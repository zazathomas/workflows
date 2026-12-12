package broker

import (
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func TestJobSchedulingReason(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	queued := func(capabilities ...string) ActiveJob {
		return ActiveJob{ID: "job", State: "queued", CreatedAt: now.Add(-time.Minute), Capabilities: capabilities}
	}
	worker := func(labels ...string) WorkerStatus {
		return WorkerStatus{ID: "r-" + api.RandomHex(16), Labels: labels, Active: true, State: "online"}
	}
	busy := worker("native")
	busy.ActiveJob = &ActiveJob{ID: "running"}
	draining := worker("native")
	draining.Draining, draining.State = true, "draining"
	offline := worker("native")
	offline.State = "offline"

	for _, tc := range []struct {
		name         string
		job          ActiveJob
		workers      []WorkerStatus
		concurrency  int
		activeLeases int
		want         string
	}{
		{name: "no worker declares the capability", job: queued("gpu"), workers: []WorkerStatus{worker("native")}, concurrency: 2, want: reasonNoCompatibleWorker},
		{name: "no worker is enrolled", job: queued(), concurrency: 2, want: reasonNoCompatibleWorker},
		{name: "matching workers are offline", job: queued("native"), workers: []WorkerStatus{offline}, concurrency: 2, want: reasonNoCompatibleWorker},
		{name: "matching workers drain", job: queued("native"), workers: []WorkerStatus{draining}, concurrency: 2, want: reasonDraining},
		{name: "the pool holds every lease", job: queued("native"), workers: []WorkerStatus{worker("native")}, concurrency: 2, activeLeases: 2, want: reasonPoolFull},
		{name: "every compatible worker is busy", job: queued("native"), workers: []WorkerStatus{busy}, concurrency: 2, want: reasonBusy},
		{name: "a credential delay without a retry time comes before worker state", job: ActiveJob{State: "queued", CreatedAt: now, Capabilities: []string{"native"}, BlockedReason: blockedReasonProvider}, workers: []WorkerStatus{worker("native")}, concurrency: 2, want: reasonCredentialUnavailable},
		{name: "a pending credential retry is retry-delayed", job: func() ActiveJob {
			job := queued("native")
			at := now.Add(time.Second)
			job.RetryAt, job.BlockedReason = &at, blockedReasonProvider
			return job
		}(), workers: []WorkerStatus{worker("native")}, concurrency: 2, want: reasonRetryDelayed},
		{name: "a credential retry past its deadline is credential-unavailable", job: func() ActiveJob {
			job := queued("native")
			at := now.Add(-time.Second)
			job.RetryAt, job.BlockedReason = &at, blockedReasonProvider
			return job
		}(), workers: []WorkerStatus{worker("native")}, concurrency: 2, want: reasonCredentialUnavailable},
		{name: "a future retry time without a credential delay is retry-delayed", job: func() ActiveJob {
			job := queued("native")
			at := now.Add(time.Second)
			job.RetryAt = &at
			return job
		}(), workers: []WorkerStatus{worker("native")}, concurrency: 2, want: reasonRetryDelayed},
		{name: "a free compatible worker can claim it", job: queued("native"), workers: []WorkerStatus{worker("native")}, concurrency: 2, want: ""},
		{name: "a job with no capabilities matches any worker", job: queued(), workers: []WorkerStatus{worker("other")}, concurrency: 2, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, jobSchedulingReason(tc.job, tc.workers, tc.concurrency, tc.activeLeases, now))
		})
	}
}

func TestEffectiveCapacity(t *testing.T) {
	online := WorkerStatus{Active: true, State: "online"}
	draining := WorkerStatus{Active: true, State: "draining", Draining: true}
	offline := WorkerStatus{Active: true, State: "offline"}
	revoked := WorkerStatus{Active: false, State: "revoked"}
	assert.Equal(t, 0, effectiveCapacity(4, nil))
	assert.Equal(t, 2, effectiveCapacity(4, []WorkerStatus{online, online, draining, offline, revoked}))
	assert.Equal(t, 2, effectiveCapacity(2, []WorkerStatus{online, online, online}))
	assert.Equal(t, 0, effectiveCapacity(4, []WorkerStatus{draining, offline, revoked}))
}

