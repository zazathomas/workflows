package harness

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// GrowthLimit is how much a latency percentile or an allocation may grow
// before a comparison flags it.
const GrowthLimit = 0.20

// The thresholds a comparison flags. A flag is not a failure: the tool reports
// flags, and fails only when asked to.
const (
	// FlagLatency: the 95th percentile of a latency grew by more than
	// GrowthLimit and beyond every repetition of the baseline.
	FlagLatency = "p95_latency_growth"
	// FlagAllocation: an allocation per operation grew by more than
	// GrowthLimit and beyond every repetition of the baseline.
	FlagAllocation = "allocation_growth"
	// FlagCounter: a gated counter, such as the queries an operation makes,
	// grew beyond every repetition of the baseline.
	FlagCounter = "counter_growth"
)

// Source is where a compared result came from.
type Source struct {
	Dir         string      `json:"dir"`
	Profile     string      `json:"profile"`
	Seed        uint64      `json:"seed"`
	Revision    Revision    `json:"revision"`
	Environment Environment `json:"environment"`
}

func sourceOf(dir string, r *Report) Source {
	return Source{Dir: dir, Profile: r.Profile, Seed: r.Seed, Revision: r.Revision, Environment: r.Environment}
}

// Verdict is one metric of one workload, compared.
type Verdict struct {
	Component  string  `json:"component"`
	Workload   string  `json:"workload"`
	Dimensions string  `json:"dimensions"`
	Metric     string  `json:"metric"`
	Kind       string  `json:"kind"`
	Unit       string  `json:"unit"`
	Baseline   float64 `json:"baseline"`
	Candidate  float64 `json:"candidate"`
	// Change is how much the candidate differs from the baseline, relative
	// to it. It is 1 when the baseline is zero and the candidate is not.
	Change float64 `json:"change"`
	// Flag is the threshold the change crossed, or empty.
	Flag string `json:"flag,omitempty"`
	// Advisory verdicts report a change without judging it: the metric is
	// too noisy to compare, or the two runs are not comparable.
	Advisory bool   `json:"advisory"`
	Note     string `json:"note,omitempty"`
}

// Comparison is two measured runs of the same workloads, compared.
type Comparison struct {
	Baseline  Source `json:"baseline"`
	Candidate Source `json:"candidate"`
	// Comparable reports that both runs measured the same fixtures with the
	// same repetitions in the same environment. Only a comparable comparison
	// flags anything.
	Comparable bool     `json:"comparable"`
	Reasons    []string `json:"reasons"`
	// Unmatched names the workloads one run measured and the other did not,
	// or measured another way, with the reason.
	Unmatched []string  `json:"unmatched"`
	Verdicts  []Verdict `json:"verdicts"`
}

// Flags returns the verdicts that crossed a threshold.
func (c *Comparison) Flags() []Verdict {
	var flags []Verdict
	for _, v := range c.Verdicts {
		if v.Flag != "" {
			flags = append(flags, v)
		}
	}
	return flags
}

// Compare compares the results in candidateDir with those in baselineDir.
// Every workload both runs measured the same way is compared metric by
// metric.
func Compare(baselineDir, candidateDir string) (*Comparison, error) {
	baseline, err := ReadDir(baselineDir)
	if err != nil {
		return nil, fmt.Errorf("baseline: %w", err)
	}
	candidate, err := ReadDir(candidateDir)
	if err != nil {
		return nil, fmt.Errorf("candidate: %w", err)
	}
	c := &Comparison{Baseline: sourceOf(baselineDir, baseline[Workflows]), Candidate: sourceOf(candidateDir, candidate[Workflows])}
	if c.Baseline.Profile != c.Candidate.Profile {
		c.Reasons = append(c.Reasons, fmt.Sprintf("profiles differ: %s and %s", c.Baseline.Profile, c.Candidate.Profile))
	}
	if c.Baseline.Seed != c.Candidate.Seed {
		c.Reasons = append(c.Reasons, fmt.Sprintf("seeds differ: %d and %d", c.Baseline.Seed, c.Candidate.Seed))
	}
	for _, component := range Components {
		b, a := baseline[component].Environment, candidate[component].Environment
		if b.key() != a.key() || b.Image != a.Image || !reflect.DeepEqual(b.Database, a.Database) {
			c.Reasons = append(c.Reasons, fmt.Sprintf("%s environments differ: %s and %s", component, describe(b.key(), b.databaseKey()), describe(a.key(), a.databaseKey())))
		}
	}
	c.Comparable = len(c.Reasons) == 0
	for _, component := range Components {
		c.compare(component, baseline[component], candidate[component])
	}
	return c, nil
}

func describe(key [5]string, database string) string {
	return fmt.Sprintf("Go %s on %s with %s CPU and %s memory bytes, GOMAXPROCS %s, database %s",
		key[0], key[1], key[2], key[3], key[4], database)
}

