package workflow

import (
	"context"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

type previewReader interface {
	store.CacheSyncReporter
	JobPreview(context.Context, string, string, string) (int, metav1.Time, wfv1.Workflows, error)
}

type jobComparison struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

// Select one candidate from each store. A live-first combined page cannot
// establish chronological order across the live/archive boundary.
func (h *JobAPI) comparison(w http.ResponseWriter, r *http.Request, ns string) {
	q := r.URL.Query()
	key, name := q.Get("label"), q.Get("name")
	before, err := time.Parse(time.RFC3339Nano, q.Get("before"))
	if err != nil || before.IsZero() || name == "" || len(validation.IsValidLabelValue(name)) > 0 || (key != common.LabelKeyWorkflowTemplate && key != common.LabelKeyClusterWorkflowTemplate && key != common.LabelKeyCronWorkflow) {
		http.Error(w, "invalid Job or start time", 400)
		return
	}
	opts, err := sutils.BuildListOptions(metav1.ListOptions{LabelSelector: key + "=" + name, Limit: 1}, ns, "", "", "", "")
	if err != nil {
		http.Error(w, "invalid Job", 400)
		return
	}
	opts.SucceededBefore = before.UTC()
	var best sqldb.RunFact
	for _, src := range []sqldb.RunFacts{h.live, h.archive} {
		if src == nil {
			continue
		}
		rows, err := src.ListRunFacts(r.Context(), opts)
		if err != nil {
			http.Error(w, "comparison history unavailable", 503)
			return
		}
		for _, row := range rows {
			if row.Phase != wfv1.WorkflowSucceeded || !row.StartedAt.Before(before) || row.StartedAt.IsZero() {
				continue
			}
			if row.StartedAt.After(best.StartedAt) || (row.StartedAt.Equal(best.StartedAt) && row.UID > best.UID) {
				best = row
			}
		}
	}
	jobResponse(w, jobComparison{UID: best.UID, Name: best.Name})
}
