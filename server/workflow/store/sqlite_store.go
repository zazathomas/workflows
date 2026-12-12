package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	sutils "github.com/argoproj/argo-workflows/v4/server/utils"

	persist "github.com/argoproj/argo-workflows/v4/persist/sqldb"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/util/sqldb"
	"github.com/argoproj/argo-workflows/v4/workflow/common"
)

const (
	workflowTableName       = "argo_workflows"
	workflowLabelsTableName = "argo_workflows_labels"
	// annotationKeyTitle is the annotation the UI displays as a workflow's title. It is stored in
	// its own indexed column so that searching by title does not have to parse the workflow JSON of
	// every row.
	annotationKeyTitle = "workflows.argoproj.io/title"
	// The title column sits before the workflow column: SQLite keeps large values in overflow pages,
	// so reading a column that follows the workflow JSON means walking those pages for every row.
	tableInitializationQuery = `create table if not exists argo_workflows (
  uid varchar(128) not null,
  instanceid varchar(64),
  name varchar(256),
  title text not null default '',
  namespace varchar(256),
  phase varchar(25),
  creationtimestamp timestamp,
  startedat timestamp,
  finishedat timestamp,
  workflow text,
  resourceversion text not null,
  primary key (uid)
);
create index if not exists idx_instanceid on argo_workflows (instanceid);
create index if not exists idx_instanceid_ns_started on argo_workflows (instanceid, namespace, startedat desc, uid desc);
create index if not exists idx_instanceid_started on argo_workflows (instanceid, startedat desc, uid desc);
create index if not exists idx_name_lower on argo_workflows (lower(name));
create index if not exists idx_title_lower on argo_workflows (lower(title));
create table if not exists argo_workflows_labels (
  uid varchar(128) not null,
  name varchar(317) not null,
  value varchar(63) not null,
  primary key (uid, name, value),
  foreign key (uid) references argo_workflows (uid) on delete cascade
);
create index if not exists idx_name_value on argo_workflows_labels (name, value);
`
	insertWorkflowQuery      = `insert into argo_workflows (uid, instanceid, name, title, namespace, phase, creationtimestamp, startedat, finishedat, workflow, resourceversion) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	insertWorkflowLabelQuery = `insert into argo_workflows_labels (uid, name, value) values (?, ?, ?)`
	deleteWorkflowQuery      = `delete from argo_workflows where uid = ?`
	sqlitePoolSize           = 8
)

var sqliteDBSeq atomic.Uint64

func initDBPool() (*sqlitex.Pool, error) {
	uri := fmt.Sprintf("file:argo_workflows_%d?mode=memory&cache=shared", sqliteDBSeq.Add(1))
	pool, err := sqlitex.NewPool(uri, sqlitex.PoolOptions{
		Flags:    sqlite.OpenReadWrite | sqlite.OpenCreate | sqlite.OpenURI | sqlite.OpenSharedCache,
		PoolSize: sqlitePoolSize,
		PrepareConn: func(conn *sqlite.Conn) error {
			return sqlitex.ExecuteTransient(conn, "pragma foreign_keys = on", nil)
		},
	})
	if err != nil {
		return nil, err
	}
	conn, err := pool.Take(context.Background())
	if err != nil {
		_ = pool.Close()
		return nil, err
	}
	defer pool.Put(conn)
	if err = sqlitex.ExecuteScript(conn, tableInitializationQuery, nil); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return pool, nil
}

type WorkflowStore interface {
	cache.Store
}

// SQLiteStore is a sqlite-based store backed by a shared-cache in-memory pool
// so concurrent list/count/summary reads run in parallel without blocking on
// JSON unmarshaling.
type SQLiteStore struct {
	pool            *sqlitex.Pool
	instanceService instanceid.Service
	mtx             sync.RWMutex
	synced          bool
}

var _ WorkflowStore = &SQLiteStore{}
var _ WorkflowLister = &SQLiteStore{}
var _ WorkflowVersions = &SQLiteStore{}

// workflowsByUIDChunk bounds the UIDs one statement binds at a time.
const workflowsByUIDChunk = 500

func NewSQLiteStore(instanceService instanceid.Service) (*SQLiteStore, error) {
	pool, err := initDBPool()
	if err != nil {
		return nil, err
	}
	return &SQLiteStore{pool: pool, instanceService: instanceService}, nil
}

func (s *SQLiteStore) Close() error {
	return s.pool.Close()
}

// ListWorkflows returns the workflows matching the options. A stored workflow whose JSON does not
// decode is logged and left out rather than failing the whole list.
func (s *SQLiteStore) ListWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (*wfv1.WorkflowList, error) {
	options, err := sutils.BuildListOptions(listOptions, namespace, "", nameFilter, createdAfter, finishedBefore)
	if err != nil {
		return nil, err
	}
	// The identity columns are read alongside the JSON: they were written from the Kubernetes object's
	// metadata rather than decoded from the JSON, so they still identify a row whose JSON does not decode.
	query := `select workflow, uid, name, namespace from argo_workflows
where instanceid = ?
`
	args := []any{s.instanceService.InstanceID()}

	query, args, err = persist.BuildWorkflowSelector(query, args, workflowTableName, workflowLabelsTableName, sqldb.SQLite, options, false, true)
	if err != nil {
		return nil, err
	}

	var rows []storedWorkflowRow
	if err := func() error {
		s.mtx.RLock()
		defer s.mtx.RUnlock()
		conn, err := s.pool.Take(ctx)
		if err != nil {
			return err
		}
		defer s.pool.Put(conn)
		return sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				rows = append(rows, storedWorkflowRow{
					raw:       stmt.ColumnText(0),
					uid:       stmt.ColumnText(1),
					name:      stmt.ColumnText(2),
					namespace: stmt.ColumnText(3),
				})
				return nil
			},
		})
	}(); err != nil {
		return nil, err
	}

	return &wfv1.WorkflowList{
		Items: decodeWorkflows(ctx, rows),
	}, nil
}

// storedWorkflowRow is one workflow row read back for a full list: the stored JSON and the
// identity columns written next to it.
type storedWorkflowRow struct {
	raw       string
	uid       string
	name      string
	namespace string
}

// decodeWorkflows decodes the stored workflows, leaving out the rows that do not decode.
func decodeWorkflows(ctx context.Context, rows []storedWorkflowRow) wfv1.Workflows {
	workflows := make(wfv1.Workflows, 0, len(rows))
	for _, row := range rows {
		w := wfv1.Workflow{}
		if err := json.Unmarshal([]byte(row.raw), &w); err != nil {
			logUndecodableWorkflow(ctx, row)
			continue
		}
		workflows = append(workflows, w)
	}
	return workflows
}

// logUndecodableWorkflow reports a stored workflow whose JSON does not decode.
//
// The stored JSON can carry workflow parameters and other values that must not reach the logs,
// and the decoder's error can quote parts of its input, so neither is logged: only the row's
// identity columns, the size of the stored value and a classification of the failure.
func logUndecodableWorkflow(ctx context.Context, row storedWorkflowRow) {
	// json.Valid only checks that the value is well-formed JSON, so the classification repeats
	// nothing from the value itself.
	reason := "schema_mismatch"
	if !json.Valid([]byte(row.raw)) {
		reason = "invalid_json"
	}
	logging.RequireLoggerFromContext(ctx).WithFields(logging.Fields{
		"uid":       row.uid,
		"workflow":  row.name,
		"namespace": row.namespace,
		"bytes":     len(row.raw),
		"reason":    reason,
	}).Error(ctx, "unable to unmarshal workflow from database")
}

// ListWorkflowSummaries returns compact workflow projections directly from
// scalar SQLite columns and the 3 template/cron labels without touching or
// unmarshaling the full workflow JSON blob.
func (s *SQLiteStore) ListWorkflowSummaries(ctx context.Context, namespace string, limit, offset int) (*wfv1.WorkflowList, error) {
	query := `select uid, name, namespace, phase, creationtimestamp, startedat, finishedat from argo_workflows where instanceid = ?`
	args := []any{s.instanceService.InstanceID()}
	if namespace != "" {
		query += ` and namespace = ?`
		args = append(args, namespace)
	}
	query += ` order by startedat desc, uid desc limit ? offset ?`
	args = append(args, limit, offset)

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
	if len(items) > 0 {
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
	}
	return &wfv1.WorkflowList{Items: items}, nil
}

func parseSQLiteTime(raw string) metav1.Time {
	if raw == "" {
		return metav1.Time{}
	}
	// Go's time.Time.String() or RFC3339 format bound by sqlitex.
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			if t.IsZero() {
				return metav1.Time{}
			}
			return metav1.Time{Time: t}
		}
	}
	// Strip monotonic clock reading if present (" m=+...").
	if idx := strings.Index(raw, " m="); idx > 0 {
		if t, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", raw[:idx]); err == nil {
			if t.IsZero() {
				return metav1.Time{}
			}
			return metav1.Time{Time: t}
		}
	}
	return metav1.Time{}
}

func (s *SQLiteStore) CountWorkflows(ctx context.Context, namespace, nameFilter, createdAfter, finishedBefore string, listOptions metav1.ListOptions) (int64, error) {
	options, err := sutils.BuildListOptions(listOptions, namespace, "", nameFilter, createdAfter, finishedBefore)
	if err != nil {
		return 0, err
	}
	query := `select count(*) as total from argo_workflows
where instanceid = ?
`
	args := []any{s.instanceService.InstanceID()}

	options.Limit = 0
	options.Offset = 0
	query, args, err = persist.BuildWorkflowSelector(query, args, workflowTableName, workflowLabelsTableName, sqldb.SQLite, options, true, true)
	if err != nil {
		return 0, err
	}

	var total int64
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return 0, err
	}
	defer s.pool.Put(conn)
	err = sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
		Args: args,
		ResultFunc: func(stmt *sqlite.Stmt) error {
			total = stmt.ColumnInt64(0)
			return nil
		},
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

// WorkflowResourceVersions returns the opaque Kubernetes resourceVersion each stored workflow was
// written with, by UID.
func (s *SQLiteStore) WorkflowResourceVersions(ctx context.Context) (map[k8stypes.UID]string, error) {
	versions := make(map[k8stypes.UID]string)
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)
	err = sqlitex.Execute(conn, `select uid, resourceversion from argo_workflows`, &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			versions[k8stypes.UID(stmt.ColumnText(0))] = stmt.ColumnText(1)
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	return versions, nil
}

// WorkflowsByUID returns the stored workflows with the given UIDs. As in a list, a stored workflow
// whose JSON does not decode is logged and left out rather than failing the read.
func (s *SQLiteStore) WorkflowsByUID(ctx context.Context, uids []k8stypes.UID) (wfv1.Workflows, error) {
	var rows []storedWorkflowRow
	s.mtx.RLock()
	defer s.mtx.RUnlock()
	conn, err := s.pool.Take(ctx)
	if err != nil {
		return nil, err
	}
	defer s.pool.Put(conn)
	for len(uids) > 0 {
		chunk := uids
		if len(chunk) > workflowsByUIDChunk {
			chunk = chunk[:workflowsByUIDChunk]
		}
		uids = uids[len(chunk):]
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, len(chunk))
		for i, uid := range chunk {
			args[i] = string(uid)
		}
		// The identity columns are read alongside the JSON for the same reason as in ListWorkflows.
		err = sqlitex.Execute(conn, `select workflow, uid, name, namespace from argo_workflows where uid in (`+placeholders+`)`, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				rows = append(rows, storedWorkflowRow{
					raw:       stmt.ColumnText(0),
					uid:       stmt.ColumnText(1),
					name:      stmt.ColumnText(2),
					namespace: stmt.ColumnText(3),
				})
				return nil
			},
		})
		if err != nil {
			return nil, err
		}
	}
	return decodeWorkflows(ctx, rows), nil
}

func (s *SQLiteStore) Add(obj any) error {
	wf, err := workflowFromObject(obj)
	if err != nil {
		return err
	}
	// Marshal workflow JSON before acquiring the write lock.
	raw, err := marshalForStore(wf)
	if err != nil {
		return err
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer s.pool.Put(conn)
	done := sqlitex.Transaction(conn)
	err = s.upsertWorkflow(conn, wf, raw)
	defer done(&err)
	return err
}

func (s *SQLiteStore) Update(obj any) error {
	wf, err := workflowFromObject(obj)
	if err != nil {
		return err
	}
	raw, err := marshalForStore(wf)
	if err != nil {
		return err
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer s.pool.Put(conn)
	done := sqlitex.Transaction(conn)
	err = s.upsertWorkflow(conn, wf, raw)
	defer done(&err)
	return err
}

func (s *SQLiteStore) Delete(obj any) error {
	wf, err := workflowFromObject(obj)
	if err != nil {
		return err
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer s.pool.Put(conn)
	return sqlitex.Execute(conn, deleteWorkflowQuery, &sqlitex.ExecOptions{Args: []any{string(wf.UID)}})
}

func (s *SQLiteStore) Replace(list []any, resourceVersion string) (err error) {
	type encodedWf struct {
		wf  *wfv1.Workflow
		raw string
	}
	encoded := make([]encodedWf, 0, len(list))
	// Marshal all workflows outside the write lock so readers are not stalled
	// by JSON encoding during 20-minute reflector resyncs.
	for _, obj := range list {
		wf, err := workflowFromObject(obj)
		if err != nil {
			return err
		}
		if wf.GetLabels()[common.LabelKeyWorkflowArchivingStatus] == "Archived" {
			continue
		}
		raw, err := json.Marshal(wf)
		if err != nil {
			return err
		}
		encoded = append(encoded, encodedWf{wf: wf, raw: string(raw)})
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	conn, err := s.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer s.pool.Put(conn)
	done := sqlitex.Transaction(conn)
	defer func() {
		done(&err)
		if err == nil {
			s.synced = true
		}
	}()
	if err := sqlitex.Execute(conn, `delete from argo_workflows`, nil); err != nil {
		return err
	}
	stmt, err := conn.Prepare(insertWorkflowQuery)
	if err != nil {
		return err
	}
	for _, item := range encoded {
		wf := item.wf
		if err = stmt.Reset(); err != nil {
			return err
		}
		stmt.BindText(1, string(wf.UID))
		stmt.BindText(2, s.instanceService.InstanceID())
		stmt.BindText(3, wf.Name)
		stmt.BindText(4, workflowTitle(wf))
		stmt.BindText(5, wf.Namespace)
		stmt.BindText(6, string(wf.Status.Phase))
		stmt.BindText(7, wf.CreationTimestamp.Time.UTC().Format(time.RFC3339Nano))
		stmt.BindText(8, wf.Status.StartedAt.Time.UTC().Format(time.RFC3339Nano))
		stmt.BindText(9, wf.Status.FinishedAt.Time.UTC().Format(time.RFC3339Nano))
		stmt.BindText(10, item.raw)
		stmt.BindText(11, wf.ResourceVersion)
		if _, err = stmt.Step(); err != nil {
			return err
		}
	}
	stmt, err = conn.Prepare(insertWorkflowLabelQuery)
	if err != nil {
		return err
	}
	for _, item := range encoded {
		wf := item.wf
		for key, val := range wf.GetLabels() {
			if err = stmt.Reset(); err != nil {
				return err
			}
			stmt.BindText(1, string(wf.UID))
			stmt.BindText(2, key)
			stmt.BindText(3, val)
			if _, err = stmt.Step(); err != nil {
				return err
			}
		}
	}
	return nil
}

// workflowFromObject converts an object handed to the cache.Store methods. The error names only the
// object's Go type: formatting the object would repeat its whole contents, including any workflow
// parameters.
func workflowFromObject(obj any) (*wfv1.Workflow, error) {
	wf, ok := obj.(*wfv1.Workflow)
	if !ok {
		return nil, fmt.Errorf("unable to convert object of type %T to Workflow", obj)
	}
	// A nil *Workflow passes the type assertion but would panic when its fields are read.
	if wf == nil {
		return nil, errors.New("unable to convert nil object to Workflow")
	}
	return wf, nil
}

func marshalForStore(wf *wfv1.Workflow) (string, error) {
	if wf.GetLabels()[common.LabelKeyWorkflowArchivingStatus] == "Archived" {
		return "", nil
	}
	b, err := json.Marshal(wf)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (s *SQLiteStore) Resync() error {
	return nil
}

func (s *SQLiteStore) List() []any {
	panic("not implemented")
}

func (s *SQLiteStore) ListKeys() []string {
	panic("not implemented")
}

func (s *SQLiteStore) Get(obj any) (item any, exists bool, err error) {
	panic("not implemented")
}

func (s *SQLiteStore) GetByKey(key string) (item any, exists bool, err error) {
	panic("not implemented")
}

func (s *SQLiteStore) upsertWorkflow(conn *sqlite.Conn, wf *wfv1.Workflow, raw string) error {
	// Called with the write mutex
	err := sqlitex.Execute(conn, deleteWorkflowQuery, &sqlitex.ExecOptions{Args: []any{string(wf.UID)}})
	if err != nil {
		return err
	}
	// if workflow is archived, we don't need to store it in the sqlite store, we get it from the archive store instead
	if wf.GetLabels()[common.LabelKeyWorkflowArchivingStatus] == "Archived" {
		return nil
	}
	err = sqlitex.Execute(conn, insertWorkflowQuery,
		&sqlitex.ExecOptions{
			Args: []any{
				string(wf.UID),
				s.instanceService.InstanceID(),
				wf.Name,
				workflowTitle(wf),
				wf.Namespace,
				wf.Status.Phase,
				wf.CreationTimestamp.Time.UTC().Format(time.RFC3339Nano),
				wf.Status.StartedAt.Time.UTC().Format(time.RFC3339Nano),
				wf.Status.FinishedAt.Time.UTC().Format(time.RFC3339Nano),
				raw,
				wf.ResourceVersion,
			},
		},
	)
	if err != nil {
		return err
	}
	stmt, err := conn.Prepare(insertWorkflowLabelQuery)
	if err != nil {
		return err
	}
	for key, value := range wf.GetLabels() {
		if err = stmt.Reset(); err != nil {
			return err
		}
		stmt.BindText(1, string(wf.UID))
		stmt.BindText(2, key)
		stmt.BindText(3, value)
		if _, err = stmt.Step(); err != nil {
			return err
		}
	}
	return nil
}

// workflowTitle returns the workflow's title annotation, which is stored in the title column.
func workflowTitle(wf *wfv1.Workflow) string {
	return wf.GetAnnotations()[annotationKeyTitle]
}
