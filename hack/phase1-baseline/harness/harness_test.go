package harness

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSummarizeUsesNearestRank(t *testing.T) {
	d := Summarize([]float64{5, 1, 3, 2, 4})
	if d.Samples != 5 || d.Mean != 3 || d.Min != 1 || d.Max != 5 || d.P50 != 3 || d.P95 != 5 || d.P99 != 5 {
		t.Fatalf("got %+v", d)
	}
	// With 20 samples the 95th percentile is the 19th: ceil(0.95*20).
	samples := make([]float64, 20)
	for i := range samples {
		samples[i] = float64(i + 1)
	}
	d = Summarize(samples)
	if d.P95 != 19 || d.P99 != 20 || d.P50 != 10 {
		t.Fatalf("got %+v", d)
	}
	if math.Abs(d.Stdev-math.Sqrt(33.25)) > 1e-9 || math.Abs(d.CV-math.Sqrt(33.25)/10.5) > 1e-9 {
		t.Fatalf("variance: %+v", d)
	}
}

func TestFixtureIsDeterministic(t *testing.T) {
	spec := FixtureSpec{Workflows: 200, ActiveRatio: 0.25, Namespaces: 4, Jobs: 3, OffloadRatio: 0.2, OffloadNodes: 16, InlineNodes: 8, InstanceID: "my-instanceid"}
	a, b := Generate(spec, DefaultSeed), Generate(spec, DefaultSeed)
	if a.Digest() != b.Digest() {
		t.Fatal("the same spec and seed built two fixtures")
	}
	if c := Generate(spec, DefaultSeed+1); c.Digest() == a.Digest() {
		t.Fatal("another seed built the same fixture")
	}
	if a.Active != 50 || a.Offloaded != 40 || len(a.Workflows) != 200 || len(a.Offloads) != 40 {
		t.Fatalf("active %d, offloaded %d, workflows %d, offloads %d", a.Active, a.Offloaded, len(a.Workflows), len(a.Offloads))
	}
	// An offloaded workflow carries the version of its record and no nodes; the record holds them.
	offloaded := 0
	for _, wf := range a.Workflows {
		if wf.Status.OffloadNodeStatusVersion == "" {
			if len(wf.Status.Nodes) != 9 {
				t.Fatalf("%s keeps %d inline nodes, want 9", wf.Name, len(wf.Status.Nodes))
			}
			continue
		}
		offloaded++
		if wf.Status.Nodes != nil || len(wf.Status.Nodes) != 0 {
			t.Fatalf("%s is offloaded and still holds nodes", wf.Name)
		}
		var found *Offload
		for i := range a.Offloads {
			if a.Offloads[i].UID == string(wf.UID) {
				found = &a.Offloads[i]
			}
		}
		if found == nil || found.Version != wf.Status.OffloadNodeStatusVersion || len(found.JSON) == 0 {
			t.Fatalf("%s has no offload record matching its version", wf.Name)
		}
		var nodes int
		if err := json.Unmarshal(found.JSON, &nodes); err == nil || nodes != 0 {
			t.Fatal("the record does not hold a node map")
		}
	}
	if offloaded != 40 || a.WorkflowBytes == 0 || a.OffloadBytes == 0 {
		t.Fatalf("offloaded %d, workflow bytes %d, offload bytes %d", offloaded, a.WorkflowBytes, a.OffloadBytes)
	}
	// Every workflow has the instance label; a list page is newest first.
	for i, wf := range a.Workflows {
		if wf.Labels["workflows.argoproj.io/controller-instanceid"] != "my-instanceid" {
			t.Fatalf("%s has no instance label", wf.Name)
		}
		if i > 0 && wf.Status.StartedAt.After(a.Workflows[i-1].Status.StartedAt.Time) {
			t.Fatal("the workflows are not newest first")
		}
	}
	if f := a.Facts(); len(f) != 7 {
		t.Fatalf("facts: %v", f)
	}
}

func setRunEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv(EnvRevision, "0123abcd")
	t.Setenv(EnvSubjectDigest, "fnv:1")
	t.Setenv(EnvCPULimit, "4.0")
	t.Setenv(EnvMemoryBytes, "4294967296")
	t.Setenv(EnvImage, "golang@sha256:1")
}

func TestRunMeasuresEveryOperation(t *testing.T) {
	setRunEnvironment(t)
	s := NewSession(Store)
	w := s.Workload("store_count", "counts", TrafficInProcess, map[string]string{"workflows": "100"})
	w.Repetitions, w.Setup.Digest = 3, "fixture"
	var calls, after atomic.Int64
	err := w.Run(Run{
		Operations: 10, Concurrency: 3, Warmup: 2,
		Op:     func(worker, i int) error { calls.Add(1); return nil },
		After:  func(worker, i int) error { after.Add(1); return nil },
		Probes: []Probe{{Name: "rows_returned", Unit: "count/op", Collection: "counted", Gate: true, Read: func() float64 { return float64(calls.Load()) }}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != int64(10*3+2) || after.Load() != int64(10*3+2) {
		t.Fatalf("ops %d, after %d", calls.Load(), after.Load())
	}
	metric := map[string]*Metric{}
	for i := range w.Metrics {
		metric[w.Metrics[i].Name] = &w.Metrics[i]
	}
	if l := metric["latency"]; l.All.Samples != 30 || len(l.Repetitions) != 3 || l.Kind != KindLatency || l.Unit != "ms" {
		t.Fatalf("latency: %+v", l)
	}
	if p := metric["rows_returned"]; p.All.Mean != 1 || p.Advisory || len(p.Repetitions) != 3 {
		t.Fatalf("probe: %+v", p)
	}
	for _, name := range []string{"allocs", "bytes_allocated", "throughput"} {
		if metric[name] == nil || metric[name].All.Samples != 3 {
			t.Fatalf("%s is not recorded per repetition", name)
		}
	}
	if metric["throughput"].Advisory != true {
		t.Fatal("throughput is advisory")
	}
	if err := Validate(s.Report()); err != nil {
		t.Fatal("a measured report does not validate:", err)
	}
	// A failing operation stops the run.
	failing := s.Workload("store_count", "counts", TrafficInProcess, map[string]string{"workflows": "200"})
	failing.Repetitions, failing.Setup.Digest = 1, "fixture"
	if err := failing.Run(Run{Operations: 2, Op: func(worker, i int) error { return errors.New("boom") }}); err == nil || !strings.Contains(err.Error(), "store_count: operation 0 of worker 0: boom") {
		t.Fatalf("a failing operation returned %v", err)
	}
}

// validReport returns a report that validates, with one measured workload.
func validReport(component string) *Report {
	r := &Report{
		Format: Format, Harness: Name, Profile: Smoke, Component: component, Seed: DefaultSeed,
		Revision:    Revision{Tested: "0123abcd", Tree: "dirty", Subject: "server/workflow", SubjectDigest: "fnv:1", Recorded: time.RFC3339},
		Environment: Environment{GoVersion: "go1.27.3", Platform: "linux/arm64", Image: "golang@sha256:1", NumCPU: 4, GoMaxProcs: 4, CPULimit: "4.0", MemoryBytes: 4 << 30},
	}
	w := Workload{
		Name: "store_count", Description: "counts", Traffic: TrafficInProcess, Dimensions: map[string]string{"workflows": "100"},
		Concurrency: 1, Repetitions: 2, Operations: 5, Setup: Setup{Digest: "fixture"}, Checks: []Check{{Name: "count", Passed: true}},
	}
	for _, m := range []Metric{
		{Name: "latency", Kind: KindLatency, Unit: "ms", Collection: collectionLatency},
		{Name: "allocs", Kind: KindAllocation, Unit: "allocs/op", Collection: collectionAllocs},
	} {
		for rep := range w.Repetitions {
			m.Repetitions = append(m.Repetitions, Repetition{Index: rep, Operations: 5, Value: 2, Mean: 2, P50: 2, P95: 2, P99: 2, Max: 2})
		}
		m.All = Distribution{Samples: w.Operations * w.Repetitions, Mean: 2, P95: 2}
		w.Metrics = append(w.Metrics, m)
	}
	r.Workloads = append(r.Workloads, &w)
	return r
}

func TestValidateRejectsUntrustworthyReports(t *testing.T) {
	if err := Validate(validReport(Store)); err != nil {
		t.Fatal("a valid report does not validate:", err)
	}
	for name, break_ := range map[string]func(r *Report){
		"format":             func(r *Report) { r.Format++ },
		"harness":            func(r *Report) { r.Harness = "other" },
		"profile":            func(r *Report) { r.Profile = "quick" },
		"component":          func(r *Report) { r.Component = "server" },
		"seed":               func(r *Report) { r.Seed = 0 },
		"revision":           func(r *Report) { r.Revision.SubjectDigest = "" },
		"no cpu limit":       func(r *Report) { r.Environment.CPULimit = "" },
		"no memory limit":    func(r *Report) { r.Environment.MemoryBytes = 0 },
		"traffic":            func(r *Report) { r.Workloads[0].Traffic = "live cluster" },
		"failed check":       func(r *Report) { r.Workloads[0].Checks[0].Passed = false },
		"fixture digest":     func(r *Report) { r.Workloads[0].Setup.Digest = "" },
		"missing latency":    func(r *Report) { r.Workloads[0].Metrics[0].Name = "time" },
		"latency samples":    func(r *Report) { r.Workloads[0].Metrics[0].All.Samples = 3 },
		"missing metric":     func(r *Report) { r.Workloads[0].Name = "list_page" },
		"repetitions":        func(r *Report) { r.Workloads[0].Metrics[1].Repetitions = nil },
		"negative value":     func(r *Report) { r.Workloads[0].Metrics[1].Repetitions[0].Value = -1 },
		"uncollected metric": func(r *Report) { r.Workloads[0].Metrics[1].Collection = "" },
	} {
		t.Run(name, func(t *testing.T) {
			r := validReport(Store)
			break_(r)
			if err := Validate(r); err == nil {
				t.Fatal("validated")
			}
		})
	}
}

func TestValidateDirDemandsWholeRun(t *testing.T) {
	dir := t.TempDir()
	if err := ValidateDir(dir, Smoke); err == nil {
		t.Fatal("an empty directory validated")
	}
	for _, component := range Components {
		r := validReport(component)
		if component == Broker {
			r.Workloads[0].Dimensions = map[string]string{"jobs": "100"}
		}
		if err := Write(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := ValidateDir(dir, Smoke); err != nil {
		t.Fatal("a whole smoke run does not validate:", err)
	}
	if err := ValidateDir(dir, Full); err == nil {
		t.Fatal("a smoke run validated as full")
	}
	other := validReport(Broker)
	other.Seed++
	if err := Write(dir, other); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDir(dir, Smoke); err == nil || !strings.Contains(err.Error(), "seed") {
		t.Fatalf("a run of two seeds validated: %v", err)
	}
}

// written returns a directory holding one valid result per component, as
// edit leaves it.
func written(t *testing.T, edit func(component string, r *Report)) string {
	t.Helper()
	dir := t.TempDir()
	for _, component := range Components {
		r := validReport(component)
		if edit != nil {
			edit(component, r)
		}
		if err := Write(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// grown scales a workload's latency percentile, allocations and a gated
// counter by factor.
func grown(w *Workload, factor float64) {
	for i := range w.Metrics {
		m := &w.Metrics[i]
		m.All.P95 *= factor
		m.All.Mean *= factor
		for j := range m.Repetitions {
			m.Repetitions[j].P95 *= factor
			m.Repetitions[j].Value *= factor
		}
	}
}

func TestCompareFlagsComparableGrowthOnly(t *testing.T) {
	baseline := written(t, func(component string, r *Report) {
		w := r.Workloads[0]
		w.Metrics = append(w.Metrics, Metric{Name: "sql_statements", Kind: KindCounter, Unit: "count/op", Collection: "counted"})
		w.Metrics = append(w.Metrics, Metric{Name: "throughput", Kind: KindThroughput, Unit: "ops/s", Collection: collectionThrough, Advisory: true})
		for i := 2; i < len(w.Metrics); i++ {
			w.Metrics[i].Repetitions = append(w.Metrics[i].Repetitions, Repetition{Index: 0, Operations: 5, Value: 10}, Repetition{Index: 1, Operations: 5, Value: 12})
			w.Metrics[i].All = Distribution{Samples: 2, Mean: 11}
		}
	})
	candidate := written(t, func(component string, r *Report) {
		w := r.Workloads[0]
		// Latency and allocations grow by half, the counter by one.
		w.Metrics[0].All.P95 *= 1.5
		w.Metrics[1].All.Mean *= 1.5
		for i := range w.Metrics[0].Repetitions {
			w.Metrics[0].Repetitions[i].P95 *= 1.5
			w.Metrics[1].Repetitions[i].Value *= 1.5
		}
		w.Metrics = append(w.Metrics, Metric{Name: "sql_statements", Kind: KindCounter, Unit: "count/op", Collection: "counted"})
		w.Metrics = append(w.Metrics, Metric{Name: "throughput", Kind: KindThroughput, Unit: "ops/s", Collection: collectionThrough, Advisory: true})
		for i := 2; i < len(w.Metrics); i++ {
			w.Metrics[i].Repetitions = append(w.Metrics[i].Repetitions, Repetition{Index: 0, Operations: 5, Value: 100}, Repetition{Index: 1, Operations: 5, Value: 100})
			w.Metrics[i].All = Distribution{Samples: 2, Mean: 100}
		}
	})
	c, err := Compare(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Comparable || len(c.Unmatched) != 0 {
		t.Fatalf("comparable %v, unmatched %v", c.Comparable, c.Unmatched)
	}
	flags := map[string]bool{}
	for _, v := range c.Flags() {
		flags[v.Metric+": "+v.Flag] = true
	}
	for _, want := range []string{"latency: " + FlagLatency, "allocs: " + FlagAllocation, "sql_statements: " + FlagCounter} {
		if !flags[want] {
			t.Fatalf("%s is not flagged: %v", want, flags)
		}
	}
	if flags["throughput: "+FlagCounter] || flags["throughput: "+FlagLatency] {
		t.Fatal("an advisory metric is flagged")
	}
	if len(c.Flags()) != 3*len(Components) {
		t.Fatalf("flags: %v", flags)
	}
}

func TestNoiseFloors(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		base, next float64
		concurrent bool
		want       string
	}{
		{"latency", KindLatency, 0.2, 0.3, false, ""},
		{"bytes_allocated", KindAllocation, 448, 608, false, ""},
		{"bytes_allocated", KindAllocation, 448, 1024, false, FlagAllocation},
		{"sql_statements", KindCounter, 33, 33.5, true, ""},
		{"sql_statements", KindCounter, 33, 33.5, false, FlagCounter},
		{"lock_acquisitions", KindCounter, 3, 4, true, FlagCounter},
	} {
		metric := func(v float64) *Metric {
			return &Metric{Name: tc.name, Kind: tc.kind, All: Distribution{P95: v, Mean: v},
				Repetitions: []Repetition{{P95: v, Value: v}, {P95: v, Value: v}}}
		}
		base, next := metric(tc.base), metric(tc.next)
		if got := judge(base, next, tc.concurrent); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
		if tc.kind == KindAllocation {
			next.Repetitions[0] = base.Repetitions[0]
			if judge(base, next, false) != "" {
				t.Error("one noisy repetition should not trigger a flag")
			}
		}
	}
}

func TestCompareIgnoresNoiseAndIncomparableRuns(t *testing.T) {
	baseline := written(t, func(component string, r *Report) {
		// The baseline's repetitions spread from 2 to 5, with a 95th percentile of 3.
		m := r.Workloads[0].Metrics[0]
		m.All.P95 = 3
		m.Repetitions[1].P95 = 5
	})
	// Growth beyond the limit but within the baseline's own spread is noise.
	noisy := written(t, func(component string, r *Report) {
		r.Workloads[0].Metrics[0].All.P95 = 4
	})
	c, err := Compare(baseline, noisy)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Flags()) != 0 {
		t.Fatalf("noise is flagged: %+v", c.Flags())
	}
	// Another environment, seed or fixture makes the runs incomparable.
	for name, edit := range map[string]func(component string, r *Report){
		"database": func(component string, r *Report) {
			if component == Broker {
				r.Environment.Database = &Database{Version: "different", CPULimit: "1"}
			}
		},
		"environment":  func(component string, r *Report) { r.Environment.CPULimit = "8.0" },
		"seed":         func(component string, r *Report) { r.Seed++ },
		"profile":      func(component string, r *Report) { r.Profile = Full },
		"fixture":      func(component string, r *Report) { r.Workloads[0].Setup.Digest = "another" },
		"repetitions":  func(component string, r *Report) { r.Workloads[0].Concurrency = 3 },
		"workload set": func(component string, r *Report) { r.Workloads[0].Dimensions = map[string]string{"workflows": "200"} },
	} {
		t.Run(name, func(t *testing.T) {
			other := written(t, func(component string, r *Report) {
				edit(component, r)
				grown(r.Workloads[0], 3)
			})
			c, err := Compare(baseline, other)
			if err != nil {
				t.Fatal(err)
			}
			if name == "workload set" {
				// One workload is missing on each side, for each component.
				if len(c.Unmatched) != 2*len(Components) {
					t.Fatalf("unmatched %v", c.Unmatched)
				}
			} else if name == "fixture" || name == "repetitions" {
				if len(c.Unmatched) != len(Components) {
					t.Fatalf("unmatched %v", c.Unmatched)
				}
			} else if c.Comparable || len(c.Reasons) == 0 {
				t.Fatalf("comparable %v, reasons %v", c.Comparable, c.Reasons)
			}
			if len(c.Flags()) != 0 {
				t.Fatalf("an incomparable run is flagged: %+v", c.Flags())
			}
		})
	}
}

// TestCommittedResultsValidate checks the results committed with the harness:
// what the full and the smoke runs measured must still satisfy the format.
func TestCommittedResultsValidate(t *testing.T) {
	for profile, dir := range map[string]string{Full: "../results/full", Smoke: "../results/smoke"} {
		if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			t.Skipf("no committed %s results: run hack/phase1-baseline/run.sh %s", profile, profile)
		}
		if err := ValidateDir(dir, profile); err != nil {
			t.Errorf("%s: %v", profile, err)
		}
	}
}

// TestConcurrentOperationsRunOnce makes sure the concurrent measurement
// performs each operation exactly once, however many goroutines share them.
func TestConcurrentOperationsRunOnce(t *testing.T) {
	s := NewSession(Workflows)
	w := s.Workload("hub_fanout", "fans out", TrafficInProcess, map[string]string{"workflows": "100"})
	w.Repetitions, w.Setup.Digest = 2, "fixture"
	var mu sync.Mutex
	seen := map[int]int{}
	err := w.Run(Run{
		Operations: 97, Concurrency: 8,
		Op: func(worker, i int) error {
			mu.Lock()
			defer mu.Unlock()
			seen[i]++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 97 {
		t.Fatalf("%d distinct operations", len(seen))
	}
	for i, n := range seen {
		if n != 2 {
			t.Fatalf("operation %d ran %d times", i, n)
		}
	}
	if w.Concurrency != 8 || w.Operations != 97 {
		t.Fatalf("workload: %+v", w)
	}
}

func TestFilenames(t *testing.T) {
	if got := ResultFile(Broker); got != "runner-broker.json" {
		t.Fatal(got)
	}
	dir := t.TempDir()
	if err := Write(dir, validReport(Workflows)); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, Workflows); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, Broker); err == nil {
		t.Fatal("read a result that was not written")
	}
	if _, err := os.Stat(filepath.Join(dir, "server-workflow.json.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the temporary file was left behind")
	}
}
