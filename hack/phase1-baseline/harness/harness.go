// Package harness is the shared part of the Phase 1 baseline: the seeded
// fixtures, the measurement loop, the result format, its validation and the
// comparison of two measured runs.
//
// It is test support only. No shipped binary imports it: the workloads live in
// the phase1_baseline_test.go files that measure the workflow server, its store
// and the runner broker, and the tool under hack/phase1-baseline/tool reads
// and compares what they wrote. See docs/phase1-baseline.md.
package harness

import (
	"os"
	"runtime"
	"strconv"
	"time"
)

const (
	// Name identifies the harness in every result it writes.
	Name = "phase1-baseline"
	// Format is the revision of the result format. It changes only when a
	// recorded field changes meaning, never when a workload is added.
	Format = 1
)

// Profiles: the small run that gates a change and the large scheduled one.
const (
	// Smoke measures the smallest fixture of each workload. A pull request
	// runs it and fails it only on a correctness violation or a malformed
	// result, never on a timing.
	Smoke = "smoke"
	// Full measures every size in Sizes with more repetitions.
	Full = "full"
)

// Components name the packages that measure a report. Each is the file name
// stem of its result.
const (
	Workflows = "server-workflow"
	Store     = "server-workflow-store"
	Broker    = "runner-broker"
)

// Components lists every result a measured run must hold.
var Components = []string{Workflows, Store, Broker}

// Sizes are the retained-workflow counts the full run measures; the smoke run
// measures the first.
var Sizes = []int{100, 1000, 10000}

// Environment variables the run script sets; the workloads skip unless
// EnvOut is set, so an ordinary go test runs none of them.
const (
	EnvOut           = "PHASE1_BASELINE_OUT"
	EnvProfile       = "PHASE1_BASELINE_PROFILE"
	EnvSeed          = "PHASE1_BASELINE_SEED"
	EnvRevision      = "PHASE1_BASELINE_REVISION"
	EnvTreeState     = "PHASE1_BASELINE_TREE"
	EnvSubject       = "PHASE1_BASELINE_SUBJECT"
	EnvSubjectDigest = "PHASE1_BASELINE_SUBJECT_DIGEST"
	EnvCPULimit      = "PHASE1_BASELINE_CPU_LIMIT"
	EnvMemoryBytes   = "PHASE1_BASELINE_MEMORY_BYTES"
	EnvImage         = "PHASE1_BASELINE_IMAGE"
	EnvDBImage       = "PHASE1_BASELINE_DATABASE_IMAGE"
	EnvDBCPULimit    = "PHASE1_BASELINE_DATABASE_CPU_LIMIT"
	EnvDBMemory      = "PHASE1_BASELINE_DATABASE_MEMORY_BYTES"
)

// Where a workload's load comes from. A result must say which of these it is,
// so no result can pass simulated traffic for a live installation's.
const (
	// TrafficInProcess: the operation runs against an in-process store.
	TrafficInProcess = "in-process"
	// TrafficSimulatedKubernetes: Kubernetes requests go to the in-process
	// fake clientset of k8s.io/client-go. Request and byte counts are real;
	// latencies are not an API server's.
	TrafficSimulatedKubernetes = "simulated-kubernetes"
	// TrafficDisposablePostgreSQL: SQL goes to a disposable PostgreSQL that
	// the run script starts for the run alone.
	TrafficDisposablePostgreSQL = "disposable-postgresql"
)

// Traffic describes where a workload's load comes from.
var Traffic = map[string]string{
	TrafficInProcess:            "in-process store; no Kubernetes, network or database",
	TrafficSimulatedKubernetes:  "k8s.io/client-go fake clientset in the test process; requests and bytes are counted for real, latencies are not a live API server's",
	TrafficDisposablePostgreSQL: "disposable PostgreSQL in a container; no other client shares it",
}

// DefaultSeed keeps a run that sets no seed repeatable.
const DefaultSeed = 20261212

// Report is one component's measured result.
type Report struct {
	Format      int         `json:"format"`
	Harness     string      `json:"harness"`
	Profile     string      `json:"profile"`
	Component   string      `json:"component"`
	Seed        uint64      `json:"seed"`
	Revision    Revision    `json:"revision"`
	Environment Environment `json:"environment"`
	// Workloads are what the component measured.
	Workloads []*Workload `json:"workloads"`
}

