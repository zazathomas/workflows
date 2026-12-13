package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authentication "k8s.io/api/authentication/v1"
	authorization "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/parameter"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

func jobRequest(h *JobAPI, ctx context.Context, path, body string) *httptest.ResponseRecorder {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	req := httptest.NewRequestWithContext(ctx, method, "/api/v1/extensions/jobs/"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
func jobAccess(ctx context.Context, update bool) context.Context {
	k := auth.GetKubeClient(ctx).(*fake.Clientset)
	k.PrependReactor("create", "selfsubjectaccessreviews", func(action kt.Action) (bool, runtime.Object, error) {
		review := action.(kt.CreateAction).GetObject().(*authorization.SelfSubjectAccessReview)
		a := review.Spec.ResourceAttributes
		review.Status.Allowed = a.Namespace == jobNamespace && a.Resource == "workflows" && (a.Verb == "list" || (update && a.Verb == "update"))
		return true, review, nil
	})
	k.PrependReactor("create", "selfsubjectreviews", func(action kt.Action) (bool, runtime.Object, error) {
		return true, &authentication.SelfSubjectReview{Status: authentication.SelfSubjectReviewStatus{UserInfo: authentication.UserInfo{Username: "reviewer"}}}, nil
	})
	return auth.WithCallerScopedCredentials(ctx)
}
func TestJobPreviewRechecksPolicy(t *testing.T) {
	run := jobRun("existing", wfv1.WorkflowPending, nil)
	run.Status.Synchronization = &wfv1.SynchronizationStatus{Mutex: &wfv1.MutexStatus{Waiting: []wfv1.MutexHolding{{}}}}
	objects := jobFixture(OnConflictReplace, run)
	tpl := objects[0].(*wfv1.WorkflowTemplate)
	tpl.Annotations[common.AnnotationKeyMaxConcurrentRuns] = "3"
	tpl.Annotations["private"] = "marker"
	s, ctx, client := newJobServer(t, objects...)
	ctx = jobAccess(ctx, false)
	h := NewJobAPI(s.instanceIDService, s.hydrator, nil, nil)
	k := auth.GetKubeClient(ctx).(*fake.Clientset)
	preview := func(capacity int) {
		w := jobRequest(h, ctx, "preview?namespace=ns&kind=WorkflowTemplate&name=tpl", "")
		require.Equal(t, 200, w.Code)
		require.NotContains(t, w.Body.String(), "marker")
		var p jobPreview
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		require.Equal(t, 3, p.Requested)
		require.Equal(t, capacity, p.Capacity)
		require.Equal(t, 1, p.Active)
		require.Equal(t, "Waiting for mutex", p.Runs[0].State)
		require.Equal(t, "replace", p.Policy)
		if capacity == 0 {
			require.NotContains(t, w.Body.String(), `"capacity"`)
		}
	}
	preview(0)
	for _, a := range k.Actions() {
		require.NotEqual(t, "configmaps/create", a.GetResource().Resource+"/"+a.GetVerb())
	}
	_, err := k.CoreV1().ConfigMaps(jobNamespace).Create(ctx, &core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: JobConcurrencyConfigMap, Namespace: jobNamespace}, Data: map[string]string{"job-wt-tpl": "2"}}, metav1.CreateOptions{})
	require.NoError(t, err)
	preview(2)
	k.PrependReactor("get", "configmaps", func(kt.Action) (bool, runtime.Object, error) { return true, nil, errors.New("denied") })
	preview(0)
	tpl.Annotations[common.AnnotationKeyOnConflict] = "reject"
	_, err = client.ArgoprojV1alpha1().WorkflowTemplates(jobNamespace).Update(ctx, tpl, metav1.UpdateOptions{})
	require.NoError(t, err)
	_, err = s.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "WorkflowTemplate", ResourceName: jobName})
	require.ErrorContains(t, err, "already active")
	assertNotStopped(t, getRun(t, ctx, client, run.Name))
}

func TestScheduledRunPreview(t *testing.T) {
	scheduled := jobRun("from-controller", wfv1.WorkflowRunning, nil)
	scheduled.Labels = map[string]string{common.LabelKeyCronWorkflow: "nightly"}
	cron := &wfv1.CronWorkflow{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: jobNamespace, Annotations: jobControlAnnotations(OnConflictReject)}}
	s, ctx, client := newJobServer(t, cron, scheduled)
	h := NewJobAPI(s.instanceIDService, s.hydrator, nil, nil)
	w := jobRequest(h, jobAccess(ctx, false), "preview?namespace=ns&kind=CronWorkflow&name=nightly", "")
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "from-controller")
	require.Nil(t, getRun(t, ctx, client, scheduled.Name).Spec.Synchronization)
}

func TestJobContractDirectSubmit(t *testing.T) {
	objects := jobFixture(OnConflictQueue)
	tpl := objects[0].(*wfv1.WorkflowTemplate)
	tpl.Annotations[parameter.ContractAnnotation] = `{"region":{"required":true,"enum":["eu","us"]},"host":{"dependsOn":"region","choices":{"eu":["a"],"us":["b"]},"required":true},"enabled":{"type":"boolean"},"size":{"type":"integer"},"credential":{"type":"reference","enum":["build-key"]}}`
	tpl.Annotations["workflows.argoproj.io/parameter-sources"] = `{"region":{"url":"https://unavailable.invalid"}}`
	for _, name := range []string{"region", "host", "enabled", "size", "credential"} {
		tpl.Spec.Arguments.Parameters = append(tpl.Spec.Arguments.Parameters, wfv1.Parameter{Name: name, Value: wfv1.AnyStringPtr("")})
	}
	s, ctx, client := newJobServer(t, objects...)
	submit := func(args ...string) error {
		_, err := s.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{Namespace: jobNamespace, ResourceKind: "WorkflowTemplate", ResourceName: jobName, SubmitOptions: &wfv1.SubmitOpts{Parameters: args}})
		return err
	}
	for _, args := range [][]string{{}, {"region=us", "host=a"}, {"region=eu", "host=a", "size=1.5"}, {"region=eu", "host=a", "enabled=1"}, {"region=eu", "host=a", "credential=private-marker"}} {
		err := submit(args...)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "private-marker")
	}
	require.NoError(t, submit("region=eu", "host=a", "size=10", "enabled=false", "credential=build-key"))
	client.PrependReactor("get", "workflowtemplates", func(kt.Action) (bool, runtime.Object, error) { return true, nil, errors.New("access denied") })
	require.ErrorContains(t, submit(), "access denied")
}