func TestQueueAgeSeconds(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	assert.Zero(t, queueAgeSeconds(nil, now))
	jobs := []ActiveJob{
		{State: "running", CreatedAt: now.Add(-time.Hour)},
		{State: "queued", CreatedAt: now.Add(-30 * time.Second)},
		{State: "queued", CreatedAt: now.Add(-2 * time.Minute)},
		{State: "queued", CreatedAt: now.Add(time.Minute)},
	}
	// The oldest queued job sets the age; a clock skew never yields a
	// negative age because a later job is ignored.
	assert.Equal(t, 120.0, queueAgeSeconds(jobs, now))
}

func TestWorkerSupports(t *testing.T) {
	assert.True(t, workerSupports(nil, nil))
	assert.True(t, workerSupports([]string{"linux"}, nil))
	assert.True(t, workerSupports([]string{"gpu", "linux", "dind"}, []string{"linux", "gpu"}))
	assert.False(t, workerSupports([]string{"linux"}, []string{"gpu"}))
}

func TestSchedulingDiagnosticsShape(t *testing.T) {
	s := testServer(t)
	s.scheduling.observeLock(2 * time.Millisecond)
	s.scheduling.observeTransaction(3 * time.Millisecond)
	s.scheduling.observeKMS(4 * time.Millisecond)
	s.scheduling.claims.Add(5)
	s.scheduling.emptyClaims.Add(2)
	reasons := newReasonCounts()
	reasons[reasonBusy] = 2
	got := s.schedulingDiagnostics(3, reasons)
	assert.Equal(t, 2.0, got.LockWaitMillis)
	assert.Equal(t, int64(1), got.LockAcquisitions)
	assert.Equal(t, 3.0, got.TransactionMillis)
	assert.Equal(t, int64(1), got.Transactions)
	assert.Equal(t, int64(5), got.Claims)
	assert.Equal(t, int64(2), got.EmptyClaims)
	assert.Equal(t, 3, got.ActiveLeases)
	assert.Equal(t, 4.0, got.KMSLatencyMillis)
	assert.Equal(t, int64(1), got.KMSCalls)
	assert.Equal(t, 2, got.Reasons[reasonBusy])
	for _, reason := range schedulingReasons {
		assert.Contains(t, got.Reasons, reason, "every bounded reason is reported")
	}
}

func TestSchedulingKMSLatencyIsMeasured(t *testing.T) {
	s := testServer(t)
	kms := newTestKMS(kmsKeyA)
	c, err := newCredentialCipher("builds/build", testKeyring(t, "k1", 1), kms)
	require.NoError(t, err)
	c.scheduling = &s.scheduling
	record := CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "value"}}}
	sealed, err := c.seal(t.Context(), record)
	require.NoError(t, err)
	_, err = c.open(t.Context(), record.Name, sealed)
	require.NoError(t, err)
	got := s.schedulingDiagnostics(0, newReasonCounts())
	assert.Equal(t, int64(2), got.KMSCalls, "one wrap and one unwrap")
	assert.Positive(t, got.KMSLatencyMillis)
}

