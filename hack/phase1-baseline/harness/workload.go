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

// How the measured allocations and time of an operation are collected. They
// are recorded with every metric so a result says what its numbers are.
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
	// repetition, so caches and prepared statements do not burden the first.
	Warmup int
	// Op performs operation i. worker is the goroutine's index, and zero
	// unless Concurrency is greater than one.
	Op func(worker, i int) error
	// After, when set, runs after each operation outside its measured time,
	// to restore what the operation changed. It still counts towards the
	// operation's allocations.
	After func(worker, i int) error
	// Probes read the counters recorded per operation.
	Probes []Probe
}

// Run measures the workload. It returns the first operation that failed, and
// records nothing for the repetition that failed.
func (w *Workload) Run(run Run) error {
	if run.Operations < 1 {
		return fmt.Errorf("workload %s: Run needs Operations", w.Name)
	}
	if run.Op == nil {
		return fmt.Errorf("workload %s: Run needs Op", w.Name)
	}
	if w.Repetitions < 1 {
		return fmt.Errorf("workload %s: set Repetitions before Run", w.Name)
	}
	w.Operations = run.Operations
	w.Warmup = max(run.Warmup, 0)
	w.Concurrency = max(run.Concurrency, 1)
	metrics := []Metric{
		{Name: "latency", Kind: KindLatency, Unit: "ms", Collection: collectionLatency},
		{Name: "allocs", Kind: KindAllocation, Unit: "allocs/op", Collection: collectionAllocs},
		{Name: "bytes_allocated", Kind: KindAllocation, Unit: "bytes/op", Collection: collectionBytes},
		{Name: "throughput", Kind: KindThroughput, Unit: "ops/s", Collection: collectionThrough, Advisory: true},
	}
	for _, probe := range run.Probes {
		metrics = append(metrics, Metric{Name: probe.Name, Kind: KindCounter, Unit: probe.Unit, Collection: probe.Collection, Advisory: !probe.Gate})
	}
	w.Metrics = append(w.Metrics, metrics...)

	for rep := range w.Repetitions {
		if rep == 0 {
			for i := range w.Warmup {
				if err := call(run, 0, i); err != nil {
					return w.fail(err)
				}
			}
		}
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
		r.Value = float64(after.Mallocs-before.Mallocs) / perOp
		metrics[1].Repetitions = append(metrics[1].Repetitions, r)
		r.Value = float64(after.TotalAlloc-before.TotalAlloc) / perOp
		metrics[2].Repetitions = append(metrics[2].Repetitions, r)
		r.Value = perOp / max(r.Seconds, 1e-9)
		metrics[3].Repetitions = append(metrics[3].Repetitions, r)
		for i, probe := range run.Probes {
			if probe.Read == nil {
				return fmt.Errorf("workload %s: probe %s needs Read", w.Name, probe.Name)
			}
			r.Value = (ended[i] - started[i]) / perOp
			metrics[len(metrics)-len(run.Probes)+i].Repetitions = append(metrics[len(metrics)-len(run.Probes)+i].Repetitions, r)
		}
		slices.Sort(samples)
		r.Value, r.Mean = samples[0]/perOp... 
```
wait: `r.Value` for latency = Mean. `r.Mean = Mean(samples)`, P50 etc.

```go
		r.Mean, r.P50, r.P95, r.P99, r.Max = mean(samples), percentile(samples, 0.50), percentile(samples, 0.95), percentile(samples, 0.99), samples[len(samples)-1]
		r.Value = r.Mean
		metrics[0].Repetitions = append(metrics[0].Repetitions, r)
		w.all = append(w.all, samples...)
	}
	for i := range metrics {
		switch metrics[i].Kind {
		case KindLatency:
			metrics[i].All = Summarize(w.all)  // hmm w.all is temp
		default:
			... summarize per-rep values
		}
	}
	return nil
}
```

Careful with the index arithmetic for probes: `metrics[len(metrics)-len(run.Probes)+i]` is right since probes are appended last. Let me restructure to hold `probeMetrics := metrics[len(metrics)-len(run.Probes):]`.

For allocation metrics' `All`: summarize over per-rep values (Distribution of per-rep per-op values).

For `fail(err)`: wraps error with workload name.

`perform`:

```go
func perform(run Run, samples []float64) error {
	if w.Concurrency == 1 → sequential
```
Write as function `perform(run Run, concurrency int, samples []float64) error`.

Concurrent: ops are distributed by an atomic counter.

Allocation in concurrent ops by goroutines: `samples[i] = ...` fine.

Now percentile/mean in stats.go:

```go
// Distribution summarizes samples of one metric.
type Distribution struct {
	Samples int     `json:"samples"`
	Mean    float64 `json:"mean"`
	Stdev   float64 `json:"stdev"`
	CV      float64 `json:"cv"`
	Min     float64 `json:"min"`
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	P99     float64 `json:"p99"`
	Max     float64 `json:"max"`
}

// Summarize returns the distribution of samples. Percentiles are nearest-rank.
func Summarize(samples []float64) Distribution
```

Stdev: population; CV = stdev/mean (0 if mean == 0).

Rounding: keep raw floats.

Now fixture.go.

```go
// FixtureSpec describes a retained-workflow fixture.
type FixtureSpec struct {
	// Workflows is how many workflows the fixture holds.
	Workflows int
	// ActiveRatio is the share of workflows that are Running or Pending; the rest finished.
	ActiveRatio float64
	// Namespaces spreads the workflows over so many namespaces.
	Namespaces int
	// Jobs is how many Jobs the workflows that run a template are spread over; every tenth workflow runs one.
	Jobs int
	// OffloadRatio is the share of workflows whose node status is offloaded.
	OffloadRatio float64
	// OffloadNodes is how many nodes each offloaded workflow has.
	OffloadNodes int
	// InlineNodes is how many nodes a workflow that is not offloaded keeps inline.
	InlineNodes int
	// InstanceID is the controller instance ID label of every workflow.
	InstanceID string
}
```

Generate:

```go
func Generate(spec FixtureSpec, seed uint64) *Fixture {
	r := rand.New(rand.NewPCG(seed, seed))
	n := spec.Workflows
	active := int(math.Round(spec.ActiveRatio * float64(n)))
	offloaded := int(math.Round(spec.OffloadRatio * float64(n)))
	// indices shuffled once: the first `active` of the permutation are active; the next `offloaded`...
	perm := r.Perm(n)
	isActive := make([]bool, n); for _, i := range perm[:active] { isActive[i] = true }
	isOffloaded := ...; perm2 := r.Perm(n)
```

To avoid overlap between active and offloaded sets (active workflows have few/no offloads in reality since offloading happens at the end? Actually offloading occurs when the status is too large — while running too). Allow overlap: independent picks.

Namespaces: `i % Namespaces`. Jobs: workflow i runs Job `job-<i%Jobs>` when `i%4 == 0`? Let me define: every workflow carries a template label unless... For the Job conflict workload I build a separate fixture anyway (fake clientset). For the list fixture: labels: instance, phase, completed, workflow-template: `build-%d` for 3/4 of workflows (`i%4 != 3`), plus a `team` label = namespace name? And `workflows.argoproj.io/workflow-archiving-status`: not set.

Timestamps: base time; `started = base.Add(time.Duration(n-i) * time.Minute)` → newest = i=n-1. Creation = started - 5 min. Finished = started + duration (for finished).

UIDs: deterministic uuid-like.

Names: `run-%06d-%s` with 5 random chars [a-z0-9].

Spec: 
```go
Spec: wfv1.WorkflowSpec{
	Entrypoint: "build",
	ServiceAccountName: "build-bot",
	Arguments: wfv1.Arguments{Parameters: []wfv1.Parameter{{Name: "revision", Value: wfv1.AnyString(...)}, {Name: "channel", Value: ...}, {Name:"verbose"}}},
	Templates: []wfv1.Template{
		{Name: "build", Steps: []wfv1.ParallelSteps{{Steps: []wfv1.WorkflowStep{{Name: "checkout", Template: "git"}, {Name:"unit-tests", Template:"test"}}}, {{Steps: []wfv1.WorkflowStep{{Name: "package", Template: "container"}}}}}},
		{Name: "git", ...},
	},
}
```
Keep templates simple to avoid validation issues (fixtures aren't validated by the server in my workloads). Use container templates only:

- "build": steps: [checkout, test, package]
- "checkout": container git image, command
- "test": container
- "package": container

Arguments: 3 parameters (one from).

Annotations: title, `workflows.argoproj.io/parameters` JSON? Keep: title + "workflows.argoproj.io/submit" + description.

Node names: for each node j: name = template name + suffix; ID = wfName + "-" + j?? IDs: `fmt.Sprintf("%s-%d", name, j)`. type Pod, phase Succeeded/Running, started/finished, message of 6 words, templateName, `BoundaryID` for step nodes: wfName. Also `PodIP`, `Daemoned`... skip.

JSON sizes: a NodeStatus marshal has lots of fields; with omitempty most are omitted; ~300 B. Fine.

Offloaded workflows: `wf.Status.Nodes = nil`, `wf.Status.OffloadNodeStatusVersion = "fnv:..."` (hash of JSON via FNV32 like the real repo) → and `Offload{UID, Version, Namespace, JSON}` records.

Facts computed. Digest: FNV-64a over concatenated workflow JSON + offload JSON (in generation order).

`Fixture.ByName`? Not needed. Provide `Fixture.Active`, etc. counts in Facts and struct fields: `Active int`, `Offloaded int`.

Also `Fixture.JSONBytes` etc.

Let me also provide a helper for the server test: `Fixture.List()` returns `[]any` for `Replace`.

Now validate.go:

```go
// Validate reports what makes a report unusable, or nil.
func Validate(r *Report) error
```
Checks as designed. Collect errors with `errors.Join`.

Required metrics:

```go
// requiredMetrics are the metrics a workload of each name must record: the baseline is defined by them, so a change that drops one is caught by the result format check rather than by a silent comparison.
var requiredMetrics = map[string][]string{
	"list_page":       {"response_bytes", "store_calls", "offload_rows_decoded"},
	"job_conflict":    {"api_requests", "runs_listed"},
	"hub_fanout":      {"events_delivered"},
	"hub_subscribe":   {"rows_returned"},
	"watch_gap":       {"native_watch_requests", "hub_served_watches", "events_replayed"},
	"store_list_page": {"rows_returned"},
	"store_list_all":  {"rows_returned"},
	"store_count":     {},
	"store_by_uid":    {"rows_returned"},
	"store_replace":   {"rows_returned"},
	"broker_claim":    {"sql_statements", "advisory_lock_acquisitions", "claims_completed"},
	"broker_submit":   {"sql_statements"},
}
```
Plus every workload requires "latency" and "allocs".

ValidateDir(dir, profile): each component file exists & validates; components match file; same seed/revision-tested/environment across; profile equals; if full → sizes present.

`Sizes` presence: for each component, the union of the `workflows` dimension (or `jobs` for broker) must cover Sizes.

Write/Read files: `Write(dir, r)` → `<component>.json` with MarshalIndent + newline.

compare.go: as designed.

Let me write all these now.</think><tool_call>write<arg_key>content</arg_key><arg_value>package harness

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
		_, r.P50, r.P95, r.P99, r.Max = quantiles(samples)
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

// CheckEqual records that got equals want.
func (w *Workload) CheckEqual(name string, got, want any) {
	w.Check(name, got == want, "got %v, want %v", got, want)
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
func quantiles(sorted []float64) (median, p95, p99, max float64) {
	rank := func(q float64) float64 {
		return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
	}
	return rank(0.50), rank(0.95), rank(0.99), sorted[len(sorted)-1]
}
