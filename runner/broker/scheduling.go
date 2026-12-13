package broker

import (
	"math"
	"sync/atomic"
	"time"
)

// The bounded explanations a queued job can carry. Each is a fixed string
// that names neither a workflow, a worker, a credential nor a value, so the
// fleet view can show why a pool is not making progress without disclosing
// anything about another pool.
const (
	// reasonNoCompatibleWorker: no active, online worker declares every
	// capability the job requests.
	reasonNoCompatibleWorker = "no-compatible-worker"
	// reasonBusy: every compatible worker already holds a live lease.
	reasonBusy = "busy"
	// reasonDraining: the compatible workers are draining and take no new job.
	reasonDraining = "draining"
	// reasonPoolFull: the pool holds as many live leases as its concurrency.
	reasonPoolFull = "pool-full"
	// reasonCredentialUnavailable: the job waits for a credential that cannot
	// be decrypted right now.
	reasonCredentialUnavailable = "credential-unavailable"
	// reasonRetryDelayed: the job is waiting for a retry time the broker set.
	reasonRetryDelayed = "retry-delayed"
	reasonManualRetry  = "manual-retry"
)

// schedulingReasons is the complete set of explanations. A fleet snapshot
// counts every one, including the reasons no job currently carries, so a
// consumer always reads the same bounded fields.
var schedulingReasons = []string{
	reasonNoCompatibleWorker,
	reasonBusy,
	reasonDraining,
	reasonPoolFull,
	reasonCredentialUnavailable,
	reasonRetryDelayed,
	reasonManualRetry,
}

// schedulingCounters aggregates the broker's own scheduling measurements for
// one pool. Every counter is a single number for the whole pool: no workflow
// ID, worker ID, credential name or other per-object value becomes a label.
// The counters are cumulative since the broker process started.
type schedulingCounters struct {
	lockNanos   atomic.Int64
	lockCalls   atomic.Int64
	txNanos     atomic.Int64
	txCalls     atomic.Int64
	claims      atomic.Int64
	emptyClaims atomic.Int64
	kmsNanos    atomic.Int64
	kmsCalls    atomic.Int64
}

func (c *schedulingCounters) observeLock(d time.Duration) {
	c.lockNanos.Add(d.Nanoseconds())
	c.lockCalls.Add(1)
}

func (c *schedulingCounters) observeTransaction(d time.Duration) {
	c.txNanos.Add(d.Nanoseconds())
	c.txCalls.Add(1)
}

func (c *schedulingCounters) observeKMS(d time.Duration) {
	c.kmsNanos.Add(d.Nanoseconds())
	c.kmsCalls.Add(1)
}

// SchedulingDiagnostics is the scheduling measurement of one pool. It is
// deliberately pool-scoped: the fleet endpoint already serves one pool per
// broker, and the caller's authorization decides whether that pool is
// visible, so no measurement needs a per-workflow or per-worker label.
type SchedulingDiagnostics struct {
	// LockWaitMillis is the time spent waiting for the pool advisory lock,
	// cumulative over the process. The broker keeps serializing capacity
	// checks and allocation under that lock.
	LockWaitMillis   float64 `json:"lockWaitMillis"`
	LockAcquisitions int64   `json:"lockAcquisitions"`
	// TransactionMillis is the duration of the scheduling transactions that
	// claim, delay or fail a job, cumulative over the process.
	TransactionMillis float64 `json:"transactionMillis"`
	Transactions      int64   `json:"transactions"`
	// Claims and EmptyClaims count claim calls and the calls that found no
	// job for the worker.
	Claims      int64 `json:"claims"`
	EmptyClaims int64 `json:"emptyClaims"`
	// ActiveLeases is the number of jobs holding a live lease when the
	// snapshot was taken.
	ActiveLeases int `json:"activeLeases"`
	// KMSLatencyMillis and KMSCalls measure remote data-key wrap and unwrap
	// calls, cumulative over the process.
	KMSLatencyMillis float64 `json:"kmsLatencyMillis"`
	KMSCalls         int64   `json:"kmsCalls"`
	// Reasons counts queued jobs by their bounded explanation. Every reason
	// is present, including those with a zero count.
	Reasons map[string]int `json:"reasons"`
}

