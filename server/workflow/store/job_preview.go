package store

import (
	"context"
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
)

// JobPreview uses the same cache snapshot for counts and the bounded active
// sample. Never load historical workflow JSON just to find the last success.
func (s *SQLiteStore) JobPreview(ctx context.Context, ns, key, name string) (int, metav1.Time, wfv1.Workflows, error) {
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return 0, metav1.Time{}, nil, err
	}
	defer s.pool.Put(conn)
	const matching = ` from argo_workflows w join argo_workflows_labels l on w.uid=l.uid
 where w.instanceid=? and w.namespace=? and l.name=? and l.value=?`
	const active = `w.phase in ('','Pending','Running')`
	args := []any{s.instanceService.InstanceID(), ns, key, name}
	var count int
	var last metav1.Time
	err = sqlitex.Execute(conn, `select count(*) filter(where `+active+`),max(w.finishedat) filter(where w.phase='Succeeded')`+matching, &sqlitex.ExecOptions{Args: args, ResultFunc: func(stmt *sqlite.Stmt) error {
		count = stmt.ColumnInt(0)
		last = parseSQLiteTime(stmt.ColumnText(1))
		return nil
	}})
	if err != nil || count == 0 {
		return count, last, nil, err
	}
	var rows wfv1.Workflows
	err = sqlitex.Execute(conn, `select w.workflow`+matching+" and "+active+" order by w.startedat desc,w.uid desc limit 50", &sqlitex.ExecOptions{Args: args, ResultFunc: func(stmt *sqlite.Stmt) error {
		var wf wfv1.Workflow
		if err := json.Unmarshal([]byte(stmt.ColumnText(0)), &wf); err != nil {
			return err
		}
		rows = append(rows, wf)
		return nil
	}})
	return count, last, rows, err
}
