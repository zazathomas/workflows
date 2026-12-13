package workflow

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wffake "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	kt "k8s.io/client-go/testing"
)

func TestPostgresAlertOutbox(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := logging.TestContext(t.Context())
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, alertSchema)
	require.NoError(t, err)
	ns := fmt.Sprintf("test-%d", time.Now().UnixNano())
	scope := ns + "/"
	defer db.ExecContext(ctx, "DELETE FROM argo_job_alerts WHERE scope=$1", scope)
	var count int
	seen := map[string]bool{}
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 || body["namespace"] != ns || body["id"] != r.Header.Get("Idempotency-Key") || body["uid"] != "uid-request" {
			t.Error("unexpected alert payload")
		}
		count++
		seen[body["kind"]] = true
		if body["kind"] == "failure" {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	n := notifier{db: db, scope: scope, endpoint: endpoint.URL, client: endpoint.Client(), instance: instanceid.NewService(""), nodes: hydrator.New(nil)}
	wf := approvalFixture()
	wf.Namespace = ns
	wf.Status.Message = "secret marker and device code"
	wf.Status.Synchronization = &wfv1.SynchronizationStatus{Mutex: &wfv1.MutexStatus{Waiting: []wfv1.MutexHolding{{}}}}
	for range 2 {
		require.NoError(t, n.enqueue(ctx, wf))
	}
	client := wffake.NewClientset(wf.DeepCopy())
	restarted := notifier{db: db, scope: scope, endpoint: endpoint.URL, client: endpoint.Client(), workflows: client.ArgoprojV1alpha1().Workflows(ns), instance: n.instance, nodes: n.nodes}
	for range 2 {
		sent, err := restarted.deliver(ctx)
		require.NoError(t, err)
		require.True(t, sent)
	}
	wf.Status.Phase = wfv1.WorkflowFailed
	require.NoError(t, n.enqueue(ctx, wf))
	for range 5 {
		_, err = db.ExecContext(ctx, "UPDATE argo_job_alerts SET due=now() WHERE scope=$1", scope)
		require.NoError(t, err)
		ok, _ := restarted.deliver(ctx)
		require.True(t, ok)
	}
	ok, err := restarted.deliver(ctx)
	require.NoError(t, err)
	require.False(t, ok)
	require.Len(t, seen, 3)
	require.Equal(t, 7, count)
	var attempts int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT attempts FROM argo_job_alerts WHERE scope=$1 and state='failed'", scope).Scan(&attempts))
	require.Equal(t, 5, attempts)
	// Same UID, another execution. A relist must not duplicate its failure.
	wf.Status.StartedAt = metav1.Now()
	for range 2 {
		require.NoError(t, n.enqueue(ctx, wf))
	}
	var episodes int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM argo_job_alerts WHERE scope=$1 AND kind='failure'", scope).Scan(&episodes))
	require.Equal(t, 2, episodes)
}

func TestPostgresActionReconciliation(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := logging.TestContext(t.Context())
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, alertSchema)
	require.NoError(t, err)
	wf := approvalFixture()
	wf.Namespace = fmt.Sprintf("review-%d", time.Now().UnixNano())
	wf.Status.Synchronization = &wfv1.SynchronizationStatus{Mutex: &wfv1.MutexStatus{Waiting: []wfv1.MutexHolding{{}}}}
	client := wffake.NewClientset()
	stream := watch.NewRaceFreeFake()
	stream.Delete(wf)
	stream.Stop()
	client.PrependWatchReactor("workflows", func(kt.Action) (bool, watch.Interface, error) { return true, stream, nil })
	n := notifier{db: db, scope: wf.Namespace + "/", workflows: client.ArgoprojV1alpha1().Workflows(wf.Namespace), instance: instanceid.NewService(""), nodes: hydrator.New(nil)}
	defer db.ExecContext(ctx, "DELETE FROM argo_job_alerts WHERE scope=$1", n.scope)
	require.NoError(t, n.observe(ctx, n.workflows))
	count := func(state string) int {
		var c int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM argo_job_alerts WHERE scope=$1 AND state=$2", n.scope, state).Scan(&c))
		return c
	}
	require.Zero(t, count("pending"))
	require.NoError(t, n.enqueue(ctx, wf))
	require.Equal(t, 2, count("pending"))
	resolved := wf.DeepCopy()
	resolved.Status.Synchronization = nil
	resolved.Status.Nodes = nil
	_, err = n.workflows.Create(ctx, resolved, metav1.CreateOptions{})
	require.NoError(t, err)
	for range 2 {
		_, err = n.deliver(ctx)
		require.NoError(t, err)
	}
	require.Equal(t, 2, count("cancelled"))
	for range 2 {
		require.NoError(t, n.enqueue(ctx, wf))
	}
	require.Equal(t, 1, count("pending"), "a new wait is a new episode; repeated observation is not")
	require.NoError(t, n.cancelActions(ctx, wf))
	require.Zero(t, count("pending"))
}
