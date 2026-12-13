package workflow

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

// TestForkContractRunViewSummary pins the authorized run-view projection: the
// route and method, the summary page shape, the opaque-cursor rejections, and
// the spec, node status, annotations and messages that never leave the server.
func TestForkContractRunViewSummary(t *testing.T) {
	doc, err := forkcontracts.Load("run-view-summary")
	require.NoError(t, err)

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			lister, err := store.NewSQLiteStore(instanceid.NewService(""))
			require.NoError(t, err)
			t.Cleanup(func() { _ = lister.Close() })
			workflow := &wfv1.Workflow{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "run",
					Namespace:   "team",
					UID:         "uid-1",
					Labels:      map[string]string{common.LabelKeyWorkflowTemplate: "deploy"},
					Annotations: map[string]string{"private": "annotation-value"},
				},
				Spec: wfv1.WorkflowSpec{Entrypoint: "private-entrypoint"},
				Status: wfv1.WorkflowStatus{
					Phase:     wfv1.WorkflowRunning,
					StartedAt: metav1.NewTime(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)),
					Nodes:     wfv1.Nodes{"pod": {ID: "pod", Type: wfv1.NodeTypePod, Phase: wfv1.NodeRunning, Message: "private-message"}},
				},
			}
			require.NoError(t, lister.Add(workflow))

			kube := kubefake.NewSimpleClientset()
			allow := tc.Setup == "allowed"
			kube.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
				review := action.(ktesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
				a := review.Spec.ResourceAttributes
				review.Status.Allowed = allow && a.Verb == "list" && a.Resource == "workflows"
				return true, review, nil
			})
			ctx := auth.WithCallerScopedCredentials(context.WithValue(logging.TestContext(t.Context()), auth.KubeKey, kube))
			recorder := httptest.NewRecorder()
			NewRunView(lister).ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, tc.Method, tc.Target, nil))

			observation := forkcontracts.Observation{Status: recorder.Code, Header: recorder.Header(), Body: recorder.Body.Bytes()}
			require.NoError(t, tc.Check(observation))
			require.NoError(t, forkcontracts.CheckExcluded(observation.Body, doc.ExcludedSensitive))
		})
	}
}
