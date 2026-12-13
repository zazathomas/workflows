package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
)

// JobAPI is mounted behind authenticatedHandler (caller credentials and managed namespace).
type JobAPI struct {
	instance                  instanceid.Service
	nodes                     hydrator.Interface
	live, archive             sqldb.RunFacts
	slots, reports, decisions chan struct{}
}

func NewJobAPI(instance instanceid.Service, nodes hydrator.Interface, live sqldb.RunFacts, archive sqldb.WorkflowArchive) *JobAPI {
	h := &JobAPI{instance: instance, nodes: nodes, live: live, slots: make(chan struct{}, 8), reports: make(chan struct{}, 2), decisions: make(chan struct{}, 4)}
	if archive != nil && archive.IsEnabled() {
		h.archive, _ = archive.(sqldb.RunFacts)
	}
	return h
}

func (h *JobAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ns := r.URL.Query().Get("namespace")
	if len(validation.IsDNS1123Label(ns)) != 0 {
		http.Error(w, "namespace required", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if !auth.CanUseParameterSources(ctx) {
		http.Error(w, "forbidden", 403)
		return
	}
	slots := h.slots
	switch r.URL.Path {
	case "/api/v1/extensions/jobs/report", "/api/v1/extensions/jobs/comparison":
		slots = h.reports
	case "/api/v1/extensions/jobs/approvals":
		if r.Method == http.MethodPost {
			slots = h.decisions
		}
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	default:
		http.Error(w, "busy", 429)
		return
	}
	r = r.WithContext(ctx)
	if r.Method == http.MethodPost && r.URL.Path == "/api/v1/extensions/jobs/approvals" {
		h.decide(w, r, ns)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", 405)
		return
	}
	ok, err := auth.CanI(ctx, "list", "workflows", ns, "")
	if err != nil || !ok {
		http.Error(w, "forbidden", 403)
		return
	}
	switch r.URL.Path {
	case "/api/v1/extensions/jobs/preview":
		h.preview(w, r, ns)
	case "/api/v1/extensions/jobs/report":
		h.report(w, r, ns)
	case "/api/v1/extensions/jobs/comparison":
		h.comparison(w, r, ns)
	case "/api/v1/extensions/jobs/approvals":
		h.inbox(w, r, ns)
	default:
		http.NotFound(w, r)
	}
}

func jobResponse(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

type activeRun struct {
	Name  string `json:"name"`
	State string `json:"state"`
}
type jobPreview struct {
	Policy      string       `json:"policy"`
	Requested   int          `json:"requested,omitempty"`
	Capacity    int          `json:"capacity,omitempty"`
	Active      int          `json:"active"`
	Runs        []activeRun  `json:"runs,omitempty"`
	LastSuccess *metav1.Time `json:"lastSuccess,omitempty"`
	Changes     []string     `json:"changes,omitempty"`
}

func waitState(wf *wfv1.Workflow) string {
	if sync := wf.Status.Synchronization; sync != nil {
		if sync.Semaphore != nil && len(sync.Semaphore.Waiting) > 0 {
			return "Waiting for semaphore"
		}
		if sync.Mutex != nil && len(sync.Mutex.Waiting) > 0 {
			return "Waiting for mutex"
		}
	}
	if wf.Spec.Suspend != nil && *wf.Spec.Suspend {
		return "Suspended"
	}
	if wf.Status.Phase == "" {
		return "Not started"
	}
	return string(wf.Status.Phase)
}

func (h *JobAPI) preview(w http.ResponseWriter, r *http.Request, ns string) {
	ctx := r.Context()
	q := r.URL.Query()
	name := q.Get("name")
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		http.Error(w, "invalid name", 400)
		return
	}
	client := auth.GetWfClient(ctx).ArgoprojV1alpha1()
	var obj metav1.Object
	var err error
	var label string
	switch q.Get("kind") {
	case "WorkflowTemplate":
		obj, err = client.WorkflowTemplates(ns).Get(ctx, name, metav1.GetOptions{})
		label = common.LabelKeyWorkflowTemplate
	case "ClusterWorkflowTemplate":
		obj, err = client.ClusterWorkflowTemplates().Get(ctx, name, metav1.GetOptions{})
		label = common.LabelKeyClusterWorkflowTemplate
	case "CronWorkflow":
		obj, err = client.CronWorkflows(ns).Get(ctx, name, metav1.GetOptions{})
		label = common.LabelKeyCronWorkflow
	default:
		http.Error(w, "invalid kind", 400)
		return
	}
	if err != nil || h.instance.Validate(obj) != nil {
		http.Error(w, "job unavailable", 404)
		return
	}
	job := &wfv1.Workflow{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Labels: map[string]string{label: name}, Annotations: obj.GetAnnotations()}}
	max, policy, err := jobConcurrency(job)
	if err != nil {
		http.Error(w, "invalid job policy", 400)
		return
	}
	out := jobPreview{Requested: max, Policy: policy}
	if max == 1 {
		out.Capacity = 1
	} else if max > 1 {
		cm, e := auth.GetKubeClient(ctx).CoreV1().ConfigMaps(ns).Get(ctx, JobConcurrencyConfigMap, metav1.GetOptions{})
		if e == nil {
			if n, e := strconv.ParseInt(cm.Data[jobMutexName(job)], 10, 32); e == nil && n > 0 {
				out.Capacity = int(n)
			}
		}
	}
	for _, entry := range obj.GetManagedFields() {
		if entry.Time != nil {
			out.Changes = append(out.Changes, entry.Time.UTC().Format(time.RFC3339)+" · "+entry.Manager)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out.Changes)))
	out.Changes = out.Changes[:min(5, len(out.Changes))]
	if cache, ok := h.live.(previewReader); ok && cache.CacheSyncStatus().Synced {
		count, last, active, err := cache.JobPreview(ctx, ns, label, name)
		if err != nil {
			http.Error(w, "history unavailable", 503)
			return
		}
		out.Active = count
		if !last.IsZero() {
			out.LastSuccess = &last
		}
		for i := range active {
			out.Runs = append(out.Runs, activeRun{active[i].Name, waitState(&active[i])})
		}
		jobResponse(w, out)
		return
	}
	opts := metav1.ListOptions{LabelSelector: jobLabelSelector(job), Limit: jobConflictPageSize}
	h.instance.With(&opts)
	for {
		page, e := client.Workflows(ns).List(ctx, opts)
		if e != nil || (page.Continue != "" && page.Continue == opts.Continue) {
			http.Error(w, "history unavailable", 503)
			return
		}
		for i := range page.Items {
			run := &page.Items[i]
			if run.Status.Phase == wfv1.WorkflowSucceeded && !run.Status.FinishedAt.IsZero() && (out.LastSuccess == nil || run.Status.FinishedAt.After(out.LastSuccess.Time)) {
				t := run.Status.FinishedAt
				out.LastSuccess = &t
			}
		}
		for _, run := range conflictingRuns(page.Items, job, newRun) {
			out.Active++
			if len(out.Runs) < 50 {
				out.Runs = append(out.Runs, activeRun{run.Name, waitState(&run)})
			}
		}
		if page.Continue == "" {
			break
		}
		opts.Continue = page.Continue
	}
	jobResponse(w, out)
}