// Revision is the provenance of the code a run measured.
type Revision struct {
	// Tested is the commit the work tree stood on.
	Tested string `json:"tested"`
	// Tree is clean when nothing differed from that commit, dirty otherwise.
	Tree string `json:"tree"`
	// Subject lists the directories whose content SubjectDigest covers: the
	// production code the workloads exercise.
	Subject string `json:"subject"`
	// SubjectDigest pins that code by content, so two runs are known to have
	// measured the same code whatever their commits say.
	SubjectDigest string `json:"subject_digest"`
	// Recorded is when the workloads ran, RFC 3339 in UTC.
	Recorded string `json:"recorded"`
}

// Environment is what a run ran in. Two results are comparable only in one.
type Environment struct {
	GoVersion   string    `json:"go_version"`
	Platform    string    `json:"platform"`
	Image       string    `json:"image"`
	NumCPU      int       `json:"num_cpu"`
	GoMaxProcs  int       `json:"gomaxprocs"`
	CPULimit    string    `json:"cpu_limit"`
	MemoryBytes int64     `json:"memory_limit_bytes"`
	Database    *Database `json:"database,omitempty"`
}

// Database is the disposable database a component ran against.
type Database struct {
	System      string            `json:"system"`
	Version     string            `json:"version"`
	Image       string            `json:"image"`
	CPULimit    string            `json:"cpu_limit"`
	MemoryBytes int64             `json:"memory_limit_bytes"`
	Settings    map[string]string `json:"settings"`
}

// key returns the fields two comparable results must share. Only the broker
// runs against a database, so its identity is compared apart, by databaseKey.
func (e Environment) key() [5]string {
	return [5]string{e.GoVersion, e.Platform, e.CPULimit, strconv.FormatInt(e.MemoryBytes, 10), strconv.Itoa(e.GoMaxProcs)}
}

// databaseKey names the database a component ran against, or none.
func (e Environment) databaseKey() string {
	if e.Database == nil {
		return "none"
	}
	return e.Database.Version + " " + e.Database.Image
}

// Workload is one measured workload and everything the result records of it.
type Workload struct {
	// Name is the workload's identity across runs.
	Name string `json:"name"`
	// Description says what the workload exercises.
	Description string `json:"description"`
	// Traffic is one of the Traffic kinds above.
	Traffic     string            `json:"traffic"`
	Dimensions  map[string]string `json:"dimensions"`
	Concurrency int               `json:"concurrency"`
	Repetitions int               `json:"repetitions"`
	// Operations is how many operations one repetition performs.
	Operations int `json:"operations"`
	// Warmup is how many operations ran unmeasured before the first repetition.
	Warmup  int      `json:"warmup"`
	Setup   Setup    `json:"setup"`
	Checks  []Check  `json:"checks"`
	Metrics []Metric `json:"metrics"`
}

// Key identifies a workload with its dimensions, for comparing two runs.
func (w *Workload) Key() string {
	return w.Name + " " + keyOf(w.Dimensions)
}

// Setup is how a workload's fixture was built; it is never measured.
type Setup struct {
	// Seconds is how long building the fixture took.
	Seconds float64 `json:"seconds"`
	// Digest identifies the fixture by content: the same seed and dimensions
	// give the same digest.
	Digest string `json:"digest"`
	// Facts describe the fixture in its unit, such as the bytes it stored.
	Facts []Fact `json:"facts"`
}

// Fact is one recorded value with its unit.
type Fact struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
}

// Check is one correctness assertion. A workload with a failed check fails its
// run; a result that records a failed check does not validate.
type Check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// Metric kinds decide how a comparison judges a change.
const (
	// KindLatency is the wall-clock duration of one operation.
	KindLatency = "latency"
	// KindAllocation counts or sizes the heap allocations of one operation.
	KindAllocation = "allocation"
	// KindCounter is a value per operation derived from counters.
	KindCounter = "counter"
	// KindThroughput is operations per second.
	KindThroughput = "throughput"
)

// Metric is one measured quantity of a workload.
type Metric struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Unit string `json:"unit"`
	// Collection says how the value was measured.
	Collection string `json:"collection"`
	// Advisory metrics are reported but never flagged: they are too noisy, or
	// too dependent on the machine, to compare.
	Advisory bool `json:"advisory"`
	// Repetitions holds what each repetition measured.
	Repetitions []Repetition `json:"repetitions"`
	// All summarizes every sample of every repetition.
	All Distribution `json:"all"`
}

