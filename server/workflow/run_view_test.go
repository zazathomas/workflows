package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

func TestRunViewAuthorizesBeforeProjectingSummary(t *testing.T) {
	lister, err := store.NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "run",
			Namespace:   "team",
			UID:         "test-uid",
			Labels:      map[string]string{common.LabelKeyPhase: string(wfv1.WorkflowRunning), common.LabelKeyWorkflowTemplate: "deploy"},
			Annotations: map[string]string{"private": "annotation-value"},
		},
		Spec: wfv1.WorkflowSpec{Entrypoint: "private-entrypoint"},
		Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowRunning, Nodes: wfv1.Nodes{
			"pod": {ID: "pod", Type: wfv1.NodeTypePod, Phase: wfv1.NodeRunning, Message: "private-message"},
		}},
	}
	require.NoError(t, lister.Add(wf))
	kube := kubefake.NewSimpleClientset()
	kube.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
		review := action.(ktesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		a := review.Spec.ResourceAttributes
		review.Status.Allowed = a.Namespace == "team" && a.Verb == "list" && a.Resource == "workflows"
		return true, review, nil
	})
	h := NewRunView(lister)
	ctx := auth.WithCallerScopedCredentials(context.WithValue(logging.TestContext(t.Context()), auth.KubeKey, kube))
	for _, tc := range []struct {
		name string
		code int
	}{{"team", http.StatusOK}, {"other", http.StatusForbidden}, {"", http.StatusForbidden}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/?view=summary&namespace="+tc.name, nil))
		require.Equal(t, tc.code, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "private-")
		assert.NotContains(t, w.Body.String(), "annotation-value")
		if tc.code == http.StatusOK {
			var out wfv1.WorkflowList
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
			require.Len(t, out.Items, 1)
			assert.Equal(t, "deploy", out.Items[0].Labels[common.LabelKeyWorkflowTemplate])
			assert.Empty(t, out.Items[0].Status.Nodes)
		}
	}
}

// newRunViewTestHandler returns a handler over an empty SQLite store whose
// authorization allows listing workflows in every namespace.
func newRunViewTestHandler(t *testing.T) (*RunView, *store.SQLiteStore, context.Context) {
	t.Helper()
	lister, err := store.NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	t.Cleanup(func() { _ = lister.Close() })
	kube := kubefake.NewSimpleClientset()
	kube.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
		review := action.(ktesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview)
		a := review.Spec.ResourceAttributes
		review.Status.Allowed = a.Verb == "list" && a.Resource == "workflows"
		return true, review, nil
	})
	ctx := auth.WithCallerScopedCredentials(context.WithValue(logging.TestContext(t.Context()), auth.KubeKey, kube))
	return NewRunView(lister), lister, ctx
}

func getRunView(t *testing.T, ctx context.Context, h *RunView, namespace, cursor string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/?view=summary"
	if namespace != "" {
		target += "&namespace=" + namespace
	}
	if cursor != "" {
		target += "&continue=" + url.QueryEscape(cursor)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil))
	return w
}

func TestRunViewContinuesFromOpaqueFilterBoundCursor(t *testing.T) {
	h, lister, ctx := newRunViewTestHandler(t)
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	for i := range runViewPageSize + 5 {
		wf := &wfv1.Workflow{
			ObjectMeta: metav1.ObjectMeta{UID: k8stypes.UID(fmt.Sprintf("uid-%03d", i)), Name: fmt.Sprintf("run-%03d", i), Namespace: "argo"},
			Status:     wfv1.WorkflowStatus{Phase: wfv1.WorkflowRunning, StartedAt: metav1.NewTime(base.Add(time.Duration(i) * time.Minute))},
		}
		require.NoError(t, lister.Add(wf))
	}

	first := getRunView(t, ctx, h, "", "")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var firstPage wfv1.WorkflowList
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &firstPage))
	require.Len(t, firstPage.Items, runViewPageSize)
	require.NotEmpty(t, firstPage.Continue)
	// The continuation is opaque, not the numeric offset the endpoint used to emit.
	_, err := strconv.Atoi(firstPage.Continue)
	require.Error(t, err)
	position, err := decodeRunViewCursor(firstPage.Continue, runViewSummary, "")
	require.NoError(t, err)
	assert.Equal(t, firstPage.Items[runViewPageSize-1].UID, position.UID)
	assert.Equal(t, firstPage.Items[runViewPageSize-1].Status.StartedAt.UTC(), position.StartedAt.UTC())

	second := getRunView(t, ctx, h, "", firstPage.Continue)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	var secondPage wfv1.WorkflowList
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &secondPage))
	require.Len(t, secondPage.Items, 5)
	assert.Empty(t, secondPage.Continue)
	seen := map[k8stypes.UID]bool{}
	for _, wf := range append(firstPage.Items, secondPage.Items...) {
		assert.False(t, seen[wf.UID], "run %s repeated across pages", wf.UID)
		seen[wf.UID] = true
	}
	assert.Len(t, seen, runViewPageSize+5)

	// The same token is rejected in another namespace: it is bound to the scope
	// that issued it and must not leak a position into someone else's list.
	crossScope := getRunView(t, ctx, h, "team", firstPage.Continue)
	assert.Equal(t, http.StatusBadRequest, crossScope.Code)
	assert.NotContains(t, crossScope.Body.String(), firstPage.Continue)
}

func TestRunViewRejectsInvalidAndCrossFilterCursors(t *testing.T) {
	h, _, ctx := newRunViewTestHandler(t)
	valid := encodeRunViewCursor(runViewSummary, "team", store.RunViewPosition{UID: "uid-1", StartedAt: metav1.NewTime(time.Now().UTC())})
	tampered := valid[:len(valid)-1] + "0"
	if tampered == valid {
		tampered = valid[:len(valid)-1] + "1"
	}
	for name, tc := range map[string]struct {
		namespace, cursor string
	}{
		"numeric offset":    {"", "160"},
		"not a token":       {"", "not-a-cursor"},
		"missing checksum":  {"", strings.Split(valid, ".")[0]},
		"tampered checksum": {"", tampered},
		"too long":          {"", strings.Repeat("a", runViewCursorMaxLength+1)},
		"other namespace":   {"other", valid},
		"all namespaces":    {"", encodeRunViewCursor(runViewSummary, "", store.RunViewPosition{UID: "uid-1"})},
	} {
		t.Run(name, func(t *testing.T) {
			w := getRunView(t, ctx, h, tc.namespace, tc.cursor)
			// A token for all namespaces is valid when used there.
			if name == "all namespaces" {
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				return
			}
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), tc.cursor)
		})
	}

	// Decoding is also strict about the view the cursor was issued for.
	_, err := decodeRunViewCursor(valid, runViewSummary, "other")
	require.ErrorIs(t, err, errInvalidRunViewCursor)
	_, err = decodeRunViewCursor(valid, "other", "team")
	require.ErrorIs(t, err, errInvalidRunViewCursor)
}