// TestPostgresSchedulingContentionKeepsUniquenessAndCap queues jobs behind two
// broker replicas and more workers than the pool has room for. Every claim
// takes the pool advisory lock, so exactly the pool's concurrency is handed
// out, no job is handed out twice and no worker holds two leases. Completing
// a round frees the same number of slots for the next one.
func TestPostgresSchedulingContentionKeepsUniquenessAndCap(t *testing.T) {
	db, ctx := postgresDB(t)
	namespace := "sched-" + api.RandomHex(6)
	cfg := Config{Namespace: namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 2}
	first, err := NewServer(db, cfg)
	require.NoError(t, err)
	second, err := NewServer(db, cfg)
	require.NoError(t, err)
	scope := namespace + "/build"

	const workers = 6
	ids := make([]string, workers)
	for i := range ids {
		ids[i] = "r-" + api.RandomHex(16)
		_, err := db.ExecContext(ctx, `INSERT INTO runner_broker_workers(id,scope,key,labels,last_seen)
			VALUES($1,$2,$3,'{native}',clock_timestamp())`, ids[i], scope, []byte(api.RandomHex(32)))
		require.NoError(t, err)
	}
	const jobs = 12
	for i := 0; i < jobs; i++ {
		in := validSubmission()
		in.Workflow.Namespace = namespace
		in.Workflow.Name = fmt.Sprintf("sched-%02d", i)
		in.Workflow.UID = fmt.Sprintf("wf-%02d", i)
		in.Node = in.Workflow.Name + ".remote"
		in.Capabilities = []string{"native"}
		_, err := first.submit(ctx, in)
		require.NoError(t, err)
	}

	// Two claims per worker race through both replicas. The advisory lock
	// serialises capacity checks, so only the pool's two slots are filled.
	claimed := make(chan *api.JobSpec, workers*2)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers*2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			server := first
			if i%2 == 1 {
				server = second
			}
			<-start
			job, err := server.claim(ctx, ids[i%workers])
			require.NoError(t, err)
			if job != nil {
				claimed <- job
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(claimed)
	var handed []*api.JobSpec
	for job := range claimed {
		handed = append(handed, job)
	}
	require.Len(t, handed, 2, "the pool hands out exactly its concurrency")

	assertLiveLeases(t, db, scope, 2, 2)
	assertNoRepeatedAttempt(t, db, scope)

	// The queued jobs explain why they wait, and the snapshot reports the
	// pool-scoped measurements without a per-job label.
	snap, err := first.Fleet(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, snap.Health.ActiveJobs)
	assert.Equal(t, 2, snap.Health.EffectiveCapacity)
	assert.Positive(t, snap.Health.QueueAgeSeconds)
	require.NotNil(t, snap.Scheduling)
	assert.Equal(t, 2, snap.Scheduling.ActiveLeases)
	assert.Equal(t, jobs-2, snap.Scheduling.Reasons[reasonPoolFull])
	for _, job := range snap.ActiveJobs {
		if job.State == "queued" {
			assert.Equal(t, reasonPoolFull, job.SchedulingReason)
		}
	}

	// Completing the round frees both slots; the next round keeps the same
	// invariants rather than exceeding the cap.
	for _, job := range handed {
		require.NoError(t, first.complete(ctx, job.RunnerID, api.ResultRequest{
			JobID: job.ID, Token: job.Token, Result: api.Result{Phase: api.PhaseSucceeded},
		}))
	}
	next := make([]*api.JobSpec, 0, 2)
	for _, id := range ids[2:4] {
		job, err := second.claim(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, job)
		next = append(next, job)
	}
	assertLiveLeases(t, db, scope, 2, 2)
	assertNoRepeatedAttempt(t, db, scope)
	again, err := second.claim(ctx, ids[4])
	require.NoError(t, err)
	assert.Nil(t, again, "the pool cap holds after another round")
}

// assertLiveLeases requires exactly want live leases held by want distinct
// workers in scope.
func assertLiveLeases(t *testing.T, db *sql.DB, scope string, want, wantWorkers int) {
	t.Helper()
	var live, owned int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*), count(DISTINCT worker)
		FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL AND lease>clock_timestamp() AND worker<>''`, scope).Scan(&live, &owned))
	assert.Equal(t, want, live)
	assert.Equal(t, wantWorkers, owned, "each live lease belongs to a different worker")
}

// assertNoRepeatedAttempt requires that no job was claimed more than once.
func assertNoRepeatedAttempt(t *testing.T, db *sql.DB, scope string) {
	t.Helper()
	var repeated int
	require.NoError(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND attempt>1`, scope).Scan(&repeated))
	assert.Zero(t, repeated, "no job is handed out twice")
}
