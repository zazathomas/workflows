package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/argoproj/argo-workflows/v4/util/logging"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
)

func execTestQuery(t *testing.T, s *SQLiteStore, query string, opts *sqlitex.ExecOptions) {
	t.Helper()
	conn, err := s.pool.Take(t.Context())
	require.NoError(t, err)
	defer s.pool.Put(conn)
	require.NoError(t, sqlitex.Execute(conn, query, opts))
}

func TestInitDB(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService("test"))
	require.NoError(t, err)
	defer func() { _ = s.Close() }()
	t.Run("TestTablesCreated", func(t *testing.T) {
		execTestQuery(t, s, `select name from sqlite_master where type='table'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				name := stmt.ColumnText(0)
				assert.Contains(t, []string{workflowTableName, workflowLabelsTableName}, name)
				return nil
			},
		})
	})
	t.Run("TestForeignKeysEnabled", func(t *testing.T) {
		execTestQuery(t, s, `pragma foreign_keys`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, "1", stmt.ColumnText(0))
				return nil
			},
		})
	})
	t.Run("TestIndexesCreated", func(t *testing.T) {
		var indexes []string
		execTestQuery(t, s, `select name from sqlite_master where type='index'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				name := stmt.ColumnText(0)
				indexes = append(indexes, name)
				return nil
			},
		})
		assert.Contains(t, indexes, "idx_instanceid")
		assert.Contains(t, indexes, "idx_instanceid_ns_started")
		assert.Contains(t, indexes, "idx_instanceid_started")
		assert.Contains(t, indexes, "idx_name_value")
		assert.Contains(t, indexes, "idx_name_lower")
		assert.Contains(t, indexes, "idx_title_lower")
	})
	t.Run("TestForeignKeysAdded", func(t *testing.T) {
		execTestQuery(t, s, `pragma foreign_key_list('argo_workflows_labels')`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, "argo_workflows", stmt.ColumnText(2))
				assert.Equal(t, "uid", stmt.ColumnText(3))
				assert.Equal(t, "uid", stmt.ColumnText(4))
				assert.Equal(t, "CASCADE", stmt.ColumnText(6))
				return nil
			},
		})
	})
}

