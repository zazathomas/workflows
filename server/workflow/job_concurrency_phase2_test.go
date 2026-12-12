package workflow

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/hack/phase1-baseline/harness"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

// The Job conflict read costs docs/job-concurrency.md reports. The run script
// hack/phase2-jobs/run.sh sets these; an ordinary go test runs no measurement.
const (
	phase2JobsOut           = "PHASE2_JOBS_OUT"
	phase2JobsProfile       = "PHASE2_JOBS_PROFILE"
	phase2JobsSeed          = "PHASE2_JOBS_SEED"
	phase2JobsImage         = "PHASE2_JOBS_IMAGE"
	phase2JobsCPULimit      = "PHASE2_JOBS_CPU_LIMIT"
	phase2JobsMemoryBytes   = "PHASE2_JOBS_MEMORY_BYTES"
	phase2JobsRevision      = "PHASE2_JOBS_REVISION"
	phase2JobsTree          = "PHASE2_JOBS_TREE"
	phase2JobsSubjectDigest = "PHASE2_JOBS_SUBJECT_DIGEST"

	phase2JobsFormat = 1
	// phase2JobsName identifies the measurement in its report.
	phase2JobsName = "phase2-jobs"
	// phase2JobsInstanceID is the controller instance of the measured runs.
	phase2JobsInstanceID = "phase2-jobs-instanceid"
	// The two ways of reading a Job's history: in one response, as the Phase 1
	// server did before pagination, and one page at a time.
	pageModeSingle = "single_page"
	pageModePaged  = "paged"
	// phase2JobsReportFile is the report the measurement writes.
	phase2JobsReportFile = "job-conflict-cost.json"
)

// jobConflictCostReport is what a measurement writes.
type jobConflictCostReport struct {
	Format      int                         `json:"format"`
	Harness     string                      `json:"harness"`
	Profile     string                      `json:"profile"`
	Seed        uint64                      `json:"seed"`
	Revision    jobConflictCostRevision     `json:"revision"`
	Environment jobConflictCostEnvironment  `json:"environment"`
	Fixtures    []jobConflictCostFixture    `json:"fixtures"`
	Cases       []jobConflictCostCase       `json:"cases"`
	Comparisons []jobConflictCostComparison `json:"comparisons"`
	Limitations []string                    `json:"limitations"`
}

// jobConflictCostRevision is the provenance of the code measured.
type jobConflictCostRevision struct {
	Tested        string `json:"tested"`
	Tree          string `json:"tree"`
	Subject       string `json:"subject"`
	SubjectDigest string `json:"subject_digest"`
	Recorded      string `json:"recorded"`
}

// jobConflictCostEnvironment is what the measurement ran in.
type jobConflictCostEnvironment struct {
	GoVersion   string `json:"go_version"`
	Platform    string `json:"platform"`
	Image       string `json:"image"`
	NumCPU      int    `json:"num_cpu"`
	GoMaxProcs  int    `json:"gomaxprocs"`
	CPULimit    string `json:"cpu_limit"`
	MemoryBytes int64  `json:"memory_limit_bytes"`
}

// jobConflictCostFixture describes one seeded Job history.
type jobConflictCostFixture struct {
	HistoryRuns    int    `json:"history_runs"`
	ActiveRuns     int    `json:"active_runs"`
	HistoryBytes   int    `json:"history_json_bytes"`
	MeanRunBytes   int    `json:"mean_run_json_bytes"`
	FirstPageBytes int    `json:"first_page_json_bytes"`
	Digest         string `json:"fixture_digest"`
}

