package store

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	"github.com/argoproj/argo-workflows/v4/hack/phase1-baseline/harness"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

const baselineInstanceID = "baseline-instanceid"

// baselineStore is a store holding one fixture, with the workflows each scope
// lists, newest first: the fixture's first namespace and the whole cluster.
type baselineStore struct {
	*SQLiteStore
	fixture *harness.Fixture
	scopes  map[string][]*wfv1.Workflow
	// conn is the one pooled connection the test reads the store with.
	conn *sqlite.Conn
}

func newBaselineStore(t *testing.T, fixture *harness.Fixture) *baselineStore {
	t.Helper()
	store, err := NewSQLiteStore(instanceid.NewService(baselineInstanceID))
	require.NoError(t, err)
	require.NoError(t, store.Replace(fixture.Objects(), "opaque-baseline-1"))
	namespace := fixture.Namespaces[0]
	b := &baselineStore{SQLiteStore: store, fixture: fixture, scopes: map[string][]*wfv1.Workflow{namespace: {}, "": {}}}
	for _, wf := range fixture.Workflows {
		b.scopes[""] = append(b.scopes[""], wf)
		if wf.Namespace == namespace {
			b.scopes[namespace] = append(b.scopes[namespace], wf)
		}
	}
	return b
}

// TestPhase1Baseline measures the store alone: the reads a list request makes,
// the read a new watch subscriber makes, the lookup the watch hub makes before
// a write and the relist the reflector makes. It skips unless the baseline run
// script sets PHASE1_BASELINE_OUT; see docs/phase1-baseline.md.
func TestPhase1Baseline(t *testing.T) {
	out := os.Getenv(harness.EnvOut)
	if out == "" {
		t.Skip("set PHASE1_BASELINE_OUT to a directory to measure the store; hack/phase1-baseline/run.sh does")
	}
	s := harness.NewSession(harness.Store)
	ctx := logging.TestContext(t.Context())
	for _, size := range s.Sizes() {
		fixture := harness.Generate(harness.FixtureSpec{
			Workflows: size, ActiveRatio: 0.2, Namespaces: 5, Jobs: 4, OffloadRatio: 0.2, OffloadNodes: 16, InlineNodes: 8, InstanceID: baselineInstanceID,
		}, s.Seed())
		started := time.Now()
		b := newBaselineStore(t, fixture)
		t.Cleanup(func() { _ = b.Close() })
		b.measure(t, s, ctx, time.Since(started).Seconds())
		t.Logf("measured the store on %d workflows", size)
	}
	require.NoError(t, s.Finish(out))
}

