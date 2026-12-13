package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ResultFile is the name of a component's result.
func ResultFile(component string) string { return component + ".json" }

// Write writes a report to dir under its component's name, replacing a
// previous result of the same component whole.
func Write(dir string, r *Report) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, ResultFile(r.Component))
	temp := file + ".tmp"
	if err := os.WriteFile(temp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, file)
}

// Read reads one component's result from dir. A result that does not validate
// does not read.
func Read(dir, component string) (*Report, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ResultFile(component)))
	if err != nil {
		return nil, err
	}
	r := &Report{}
	if err := json.Unmarshal(raw, r); err != nil {
		return nil, fmt.Errorf("%s: %w", ResultFile(component), err)
	}
	if r.Component != component {
		return nil, fmt.Errorf("%s: holds the result of %q", ResultFile(component), r.Component)
	}
	if err := Validate(r); err != nil {
		return nil, fmt.Errorf("%s: %w", ResultFile(component), err)
	}
	return r, nil
}

// ReadDir reads every component's result from dir. A missing result is an
// error: a run that is not whole does not pass.
func ReadDir(dir string) (map[string]*Report, error) {
	reports := make(map[string]*Report, len(Components))
	for _, component := range Components {
		r, err := Read(dir, component)
		if err != nil {
			return nil, err
		}
		reports[component] = r
	}
	return reports, nil
}

// keyOf returns dimensions as "key=value" pairs in key order.
func keyOf(dimensions map[string]string) string {
	keys := slices.Sorted(maps.Keys(dimensions))
	pairs := make([]string, len(keys))
	for i, key := range keys {
		pairs[i] = key + "=" + dimensions[key]
	}
	return strings.Join(pairs, ",")
}

// size returns the fixture size a workload's dimension names.
func (w *Workload) size(dimension string) (int, error) {
	value, ok := w.Dimensions[dimension]
	if !ok {
		return 0, fmt.Errorf("workload %s has no %q dimension", w.Name, dimension)
	}
	size, err := strconv.Atoi(value)
	if err != nil || size < 1 {
		return 0, fmt.Errorf("workload %s: %s %q is not a whole number", w.Name, dimension, value)
	}
	return size, nil
}

// Validate reports every reason a report cannot be trusted, or nil.
func Validate(r *Report) error {
	var errs []error
	switch {
	case r.Format != Format:
		errs = append(errs, fmt.Errorf("format is %d, want %d", r.Format, Format))
	case r.Harness != Name:
		errs = append(errs, fmt.Errorf("harness is %q, want %q", r.Harness, Name))
	case r.Profile != Smoke && r.Profile != Full:
		errs = append(errs, fmt.Errorf("profile %q is not %q or %q", r.Profile, Smoke, Full))
	case !slices.Contains(Components, r.Component):
		errs = append(errs, fmt.Errorf("component %q is not one of %v", r.Component, Components))
	}
	if r.Seed == 0 {
		errs = append(errs, errors.New("seed is not recorded"))
	}
	if r.Revision.Tested == "" || r.Revision.SubjectDigest == "" || r.Revision.Recorded == "" {
		errs = append(errs, errors.New("revision does not record the tested commit, the digest of the code measured and the time"))
	}
	if e := r.Environment; e.GoVersion == "" || e.Platform == "" || e.Image == "" || e.CPULimit == "" || e.MemoryBytes < 1 {
		errs = append(errs, errors.New("environment does not record the Go version, the platform, the image, a CPU limit and a memory limit"))
	}
	if len(r.Workloads) == 0 {
		errs = append(errs, errors.New("no workload is recorded"))
	}
	seen := make(map[string]bool, len(r.Workloads))
	for i := range r.Workloads {
		if err := validateWorkload(r.Workloads[i]); err != nil {
			errs = append(errs, err)
		}
		key := r.Workloads[i].Key()
		if seen[key] {
			errs = append(errs, fmt.Errorf("workload %s is recorded twice", key))
		}
		seen[key] = true
	}
	return errors.Join(errs...)
}

func validateWorkload(w *Workload) error {
	var errs []error
	if w.Name == "" || w.Description == "" {
		errs = append(errs, errors.New("a workload has no name or no description"))
	}
	if _, ok := Traffic[w.Traffic]; !ok {
		errs = append(errs, fmt.Errorf("workload %s: traffic %q is not one of %v", w.Name, w.Traffic, slices.Sorted(maps.Keys(Traffic))))
	}
	if len(w.Dimensions) == 0 {
		errs = append(errs, fmt.Errorf("workload %s: no dimensions are recorded", w.Name))
	}
	if w.Concurrency < 1 || w.Repetitions < 1 || w.Operations < 1 {
		errs = append(errs, fmt.Errorf("workload %s: concurrency, repetitions and operations are each at least 1", w.Name))
	}
	if w.Setup.Digest == "" {
		errs = append(errs, fmt.Errorf("workload %s: the fixture's digest is not recorded", w.Name))
	}
	for _, check := range w.Checks {
		if !check.Passed {
			errs = append(errs, fmt.Errorf("workload %s: check %s failed: %s", w.Name, check.Name, check.Detail))
		}
	}
	recorded := make(map[string]bool, len(w.Metrics))
	for i := range w.Metrics {
		if err := validateMetric(w, &w.Metrics[i]); err != nil {
			errs = append(errs, err)
		}
		recorded[w.Metrics[i].Name] = true
	}
	for _, name := range requiredMetrics[w.Name] {
		if !recorded[name] {
			errs = append(errs, fmt.Errorf("workload %s: metric %q is not recorded", w.Name, name))
		}
	}
	for _, name := range []string{"latency", "allocs"} {
		if !recorded[name] {
			errs = append(errs, fmt.Errorf("workload %s: metric %q is not recorded", w.Name, name))
		}
	}
	return errors.Join(errs...)
}