// jobConflictCostCase is one policy, history and page mode measured.
type jobConflictCostCase struct {
	Policy              string               `json:"policy"`
	Mode                string               `json:"mode"`
	HistoryRuns         int                  `json:"history_runs"`
	PageSize            int                  `json:"page_size"`
	Operations          int                  `json:"operations"`
	Repetitions         int                  `json:"repetitions"`
	LatencyMS           harness.Distribution `json:"latency_ms"`
	AllocatedBytesPerOp harness.Distribution `json:"allocated_bytes_per_op"`
	ListRequestsPerOp   harness.Distribution `json:"list_requests_per_op"`
	RowsReadPerOp       harness.Distribution `json:"rows_read_per_op"`
	ResponseBytesPerOp  harness.Distribution `json:"response_bytes_per_op"`
	Checks              []harness.Check      `json:"checks"`
}

// jobConflictCostComparison relates two measured cases.
type jobConflictCostComparison struct {
	Name               string  `json:"name"`
	Baseline           string  `json:"baseline"`
	Candidate          string  `json:"candidate"`
	LatencyP50Ratio    float64 `json:"latency_p50_ratio"`
	ResponseBytesRatio float64 `json:"response_bytes_ratio"`
	RowsReadRatio      float64 `json:"rows_read_ratio"`
}

// TestJobConflictHistoryCost measures the cost of the conflict read of one
// Job's history: on-conflict=reject's scan, which stops at the first page with
// a conflict, and on-conflict=replace's lookup, which reads every page. It
// measures each through a single response, as the Phase 1 server read the
// history, and page by page, so the two are comparable on one fixture.
func TestJobConflictHistoryCost(t *testing.T) {
	out := os.Getenv(phase2JobsOut)
	if out == "" {
		t.Skip("set PHASE2_JOBS_OUT to a directory to measure the Job conflict read; hack/phase2-jobs/run.sh does")
	}
	report := newJobConflictCostReport()
	limitations := []string{
		"Kubernetes requests go to the in-process fake clientset: request and row counts are real, but response bytes are the JSON size of the runs returned, not wire framing, and latencies are not an API server's.",
		"Latency times the conflict read the server calls, not the whole submit handler, a live API server round trip or the controller.",
		"The single-page mode sends a limit that the fake server ignores, returning the whole history in one response as the Phase 1 server read it.",
		"Replace is measured as its lookup alone: the stops it makes afterwards are unchanged by pagination and cost one request per active run.",
		"Each case's operations run in one process on the container's CPUs; variance is recorded per case and absolute values do not transfer to a live cluster.",
	}
	for _, size := range phase2JobsSizes() {
		fixture, history := newJobConflictCostFixture(size, phase2JobsSeedValue())
		report.Fixtures = append(report.Fixtures, fixture)
		for _, policy := range []string{OnConflictReject, OnConflictReplace} {
			for _, mode := range []struct {
				name     string
				pageSize int
			}{{pageModeSingle, 0}, {pageModePaged, jobConflictPageSize}} {
				cost := measureJobConflictCost(t, fixture, history, policy, mode.name, mode.pageSize)
				report.Cases = append(report.Cases, cost)
				t.Logf("%d runs, %s, %s: p50 %.2fms, %.0f pages, %.0f rows, %.0f bytes per operation",
					fixture.HistoryRuns, policy, mode.name, cost.LatencyMS.P50,
					cost.ListRequestsPerOp.Mean, cost.RowsReadPerOp.Mean, cost.ResponseBytesPerOp.Mean)
			}
		}
	}
	report.Comparisons = compareJobConflictCosts(report.Cases)
	report.Limitations = limitations
	t.Logf("comparisons: %+v", report.Comparisons)
	require.NoError(t, writeJobConflictCostReport(out, &report))
}