func (b *baselineStore) measure(t *testing.T, s *harness.Session, ctx context.Context, loadSeconds float64) {
	t.Helper()
	ops, reps := s.Scale(5, 3), s.Repetitions(3)
	dimension := strconv.Itoa(len(b.fixture.Workflows))
	for _, scope := range []struct{ name, namespace string }{{"namespace", b.fixture.Namespaces[0]}, {"cluster", ""}} {
		expected := b.scopes[scope.namespace]
		dimensions := map[string]string{"workflows": dimension, "scope": scope.name}
		pageSize := max(10, min(100, len(expected)/10))
		for _, page := range []string{"first", "deep"} {
			options := metav1.ListOptions{Limit: int64(pageSize)}
			if page == "deep" {
				options.Continue = strconv.Itoa(len(expected) - pageSize)
			}
			offset, _ := strconv.Atoi(options.Continue)
			w := b.begin(t, s, "store_list_page", "counts the matches and reads one page, as a list request served through the watch hub does",
				map[string]string{"workflows": dimension, "scope": scope.name, "page": page, "page_size": strconv.Itoa(pageSize)}, reps, loadSeconds)
			err := b.read(w, ops, func() (int, error) {
				count, err := b.CountWorkflows(ctx, scope.namespace, "", "", "", options)
				if err != nil {
					return 0, err
				}
				list, err := b.ListWorkflows(ctx, scope.namespace, "", "", "", options)
				if err != nil {
					return 0, err
				}
				first, last := expected[offset], expected[offset+pageSize-1]
				switch {
				case count != int64(len(expected)):
					return len(list.Items), fmt.Errorf("counted %d workflows, want %d", count, len(expected))
				case len(list.Items) != pageSize:
					return len(list.Items), fmt.Errorf("read %d workflows, want a page of %d", len(list.Items), pageSize)
				case list.Items[0].UID != first.UID || list.Items[pageSize-1].UID != last.UID:
					return len(list.Items), fmt.Errorf("the %s page holds %s to %s, want %s to %s", page, list.Items[0].Name, list.Items[pageSize-1].Name, first.Name, last.Name)
				}
				return len(list.Items), nil
			})
			w.Check("page_holds_the_newest_matches_in_order", err == nil, "%v", err)
			require.NoError(t, err)
			b.planFact(t, w, scope.namespace, pageSize)

			var after *RunViewPosition
			if offset > 0 {
				prev := expected[offset-1]
				after = &RunViewPosition{StartedAt: prev.Status.StartedAt, UID: prev.UID}
			}
			cursor := b.begin(t, s, "store_cursor", "reads run-view summaries directly from the first or a deep keyset position",
				map[string]string{"workflows": dimension, "scope": scope.name, "page": page, "page_size": strconv.Itoa(pageSize)}, reps, loadSeconds)
			err = b.read(cursor, ops, func() (int, error) {
				result, err := b.ListRunViewPage(ctx, scope.namespace, after, pageSize)
				if err != nil {
					return 0, err
				}
				if len(result.Items) != pageSize || result.HasMore != (offset+pageSize < len(expected)) {
					return 0, fmt.Errorf("incorrect cursor page size or continuation")
				}
				for i := range result.Items {
					if result.Items[i].UID != expected[offset+i].UID {
						return 0, fmt.Errorf("unexpected cursor row %d", i)
					}
				}
				return len(result.Items), nil
			})
			cursor.Check("cursor_returns_expected_rows", err == nil, "%v", err)
			require.NoError(t, err)
		}

		w := b.begin(t, s, "store_list_all", "reads every match, as a watch from the present does for each new subscriber", dimensions, reps, loadSeconds)
		err := b.read(w, ops, func() (int, error) {
			list, err := b.ListWorkflows(ctx, scope.namespace, "", "", "", metav1.ListOptions{})
			if err != nil {
				return 0, err
			}
			if len(list.Items) != len(expected) || list.Items[0].UID != expected[0].UID {
				return len(list.Items), fmt.Errorf("read %d workflows starting at %s, want %d starting at %s", len(list.Items), list.Items[0].Name, len(expected), expected[0].Name)
			}
			return len(list.Items), nil
		})
		w.Check("every_match_is_read_newest_first", err == nil, "%v", err)
		require.NoError(t, err)

		w = b.begin(t, s, "store_count", "counts the matches of a list request", dimensions, reps, loadSeconds)
		err = b.read(w, ops, func() (int, error) {
			count, err := b.CountWorkflows(ctx, scope.namespace, "", "", "", metav1.ListOptions{Limit: int64(pageSize)})
			if err != nil {
				return 0, err
			}
			if count != int64(len(expected)) {
				return int(count), fmt.Errorf("counted %d workflows, want %d", count, len(expected))
			}
			return int(count), nil
		})
		w.Check("count_matches_the_fixture", err == nil, "%v", err)
		require.NoError(t, err)
	}

	var next atomic.Int64
	w := b.begin(t, s, "store_by_uid", "reads one workflow by UID, as the watch hub does before every write it has subscribers for",
		map[string]string{"workflows": dimension}, reps, loadSeconds)
	err := b.read(w, ops, func() (int, error) {
		wanted := b.fixture.Workflows[next.Add(1)%int64(len(b.fixture.Workflows))]
		found, err := b.WorkflowsByUID(ctx, []k8stypes.UID{wanted.UID})
		if err != nil {
			return 0, err
		}
		if len(found) != 1 || found[0].Name != wanted.Name {
			return len(found), fmt.Errorf("read %d workflows for %s, want %s", len(found), wanted.UID, wanted.Name)
		}
		return len(found), nil
	})
	w.Check("the_workflow_of_the_uid_is_read", err == nil, "%v", err)
	require.NoError(t, err)

	w = b.begin(t, s, "store_replace", "installs every workflow again, as the reflector does when it relists or resyncs",
		map[string]string{"workflows": dimension}, reps, loadSeconds)
	err = w.Run(harness.Run{Operations: s.Scale(3, 2), Op: func(_, i int) error {
		return b.Replace(b.fixture.Objects(), fmt.Sprintf("opaque-baseline-%d", i+2))
	}})
	var stored int64
	require.NoError(t, sqlitex.Execute(b.connection(t), `select count(*) from argo_workflows`, &sqlitex.ExecOptions{ResultFunc: func(stmt *sqlite.Stmt) error {
		stored = stmt.ColumnInt64(0)
		return nil
	}}))
	w.Check("replace_keeps_every_workflow", err == nil && stored == int64(len(b.fixture.Workflows)), "%d workflows stored, want %d (%v)", stored, len(b.fixture.Workflows), err)
	require.NoError(t, err)
	require.Equal(t, int64(len(b.fixture.Workflows)), stored)
}

