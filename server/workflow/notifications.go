package workflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	wfclient "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/typed/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/server/runnerfleet"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
)

// Only the configured namespace and opaque identifiers leave the cluster. In
// particular, no message, workflow name, node name, log or label is forwarded.
type alert struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	UID       string `json:"uid"`
	Kind      string `json:"kind"`
}

type notifier struct {
	db              *sql.DB
	scope, endpoint string
	client          *http.Client
	instance        instanceid.Service
	nodes           hydrator.Interface
	workflows       wfclient.WorkflowInterface
	pools           []runnerfleet.BrokerEndpoint
}

const alertSchema = `CREATE TABLE IF NOT EXISTS argo_job_alerts(
 scope text NOT NULL, id text NOT NULL, namespace text NOT NULL, uid text NOT NULL, kind text NOT NULL,
 state text NOT NULL DEFAULT 'pending', attempts int NOT NULL DEFAULT 0,
 due timestamptz NOT NULL DEFAULT now(), created timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(scope,id));
 ALTER TABLE argo_job_alerts ADD COLUMN IF NOT EXISTS workflow_name text NOT NULL DEFAULT '';
 ALTER TABLE argo_job_alerts ADD COLUMN IF NOT EXISTS source text NOT NULL DEFAULT '';
 ALTER TABLE argo_job_alerts ADD COLUMN IF NOT EXISTS open_wait boolean NOT NULL DEFAULT false;
 CREATE UNIQUE INDEX IF NOT EXISTS argo_job_open_wait ON argo_job_alerts(scope,uid,source) WHERE open_wait;
 CREATE INDEX IF NOT EXISTS argo_job_active_actions ON argo_job_alerts(scope,uid) WHERE kind<>'failure' AND (state='pending' OR open_wait);
 CREATE INDEX IF NOT EXISTS argo_job_alerts_due ON argo_job_alerts(scope,due) WHERE state='pending';`