// newJobConflictCostReport returns the report of this run, with the
// environment and the provenance of the code measured.
func newJobConflictCostReport() jobConflictCostReport {
	memory, _ := strconv.ParseInt(os.Getenv(phase2JobsMemoryBytes), 10, 64)
	return jobConflictCostReport{
		Format:  phase2JobsFormat,
		Harness: phase2JobsName,
		Profile: envOr(phase2JobsProfile, harness.Smoke),
		Seed:    phase2JobsSeedValue(),
		Revision: jobConflictCostRevision{
			Tested:        envOr(phase2JobsRevision, "unknown"),
			Tree:          envOr(phase2JobsTree, "unknown"),
			Subject:       "server/workflow/job_concurrency.go",
			SubjectDigest: envOr(phase2JobsSubjectDigest, "unknown"),
			Recorded:      time.Now().UTC().Format(time.RFC3339),
		},
		Environment: jobConflictCostEnvironment{
			GoVersion:   goruntime.Version(),
			Platform:    goruntime.GOOS + "/" + goruntime.GOARCH,
			Image:       envOr(phase2JobsImage, "unknown"),
			NumCPU:      goruntime.NumCPU(),
			GoMaxProcs:  goruntime.GOMAXPROCS(0),
			CPULimit:    envOr(phase2JobsCPULimit, "unknown"),
			MemoryBytes: memory,
		},
	}
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// phase2JobsSeedValue is the fixture seed, the Phase 1 default when unset.
func phase2JobsSeedValue() uint64 {
	seed, err := strconv.ParseUint(os.Getenv(phase2JobsSeed), 10, 64)
	if err != nil {
		return harness.DefaultSeed
	}
	return seed
}

// phase2JobsSizes are the history sizes measured: the smoke profile measures
// the smaller one only.
func phase2JobsSizes() []int {
	if envOr(phase2JobsProfile, harness.Smoke) == harness.Full {
		return []int{1000, 10000}
	}
	return []int{1000}
}

// phase2JobsOperations returns the operations and repetitions of a case: a
// full run measures a long history more often than a pull request's smoke run.
func phase2JobsOperations(profile string) (operations, repetitions int) {
	if profile == harness.Full {
		return 3, 5
	}
	return 2, 3
}

// jobConflictCost serves one Job's seeded history: one response holding the
// whole history, as the Phase 1 server read it, or one page at a time with a
// continue token. It counts the requests, rows and JSON bytes it returned.
type jobConflictCost struct {
	// runs are the runs of the Job in the order the API server lists them.
	runs []*wfv1.Workflow
	// rowBytes is the JSON size of each run, by name.
	rowBytes map[string]int
	// pageSize is the most runs one response holds; zero serves the whole
	// history in one response.
	pageSize int

	mu       sync.Mutex
	requests int64
	rows     int64
	bytes    int64
}

// newJobConflictCostFixture returns a seeded long history of one Job and the
// counters its list server keeps. The first run the API server lists is
// active, so on-conflict=reject finds a conflict on the first page.
func newJobConflictCostFixture(size int, seed uint64) (jobConflictCostFixture, *jobConflictCost) {
	fixture := harness.Generate(harness.FixtureSpec{
		Workflows:   size,
		ActiveRatio: 0.05,
		Namespaces:  1,
		Jobs:        1,
		InlineNodes: 8,
		InstanceID:  phase2JobsInstanceID,
	}, seed)
	runs := slices.Clone(fixture.Workflows)
	slices.SortFunc(runs, func(a, b *wfv1.Workflow) int { return cmp.Compare(a.Name, b.Name) })
	runs[0].Status.Phase = wfv1.WorkflowRunning
	rowBytes := make(map[string]int, len(runs))
	active, total, firstPage := 0, 0, 0
	for i, run := range runs {
		raw, err := json.Marshal(run)
		if err != nil {
			panic(err)
		}
		rowBytes[run.Name] = len(raw)
		total += len(raw)
		if i < jobConflictPageSize {
			firstPage += len(raw)
		}
		switch run.Status.Phase {
		case "", wfv1.WorkflowRunning, wfv1.WorkflowPending:
			active++
		}
	}
	summary := jobConflictCostFixture{
		HistoryRuns:    len(runs),
		ActiveRuns:     active,
		HistoryBytes:   total,
		MeanRunBytes:   total / len(runs),
		FirstPageBytes: firstPage,
		Digest:         fixture.Digest(),
	}
	lists := &jobConflictCost{runs: runs, rowBytes: rowBytes}
	return summary, lists
}

// serve answers one list of the Job's runs.
func (c *jobConflictCost) serve(action ktesting.Action) (bool, runtime.Object, error) {
	options := action.(ktesting.ListActionImpl).ListOptions
	selector := action.(ktesting.ListAction).GetListRestrictions().Labels
	c.mu.Lock()
	defer c.mu.Unlock()
	matching := make([]*wfv1.Workflow, 0, len(c.runs))
	for _, run := range c.runs {
		if selector == nil || selector.Matches(labels.Set(run.Labels)) {
			matching = append(matching, run)
		}
	}
	offset := 0
	if options.Continue != "" {
		parsed, err := strconv.Atoi(options.Continue)
		if err != nil || parsed < 0 || parsed > len(matching) {
			return true, nil, fmt.Errorf("invalid continue token %q", options.Continue)
		}
		offset = parsed
	}
	// One-response mode ignores the limit the paged read sends, so the same
	// scan code measures the read the Phase 1 server made without pages.
	size := len(matching)
	if c.pageSize > 0 {
		size = c.pageSize
		if options.Limit > 0 && int(options.Limit) < size {
			size = int(options.Limit)
		}
	}
	end := min(offset+size, len(matching))
	page := &wfv1.WorkflowList{}
	for _, run := range matching[offset:end] {
		page.Items = append(page.Items, *run.DeepCopy())
		c.rows++
		c.bytes += int64(c.rowBytes[run.Name])
	}
	c.requests++
	if end < len(matching) {
		page.Continue = strconv.Itoa(end)
	}
	return true, page, nil
}

// snapshot returns the counters as they stand.
func (c *jobConflictCost) snapshot() (requests, rows, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests, c.rows, c.bytes
}

// newRun returns the run whose conflict read the case measures: a run of the
// Job created after every run of its history, so no run is left out by the
// creation-time order.
func (c *jobConflictCost) newRun(name, policy string) *wfv1.Workflow {
	labels := map[string]string{common.LabelKeyWorkflowTemplate: "build-0"}
	// The server labels a run it creates with its controller instance, which
	// its conflict read then scopes the list to.
	if instance := c.runs[0].Labels[common.LabelKeyControllerInstanceID]; instance != "" {
		labels[common.LabelKeyControllerInstanceID] = instance
	}
	run := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: c.runs[0].Namespace,
			UID:       "ffffffff-ffff-ffff-ffff-ffffffffffff",
			Labels:    labels,
			Annotations: map[string]string{
				common.AnnotationKeyMaxConcurrentRuns: "1",
				common.AnnotationKeyOnConflict:        policy,
			},
		},
	}
	latest := metav1.Time{}
	for _, previous := range c.runs {
		if previous.CreationTimestamp.After(latest.Time) {
			latest = previous.CreationTimestamp
		}
	}
	run.CreationTimestamp = metav1.NewTime(latest.Add(time.Minute))
	return run
}

