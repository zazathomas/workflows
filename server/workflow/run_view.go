package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

var runViewLatency = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name: "argo_fork_run_view_duration_seconds",
	Help: "Latency of authorized fork run-view requests.",
}, []string{"view"})

// WorkflowSummaryLister is an optional fast path implemented by SQLiteStore to
// project compact workflow summaries straight from indexed columns without
// unmarshaling full workflow JSON blobs.
type WorkflowSummaryLister interface {
	ListWorkflowSummaries(ctx context.Context, namespace string, limit, offset int) (*wfv1.WorkflowList, error)
}

// RunView returns a compact summary projection from the server's reflected
// Workflow store. Projections omit Workflow specs, parameters, and node status.
type RunView struct {
	store store.WorkflowLister
	slots chan struct{}
}

func NewRunView(lister store.WorkflowLister) *RunView {
	return &RunView{store: lister, slots: make(chan struct{}, 64)}
}

func (h *RunView) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	if !auth.CanUseParameterSources(r.Context()) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	namespace := q.Get("namespace")
	if namespace != "" && len(validation.IsDNS1123Label(namespace)) != 0 {
		http.Error(w, "invalid namespace", http.StatusBadRequest)
		return
	}
	view := q.Get("view")
	if view != "summary" {
		http.Error(w, "invalid view", http.StatusBadRequest)
		return
	}
	const limit = 160
	offset := 0
	if raw := q.Get("continue"); raw != "" {
		var err error
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 || offset > 1_000_000 {
			http.Error(w, "invalid cursor", http.StatusBadRequest)
			return
		}
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		http.Error(w, "run view is busy", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	allowed, err := auth.CanI(ctx, "list", "workflows", namespace, "")
	if err != nil {
		http.Error(w, "could not check Workflow access", http.StatusServiceUnavailable)
		return
	}
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	started := time.Now()
	defer func() { runViewLatency.WithLabelValues(view).Observe(time.Since(started).Seconds()) }()
	var (
		list      *wfv1.WorkflowList
		projected bool
	)
	if summaryLister, ok := h.store.(WorkflowSummaryLister); ok {
		list, err = summaryLister.ListWorkflowSummaries(ctx, namespace, limit+1, offset)
		projected = true
	} else {
		opts := metav1.ListOptions{Limit: int64(limit + 1), Continue: strconv.Itoa(offset)}
		list, err = h.store.ListWorkflows(ctx, namespace, "", "", "", opts)
	}
	if err != nil {
		logging.RequireLoggerFromContext(ctx).WithError(err).Warn(ctx, "run view failed")
		http.Error(w, "run view unavailable", http.StatusServiceUnavailable)
		return
	}
	out := wfv1.WorkflowList{Items: make([]wfv1.Workflow, 0, min(len(list.Items), limit))}
	if len(list.Items) > limit {
		out.Continue = strconv.Itoa(offset + limit)
		list.Items = list.Items[:limit]
	}
	if projected {
		out.Items = list.Items
	} else {
		for i := range list.Items {
			out.Items = append(out.Items, projectWorkflow(&list.Items[i]))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

func projectWorkflow(wf *wfv1.Workflow) wfv1.Workflow {
	out := wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: wf.Name, Namespace: wf.Namespace, UID: wf.UID, CreationTimestamp: wf.CreationTimestamp},
		Status:     wfv1.WorkflowStatus{Phase: wf.Status.Phase, StartedAt: wf.Status.StartedAt, FinishedAt: wf.Status.FinishedAt},
	}
	for _, key := range []string{common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow} {
		if value := wf.Labels[key]; value != "" {
			if out.Labels == nil {
				out.Labels = make(map[string]string, 3)
			}
			out.Labels[key] = value
		}
	}
	return out
}