// RunNotifications is independent of the HTTP request path. If delivery is down,
// observation can continue, and an unavailable cluster does not strand the outbox.
func RunNotifications(ctx context.Context, ns, endpoint, dsn string, workflows wfclient.WorkflowInterface, instance instanceid.Service, nodes hydrator.Interface, pools []runnerfleet.BrokerEndpoint) {
	log := logging.RequireLoggerFromContext(ctx)
	u, err := url.Parse(endpoint)
	if ns == "" || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || dsn == "" {
		log.Error(ctx, "Job notifications need a managed namespace, HTTPS webhook and PostgreSQL database")
		return
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Error(ctx, "Job notification database configuration failed")
		return
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(4)
	n := &notifier{db: db, workflows: workflows, pools: pools, scope: ns + "/" + instance.InstanceID(), endpoint: endpoint, instance: instance, nodes: nodes, client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	for ctx.Err() == nil {
		if _, err = db.ExecContext(ctx, alertSchema); err == nil {
			break
		}
		log.Error(ctx, "Job notification storage unavailable")
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
	go n.monitor(ctx)
	for _, pool := range pools {
		if pool.Namespace == ns {
			go n.observePool(ctx, workflows, pool)
		}
	}
	go func() {
		for ctx.Err() == nil {
			if n.observe(ctx, workflows) != nil && ctx.Err() == nil {
				log.Warn(ctx, "Job notification observation interrupted; relisting")
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	for ctx.Err() == nil {
		sent, err := n.deliver(ctx)
		if err != nil {
			log.Warn(ctx, "Job alert delivery failed; check argo_job_alerts")
		}
		if !sent || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func (n *notifier) observePool(ctx context.Context, client wfclient.WorkflowInterface, pool runnerfleet.BrokerEndpoint) {
	for ctx.Err() == nil {
		poll, cancel := context.WithTimeout(ctx, 20*time.Second)
		runs, err := pool.BlockedRuns(poll)
		if err != nil {
			logging.RequireLoggerFromContext(ctx).Warn(ctx, "Cannot check runner queue for notifications")
		}
		if err == nil {
			waiting := make([]string, 0, len(runs))
			for _, uid := range runs {
				waiting = append(waiting, uid)
			}
			if _, err := n.db.ExecContext(poll, endWaitSQL+" AND NOT (uid = ANY($3))", n.scope, pool.Pool, pq.Array(waiting)); err != nil {
				logging.RequireLoggerFromContext(ctx).Warn(ctx, "Cannot reconcile runner queue alerts")
			}
		}
		for name, uid := range runs {
			if len(validation.IsDNS1123Subdomain(name)) != 0 {
				continue
			}
			wf, err := client.Get(poll, name, metav1.GetOptions{})
			if err != nil || string(wf.UID) != uid || n.instance.Validate(wf) != nil || (wf.Status.Phase != wfv1.WorkflowRunning && wf.Status.Phase != wfv1.WorkflowPending) {
				continue
			}
			if err = n.emit(poll, wf, "queue-blocked", pool.Pool); err != nil {
				logging.RequireLoggerFromContext(ctx).Warn(ctx, "Cannot store runner queue alert")
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func (n *notifier) observe(ctx context.Context, client wfclient.WorkflowInterface) error {
	opts := metav1.ListOptions{Limit: 100}
	n.instance.With(&opts)
	for {
		page, err := client.List(ctx, opts)
		if err != nil {
			return err
		}
		for i := range page.Items {
			if err = n.enqueue(ctx, &page.Items[i]); err != nil {
				return err
			}
		}
		if page.Continue == "" {
			opts.ResourceVersion = page.ResourceVersion
			opts.Continue = ""
			opts.Limit = 0
			break
		}
		opts.Continue = page.Continue
	}
	stream, err := client.Watch(ctx, opts)
	if err != nil {
		return err
	}
	defer stream.Stop()
	for event := range stream.ResultChan() {
		if event.Type == watch.Error {
			return errors.New("workflow watch interrupted")
		}
		wf, ok := event.Object.(*wfv1.Workflow)
		if !ok {
			continue
		}
		switch event.Type {
		case watch.Added, watch.Modified:
			err = n.enqueue(ctx, wf)
		case watch.Deleted:
			err = n.cancelActions(ctx, wf)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

const endWaitSQL = `UPDATE argo_job_alerts SET open_wait=false,
 state=CASE WHEN state='pending' THEN 'cancelled' ELSE state END WHERE scope=$1 AND source=$2 AND open_wait`

func (n *notifier) cancelActions(ctx context.Context, wf *wfv1.Workflow) error {
	_, err := n.db.ExecContext(ctx, `UPDATE argo_job_alerts SET open_wait=false,
 state=CASE WHEN state='pending' THEN 'cancelled' ELSE state END
 WHERE scope=$1 AND uid=$2 AND kind<>'failure' AND (open_wait OR state='pending')`, n.scope, string(wf.UID))
	return err
}

func alertID(wf *wfv1.Workflow, kind, key string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(wf.UID)+"\x00"+kind+"\x00"+key)))
}

func (n *notifier) emit(ctx context.Context, wf *wfv1.Workflow, kind, key string) error {
	if wf.UID == "" || n.instance.Validate(wf) != nil || n.scope != wf.Namespace+"/"+n.instance.InstanceID() {
		return nil
	}
	source := ""
	if kind == "queue-blocked" {
		// A partial unique index keeps a single episode open across polls and replicas.
		// Only a new observation after resolution gets a new identity.
		source = key
		key += "\x00" + rand.Text()
	}
	id := alertID(wf, kind, key)
	_, err := n.db.ExecContext(ctx, `INSERT INTO argo_job_alerts(scope,id,namespace,uid,kind,workflow_name,source,open_wait)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, n.scope, id, wf.Namespace, string(wf.UID), kind, wf.Name, source, kind == "queue-blocked")
	return err
}

func (n *notifier) enqueue(ctx context.Context, wf *wfv1.Workflow) error {
	if wf.DeletionTimestamp != nil {
		return n.cancelActions(ctx, wf)
	}
	emit := func(kind, key string) error { return n.emit(ctx, wf, kind, key) }
	if wf.Status.Phase == wfv1.WorkflowFailed || wf.Status.Phase == wfv1.WorkflowError {
		if err := n.cancelActions(ctx, wf); err != nil {
			return err
		}
		return emit("failure", wf.Status.StartedAt.UTC().Format(time.RFC3339Nano))
	}
	if wf.Status.Phase != wfv1.WorkflowPending && wf.Status.Phase != wfv1.WorkflowRunning {
		return n.cancelActions(ctx, wf)
	}
	if state := waitState(wf); state == "Waiting for semaphore" || state == "Waiting for mutex" {
		if err := emit("queue-blocked", ""); err != nil {
			return err
		}
	} else if _, err := n.db.ExecContext(ctx, endWaitSQL+" AND uid=$3", n.scope, "", string(wf.UID)); err != nil {
		return err
	}
	if wf.Labels[approvalLabel] != "true" {
		return nil
	}
	if err := n.nodes.Hydrate(ctx, wf); err != nil {
		logging.RequireLoggerFromContext(ctx).Warn(ctx, "Skipping unreadable approval status during notification scan")
		return nil
	}
	for id := range wf.Status.Nodes {
		if a, ok := pendingApproval(wf, id); ok && time.Now().Before(a.Expires) {
			if err := emit("approval-pending", id+"\x00"+a.Expires.Format(time.RFC3339Nano)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Look up the original UID before every actionable send, including after a restart.
// Historical failures remain deliverable after recovery or deletion.
func (n *notifier) stillActive(parent context.Context, a alert, name, source string) (bool, error) {
	if a.Kind == "failure" {
		return true, nil
	}
	if name == "" || n.workflows == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	wf, err := n.workflows.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if string(wf.UID) != a.UID || wf.DeletionTimestamp != nil || wf.Spec.Shutdown != "" || n.instance.Validate(wf) != nil || (wf.Status.Phase != wfv1.WorkflowPending && wf.Status.Phase != wfv1.WorkflowRunning) {
		return false, nil
	}
	if a.Kind == "queue-blocked" {
		if source == "" {
			state := waitState(wf)
			return state == "Waiting for semaphore" || state == "Waiting for mutex", nil
		}
		for _, pool := range n.pools {
			if pool.Namespace == a.Namespace && pool.Pool == source {
				runs, err := pool.BlockedRuns(ctx)
				return runs[name] == a.UID, err
			}
		}
		return false, nil
	}
	if err := n.nodes.Hydrate(ctx, wf); err != nil {
		return false, err
	}
	for id := range wf.Status.Nodes {
		if p, ok := pendingApproval(wf, id); ok && time.Now().Before(p.Expires) && alertID(wf, a.Kind, id+"\x00"+p.Expires.Format(time.RFC3339Nano)) == a.ID {
			return true, nil
		}
	}
	return false, nil
}

var (
	alertDeliveries = promauto.NewCounterVec(prometheus.CounterOpts{Name: "argo_fork_job_alert_transitions_total", Help: "Outbox delivery transitions by resulting state."}, []string{"state"})
	alertRows       = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "argo_fork_job_alerts", Help: "Current pending and failed alerts in the configured outbox."}, []string{"state"})
	oldestAlert     = promauto.NewGauge(prometheus.GaugeOpts{Name: "argo_fork_job_alert_oldest_pending_seconds", Help: "Age of the oldest pending alert."})
)

func (n *notifier) monitor(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		var pending, failed, age float64
		err := n.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE state='pending'),count(*) FILTER(WHERE state='failed'),
 coalesce(extract(epoch FROM now()-min(created) FILTER(WHERE state='pending')),0)
 FROM argo_job_alerts WHERE scope=$1 AND state IN ('pending','failed')`, n.scope).Scan(&pending, &failed, &age)
		if err == nil {
			alertRows.WithLabelValues("pending").Set(pending)
			alertRows.WithLabelValues("failed").Set(failed)
			oldestAlert.Set(age)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Lease with a single autocommit statement. No DB lock spans the HTTP request.
// A crash after acceptance but before acknowledgement reuses the idempotency key.
func (n *notifier) deliver(ctx context.Context) (bool, error) {
	var a alert
	var name, source string
	var attempt int
	err := n.db.QueryRowContext(ctx, `UPDATE argo_job_alerts SET attempts=attempts+1,due=now()+interval '30 seconds'
 WHERE scope=$1 AND id=(SELECT id FROM argo_job_alerts WHERE scope=$1 AND state='pending' AND due<=now() ORDER BY due,id LIMIT 1 FOR UPDATE SKIP LOCKED)
 RETURNING id,namespace,uid,kind,attempts,workflow_name,source`, n.scope).Scan(&a.ID, &a.Namespace, &a.UID, &a.Kind, &attempt, &name, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state := "failed"
	active, checkErr := n.stillActive(ctx, a, name, source)
	if checkErr != nil {
		// A dependency outage is not a webhook attempt. Keep the lease delay.
		_, err = n.db.ExecContext(ctx, "UPDATE argo_job_alerts SET attempts=attempts-1 WHERE scope=$1 AND id=$2 AND attempts=$3 AND state='pending'", n.scope, a.ID, attempt)
		return true, errors.Join(checkErr, err)
	}
	if !active {
		state = "cancelled"
	} else if attempt <= 5 {
		body, _ := json.Marshal(a)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.endpoint, bytes.NewReader(body))
		if err != nil {
			return true, err
		}
		req.Header.Set("Idempotency-Key", a.ID)
		req.Header.Set("Content-Type", "application/json")
		res, err := n.client.Do(req)
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode >= 200 && res.StatusCode < 300 {
				state = "sent"
			}
		}
		if state != "sent" && attempt < 5 {
			state = "pending"
		}
	}
	_, err = n.db.ExecContext(ctx, `UPDATE argo_job_alerts SET state=$4,open_wait=open_wait AND $4<>'cancelled',due=now()+make_interval(secs=>$5) WHERE scope=$1 AND id=$2 AND attempts=$3 AND state='pending'`, n.scope, a.ID, attempt, state, 5<<min(attempt, 5))
	if err == nil {
		alertDeliveries.WithLabelValues(state).Inc()
	}
	if err == nil && (state == "pending" || state == "failed") {
		err = errors.New("delivery not acknowledged")
	}
	return true, err
}