// measureJobConflictCost measures one policy and page mode over a seeded
// history.
func measureJobConflictCost(t *testing.T, fixture jobConflictCostFixture, history *jobConflictCost, policy, mode string, pageSize int) jobConflictCostCase {
	t.Helper()
	size := fixture.HistoryRuns
	lists := &jobConflictCost{runs: history.runs, rowBytes: history.rowBytes, pageSize: pageSize}
	wfClient := wffake.NewSimpleClientset()
	wfClient.PrependReactor("list", "workflows", func(action ktesting.Action) (bool, runtime.Object, error) {
		return lists.serve(action)
	})
	server, ctx := newJobServerWithClient(t, wfClient, phase2JobsInstanceID)
	operations, repetitions := phase2JobsOperations(envOr(phase2JobsProfile, harness.Smoke))
	w := &harness.Workload{
		Name:        "job_conflict_cost",
		Description: "reads one Job's seeded history the server's conflict check reads, with on-conflict=" + policy + ", in " + mode + " mode",
		Traffic:     harness.TrafficSimulatedKubernetes,
		Dimensions: map[string]string{
			"runs_of_the_job": strconv.Itoa(size),
			"policy":          policy,
			"page_mode":       mode,
		},
		Concurrency: 1,
		Repetitions: repetitions,
	}
	err := w.Run(harness.Run{
		Operations: operations,
		Warmup:     1,
		Probes: []harness.Probe{
			{Name: "list_requests", Unit: "count/op", Gate: true, Collection: "list requests of the Job's history the server made of the fake Kubernetes client, counted by its reactor", Read: func() float64 {
				requests, _, _ := lists.snapshot()
				return float64(requests)
			}},
			{Name: "rows_read", Unit: "count/op", Gate: true, Collection: "runs of the Job the list returned", Read: func() float64 {
				_, rows, _ := lists.snapshot()
				return float64(rows)
			}},
			{Name: "response_bytes", Unit: "bytes/op", Collection: "JSON bytes of the runs the list returned, measured once per run at setup", Read: func() float64 {
				_, _, bytes := lists.snapshot()
				return float64(bytes)
			}},
		},
		Op: func(_, i int) error {
			switch policy {
			case OnConflictReject:
				run := lists.newRun("run-new-"+strconv.Itoa(i), OnConflictReject)
				err := server.enforceOnConflictReject(ctx, wfClient, run, newRun)
				if status.Code(err) != codes.AlreadyExists {
					return fmt.Errorf("on-conflict=reject returned %v, want AlreadyExists", err)
				}
				return nil
			default:
				running, err := listRunningWorkflowsOfJob(ctx, wfClient, lists.newRun("run-new-"+strconv.Itoa(i), OnConflictReplace), newRun)
				if err != nil {
					return err
				}
				if len(running) != fixture.ActiveRuns {
					return fmt.Errorf("the lookup found %d active runs, want %d", len(running), fixture.ActiveRuns)
				}
				return nil
			}
		},
	})
	require.NoError(t, err)
	result := jobConflictCostCase{
		Policy:              policy,
		Mode:                mode,
		HistoryRuns:         size,
		PageSize:            pageSize,
		Operations:          w.Operations,
		Repetitions:         w.Repetitions,
		LatencyMS:           metricDistribution(w, "latency"),
		AllocatedBytesPerOp: metricDistribution(w, "bytes_allocated"),
		ListRequestsPerOp:   probeDistribution(w, "list_requests"),
		RowsReadPerOp:       probeDistribution(w, "rows_read"),
		ResponseBytesPerOp:  probeDistribution(w, "response_bytes"),
	}
	// The checks are about the read, not its timing: a rejected run reads at
	// most the first page, and a replace lookup reads the whole history.
	wantPages, wantRows := 1, size
	if pageSize > 0 {
		wantPages = ceilDiv(size, pageSize)
		if policy == OnConflictReject {
			// The first page holds an active run, so the scan stops there.
			wantPages, wantRows = 1, min(pageSize, size)
		}
	}
	result.Checks = []harness.Check{
		{
			Name:   "the_conflict_read_uses_the_expected_pages",
			Passed: result.ListRequestsPerOp.Mean == float64(wantPages),
			Detail: fmt.Sprintf("%.0f list requests per operation, want %d", result.ListRequestsPerOp.Mean, wantPages),
		},
		{
			Name:   "the_conflict_read_reads_the_expected_rows",
			Passed: result.RowsReadPerOp.Mean == float64(wantRows),
			Detail: fmt.Sprintf("%.0f rows per operation, want %d of %d", result.RowsReadPerOp.Mean, wantRows, size),
		},
		{
			Name:   "the_read_cost_is_positive",
			Passed: result.LatencyMS.P50 > 0 && result.ResponseBytesPerOp.Mean > 0,
			Detail: fmt.Sprintf("p50 latency %.3fms, %.0f response bytes per operation", result.LatencyMS.P50, result.ResponseBytesPerOp.Mean),
		},
	}
	for _, check := range result.Checks {
		require.True(t, check.Passed, "%s/%s: %s: %s", policy, mode, check.Name, check.Detail)
	}
	return result
}