func TestStoreOperation(t *testing.T) {
	instanceIDSvc := instanceid.NewService("my-instanceid")
	store, err := NewSQLiteStore(instanceIDSvc)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	// Use a fixed reference time to avoid flaky boundary comparisons between
	// workflow timestamps and filter parameters.
	now := time.Now().UTC()
	t.Run("TestAddWorkflow", func(t *testing.T) {
		for i := range 10 {
			require.NoError(t, store.Add(generateWorkflow(now, i)))
		}
		ctx := logging.TestContext(t.Context())
		num, err := store.CountWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Equal(t, int64(10), num)
		// Labels are also added
		execTestQuery(t, store, `select count(*) from argo_workflows_labels`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, 10*4, stmt.ColumnInt(0))
				return nil
			},
		})
	})
	t.Run("TestUpdateWorkflow", func(t *testing.T) {
		wf := generateWorkflow(now, 0)
		wf.Labels["test-label-2"] = "value-2"
		wf.Annotations = map[string]string{annotationKeyTitle: "Updated title"}
		require.NoError(t, store.Update(wf))
		// workflow is updated
		execTestQuery(t, store, `select workflow from argo_workflows where uid = 'uid-0'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				w := stmt.ColumnText(0)
				require.NoError(t, json.Unmarshal([]byte(w), &wf))
				assert.Len(t, wf.Labels, 5)
				return nil
			},
		})
		// the title column follows the annotation
		assertTitle(t, store, "uid-0", "Updated title")
		execTestQuery(t, store, `select count(*) from argo_workflows_labels where name = 'test-label-2' and value = 'value-2'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, 1, stmt.ColumnInt(0))
				return nil
			},
		})
	})
	t.Run("TestDeleteWorkflow", func(t *testing.T) {
		wf := generateWorkflow(now, 0)
		require.NoError(t, store.Delete(wf))
		// workflow is deleted
		execTestQuery(t, store, `select count(*) from argo_workflows where uid = 'uid-0'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, 0, stmt.ColumnInt(0))
				return nil
			},
		})
		// labels are also deleted
		execTestQuery(t, store, `select count(*) from argo_workflows_labels where uid = 'uid-0'`, &sqlitex.ExecOptions{
			ResultFunc: func(stmt *sqlite.Stmt) error {
				assert.Equal(t, 0, stmt.ColumnInt(0))
				return nil
			},
		})
	})
	t.Run("TestListWorkflows", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		wfList, err := store.ListWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{Limit: 5})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 5)
	})
	t.Run("TestListWorkflows name", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		wfList, err := store.ListWorkflows(ctx, "argo", "Exact", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=flow"})
		require.NoError(t, err)
		assert.Empty(t, wfList.Items)

		wfList, err = store.ListWorkflows(ctx, "argo", "Exact", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=workflow-1"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 1)

		wfList, err = store.ListWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=workflow-1"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 1)
	})
	t.Run("TestListWorkflows namePrefix", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		wfList, err := store.ListWorkflows(ctx, "argo", "Prefix", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=flow"})
		require.NoError(t, err)
		assert.Empty(t, wfList.Items)

		wfList, err = store.ListWorkflows(ctx, "argo", "Prefix", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=workflow-"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 5)

		wfList, err = store.ListWorkflows(ctx, "argo", "Prefix", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=workflow-1"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 1)
	})
	t.Run("TestListWorkflows namePattern", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		wfList, err := store.ListWorkflows(ctx, "argo", "Contains", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=non-existing-pattern"})
		require.NoError(t, err)
		assert.Empty(t, wfList.Items)

		wfList, err = store.ListWorkflows(ctx, "argo", "Contains", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=flow"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 5)

		wfList, err = store.ListWorkflows(ctx, "argo", "Contains", "", "", metav1.ListOptions{Limit: 5, FieldSelector: "metadata.name=workflow-1"})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 1)
	})
	t.Run("TestListWorkflows finishedBefore", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		// Finished before today
		wfList, err := store.ListWorkflows(ctx, "argo", "", "", now.Format(time.RFC3339), metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 9)

		// Finished before 1 day ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", "", now.Add(-24*time.Hour).Format(time.RFC3339), metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 8)

		// Finished before 5 days ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", "", now.Add(-5*24*time.Hour).Format(time.RFC3339), metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 4)

		// Finished before 10 days ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", "", now.Add(-24*10*time.Hour).Format(time.RFC3339), metav1.ListOptions{})
		require.NoError(t, err)
		assert.Empty(t, wfList.Items)
	})
	t.Run("TestListWorkflows createdAfter", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		// Created after today
		wfList, err := store.ListWorkflows(ctx, "argo", "", now.Format(time.RFC3339), "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Empty(t, wfList.Items)

		// Created after 1 day ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", now.Add(-24*time.Hour).Format(time.RFC3339), "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 1)

		// Created after 3 days ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", now.Add(-3*24*time.Hour).Format(time.RFC3339), "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 3)

		// Created after 10 days ago
		wfList, err = store.ListWorkflows(ctx, "argo", "", now.Add(-10*24*time.Hour).Format(time.RFC3339), "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Len(t, wfList.Items, 9)
	})
	t.Run("TestCountWorkflows", func(t *testing.T) {
		ctx := logging.TestContext(t.Context())
		num, err := store.CountWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{})
		require.NoError(t, err)
		assert.Equal(t, int64(9), num)
	})
}

// assertTitle checks the title column of the stored workflow with the given uid.
func assertTitle(t *testing.T, s *SQLiteStore, uid, expected string) {
	t.Helper()
	found := false
	execTestQuery(t, s, `select title from argo_workflows where uid = ?`, &sqlitex.ExecOptions{
		Args: []any{uid},
		ResultFunc: func(stmt *sqlite.Stmt) error {
			found = true
			assert.Equal(t, expected, stmt.ColumnText(0))
			return nil
		},
	})
	require.True(t, found, "workflow %s not stored", uid)
}

func TestTitleColumn(t *testing.T) {
	store, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, store.Close())
	})
	ctx := logging.TestContext(t.Context())
	now := time.Now().UTC()

	titled := generateWorkflow(now, 0)
	titled.Annotations = map[string]string{annotationKeyTitle: "Nightly 100%_! report"}
	require.NoError(t, store.Add(titled))
	untitled := generateWorkflow(now, 1)
	require.NoError(t, store.Add(untitled))

	t.Run("TestTitleStored", func(t *testing.T) {
		assertTitle(t, store, "uid-0", "Nightly 100%_! report")
		// no annotation, no title
		assertTitle(t, store, "uid-1", "")
	})
	t.Run("TestTitleUpdated", func(t *testing.T) {
		untitled.Annotations = map[string]string{annotationKeyTitle: "Re-run"}
		require.NoError(t, store.Update(untitled))
		assertTitle(t, store, "uid-1", "Re-run")
		// removing the annotation empties the column rather than leaving the old title behind
		untitled.Annotations = nil
		require.NoError(t, store.Update(untitled))
		assertTitle(t, store, "uid-1", "")
	})
	t.Run("TestTitleReplaced", func(t *testing.T) {
		untitled.Annotations = map[string]string{annotationKeyTitle: "Replaced"}
		require.NoError(t, store.Replace([]any{titled, untitled}, "1"))
		assertTitle(t, store, "uid-0", "Nightly 100%_! report")
		assertTitle(t, store, "uid-1", "Replaced")
		untitled.Annotations = nil
		require.NoError(t, store.Replace([]any{titled, untitled}, "2"))
		assertTitle(t, store, "uid-1", "")
	})
	t.Run("TestNameTitleContains", func(t *testing.T) {
		// Searching by title matches case-insensitively, treats LIKE metacharacters as literal text
		// and still finds workflows by name.
		for _, tt := range []struct {
			name, term string
			want       []string
		}{
			{name: "title, case-insensitive", term: "NIGHTLY 100%_! REPORT", want: []string{"workflow-0"}},
			{name: "title, LIKE metacharacters are literal", term: "100%_!", want: []string{"workflow-0"}},
			{name: "escaped metacharacters do not act as wildcards", term: "100x_!", want: nil},
			{name: "name", term: "WORKFLOW-1", want: []string{"workflow-1"}},
			{name: "name or title", term: "R", want: []string{"workflow-0", "workflow-1"}},
			{name: "no match", term: "does-not-exist", want: nil},
		} {
			t.Run(tt.name, func(t *testing.T) {
				listOptions := metav1.ListOptions{Limit: 10, FieldSelector: "ext.nameTitleContains=" + hex.EncodeToString([]byte(tt.term))}
				wfList, err := store.ListWorkflows(ctx, "argo", "", "", "", listOptions)
				require.NoError(t, err)
				var names []string
				for _, wf := range wfList.Items {
					names = append(names, wf.Name)
				}
				assert.ElementsMatch(t, tt.want, names)
				num, err := store.CountWorkflows(ctx, "argo", "", "", "", listOptions)
				require.NoError(t, err)
				assert.Equal(t, int64(len(tt.want)), num)
			})
		}
	})
}

// renderLogEntry flattens a captured entry, message and fields alike, so an absence check covers
// everything the logger emits for it.
func renderLogEntry(entry logging.TestEntry) string {
	var rendered strings.Builder
	rendered.WriteString(entry.Msg)
	for key, value := range entry.Fields {
		fmt.Fprintf(&rendered, " %s=%v", key, value)
	}
	return rendered.String()
}

func TestListWorkflowsRedactsUndecodableWorkflows(t *testing.T) {
	const (
		// Payload markers: the decoder's own error quotes parts of its input, so neither the stored
		// JSON nor the error may reach the log.
		secretMarker = "TOPSECRET-MARKER-password=hunter2"
		numberMarker = "9876543210987654321"
		// The first row is not well-formed JSON; the second is well-formed but does not fit the
		// Workflow type. Neither carries the identity of the row it is stored under.
		truncatedJSON  = `{"metadata":{"uid":"` + secretMarker + `","name":"` + secretMarker + `","annotations":{"token":"` + secretMarker
		mismatchedJSON = `{"metadata":{"uid":"uid-3","name":` + numberMarker + `}}`
	)
	hook := logging.NewTestHook()
	ctx := logging.WithLogger(t.Context(), logging.NewTestLogger(logging.Info, logging.Text, hook))
	store, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, uid := range []int{0, 2} {
		require.NoError(t, store.Add(generateWorkflow(now, uid)))
	}
	for uid, raw := range map[int]string{1: truncatedJSON, 3: mismatchedJSON} {
		wf := generateWorkflow(now, uid)
		require.NoError(t, store.Add(wf))
		execTestQuery(t, store, `update argo_workflows set workflow = ? where uid = ?`, &sqlitex.ExecOptions{Args: []any{raw, string(wf.UID)}})
	}
	hook.Reset()

	wfList, err := store.ListWorkflows(ctx, "argo", "", "", "", metav1.ListOptions{})
	require.NoError(t, err)
	// The rows that decode are still returned; the others are only logged.
	var names []string
	for _, wf := range wfList.Items {
		names = append(names, wf.Name)
	}
	assert.ElementsMatch(t, []string{"workflow-0", "workflow-2"}, names)

	entries := hook.AllEntries()
	require.Len(t, entries, 2, "one entry per row that does not decode")
	// Exactly the row's identity columns, the stored size and the classification: no decoder
	// error and no stored JSON.
	wantByUID := map[string]logging.Fields{
		"uid-1": {"uid": "uid-1", "workflow": "workflow-1", "namespace": "argo", "bytes": len(truncatedJSON), "reason": "invalid_json"},
		"uid-3": {"uid": "uid-3", "workflow": "workflow-3", "namespace": "argo", "bytes": len(mismatchedJSON), "reason": "schema_mismatch"},
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		rendered := renderLogEntry(entry)
		uid, _ := entry.Fields["uid"].(string)
		seen[uid] = true
		assert.Equal(t, logging.Error, entry.Level)
		assert.Equal(t, "unable to unmarshal workflow from database", entry.Msg)
		assert.Equal(t, wantByUID[uid], entry.Fields)
		assert.NotContains(t, rendered, secretMarker)
		assert.NotContains(t, rendered, numberMarker)
	}
	assert.Equal(t, map[string]bool{"uid-1": true, "uid-3": true}, seen)
}

func TestStoreRejectsNonWorkflowObjectsWithoutRepeatingThem(t *testing.T) {
	const secretMarker = "TOPSECRET-MARKER-password=hunter2"
	store, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()

	// A Workflow handed over by value instead of pointer is the likely mistake; formatting it would
	// repeat the whole object, parameters included. Formatting a string repeats it verbatim. A nil
	// *Workflow has the right type but no fields to read.
	wf := generateWorkflow(now, 0)
	wf.Spec.Arguments.Parameters = []wfv1.Parameter{{Name: "token", Value: wfv1.AnyStringPtr(secretMarker)}}
	for _, tc := range []struct {
		name    string
		obj     any
		wantErr string
	}{
		{name: "Workflow by value", obj: *wf, wantErr: "unable to convert object of type v1alpha1.Workflow to Workflow"},
		{name: "string", obj: secretMarker, wantErr: "unable to convert object of type string to Workflow"},
		{name: "nil Workflow pointer", obj: (*wfv1.Workflow)(nil), wantErr: "unable to convert nil object to Workflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations := []struct {
				name string
				call func(obj any) error
			}{
				{name: "Add", call: store.Add},
				{name: "Update", call: store.Update},
				{name: "Delete", call: store.Delete},
				{name: "Replace", call: func(obj any) error { return store.Replace([]any{obj}, "1") }},
			}
			for _, op := range operations {
				t.Run(op.name, func(t *testing.T) {
					var err error
					require.NotPanics(t, func() { err = op.call(tc.obj) })
					// The error names the object's type and nothing from the object itself.
					require.EqualError(t, err, tc.wantErr)
					assert.NotContains(t, err.Error(), secretMarker)
				})
			}
		})
	}

	// Every object is checked before anything is replaced, so a rejected list leaves the stored
	// workflows as they were.
	t.Run("Replace keeps stored workflows", func(t *testing.T) {
		stored := generateWorkflow(now, 1)
		require.NoError(t, store.Add(stored))
		err := store.Replace([]any{stored, (*wfv1.Workflow)(nil)}, "1")
		require.EqualError(t, err, "unable to convert nil object to Workflow")
		wfList, err := store.ListWorkflows(logging.TestContext(t.Context()), "argo", "", "", "", metav1.ListOptions{})
		require.NoError(t, err)
		require.Len(t, wfList.Items, 1)
		assert.Equal(t, "workflow-1", wfList.Items[0].Name)
	})
}

func generateWorkflow(now time.Time, uid int) *wfv1.Workflow {
	ts := now.Add(-24 * time.Duration(uid) * time.Hour)
	return &wfv1.Workflow{ObjectMeta: metav1.ObjectMeta{
		UID:               types.UID(fmt.Sprintf("uid-%d", uid)),
		Name:              fmt.Sprintf("workflow-%d", uid),
		Namespace:         "argo",
		CreationTimestamp: metav1.Time{Time: ts},
		Labels: map[string]string{
			"workflows.argoproj.io/completed":             "true",
			"workflows.argoproj.io/phase":                 "Succeeded",
			"workflows.argoproj.io/controller-instanceid": "my-instanceid",
			"test-label": fmt.Sprintf("label-%d", uid),
		},
	}, Status: wfv1.WorkflowStatus{FinishedAt: metav1.NewTime(ts)}}
}

func TestWorkflowsByUID(t *testing.T) {
	store, err := NewSQLiteStore(instanceid.NewService("my-instanceid"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	ctx := logging.TestContext(t.Context())
	now := time.Now().UTC()
	for uid := range 3 {
		require.NoError(t, store.Add(generateWorkflow(now, uid)))
	}

	byUID, err := store.WorkflowsByUID(ctx, []types.UID{"uid-2", "uid-0", "uid-missing"})
	require.NoError(t, err)
	// Only the stored UIDs come back; a missing one is not an error.
	assert.ElementsMatch(t, []string{"workflow-0", "workflow-2"}, []string{byUID[0].Name, byUID[1].Name})

	// A row whose JSON does not decode is left out and logged without its content.
	execTestQuery(t, store, `update argo_workflows set workflow = ? where uid = 'uid-1'`, &sqlitex.ExecOptions{Args: []any{`{"metadata":{"uid":"TOPSECRET-MARKER"`}})
	hook := logging.NewTestHook()
	ctx = logging.WithLogger(t.Context(), logging.NewTestLogger(logging.Info, logging.Text, hook))
	byUID, err = store.WorkflowsByUID(ctx, []types.UID{"uid-1"})
	require.NoError(t, err)
	assert.Empty(t, byUID)
	entries := hook.AllEntries()
	require.Len(t, entries, 1)
	assert.NotContains(t, renderLogEntry(entries[0]), "TOPSECRET-MARKER")

	none, err := store.WorkflowsByUID(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, none)
}

// runViewFixture stores a workflow with an explicit start time. A zero start
// time is stored the way a workflow that has not started yet is.
func runViewFixture(t *testing.T, s *SQLiteStore, uid, name string, startedAt time.Time) *wfv1.Workflow {
	t.Helper()
	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{UID: types.UID(uid), Name: name, Namespace: "argo", CreationTimestamp: metav1.Time{Time: startedAt}},
		Status:     wfv1.WorkflowStatus{Phase: wfv1.WorkflowRunning, StartedAt: metav1.Time{Time: startedAt}},
	}
	if startedAt.IsZero() {
		wf.Status.StartedAt = metav1.Time{}
	}
	require.NoError(t, s.Add(wf))
	return wf
}

func runViewUIDs(items wfv1.Workflows) []string {
	uids := make([]string, 0, len(items))
	for _, wf := range items {
		uids = append(uids, string(wf.UID))
	}
	return uids
}

func TestListRunViewPageOrdersTiesAndMissingTimes(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	// Insertion order is deliberately not the page order.
	for _, wf := range []struct {
		uid, name string
		started   time.Time
	}{
		{"uid-b", "shared-b", base},
		{"uid-z", "missing-z", time.Time{}},
		{"uid-a", "shared-a", base},
		{"uid-new", "newest", base.Add(time.Hour)},
		{"uid-y", "missing-y", time.Time{}},
		{"uid-old", "older", base.Add(-time.Hour)},
	} {
		runViewFixture(t, s, wf.uid, wf.name, wf.started)
	}

	ctx := logging.TestContext(t.Context())
	var after *RunViewPosition
	var got []string
	for pages := 0; ; pages++ {
		require.Less(t, pages, 10, "keyset pagination did not terminate")
		page, err := s.ListRunViewPage(ctx, "argo", after, 2)
		require.NoError(t, err)
		got = append(got, runViewUIDs(page.Items)...)
		if !page.HasMore {
			break
		}
		require.Len(t, page.Items, 2)
		last := page.Items[len(page.Items)-1]
		after = &RunViewPosition{StartedAt: last.Status.StartedAt, UID: last.UID}
	}
	// Newest first; equal start times fall back to UID descending; runs that
	// never started come last even though their UID would otherwise sort early.
	assert.Equal(t, []string{"uid-new", "uid-b", "uid-a", "uid-old", "uid-z", "uid-y"}, got)

	// A cursor inside the missing-start group continues by UID without
	// revisiting the runs that started.
	page, err := s.ListRunViewPage(ctx, "argo", &RunViewPosition{UID: "uid-z"}, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"uid-y"}, runViewUIDs(page.Items))
	assert.False(t, page.HasMore)

	// The namespace is part of the scope, not the cursor.
	page, err = s.ListRunViewPage(ctx, "other", nil, 2)
	require.NoError(t, err)
	assert.Empty(t, page.Items)
}

func TestListRunViewPageNeverDecodesWorkflowJSON(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	runViewFixture(t, s, "uid-0", "run-0", base)
	runViewFixture(t, s, "uid-1", "run-1", base.Add(-time.Hour))
	// A row whose JSON is unreadable still has its identity and sort columns.
	execTestQuery(t, s, `update argo_workflows set workflow = ? where uid = 'uid-0'`,
		&sqlitex.ExecOptions{Args: []any{`{"metadata":{"uid":"TOPSECRET-MARKER"`}})

	page, err := s.ListRunViewPage(logging.TestContext(t.Context()), "argo", nil, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Equal(t, "run-0", page.Items[0].Name)
	assert.Equal(t, wfv1.WorkflowRunning, page.Items[0].Status.Phase)
	assert.Empty(t, page.Items[0].Spec.Entrypoint)
	assert.Empty(t, page.Items[0].Status.Nodes)
}

func TestListRunViewPageFollowsInsertsAndMovingSortKeys(t *testing.T) {
	s, err := NewSQLiteStore(instanceid.NewService(""))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	ctx := logging.TestContext(t.Context())
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	runViewFixture(t, s, "uid-a", "a", base.Add(2*time.Hour))
	runViewFixture(t, s, "uid-b", "b", base.Add(time.Hour))

	first, err := s.ListRunViewPage(ctx, "argo", nil, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"uid-a"}, runViewUIDs(first.Items))
	require.True(t, first.HasMore)
	after := &RunViewPosition{StartedAt: first.Items[0].Status.StartedAt, UID: first.Items[0].UID}

	// An insert ahead of the cursor belongs to the page already read, so the next
	// page must not repeat it; an insert behind the cursor is picked up.
	runViewFixture(t, s, "uid-newer", "newer", base.Add(3*time.Hour))
	runViewFixture(t, s, "uid-older", "older", base)

	second, err := s.ListRunViewPage(ctx, "argo", after, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"uid-b", "uid-older"}, runViewUIDs(second.Items))
	assert.NotContains(t, runViewUIDs(second.Items), "uid-a")
	assert.NotContains(t, runViewUIDs(second.Items), "uid-newer")

	// A row moved behind the cursor is seen again: keyset paging follows sort
	// keys, it does not snapshot the result set.
	runViewFixture(t, s, "uid-a", "a", base.Add(-time.Hour))
	third, err := s.ListRunViewPage(ctx, "argo", after, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"uid-b", "uid-older", "uid-a"}, runViewUIDs(third.Items))
	assert.False(t, third.HasMore)
}