func (c *Comparison) compare(component string, baseline, candidate *Report) {
	measured := make(map[string]*Workload, len(baseline.Workloads))
	for i := range baseline.Workloads {
		measured[baseline.Workloads[i].Key()] = baseline.Workloads[i]
	}
	for i := range candidate.Workloads {
		w := candidate.Workloads[i]
		b := measured[w.Key()]
		if b == nil {
			c.Unmatched = append(c.Unmatched, fmt.Sprintf("%s %s: the baseline did not measure it", component, w.Key()))
			continue
		}
		delete(measured, w.Key())
		switch {
		case b.Setup.Digest != w.Setup.Digest:
			c.Unmatched = append(c.Unmatched, fmt.Sprintf("%s %s: the fixtures differ (%s and %s)", component, w.Key(), b.Setup.Digest, w.Setup.Digest))
		case b.Repetitions != w.Repetitions || b.Operations != w.Operations || b.Concurrency != w.Concurrency:
			c.Unmatched = append(c.Unmatched, fmt.Sprintf("%s %s: measured %dx%d at concurrency %d, the baseline %dx%d at %d",
				component, w.Key(), w.Repetitions, w.Operations, w.Concurrency, b.Repetitions, b.Operations, b.Concurrency))
		default:
			c.compareWorkload(component, b, w)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(measured)) {
		c.Unmatched = append(c.Unmatched, fmt.Sprintf("%s %s: the candidate did not measure it", component, key))
	}
}

func (c *Comparison) compareWorkload(component string, baseline, candidate *Workload) {
	recorded := make(map[string]*Metric, len(baseline.Metrics))
	for i := range baseline.Metrics {
		recorded[baseline.Metrics[i].Name] = &baseline.Metrics[i]
	}
	for i := range candidate.Metrics {
		m := &candidate.Metrics[i]
		b := recorded[m.Name]
		if b == nil || b.Kind != m.Kind {
			continue
		}
		v := Verdict{
			Component: component, Workload: candidate.Name, Dimensions: keyOf(candidate.Dimensions),
			Metric: m.Name, Kind: m.Kind, Unit: m.Unit,
			Baseline: compared(b), Candidate: compared(m),
		}
		v.Change = change(v.Baseline, v.Candidate)
		v.Advisory = m.Advisory || !c.Comparable
		if !v.Advisory {
			v.Flag = judge(b, m, candidate.Name == "broker_claim" && candidate.Concurrency > 1)
		}
		c.Verdicts = append(c.Verdicts, v)
	}
}

// compared is the metric's value that a comparison judges: the 95th
// percentile of a latency, the mean of everything else.
func compared(m *Metric) float64 {
	if m.Kind == KindLatency {
		return m.All.P95
	}
	return m.All.Mean
}

func change(baseline, candidate float64) float64 {
	switch {
	case baseline == 0 && candidate == 0:
		return 0
	case baseline == 0:
		return 1
	case (baseline < 0) != (candidate < 0):
		return -1
	default:
		return (candidate - baseline) / baseline
	}
}

// majorityAbove keeps a single slow repetition from dominating the pooled p95.
func majorityAbove(metric *Metric, threshold float64) bool {
	above := 0
	for _, rep := range metric.Repetitions {
		value := rep.Value
		if metric.Kind == KindLatency {
			value = rep.P95
		}
		if value > threshold {
			above++
		}
	}
	return above > len(metric.Repetitions)/2
}

// judge flags only growth outside the baseline's observed spread.
func judge(baseline, candidate *Metric, concurrentClaims bool) string {
	b, c := compared(baseline), compared(candidate)
	spread := 0.0
	for i := range baseline.Repetitions {
		if v := baseline.Repetitions[i].P95; v > spread {
			spread = v
		}
		if v := baseline.Repetitions[i].Value; v > spread {
			spread = v
		}
	}
	switch baseline.Kind {
	case KindLatency, KindAllocation:
		// Ignore sub-millisecond jitter and small allocator size-class changes.
		// One slow repetition alone should not turn an entire profile red.
		threshold := max(spread, b*(1+GrowthLimit))
		if baseline.Kind == KindLatency {
			threshold = max(threshold, b+0.25) // milliseconds
		} else if baseline.Name == "bytes_allocated" {
			threshold = max(threshold, b+512)
		}
		if c <= threshold || !majorityAbove(candidate, threshold) {
			return ""
		}
		if candidate.Kind == KindLatency {
			return FlagLatency
		}
		return FlagAllocation
	case KindCounter:
		// Concurrent workers can select the same candidate and repeat a claim.
		if concurrentClaims && (baseline.Name == "sql_statements" || baseline.Name == "lock_acquisitions") && c <= b*1.05 {
			return ""
		}
		if c > spread && c-b > 1e-9*max(b, 1) {
			return FlagCounter
		}
	}
	return ""
}
