package harness

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// How the time, the allocations and the rate of an operation are collected.
// They are recorded with every metric, so a result says what its numbers are.
const (
	collectionLatency = "time.Since around the operation, per operation, wall clock"
	collectionAllocs  = "runtime.MemStats.Mallocs before and after each repetition, divided by its operations; includes the After hook"
	collectionBytes   = "runtime.MemStats.TotalAlloc before and after each repetition, divided by its operations; includes the After hook"
	collectionThrough = "operations divided by the wall-clock seconds of each repetition"
)

// Probe is a cumulative counter read before and after each repetition. Its
// change per operation is recorded as a counter metric.
type Probe struct {
	// Name is the metric's name.
	Name string
	// Unit is the metric's unit: "count/op" for counts, "bytes/op" for bytes.
	Unit string
	// Collection says how the counter is counted.
	Collection string
	// Gate marks a counter that must not grow between comparable runs, such
	// as the queries an operation makes. A counter that is not gated is
	// reported but never flagged.
	Gate bool
	// Read returns the counter's cumulative value.
	Read func() float64
}

// Run is what one workload measures: repetitions of a number of operations.
type Run struct {
	// Operations is how many operations one repetition performs.
	Operations int
	// Concurrency is how many goroutines perform them together. One, or
	// less, performs them in sequence.
	Concurrency int
	// Warmup is how many operations run unmeasured before the first
	// repetition, so cold caches and unprepared statements do not burden the
	// first.
	Warmup int
	// Op performs operation i. worker is the index of the goroutine that
	// performs it, and zero unless Concurrency is greater than one.
	Op func(worker, i int) error
	// After, when set, runs after each operation outside its measured time,
	// to restore what the operation changed. Its allocations still count
	// towards the operation's.
	After func(worker, i int) error
	// Probes read the counters recorded per operation.
	Probes []Probe
}

// Run measures the workload and records its metrics. It returns the first
// operation that failed.
func (w *Workload) Run(run Run) error {
	if w.Repetitions < 1 {
		return w.fail(errors.New("set Repetitions before Run"))
	}
	if run.Operations < 1 {
		return w.fail(errors.New("Run needs Operations"))
	}
	if run.Op == nil {
		return w.fail(errors.New("Run needs Op"))
	}
	for _, probe := range run.Probes {
		if probe.Read == nil {
			return w.fail(fmt.Errorf("probe %s needs Read", probe.Name))
		}
	}
	w.Operations, w.Warmup, w.Concurrency = run.Operations, max(run.Warmup, 0), max(run.Concurrency, 1)

	latency := Metric{Name: "latency", Kind: KindLatency, Unit: "ms", Collection: collectionLatency}
	allocs := Metric{Name: "allocs", Kind: KindAllocation, Unit: "allocs/op", Collection: collectionAllocs}
	allocated := Metric{Name: "bytes_allocated", Kind: KindAllocation, Unit: "bytes/op", Collection: collectionBytes}
	throughput := Metric{Name: "throughput", Kind: KindThroughput, Unit: "ops/s", Collection: collectionThrough, Advisory: true}
	probeMetrics := make([]Metric, len(run.Probes))
	for i, probe := range run.Probes {
		probeMetrics[i] = Metric{Name: probe.Name, Kind: KindCounter, Unit: probe.Unit, Collection: probe.Collection, Advisory: !probe.Gate}
	}

	var latencies []float64
	for rep := range w.Repetitions {
		if rep == 0 {
			for i := range w.Warmup {
				if err := call(run, 0, i); err != nil {
					return w.fail(err)
				}
			}
		}
		// The garbage collector runs and the counters are read before the
		// repetition, so nothing that ran earlier counts towards it.
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		started := readProbes(run.Probes)
		samples := make([]float64, w.Operations)
		begin := time.Now()
		if err := perform(run, samples); err != nil {
			return w.fail(err)
		}
		r := Repetition{Index: rep, Operations: w.Operations, Seconds: time.Since(begin).Seconds()}
		ended := readProbes(run.Probes)
		runtime.ReadMemStats(&after)
		perOp := float64(w.Operations)

		slices.Sort(samples)
		r.Mean = mean(samples)
		r.Value = r.Mean
		r.P50, r.P95, r.P99, r.Max = quantiles(samples)
		latency.Repetitions = append(latency.Repetitions, r)
		latencies = append(latencies, samples...)

		r.P50, r.P95, r.P99, r.Max = 0, 0, 0, 0
		r.Value = float64(after.Mallocs-before.Mallocs) / perOp
		allocs.Repetitions = append(allocs.Repetitions, r)
		r.Value = float64(after.TotalAlloc-before.TotalAlloc) / perOp
		allocated.Repetitions = append(allocated.Repetitions, r)
		r.Value = perOp / max(r.Seconds, 1e-9)
		throughput.Repetitions = append(throughput.Repetitions, r)
		for i := range probeMetrics {
			r.Value = (ended[i] - started[i]) / perOp
			probeMetrics[i].Repetitions = append(probeMetrics[i].Repetitions, r)
		}
	}

	latency.All = Summarize(latencies)
	for _, metric := range []*Metric{&allocs, &allocated, &throughput} {
		metric.All = Summarize(values(metric.Repetitions))
	}
	for i := range probeMetrics {
		probeMetrics[i].All = Summarize(values(probeMetrics[i].Repetitions))
	}
	w.Metrics = append(w.Metrics, latency, allocs, allocated, throughput)
	w.Metrics = append(w.Metrics, probeMetrics...)
	return nil
}