func validateMetric(w *Workload, m *Metric) error {
	var errs []error
	switch m.Kind {
	case KindLatency, KindAllocation, KindCounter, KindThroughput:
	default:
		errs = append(errs, fmt.Errorf("metric %s of workload %s: kind %q is unknown", m.Name, w.Name, m.Kind))
	}
	if m.Unit == "" || m.Collection == "" {
		errs = append(errs, fmt.Errorf("metric %s of workload %s: the unit and the collection method are not both recorded", m.Name, w.Name))
	}
	if len(m.Repetitions) != w.Repetitions {
		errs = append(errs, fmt.Errorf("metric %s of workload %s: %d repetitions are recorded, want %d", m.Name, w.Name, len(m.Repetitions), w.Repetitions))
	}
	for i, rep := range m.Repetitions {
		if rep.Index != i || rep.Operations != w.Operations {
			errs = append(errs, fmt.Errorf("metric %s of workload %s: repetition %d is out of order or measured %d operations, want %d", m.Name, w.Name, i, rep.Operations, w.Operations))
		}
		if rep.lowest() < 0 {
			errs = append(errs, fmt.Errorf("metric %s of workload %s: repetition %d measured a negative value", m.Name, w.Name, i))
		}
	}
	if m.All.Samples < 1 {
		errs = append(errs, fmt.Errorf("metric %s of workload %s: no sample is summarized", m.Name, w.Name))
	}
	if m.Kind == KindLatency && m.All.Samples != w.Operations*w.Repetitions {
		errs = append(errs, fmt.Errorf("metric %s of workload %s: %d samples are summarized, want one per operation of every repetition (%d)", m.Name, w.Name, m.All.Samples, w.Operations*w.Repetitions))
	}
	return errors.Join(errs...)
}

// lowest returns the smallest value the repetition recorded.
func (r Repetition) lowest() float64 { return min(r.Value, r.Mean, r.P50, r.P95, r.P99, r.Max) }

// requiredMetrics are, by workload name, the metrics the baseline is defined
// by beyond every workload's latency and allocations. A change that stops
// recording one fails the result format check instead of passing unnoticed.
var requiredMetrics = map[string][]string{
	"list_page":       {"response_bytes", "store_calls", "offload_list_calls", "offload_rows_decoded"},
	"job_conflict":    {"api_requests", "runs_listed", "stopped_runs"},
	"hub_fanout":      {"events_delivered", "store_lookups"},
	"hub_subscribe":   {"rows_returned"},
	"watch_gap":       {"native_watch_requests", "hub_served_watches", "events_replayed"},
	"watch_current":   {"native_watch_requests", "hub_served_watches"},
	"store_list_page": {"rows_returned"},
	"store_cursor":    {"rows_returned"},
	"store_list_all":  {"rows_returned"},
	"store_count":     nil,
	"store_by_uid":    {"rows_returned"},
	"store_replace":   nil,
	"broker_claim":    {"sql_statements", "lock_acquisitions", "jobs_completed"},
	"broker_submit":   {"sql_statements"},
}

// ValidateDir reports every reason the results in dir do not form a whole,
// trustworthy run of profile, or nil. A full run must have measured every size.
func ValidateDir(dir, profile string) error {
	reports, err := ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	var first *Report
	for _, component := range Components {
		r := reports[component]
		if r.Profile != profile {
			errs = append(errs, fmt.Errorf("%s: profile is %q, want %q", r.Component, r.Profile, profile))
		}
		if first == nil {
			first = r
			continue
		}
		if r.Seed != first.Seed {
			errs = append(errs, fmt.Errorf("%s: seed %d differs from %s (%d)", r.Component, r.Seed, first.Component, first.Seed))
		}
		if r.Revision.Tested != first.Revision.Tested || r.Revision.SubjectDigest != first.Revision.SubjectDigest {
			errs = append(errs, fmt.Errorf("%s: measured another revision than %s", r.Component, first.Component))
		}
		if r.Environment.key() != first.Environment.key() {
			errs = append(errs, fmt.Errorf("%s: ran in another environment than %s", r.Component, first.Component))
		}
	}
	if profile == Full {
		for _, component := range Components {
			if err := validateSizes(reports[component], component); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// validateSizes reports a size of the full profile that the component did not
// measure.
func validateSizes(r *Report, component string) error {
	dimension := "workflows"
	if component == Broker {
		dimension = "jobs"
	}
	measured := make(map[int]bool, len(r.Workloads))
	for i := range r.Workloads {
		size, err := r.Workloads[i].size(dimension)
		if err != nil {
			return err
		}
		measured[size] = true
	}
	for _, size := range Sizes {
		if !measured[size] {
			return fmt.Errorf("%s: no workload measured %s %d", r.Component, dimension, size)
		}
	}
	return nil
}
