package store

import (
	"context"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

// runViewSummaryColumns are the scalar columns a compact summary is built from.
// The workflow JSON column is deliberately absent: a summary page never decodes
// it, even for a row whose stored JSON is unreadable.
const runViewSummaryColumns = `uid, name, namespace, phase, creationtimestamp, startedat, finishedat`

// runViewStartedAtLayout is a fixed-width UTC timestamp. Unlike RFC3339Nano,
// which trims trailing zeros from the fraction, every value has the same
// length, so SQLite's text ordering is also chronological ordering. A run that
// never started is stored as the empty string, which sorts after every real
// timestamp in descending order.
const runViewStartedAtLayout = "2006-01-02T15:04:05.000000000Z"

// RunViewPosition is the sort key of the last row on a run-view page: the stored
// startedat value and the workflow UID. A zero StartedAt means the run never
// started and sorts after every run that did.
type RunViewPosition struct {
	StartedAt metav1.Time
	UID       k8stypes.UID
}

// RunViewPage is one keyset page of compact workflow summaries. HasMore reports
// whether a row followed the page, which the store determines by reading one
// extra row rather than counting the scope.
type RunViewPage struct {
	Items   wfv1.Workflows
	HasMore bool
}

// RunViewPager reads compact run-view summaries from a keyset position instead
// of a numeric offset, so a concurrent insert or delete cannot duplicate or skip
// a row whose own sort key did not change.
type RunViewPager interface {
	ListRunViewPage(ctx context.Context, namespace string, after *RunViewPosition, limit int) (*RunViewPage, error)
}

// formatRunViewStartedAt renders a start time in the fixed-width layout the
// keyset ordering compares, or the empty string when the run never started.
func formatRunViewStartedAt(t metav1.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(runViewStartedAtLayout)
}

// ListRunViewPage returns up to limit compact summaries strictly after the
// position, ordered by startedat descending with runs that never started last,
// then by UID descending. It reads limit+1 rows so the caller learns whether a
// further page exists without a count query.
func (s *SQLiteStore) ListRunViewPage(ctx context.Context, namespace string, after *RunViewPosition, limit int) (*RunViewPage, error) {
	if limit <= 0 {
		return &RunViewPage{}, nil
	}
	query := `select ` + runViewSummaryColumns + ` from argo_workflows where instanceid = ?`
	args := []any{s.instanceService.InstanceID()}
	if namespace != "" {
		query += ` and namespace = ?`
		args = append(args, namespace)
	}
	if after != nil {
		if after.StartedAt.IsZero() {
			// Runs without a start time tie on the empty value, so the UID alone orders them.
			query += ` and startedat = '' and uid < ?`
			args = append(args, string(after.UID))
		} else {
			startedAt := formatRunViewStartedAt(after.StartedAt)
			query += ` and (startedat < ? or (startedat = ? and uid < ?) or startedat = '')`
			args = append(args, startedAt, startedAt, string(after.UID))
		}
	}
	query += ` order by startedat desc, uid desc limit ?`
	args = append(args, limit+1)

	items, err := s.scanRunViewSummaries(ctx, query, args)
	if err != nil {
		return nil, err
	}
	page := &RunViewPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		page.HasMore = true
	}
	return page, nil
}

// scanRunViewSummaries reads the projected columns and then the three
// template/cron labels the summary exposes. It never touches the workflow JSON.
func (s *SQLiteStore) scanRunViewSummaries(ctx context.Context, query string, args []any) (wfv1.Workflows, error) {
	var items wfv1.Workflows
	indexByUID := map[string]int{}
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)

	err = sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			uid := stmt.ColumnText(0)
			wf := wfv1.Workflow{
				ObjectMeta: metav1.ObjectMeta{
					UID:               k8stypes.UID(uid),
					Name:              stmt.ColumnText(1),
					Namespace:         stmt.ColumnText(2),
					CreationTimestamp: parseSQLiteTime(stmt.ColumnText(4)),
				},
				Status: wfv1.WorkflowStatus{
					Phase:      wfv1.WorkflowPhase(stmt.ColumnText(3)),
					StartedAt:  parseSQLiteTime(stmt.ColumnText(5)),
					FinishedAt: parseSQLiteTime(stmt.ColumnText(6)),
				},
			}
			indexByUID[uid] = len(items)
			items = append(items, wf)
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return items, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(items)), ",")
	labelArgs := make([]any, 0, len(items)+3)
	labelArgs = append(labelArgs, common.LabelKeyWorkflowTemplate, common.LabelKeyClusterWorkflowTemplate, common.LabelKeyCronWorkflow)
	for _, wf := range items {
		labelArgs = append(labelArgs, string(wf.UID))
	}
	labelQuery := `select uid, name, value from argo_workflows_labels where name in (?, ?, ?) and uid in (` + placeholders + `)`
	err = sqlitex.Execute(conn, labelQuery, &sqlitex.ExecOptions{
		Args: labelArgs,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			uid := stmt.ColumnText(0)
			if idx, ok := indexByUID[uid]; ok {
				if items[idx].Labels == nil {
					items[idx].Labels = make(map[string]string, 3)
				}
				items[idx].Labels[stmt.ColumnText(1)] = stmt.ColumnText(2)
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}