// Check records a correctness assertion. Its detail should say what was found
// when it did not pass.
func (w *Workload) Check(name string, passed bool, format string, args ...any) {
	w.Checks = append(w.Checks, Check{Name: name, Passed: passed, Detail: fmt.Sprintf(format, args...)})
}

// Fact records a fact about the fixture in its unit.
func (w *Workload) Fact(name, value, unit string) {
	w.Setup.Facts = append(w.Setup.Facts, Fact{Name: name, Value: value, Unit: unit})
}

// SetupDone records how long building the fixture took and what it holds.
func (w *Workload) SetupDone(digest string, seconds float64) {
	w.Setup.Digest, w.Setup.Seconds = digest, seconds
}

func (w *Workload) fail(err error) error {
	return fmt.Errorf("workload %s: %w", w.Name, err)
}

// call performs one operation and its After hook.
func call(run Run, worker, i int) error {
	if err := run.Op(worker, i); err != nil {
		return fmt.Errorf("operation %d of worker %d: %w", i, worker, err)
	}
	if run.After != nil {
		if err := run.After(worker, i); err != nil {
			return fmt.Errorf("after operation %d of worker %d: %w", i, worker, err)
		}
	}
	return nil
}

// perform runs one repetition's operations and stores each one's milliseconds.
func perform(run Run, samples []float64) error {
	if run.Concurrency <= 1 {
		for i := range run.Operations {
			start := time.Now()
			err := call(run, 0, i)
			samples[i] = float64(time.Since(start)) / float64(time.Millisecond)
			if err != nil {
				return err
			}
		}
		return nil
	}
	// The goroutines take operations from a shared counter, so a fast one
	// does more than a slow one.
	var next atomic.Int64
	failed := make([]error, run.Concurrency)
	var wg sync.WaitGroup
	for worker := range run.Concurrency {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= run.Operations {
					return
				}
				start := time.Now()
				err := call(run, worker, i)
				samples[i] = float64(time.Since(start)) / float64(time.Millisecond)
				if err != nil {
					failed[worker] = err
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range failed {
		if err != nil {
			return err
		}
	}
	return nil
}

func readProbes(probes []Probe) []float64 {
	values := make([]float64, len(probes))
	for i, probe := range probes {
		values[i] = probe.Read()
	}
	return values
}

func values(repetitions []Repetition) []float64 {
	values := make([]float64, len(repetitions))
	for i := range repetitions {
		values[i] = repetitions[i].Value
	}
	return values
}

// mean returns the arithmetic mean of samples, which are not empty.
func mean(samples []float64) float64 {
	var total float64
	for _, sample := range samples {
		total += sample
	}
	return total / float64(len(samples))
}

// quantiles returns the nearest-rank median, 95th and 99th percentile and the
// maximum of sorted samples, which are not empty.
func quantiles(sorted []float64) (median, p95, p99, largest float64) {
	rank := func(q float64) float64 {
		return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
	}
	return rank(0.50), rank(0.95), rank(0.99), sorted[len(sorted)-1]
}