const maxFacts = 100000

type runReport struct {
	From      time.Time  `json:"from"`
	Until     time.Time  `json:"until"`
	Earliest  *time.Time `json:"earliest,omitempty"`
	Archive   string     `json:"archive"`
	Truncated bool       `json:"truncated"`
	Completed int        `json:"completed"`
	Succeeded int        `json:"succeeded"`
	Durations int        `json:"durations"`
	P50       float64    `json:"p50"`
	P95       float64    `json:"p95"`
	P99       float64    `json:"p99"`
}

func (h *JobAPI) report(w http.ResponseWriter, r *http.Request, ns string) {
	opts, err := sutils.BuildListOptions(metav1.ListOptions{LabelSelector: r.URL.Query().Get("labels")}, ns, "", "", "", "")
	if err != nil {
		http.Error(w, "invalid selector", 400)
		return
	}
	opts.MaxStartedAt = time.Now().UTC().Truncate(time.Second)
	opts.MinStartedAt = opts.MaxStartedAt.AddDate(0, 0, -30)
	opts.Limit = maxFacts + 1
	out := runReport{From: opts.MinStartedAt, Until: opts.MaxStartedAt, Archive: "disabled"}
	live, err := h.live.ListRunFacts(r.Context(), opts)
	if err != nil {
		http.Error(w, "live report unavailable", 503)
		return
	}
	var archived []sqldb.RunFact
	if h.archive != nil {
		archived, err = h.archive.ListRunFacts(r.Context(), opts)
		out.Archive = "included"
		if err != nil {
			out.Archive = "unavailable"
			archived = nil
		}
	}
	out.aggregate(live, archived)
	jobResponse(w, out)
}

func (out *runReport) aggregate(sources ...[]sqldb.RunFact) {
	capacity := 0
	for _, rows := range sources {
		capacity += min(len(rows), maxFacts)
	}
	seen := make(map[string]bool, capacity)
	durations := make([]float64, 0, capacity)
	var earliest time.Time
	for _, rows := range sources {
		if len(rows) > maxFacts {
			out.Truncated = true
			rows = rows[:maxFacts]
		}
		for _, row := range rows {
			if row.UID == "" || seen[row.UID] || row.StartedAt.Before(out.From) || row.StartedAt.After(out.Until) {
				continue
			}
			seen[row.UID] = true
			if earliest.IsZero() || row.StartedAt.Before(earliest) {
				earliest = row.StartedAt
			}
			switch row.Phase {
			case wfv1.WorkflowSucceeded:
				out.Succeeded++
			case wfv1.WorkflowError, wfv1.WorkflowFailed:
			default:
				continue
			}
			out.Completed++
			if !row.FinishedAt.Before(row.StartedAt) {
				durations = append(durations, row.FinishedAt.Sub(row.StartedAt).Seconds())
			}
		}
	}
	if !earliest.IsZero() {
		out.Earliest = &earliest
	}
	if n := len(durations); n > 0 {
		sort.Float64s(durations)
		out.Durations = n
		out.P50 = durations[(n*50-1)/100]
		out.P95 = durations[(n*95-1)/100]
		out.P99 = durations[(n*99-1)/100]
	}
}
