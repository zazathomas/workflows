package store

import (
	"context"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	persist "github.com/argoproj/argo-workflows/v4/persist/sqldb"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/sqldb"
)

// workflowProjectionColumns are the scalar columns a compact list projection is built from. The
// workflow JSON column is deliberately absent: a projected page never reads or decodes it, even
// for a row whose stored JSON is unreadable.
const workflowProjectionColumns = `uid, name, namespace, resourceversion, creationtimestamp, startedat, finishedat, phase`

var _ WorkflowProjector = &SQLiteStore{}

// ListWorkflowProjections returns the workflows matching the options as compact projections: their
// identity and status columns and all of their labels, read from the scalar and label tables. The
// stored workflow JSON is not decoded, so a row whose JSON no longer parses still appears.
//
// The filters, ordering, limit and offset are the ones ListWorkflows applies, so a projection
// selects exactly the same rows as the full read of the same request. Timestamps are read from the
// columns the store wrote, which normalizes them to UTC; a client comparing instants sees no
// difference.
func (s *SQLiteStore) ListWorkflowProjections(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (wfv1.Workflows, error) {
	options, err := sutils.BuildListOptions(listOptions, namespace, "", nameFilter, createdAfter, finishedBefore)
	if err != nil {
		return nil, err
	}
	query := `select ` + workflowProjectionColumns + ` from argo_workflows where instanceid = ?`
	args := []any{s.instanceService.InstanceID()}
	query, args, err = persist.BuildWorkflowSelector(query, args, workflowTableName, workflowLabelsTableName, sqldb.SQLite, options, false, true)
	if err != nil {
		return nil, err
	}

	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	var items wfv1.Workflows
	err = sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			items = append(items, wfv1.Workflow{
				ObjectMeta: metav1.ObjectMeta{
					UID:               k8stypes.UID(stmt.ColumnText(0)),
					Name:              stmt.ColumnText(1),
					Namespace:         stmt.ColumnText(2),
					ResourceVersion:   stmt.ColumnText(3),
					CreationTimestamp: parseSQLiteTime(stmt.ColumnText(4)),
				},
				Status: wfv1.WorkflowStatus{
					StartedAt:  parseSQLiteTime(stmt.ColumnText(5)),
					FinishedAt: parseSQLiteTime(stmt.ColumnText(6)),
					Phase:      wfv1.WorkflowPhase(stmt.ColumnText(7)),
				},
			})
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	if err := addProjectionLabels(conn, items); err != nil {
		return nil, err
	}
	return items, nil
}

// addProjectionLabels adds every label of the projected workflows, in bounded chunks, from the
// label table. The rows are matched by UID rather than by their JSON, so the label table is the
// only source of labels a projection reads.
func addProjectionLabels(conn *sqlite.Conn, items wfv1.Workflows) error {
	if len(items) == 0 {
		return nil
	}
	indexByUID := make(map[string]int, len(items))
	for i := range items {
		indexByUID[string(items[i].UID)] = i
	}
	for start := 0; start < len(items); start += workflowsByUIDChunk {
		end := min(start+workflowsByUIDChunk, len(items))
		placeholders := strings.TrimSuffix(strings.Repeat("?,", end-start), ",")
		args := make([]any, 0, end-start)
		for _, wf := range items[start:end] {
			args = append(args, string(wf.UID))
		}
		query := `select uid, name, value from argo_workflows_labels where uid in (` + placeholders + `)`
		err := sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				index, ok := indexByUID[stmt.ColumnText(0)]
				if !ok {
					return nil
				}
				if items[index].Labels == nil {
					items[index].Labels = make(map[string]string)
				}
				items[index].Labels[stmt.ColumnText(1)] = stmt.ColumnText(2)
				return nil
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}