// Repetition is what one repetition measured.
type Repetition struct {
	Index      int `json:"index"`
	Operations int `json:"operations"`
	// Seconds is the repetition's wall-clock time.
	Seconds float64 `json:"seconds"`
	// Value is the repetition's value per operation, or per second for a
	// throughput.
	Value float64 `json:"value"`
	// The latency fields are set for a latency metric alone.
	Mean float64 `json:"mean"`
	P50  float64 `json:"p50"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	Max  float64 `json:"max"`
}

// Session builds one component's report from the environment the run script
// set, and writes it.
type Session struct {
	report Report
}

// NewSession starts the report of component, as the run script configured it.
func NewSession(component string) *Session {
	profile := env(EnvProfile, Smoke)
	if profile != Smoke && profile != Full {
		profile = Smoke
	}
	seed, err := strconv.ParseUint(env(EnvSeed, ""), 10, 64)
	if err != nil {
		seed = DefaultSeed
	}
	memory, _ := strconv.ParseInt(env(EnvMemoryBytes, "0"), 10, 64)
	s := &Session{report: Report{
		Format:    Format,
		Harness:   Name,
		Profile:   profile,
		Component: component,
		Seed:      seed,
		Revision: Revision{
			Tested:        env(EnvRevision, "unknown"),
			Tree:          env(EnvTreeState, "unknown"),
			Subject:       env(EnvSubject, "unknown"),
			SubjectDigest: env(EnvSubjectDigest, "unknown"),
			Recorded:      time.Now().UTC().Format(time.RFC3339),
		},
		Environment: Environment{
			GoVersion:   runtime.Version(),
			Platform:    runtime.GOOS + "/" + runtime.GOARCH,
			Image:       env(EnvImage, "unknown"),
			NumCPU:      runtime.NumCPU(),
			GoMaxProcs:  runtime.GOMAXPROCS(0),
			CPULimit:    env(EnvCPULimit, "unknown"),
			MemoryBytes: memory,
		},
	}}
	return s
}

// Profile is the profile the run script selected.
func (s *Session) Profile() string { return s.report.Profile }

// Seed is the fixture seed.
func (s *Session) Seed() uint64 { return s.report.Seed }

// Sizes are the fixture sizes to measure, smallest first.
func (s *Session) Sizes() []int {
	if s.report.Profile == Full {
		return Sizes
	}
	return Sizes[:1]
}

// Repetitions are the repetitions of a workload: full for the full run, two
// for the smoke run.
func (s *Session) Repetitions(full int) int {
	if s.report.Profile == Full {
		return full
	}
	return 2
}

// Scale returns full for the full run and the lesser of smoke and full for
// the smoke run, so a smoke run keeps each workload short.
func (s *Session) Scale(full, smoke int) int {
	if s.report.Profile == Full {
		return full
	}
	return min(smoke, full)
}

// Workload adds a workload to the report and returns it for measuring.
func (s *Session) Workload(name, description, traffic string, dimensions map[string]string) *Workload {
	w := &Workload{
		Name:        name,
		Description: description,
		Traffic:     traffic,
		Dimensions:  dimensions,
		Concurrency: 1,
		Repetitions: 1,
	}
	s.report.Workloads = append(s.report.Workloads, w)
	return w
}

// Finish writes the report to dir as <component>.json. It fails when a
// recorded check failed or the report does not validate; a run that failed
// earlier wrote nothing.
func (s *Session) Finish(dir string) error {
	for i := range s.report.Workloads {
		for _, check := range s.report.Workloads[i].Checks {
			if !check.Passed {
				return &FailedCheckError{Workload: s.report.Workloads[i].Name, Check: check.Name, Detail: check.Detail}
			}
		}
	}
	if err := Validate(&s.report); err != nil {
		return err
	}
	return Write(dir, &s.report)
}

// Report returns the report as it stands.
func (s *Session) Report() *Report { return &s.report }

// FailedCheckError reports a correctness violation.
type FailedCheckError struct {
	Workload string
	Check    string
	Detail   string
}

func (e *FailedCheckError) Error() string {
	return e.Workload + ": correctness check failed: " + e.Check + ": " + e.Detail
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