// begin adds a workload on this store's fixture and records what the fixture
// holds.
func (b *baselineStore) begin(t *testing.T, s *harness.Session, name, description string, dimensions map[string]string, reps int, loadSeconds float64) *harness.Workload {
	t.Helper()
	w := s.Workload(name, description, harness.TrafficInProcess, dimensions)
	w.Repetitions = reps
	w.SetupDone(b.fixture.Digest(), loadSeconds)
	w.Setup.Facts = append(w.Setup.Facts, b.fixture.Facts()...)
	all, namespace := b.storedBytes(t)
	w.Fact("sqlite_stored_json_bytes_all", strconv.FormatInt(all, 10), "bytes")
	w.Fact("sqlite_stored_json_bytes_first_namespace", strconv.FormatInt(namespace, 10), "bytes")
	return w
}

// read runs a read workload: ops reads per repetition, counting the rows each
// returned. read returns the rows it returned and why it fell short.
func (b *baselineStore) read(w *harness.Workload, ops int, read func() (int, error)) error {
	var rows atomic.Int64
	return w.Run(harness.Run{Operations: ops, Warmup: 1, Probes: []harness.Probe{{
		Name: "rows_returned", Unit: "count/op", Gate: true,
		Collection: "workflows the query returned, counted from the returned list",
		Read:       func() float64 { return float64(rows.Load()) },
	}}, Op: func(_, _ int) error {
		n, err := read()
		if n > 0 {
			rows.Add(int64(n))
		}
		return err
	}})
}

// storedBytes returns the JSON bytes the store holds, in every namespace and
// in the fixture's first one.
func (b *baselineStore) storedBytes(t *testing.T) (all, namespace int64) {
	t.Helper()
	conn := b.connection(t)
	for i, query := range []string{
		`select coalesce(sum(length(workflow)), 0) from argo_workflows`,
		`select coalesce(sum(length(workflow)), 0) from argo_workflows where namespace = ?`,
	} {
		var args []any
		if i == 1 {
			args = append(args, b.fixture.Namespaces[0])
		}
		var total int64
		require.NoError(t, sqlitex.Execute(conn, query, &sqlitex.ExecOptions{Args: args, ResultFunc: func(stmt *sqlite.Stmt) error {
			total = int64(stmt.ColumnInt(0))
			return nil
		}}))
		if i == 0 {
			all = total
		} else {
			namespace = total
		}
	}
	return all, namespace
}

// planFact records how SQLite plans the first page of a scope. The store has
// no statement counter, so the plan is the record of what a page costs.
func (b *baselineStore) planFact(t *testing.T, w *harness.Workload, namespace string, pageSize int) {
	t.Helper()
	query := `explain query plan select workflow, uid, name, namespace from argo_workflows where instanceid = ?`
	args := []any{baselineInstanceID}
	if namespace != "" {
		query += ` and namespace = ?`
		args = append(args, namespace)
	}
	query += ` order by startedat desc, uid desc limit ? offset ?`
	args = append(args, pageSize, 0)
	var plan []string
	require.NoError(t, sqlitex.Execute(b.connection(t), query, &sqlitex.ExecOptions{Args: args, ResultFunc: func(stmt *sqlite.Stmt) error {
		plan = append(plan, stmt.ColumnText(3))
		return nil
	}}))
	w.Fact("first_page_query_plan", strings.Join(plan, "; "), "EXPLAIN QUERY PLAN")
}

// connection borrows one pooled connection for the store's lifetime: the pool
// holds eight, and a borrowed one is returned only when the test ends.
func (b *baselineStore) connection(t *testing.T) *sqlite.Conn {
	t.Helper()
	if b.conn == nil {
		conn, err := b.pool.Take(context.Background())
		require.NoError(t, err)
		t.Cleanup(func() { b.pool.Put(conn) })
		b.conn = conn
	}
	return b.conn
}
