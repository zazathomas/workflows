package workflow

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"time"

	authentication "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
	"github.com/argoproj/argo-workflows/v4/workflow/util"
)

const approvalLabel = "workflows.argoproj.io/approvals"
const approvalHistory = "workflows.argoproj.io/approval-history"

type approval struct {
	Name        string       `json:"name"`
	UID         string       `json:"uid"`
	Version     string       `json:"version"`
	Node        string       `json:"node"`
	Decision    string       `json:"decision"`
	Actor       string       `json:"actor,omitempty"`
	At          *time.Time   `json:"at,omitempty"`
	Expires     time.Time    `json:"expires"`
	Step        string       `json:"step,omitempty"`
	Job         string       `json:"job,omitempty"`
	Requester   string       `json:"requester,omitempty"`
	Environment string       `json:"environment,omitempty"`
	Started     *metav1.Time `json:"started,omitempty"`
}

func pendingApproval(wf *wfv1.Workflow, node string) (approval, bool) {
	n, err := wf.Status.Nodes.Get(node)
	if wf.Labels[approvalLabel] != "true" || wf.Status.Phase != wfv1.WorkflowRunning || wf.DeletionTimestamp != nil || wf.Spec.Shutdown != "" || err != nil || !n.IsActiveSuspendNode() || n.StartedAt.IsZero() {
		return approval{}, false
	}
	job := wf.Labels[common.LabelKeyWorkflowTemplate]
	if job == "" {
		job = wf.Labels[common.LabelKeyClusterWorkflowTemplate]
	}
	if job == "" {
		job = wf.Labels[common.LabelKeyCronWorkflow]
	}
	return approval{Step: n.DisplayName, Job: job, Requester: wf.Labels[common.LabelKeyCreator], Environment: wf.Labels["environment"], Started: &n.StartedAt, Name: wf.Name, UID: string(wf.UID), Version: wf.ResourceVersion, Node: node, Decision: "pending", Expires: n.StartedAt.UTC().Add(24 * time.Hour)}, true
}

type approvalPage struct {
	Items      []approval `json:"items"`
	Unreadable int        `json:"unreadable"`
	CanDecide  bool       `json:"canDecide"`
	Continue   string     `json:"continue"`
}

func (h *JobAPI) inbox(w http.ResponseWriter, r *http.Request, ns string) {
	ctx := r.Context()
	client := auth.GetWfClient(ctx).ArgoprojV1alpha1().Workflows(ns)
	opts := metav1.ListOptions{LabelSelector: approvalLabel + "=true", Limit: 100, Continue: r.URL.Query().Get("continue")}
	h.instance.With(&opts)
	page, err := client.List(ctx, opts)
	if err != nil {
		http.Error(w, "inbox unavailable", 503)
		return
	}
	items := []approval{}
	unreadable := 0
	for i := range page.Items {
		wf := &page.Items[i]
		var history []approval
		if json.Unmarshal([]byte(wf.Annotations[approvalHistory]), &history) == nil {
			for _, a := range history {
				if a.Name == wf.Name && a.UID == string(wf.UID) && (a.Decision == "approve" || a.Decision == "reject") {
					items = append(items, a)
				}
			}
		}
		if wf.Status.Phase != wfv1.WorkflowRunning {
			continue
		}
		if h.nodes.Hydrate(ctx, wf) != nil {
			unreadable++
			continue
		}
		for id := range wf.Status.Nodes {
			if a, ok := pendingApproval(wf, id); ok {
				if !time.Now().Before(a.Expires) {
					a.Decision = "expired"
				}
				items = append(items, a)
			}
		}
	}
	allowed, _ := auth.CanI(ctx, "update", "workflows", ns, "")
	jobResponse(w, approvalPage{Items: items, Unreadable: unreadable, CanDecide: allowed, Continue: page.Continue})
}

func approvalActor(ctx context.Context) string {
	if auth.AuthenticatedWithSSO(ctx) {
		if c := auth.GetClaims(ctx); c != nil && c.Subject != "" {
			return "sso:" + c.Subject
		}
		return ""
	}
	review, err := auth.GetKubeClient(ctx).AuthenticationV1().SelfSubjectReviews().Create(ctx, &authentication.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil || review.Status.UserInfo.Username == "" {
		return ""
	}
	return "kubernetes:" + review.Status.UserInfo.Username
}

func (h *JobAPI) decide(w http.ResponseWriter, r *http.Request, ns string) {
	ctx := r.Context()
	var in approval
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || len(validation.IsDNS1123Subdomain(in.Name)) != 0 || in.Version == "" || in.UID == "" || (in.Decision != "approve" && in.Decision != "reject") {
		http.Error(w, "invalid decision", 400)
		return
	}
	if allowed, err := auth.CanI(ctx, "update", "workflows", ns, in.Name); err != nil || !allowed {
		http.Error(w, "forbidden", 403)
		return
	}
	actor := approvalActor(ctx)
	if actor == "" {
		http.Error(w, "verified identity required", 403)
		return
	}
	client := auth.GetWfClient(ctx).ArgoprojV1alpha1().Workflows(ns)
	wf, err := client.Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil || h.instance.Validate(wf) != nil {
		http.Error(w, "workflow unavailable", 404)
		return
	}
	if wf.ResourceVersion != in.Version || string(wf.UID) != in.UID {
		http.Error(w, "stale decision", 409)
		return
	}
	if h.nodes.Hydrate(ctx, wf) != nil {
		http.Error(w, "status unavailable", 503)
		return
	}
	a, ok := pendingApproval(wf, in.Node)
	if !ok {
		http.Error(w, "not pending", 409)
		return
	}
	now := time.Now().UTC()
	if !now.Before(a.Expires) {
		http.Error(w, "expired", 410)
		return
	}
	a.At = &now
	a.Decision = in.Decision
	a.Actor = actor
	n, _ := wf.Status.Nodes.Get(in.Node)
	n.Phase = wfv1.NodeFailed
	if in.Decision == "approve" {
		if util.OverrideOutputParametersWithDefault(n.Outputs) != nil {
			http.Error(w, "output values required", 422)
			return
		}
		if n.Outputs != nil {
			for _, p := range n.Outputs.Parameters {
				util.AddParamToGlobalScope(ctx, wf, p)
			}
		}
		n.Phase = wfv1.NodeSucceeded
	}
	n.Message = in.Decision + " by " + actor
	n.FinishedAt = metav1.NewTime(now)
	wf.Status.Nodes.Set(ctx, in.Node, *n)
	var history []approval
	if wf.Annotations == nil {
		wf.Annotations = map[string]string{}
	}
	if raw := wf.Annotations[approvalHistory]; raw != "" && json.Unmarshal([]byte(raw), &history) != nil {
		http.Error(w, "invalid history", 409)
		return
	}
	data, _ := json.Marshal(append(history, a))
	if len(data) > 128*1024 {
		http.Error(w, "history full", 409)
		return
	}
	wf.Annotations[approvalHistory] = string(data)
	if h.nodes.Dehydrate(ctx, wf) != nil {
		http.Error(w, "status unavailable", 503)
		return
	}
	if !time.Now().Before(a.Expires) {
		http.Error(w, "expired", 410)
		return
	}
	// A single resourceVersion-guarded write commits both the transition and its attribution. Never retry a conflict against a newer suspension.
	if _, err = client.Update(ctx, wf, metav1.UpdateOptions{}); err != nil {
		code := 503
		if apierrors.IsConflict(err) {
			code = 409
		} else if apierrors.IsForbidden(err) {
			code = 403
		}
		http.Error(w, "decision not recorded", code)
		return
	}
	jobResponse(w, a)
}
