package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"zombiezen.com/go/sqlite/sqlitex"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// TestListWorkflowProjectionsMatchesFullList checks that a projection selects the same rows, in the
// same order, as the full read of the same request, and that its columns and labels carry the same
// identity, labels and status the decoded workflows do.
func TestListWorkflowProjectionsMatchesFullList(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	for uid := range 6 {
		wf := generateWorkflow(base, uid)
		// Values only the stored JSON holds must not be read by the projection.
		wf.ResourceVersion = "rv-" + wf.Name
		wf.Annotations = map[string]string{annotationKeyTitle: "title-" + wf.Name}
		wf.Spec.Entrypoint = "entry-" + wf.Name
		wf.Status.Phase = wfv1.WorkflowRunning
		wf.Status.StartedAt = metav1.NewTime(base.Add(-time.Duration(uid) * time.Hour))
		wf.Status.Nodes = wfv1.Nodes{"node": {ID: "node"}}
		require.NoError(t, s.Add(wf))
	}
	// One workflow that never started sorts last in both reads.
	missing := generateWorkflow(base, 6)
	missing.Status.StartedAt = metav1.Time{}
	missing.Status.FinishedAt = metav1.Time{}
	require.NoError(t, s.Add(missing))

	ctx := logging.TestContext(t.Context())
	for _, listOptions := range []metav1.ListOptions{
		{Limit: 3},
		{Limit: 3, Continue: "2"},
		{},
		{Limit: 4, FieldSelector: "metadata.name=workflow-1"},
	} {
		full, err := s.ListWorkflows(ctx, "argo", "", "", "", listOptions)
		require.NoError(t, err, "options %+v", listOptions)
		projected, err := s.ListWorkflowProjections(ctx, "argo", "", "", "", listOptions)
		require.NoError(t, err, "options %+v", listOptions)
		require.Len(t, projected, len(full.Items), "options %+v", listOptions)
		for i := range full.Items {
			requireSameProjection(t, full.Items[i], projected[i])
		}
	}
}

func TestSQLiteTimeFilters(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	ctx := logging.TestContext(t.Context())
	at := time.Date(2026, 3, 1, 15, 0, 0, 500000000, time.UTC)
	wf := generateWorkflow(at, 0)
	wf.Status.StartedAt = metav1.NewTime(at)
	require.NoError(t, s.Add(wf))
	missing := generateWorkflow(at, 1)
	missing.Status.FinishedAt = metav1.Time{}
	require.NoError(t, s.Add(missing))
	for _, tc := range []struct {
		selector, after, before string
		want                    int
	}{
		{"spec.startedAt>2026-03-01T18:00:00Z", "", "", 0},
		{"spec.startedAt<2026-03-01T18:00:00Z", "", "", 1},
		{"spec.startedAt>2026-03-01T16:00:00.5+01:00,spec.startedAt<2026-03-01T15:00:00.5Z", "", "", 1},
		{"spec.startedAt<2026-03-01T15:00:00.499Z", "", "", 0},
		{"", "2026-03-01T16:00:00.5+01:00", "2026-03-01T15:00:00.5Z", 1},
		{"", "2026-03-01T15:00:00.501Z", "", 0},
		{"", "", "2026-03-01T15:00:00.499Z", 0},
	} {
		opts := metav1.ListOptions{FieldSelector: tc.selector, Limit: 10}
		full, err := s.ListWorkflows(ctx, "argo", "", tc.after, tc.before, opts)
		require.NoError(t, err)
		proj, err := s.ListWorkflowProjections(ctx, "argo", "", tc.after, tc.before, opts)
		require.NoError(t, err)
		count, err := s.CountWorkflows(ctx, "argo", "", tc.after, tc.before, opts)
		require.NoError(t, err)
		require.Len(t, full.Items, tc.want, "%+v", tc)
		require.Len(t, proj, tc.want, "%+v", tc)
		require.EqualValues(t, tc.want, count, "%+v", tc)
	}
}

func requireSameProjection(t *testing.T, full, projected wfv1.Workflow) {
	t.Helper()
	assert.Equal(t, full.UID, projected.UID)
	assert.Equal(t, full.Name, projected.Name)
	assert.Equal(t, full.Namespace, projected.Namespace)
	assert.Equal(t, full.ResourceVersion, projected.ResourceVersion)
	assert.Equal(t, full.Labels, projected.Labels)
	assert.Equal(t, full.Status.Phase, projected.Status.Phase)
	assert.True(t, full.CreationTimestamp.Time.Equal(projected.CreationTimestamp.Time), "creationTimestamp %v != %v", full.CreationTimestamp, projected.CreationTimestamp)
	assert.True(t, full.Status.StartedAt.Time.Equal(projected.Status.StartedAt.Time), "startedAt %v != %v", full.Status.StartedAt, projected.Status.StartedAt)
	assert.True(t, full.Status.FinishedAt.Time.Equal(projected.Status.FinishedAt.Time), "finishedAt %v != %v", full.Status.FinishedAt, projected.Status.FinishedAt)
}

// TestListWorkflowProjectionsNeverDecodesWorkflowJSON checks the promise of the compact read: a row
// whose stored JSON no longer parses still has its columns and labels, so the projection returns it
// while the full read drops it. Nothing from the unreadable JSON reaches the result.
func TestListWorkflowProjectionsNeverDecodesWorkflowJSON(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	runViewFixture(t, s, "uid-0", "run-0", base)
	runViewFixture(t, s, "uid-1", "run-1", base.Add(-time.Hour))
	execTestQuery(t, s, `update argo_workflows set workflow = ? where uid = 'uid-0'`,
		&sqlitex.ExecOptions{Args: []any{`{"metadata":{"uid":"TOPSECRET-MARKER"`}})

	ctx := logging.TestContext(t.Context())
	full, err := s.ListWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"uid-1"}, runViewUIDs(full.Items), "the unreadable row is left out of a full read")

	projected, err := s.ListWorkflowProjections(ctx, "argo", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"uid-0", "uid-1"}, runViewUIDs(projected))
	assert.Equal(t, "run-0", projected[0].Name)
	assert.Equal(t, wfv1.WorkflowRunning, projected[0].Status.Phase)
	assert.Empty(t, projected[0].Spec.Entrypoint)
	assert.Empty(t, projected[0].Status.Nodes)
}

// TestListWorkflowProjectionsReadNoNodeStatus keeps a projection's status limited to the columns the
// page is built from, so nothing downstream can mistake it for a hydrated workflow.
func TestListWorkflowProjectionsReadNoNodeStatus(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	wf := generateWorkflow(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC), 0)
	wf.Status.Nodes = wfv1.Nodes{"node": {ID: "node"}}
	wf.Status.OffloadNodeStatusVersion = "offload-v1"
	require.NoError(t, s.Add(wf))

	items, err := s.ListWorkflowProjections(logging.TestContext(t.Context()), "argo", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Empty(t, items[0].Status.Nodes)
	assert.Empty(t, items[0].Status.OffloadNodeStatusVersion)
}