func millis(nanos int64) float64 {
	return float64(nanos) / float64(time.Millisecond)
}

// schedulingDiagnostics snapshots the pool's counters. reasons must contain
// every bounded reason; newReasonCounts supplies that shape.
func (s *Server) schedulingDiagnostics(activeLeases int, reasons map[string]int) SchedulingDiagnostics {
	c := &s.scheduling
	return SchedulingDiagnostics{
		LockWaitMillis:    millis(c.lockNanos.Load()),
		LockAcquisitions:  c.lockCalls.Load(),
		TransactionMillis: millis(c.txNanos.Load()),
		Transactions:      c.txCalls.Load(),
		Claims:            c.claims.Load(),
		EmptyClaims:       c.emptyClaims.Load(),
		ActiveLeases:      activeLeases,
		KMSLatencyMillis:  millis(c.kmsNanos.Load()),
		KMSCalls:          c.kmsCalls.Load(),
		Reasons:           reasons,
	}
}

func newReasonCounts() map[string]int {
	counts := make(map[string]int, len(schedulingReasons))
	for _, reason := range schedulingReasons {
		counts[reason] = 0
	}
	return counts
}

// effectiveCapacity is how many jobs the pool can run right now: its
// configured concurrency, limited by the active, online workers that are not
// draining. Each worker holds at most one live lease.
func effectiveCapacity(concurrency int, workers []WorkerStatus) int {
	available := 0
	for _, w := range workers {
		if w.Active && !w.Draining && w.State == "online" {
			available++
		}
	}
	if available > concurrency {
		return concurrency
	}
	return available
}

// queueAgeSeconds is the age of the oldest queued job at now, or zero when no
// job is queued. It is measured on the broker's clock, so a browser's clock
// never changes the value.
func queueAgeSeconds(jobs []ActiveJob, now time.Time) float64 {
	var oldest time.Time
	for _, job := range jobs {
		if job.State != "queued" {
			continue
		}
		if oldest.IsZero() || job.CreatedAt.Before(oldest) {
			oldest = job.CreatedAt
		}
	}
	if oldest.IsZero() {
		return 0
	}
	seconds := now.Sub(oldest).Seconds()
	if seconds < 0 {
		return 0
	}
	return math.Round(seconds*1000) / 1000
}

// jobSchedulingReason explains why a queued job is not claimable right now,
// using the bounded set above, or returns "" for a job a compatible idle
// worker could take. A future retry time comes first: while a credential
// delay is pending, the job's wait is the retry deadline, and its
// blockedReason still carries the credential context. Once that deadline has
// passed and the job waits for the next claim, the credential reason remains.
// Either comes before the pool's worker state, because the job would still
// wait after a worker became free.
func jobSchedulingReason(job ActiveJob, workers []WorkerStatus, concurrency, activeLeases int, now time.Time) string {
	if job.RetryAt != nil && job.RetryAt.After(now) {
		return reasonRetryDelayed
	}
	if job.BlockedReason != "" {
		return reasonCredentialUnavailable
	}
	online, draining, free := 0, 0, false
	for _, w := range workers {
		if !w.Active || !workerSupports(w.Labels, job.Capabilities) {
			continue
		}
		if w.Draining || w.State == "draining" {
			draining++
			continue
		}
		if w.State != "online" {
			continue
		}
		online++
		if w.ActiveJob == nil {
			free = true
		}
	}
	switch {
	case online == 0 && draining > 0:
		return reasonDraining
	case online == 0:
		return reasonNoCompatibleWorker
	case activeLeases >= concurrency:
		return reasonPoolFull
	case !free:
		return reasonBusy
	}
	return ""
}

// workerSupports reports whether a worker's labels declare every capability
// a job requests. An empty request matches every worker.
func workerSupports(labels, capabilities []string) bool {
	for _, capability := range capabilities {
		found := false
		for _, label := range labels {
			if label == capability {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
