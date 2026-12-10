package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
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