type testFacts []sqldb.RunFact

func (f testFacts) ListRunFacts(context.Context, sutils.ListOptions) ([]sqldb.RunFact, error) {
	if f == nil {
		return nil, errors.New("offline")
	}
	return f, nil
}
func TestJobReportWindow(t *testing.T) {
	_, ctx, _ := newJobServer(t)
	ctx = jobAccess(ctx, false)
	instance := instanceid.NewService("")
	live, err := store.NewSQLiteStore(instance)
	require.NoError(t, err)
	defer live.Close()
	h := NewJobAPI(instance, nil, live, nil)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for i := range 105 {
		wf := jobRun(fmt.Sprint(i), wfv1.WorkflowRunning, nil)
		wf.Status.StartedAt = metav1.NewTime(start)
		if i == 0 {
			wf.Status.Phase = wfv1.WorkflowSucceeded
			wf.Status.StartedAt = metav1.NewTime(start.Add(-time.Hour))
			wf.Status.FinishedAt = metav1.NewTime(wf.Status.StartedAt.Add(time.Minute))
		}
		require.NoError(t, live.Add(wf))
	}
	report := func(extra string) runReport {
		w := jobRequest(h, ctx, "report?namespace=ns"+extra, "")
		require.Equal(t, 200, w.Code, w.Body.String())
		var p runReport
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
		return p
	}
	require.Equal(t, 403, jobRequest(h, ctx, "report?namespace=other", "").Code)
	p := report("")
	require.Equal(t, 1, p.Completed)
	require.Equal(t, "disabled", p.Archive)
	require.Zero(t, report("&labels=foo%3Dbar").Completed)
	h.archive = testFacts(nil)
	require.Equal(t, "unavailable", report("").Archive)
	h.archive = testFacts{{UID: "uid-0", StartedAt: start, Phase: wfv1.WorkflowFailed}, {UID: "old", StartedAt: start.AddDate(0, 0, -31), Phase: wfv1.WorkflowSucceeded}, {UID: "second", StartedAt: start.Add(-time.Hour * 24), FinishedAt: start.Add(-time.Hour*24 + time.Second*120), Phase: wfv1.WorkflowFailed}}
	p = report("")
	require.Equal(t, 2, p.Completed)
	require.Equal(t, 1, p.Succeeded)
	require.Equal(t, 2, p.Durations)
	require.Equal(t, float64(60), p.P50)
	require.Equal(t, float64(120), p.P95)
	require.True(t, p.Earliest.After(p.From))
	require.Equal(t, "included", p.Archive)
}

func approvalFixture() *wfv1.Workflow {
	wf := jobRun("request", wfv1.WorkflowRunning, nil)
	wf.Labels[approvalLabel] = "true"
	wf.ResourceVersion = "42"
	wf.Status.Nodes = wfv1.Nodes{"gate": {Name: "request.gate", ID: "gate", Type: wfv1.NodeTypeSuspend, StartedAt: metav1.Now(), Phase: wfv1.NodeRunning}}
	return wf
}
func TestJobApprovalAPI(t *testing.T) {
	const path = "approvals?namespace=ns"
	const body = `{"name":"request","uid":"uid-request","node":"gate","version":"42","decision":"approve","actor":"spoof"}`
	wf := approvalFixture()
	s, ctx, client := newJobServer(t, wf)
	h := NewJobAPI(s.instanceIDService, s.hydrator, nil, nil)
	ctx = jobAccess(ctx, false)
	require.Equal(t, 403, jobRequest(h, ctx, path, body).Code)
	ctx = jobAccess(ctx, true)
	require.Contains(t, jobRequest(h, ctx, path, "").Body.String(), "pending")
	// The fake tracker has no resource version support; emulate the API server's CAS.
	committed := false
	client.PrependReactor("update", "workflows", func(action kt.Action) (bool, runtime.Object, error) {
		if committed {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "workflows"}, "request", errors.New("stale"))
		}
		committed = true
		return false, nil, nil
	})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, request := range []string{body, strings.Replace(body, "approve", "reject", 1)} {
		wg.Go(func() { codes[i] = jobRequest(h, ctx, path, request).Code })
	}
	wg.Wait()
	require.ElementsMatch(t, []int{200, 409}, codes)
	fresh := NewJobAPI(s.instanceIDService, s.hydrator, nil, nil)
	history := jobRequest(fresh, ctx, path, "").Body.String()
	require.Contains(t, history, "kubernetes:reviewer")
	require.NotContains(t, history, "spoof")
	require.NotContains(t, history, "pending")
	node := wf.Status.Nodes["gate"]
	node.StartedAt = metav1.NewTime(time.Now().Add(-25 * time.Hour))
	wf.Status.Nodes["gate"] = node
	_, ctx, _ = newJobServer(t, wf)
	require.Equal(t, 410, jobRequest(h, jobAccess(ctx, true), path, body).Code)
}