// ceilDiv divides a by b, rounding up.
func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}

// metricDistribution returns the metric of a workload by name.
func metricDistribution(w *harness.Workload, name string) harness.Distribution {
	for i := range w.Metrics {
		if w.Metrics[i].Name == name {
			return w.Metrics[i].All
		}
	}
	panic("the workload did not record " + name)
}

// probeDistribution returns the distribution of a recorded probe.
func probeDistribution(w *harness.Workload, name string) harness.Distribution {
	return metricDistribution(w, name)
}

// compareJobConflictCosts relates the measured cases: page by page against one
// response for each policy, and reject against replace for the paged read.
func compareJobConflictCosts(cases []jobConflictCostCase) []jobConflictCostComparison {
	index := make(map[string]jobConflictCostCase, len(cases))
	for _, c := range cases {
		index[caseKey(c.Policy, c.HistoryRuns, c.Mode)] = c
	}
	var comparisons []jobConflictCostComparison
	for _, c := range cases {
		single, ok := index[caseKey(c.Policy, c.HistoryRuns, pageModeSingle)]
		if !ok || c.Mode != pageModePaged {
			continue
		}
		comparisons = append(comparisons, jobConflictCostComparison{
			Name:               c.Policy + ": paged over single page",
			Baseline:           caseKey(single.Policy, single.HistoryRuns, single.Mode),
			Candidate:          caseKey(c.Policy, c.HistoryRuns, c.Mode),
			LatencyP50Ratio:    ratio(c.LatencyMS.P50, single.LatencyMS.P50),
			ResponseBytesRatio: ratio(c.ResponseBytesPerOp.Mean, single.ResponseBytesPerOp.Mean),
			RowsReadRatio:      ratio(c.RowsReadPerOp.Mean, single.RowsReadPerOp.Mean),
		})
	}
	for _, c := range cases {
		replace, ok := index[caseKey(OnConflictReplace, c.HistoryRuns, c.Mode)]
		if !ok || c.Policy != OnConflictReject {
			continue
		}
		comparisons = append(comparisons, jobConflictCostComparison{
			Name:               "reject over replace: " + c.Mode,
			Baseline:           caseKey(replace.Policy, replace.HistoryRuns, replace.Mode),
			Candidate:          caseKey(c.Policy, c.HistoryRuns, c.Mode),
			LatencyP50Ratio:    ratio(c.LatencyMS.P50, replace.LatencyMS.P50),
			ResponseBytesRatio: ratio(c.ResponseBytesPerOp.Mean, replace.ResponseBytesPerOp.Mean),
			RowsReadRatio:      ratio(c.RowsReadPerOp.Mean, replace.RowsReadPerOp.Mean),
		})
	}
	return comparisons
}

// caseKey names one measured case.
func caseKey(policy string, history int, mode string) string {
	return policy + "/" + mode + "/" + strconv.Itoa(history)
}

// ratio returns candidate over baseline, or zero when the baseline is zero.
func ratio(candidate, baseline float64) float64 {
	if baseline == 0 {
		return 0
	}
	return candidate / baseline
}

// writeJobConflictCostReport writes the report to dir.
func writeJobConflictCostReport(dir string, report *jobConflictCostReport) error {
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(dir, phase2JobsReportFile)
	temp := file + ".tmp"
	if err := os.WriteFile(temp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, file)
}
