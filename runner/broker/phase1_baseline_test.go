package broker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/hack/phase1-baseline/harness"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// baselineDB counts what the broker sends to PostgreSQL and gets back: the
// statements, the bytes of their parameters and results, and the time spent in
// the statements that take the pool lock. It is test-only instrumentation: the
// broker receives an ordinary *sql.DB and never sees it. The counters are
// cumulative; a probe reads them before and after each repetition.
type baselineDB struct {
	mu             sync.Mutex
	statements     int64
	locks          int64
	lockNanos      int64
	sent, received int64
}

func (d *baselineDB) statementCount() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return float64(d.statements)
}

func (d *baselineDB) lockCount() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return float64(d.locks)
}

func (d *baselineDB) lockMillis() float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return float64(d.lockNanos) / 1e6
}

func (d *baselineDB) bytes(sent bool) float64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if sent {
		return float64(d.sent)
	}
	return float64(d.received)
}

// ran records a statement database/sql ran, with what its parameters weighed
// and how long it took.
func (d *baselineDB) ran(query string, sent int64, spent time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.statements++
	d.sent += sent
	if strings.HasPrefix(strings.TrimSpace(query), "SELECT pg_advisory_xact_lock") {
		d.locks++
		d.lockNanos += int64(spent)
	}
}

func (d *baselineDB) result(bytes int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.received += bytes
}

// baselineBytes weighs statement parameters: strings and bytes by their
// length, every other value as 8 bytes.
func baselineBytes(values []driver.NamedValue) int64 {
	var total int64
	for _, v := range values {
		switch value := v.Value.(type) {
		case []byte:
			total += int64(len(value))
		case string:
			total += int64(len(value))
		case nil:
		default:
			total += 8
		}
	}
	return total
}

// baselineResultBytes weighs a result row the same way.
func baselineResultBytes(values []driver.Value) int64 {
	var total int64
	for _, v := range values {
		switch value := v.(type) {
		case []byte:
			total += int64(len(value))
		case string:
			total += int64(len(value))
		case nil:
		default:
			total += 8
		}
	}
	return total
}

// baselineConnector hands out counting connections around the pq driver's.
type baselineConnector struct {
	*pq.Connector
	db *baselineDB
}

func (c *baselineConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &baselineConn{Conn: conn, db: c.db}, nil
}

// baselineConn counts every statement database/sql runs on the connection.
type baselineConn struct {
	driver.Conn
	db *baselineDB
}

func (c *baselineConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	start, sent := time.Now(), baselineBytes(args)
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	c.db.ran(query, sent, time.Since(start))
	if err != nil {
		return nil, err
	}
	return &baselineRows{Rows: rows, db: c.db}, nil
}

func (c *baselineConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	start, sent := time.Now(), baselineBytes(args)
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	c.db.ran(query, sent, time.Since(start))
	return result, err
}

func (c *baselineConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	return c.begun(tx, err)
}

func (c *baselineConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.(driver.Conn).Begin()
	return c.begun(tx, err)
}

// begun counts the BEGIN the driver sent and wraps the transaction so that
// the statement that ends it counts too.
func (c *baselineConn) begun(tx driver.Tx, err error) (driver.Tx, error) {
	if err != nil {
		return nil, err
	}
	c.db.ran("BEGIN", 0, 0)
	return &baselineTx{Tx: tx, db: c.db}, nil
}

func (c *baselineConn) CheckNamedValue(value *driver.NamedValue) error {
	return c.Conn.(driver.NamedValueChecker).CheckNamedValue(value)
}

// baselineTx counts the statement that ends the transaction.
type baselineTx struct {
	driver.Tx
	db *baselineDB
}

func (t *baselineTx) Commit() error   { t.db.ran("COMMIT", 0, 0); return t.Tx.Commit() }
func (t *baselineTx) Rollback() error { t.db.ran("ROLLBACK", 0, 0); return t.Tx.Rollback() }

// baselineRows weighs the rows a statement returns.
type baselineRows struct {
	driver.Rows
	db *baselineDB
}

func (r *baselineRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err == nil {
		r.db.result(baselineResultBytes(dest))
	}
	return err
}

// openBaselineDB opens the disposable database through the counting connector
// for the broker, and a second plain handle for the fixture and the monitors,
// whose statements are not the broker's and must not be counted.
func openBaselineDB(t *testing.T, dsn string) (*sql.DB, *sql.DB, *baselineDB) {
	t.Helper()
	connector, err := pq.NewConnector(dsn)
	require.NoError(t, err)
	counted := &baselineDB{}
	counting := sql.OpenDB(&baselineConnector{Connector: connector, db: counted})
	plain, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = counting.Close(); _ = plain.Close() })
	return counting, plain, counted
}

// baselineDatabase records the database and the settings that change how it behaves.
func baselineDatabase(t *testing.T, raw *sql.DB) *harness.Database {
	t.Helper()
	var version string
	require.NoError(t, raw.QueryRow(`SELECT version()`).Scan(&version))
	settings := map[string]string{}
	for _, name := range []string{"shared_buffers", "fsync", "synchronous_commit", "max_connections"} {
		var value string
		require.NoError(t, raw.QueryRow("SHOW "+name).Scan(&value))
		settings[name] = value
	}
	memory, _ := strconv.ParseInt(os.Getenv(harness.EnvDBMemory), 10, 64)
	return &harness.Database{
		System:      "PostgreSQL",
		Version:     strings.TrimPrefix(strings.Split(version, ",")[0], "PostgreSQL "),
		Image:       os.Getenv(harness.EnvDBImage),
		CPULimit:    os.Getenv(harness.EnvDBCPULimit),
		MemoryBytes: memory,
		Settings:    settings,
	}
}

// baselineFixture is one pool: a share of its jobs leased by other workers,
// half of the rest finished and the others queued, with the workers that claim
// them.
type baselineFixture struct {
	scope, namespace string
	workers          []string
	queued           int
}

// seed inserts the jobs of a pool directly, outside the broker: the fixture is
// built, never measured. A job is older than every job of a higher index, so
// the lowest index is claimed first.
func seed(t *testing.T, raw *sql.DB, size int, activeRatio float64, workers int) *baselineFixture {
	t.Helper()
	namespace := "p1b" + api.RandomHex(6)
	f := &baselineFixture{scope: namespace + "/build", namespace: namespace, workers: make([]string, workers)}
	active := int(float64(size) * activeRatio)
	finished := (size - active) / 2
	f.queued = size - active - finished
	for i := range workers {
		f.workers[i] = "r-" + api.RandomHex(16)
		_, err := raw.Exec(`INSERT INTO runner_broker_workers(id, scope, key, labels) VALUES($1, $2, $3, '{native}')`,
			f.workers[i], f.scope, []byte(api.RandomHex(32)))
		require.NoError(t, err)
	}
	for from := 0; from < size; {
		// One statement inserts 200 rows, so a large fixture is seeded quickly.
		to := min(from+200, size)
		var rows []string
		var args []any
		for i := from; i < to; i++ {
			in := submission{
				Workflow: api.WorkflowRef{UID: fmt.Sprintf("wf-%06d", i), Name: "workflow", Namespace: namespace},
				Node:     "workflow.remote", TimeoutSeconds: 3600,
				Task: api.JobTemplate{Image: testImage}, Capabilities: []string{},
			}
			request, err := json.Marshal(in)
			require.NoError(t, err)
			var attempt int
			worker, token := "", ""
			var lease, result, ended any
			switch {
			case i < active:
				// Leased by another worker, as a running job is.
				attempt, worker, token, lease = 1, "held-"+strconv.Itoa(i), api.RandomHex(32), time.Now().Add(time.Hour)
			case i < active+finished:
				// Finished and retained, as history is.
				attempt, worker, token, result, ended = 1, "done-"+strconv.Itoa(i), api.RandomHex(32), `{"result":{"phase":"Succeeded"}}`, time.Now()
			}
			rows = append(rows, fmt.Sprintf(`($%d,$%d,$%d,$%d,'{}',clock_timestamp()-make_interval(secs=>$%d),
				clock_timestamp()+make_interval(secs=>3600),clock_timestamp()+make_interval(secs=>3600),$%d,$%d,$%d,$%d,$%d,$%d)`,
				len(args)+1, len(args)+2, len(args)+3, len(args)+4, len(args)+5, len(args)+6,
				len(args)+7, len(args)+8, len(args)+9, len(args)+10, len(args)+11))
			args = append(args, api.RandomHex(32), f.scope, string(request), api.BodyHash(request), size-i,
				attempt, worker, token, lease, result, ended)
		}
		_, err := raw.Exec(`INSERT INTO runner_broker_jobs
			(id, scope, request, fingerprint, capabilities, created, deadline, interest, attempt, worker, token, lease, result, finished) VALUES `+strings.Join(rows, ","), args...)
		require.NoError(t, err)
		from = to
	}
	return f
}

// baselineMonitor samples, while a workload runs, how many sessions wait for
// an advisory lock and whether a worker holds more than one live lease.
type baselineMonitor struct {
	stop, done      chan struct{}
	waiters, leases atomic.Int64
	samplingErrors  atomic.Int64
}

func startMonitor(raw *sql.DB, scope string) *baselineMonitor {
	m := &baselineMonitor{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(m.done)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-m.stop:
				return
			case <-tick.C:
				var waiting int
				if raw.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted`).Scan(&waiting) == nil && int64(waiting) > m.waiters.Load() {
					m.waiters.Store(int64(waiting))
				}
				var doubled int
				err := raw.QueryRow(`SELECT count(*) FROM (SELECT worker FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL AND lease>clock_timestamp() AND worker<>'' GROUP BY worker HAVING count(*)>1) d`, scope).Scan(&doubled)
				if err != nil {
					m.samplingErrors.Add(1)
				} else if int64(doubled) > m.leases.Load() {
					m.leases.Store(int64(doubled))
				}
			}
		}
	}()
	return m
}

func (m *baselineMonitor) finish() {
	close(m.stop)
	<-m.done
}

// TestPhase1Baseline measures the broker against a disposable PostgreSQL: how
// long a claim and a submission take, how many statements they run, how often
// and how long a claim waits for the pool lock, and that two replicas and
// several workers never hand out one job twice or one worker two leases. It
// skips unless the baseline run script sets PHASE1_BASELINE_OUT and
// BROKER_TEST_DATABASE_URL; see docs/phase1-baseline.md.
func TestPhase1Baseline(t *testing.T) {
	out := os.Getenv(harness.EnvOut)
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if out == "" || dsn == "" {
		t.Skip("set PHASE1_BASELINE_OUT and BROKER_TEST_DATABASE_URL to measure the broker; hack/phase1-baseline/run.sh does")
	}
	s := harness.NewSession(harness.Broker)
	ctx := t.Context()
	counting, raw, counted := openBaselineDB(t, dsn)
	require.NoError(t, Migrate(ctx, counting))
	s.Report().Environment.Database = baselineDatabase(t, raw)
	for _, size := range s.Sizes() {
		for _, active := range []float64{0, 0.05} {
			for _, workers := range []int{1, 4} {
				measureClaims(t, s, ctx, counting, raw, counted, size, active, workers)
			}
		}
		measureSubmit(t, s, ctx, counting, raw, counted, size)
		t.Logf("measured the broker on %d jobs", size)
	}
	require.NoError(t, s.Finish(out))
}

func measureClaims(t *testing.T, s *harness.Session, ctx context.Context, counting, raw *sql.DB, counted *baselineDB, size int, activeRatio float64, workers int) {
	t.Helper()
	started := time.Now()
	f := seed(t, raw, size, activeRatio, workers)
	// The pool holds the leased jobs and has room for each claiming worker besides.
	held := int(float64(size) * activeRatio)
	reps := s.Repetitions(3)
	// Every claim of every repetition takes a job the fixture queued.
	ops := max(1, min(s.Scale(100, 20), f.queued/reps))
	servers := make([]*Server, 2)
	for i := range servers {
		server, err := NewServer(counting, Config{Namespace: f.namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: held + workers, MaxQueued: size})
		require.NoError(t, err)
		servers[i] = server
	}
	w := s.Workload("broker_claim",
		"claims the oldest queued job and completes it, through two broker replicas that share the pool lock and as many workers claiming at once; a share of the pool's jobs is leased by other workers",
		harness.TrafficDisposablePostgreSQL,
		map[string]string{
			"jobs": strconv.Itoa(size), "active_ratio": strconv.FormatFloat(activeRatio, 'f', -1, 64), "workers": strconv.Itoa(workers),
			"brokers": "2", "pool_concurrency": strconv.Itoa(held + workers),
		})
	w.Repetitions = reps
	w.SetupDone(fmt.Sprintf("jobs=%d active=%g workers=%d", size, activeRatio, workers), time.Since(started).Seconds())
	w.Fact("queued_jobs_at_start", strconv.Itoa(f.queued), "count")
	w.Fact("leased_jobs_at_start", strconv.Itoa(held), "count")
	w.Fact("finished_jobs", strconv.Itoa((size-held)/2), "count")

	var completed, claimed, empties atomic.Int64
	var seen sync.Map
	monitor := startMonitor(raw, f.scope)
	err := w.Run(harness.Run{Operations: ops, Concurrency: workers, Probes: []harness.Probe{
		{
			Name: "sql_statements", Unit: "count/op", Gate: true,
			Collection: "SQL statements the broker ran through database/sql, counted by a driver connector that wraps pq; BEGIN, COMMIT and ROLLBACK each count",
			Read:       counted.statementCount,
		},
		{
			Name: "lock_acquisitions", Unit: "count/op", Gate: true,
			Collection: "statements that take the pool's advisory transaction lock (pg_advisory_xact_lock)",
			Read:       counted.lockCount,
		},
		{
			Name: "advisory_lock_ms", Unit: "ms/op",
			Collection: "time inside the advisory lock statements: the wait for the lock plus one round trip",
			Read:       counted.lockMillis,
		},
		{
			Name: "driver_bytes_sent", Unit: "bytes/op",
			Collection: "bytes of statement parameters handed to the pq driver: strings and bytes by length, other values as 8 bytes",
			Read:       func() float64 { return counted.bytes(true) },
		},
		{
			Name: "driver_bytes_received", Unit: "bytes/op",
			Collection: "bytes of result rows read from the pq driver, weighed like the parameters",
			Read:       func() float64 { return counted.bytes(false) },
		},
		{
			Name: "empty_claims", Unit: "count/op",
			Collection: "claims that found no job for the worker while jobs were open, because other workers claimed the jobs each pass examined",
			Read:       func() float64 { return float64(empties.Load()) },
		},
		{
			Name: "jobs_completed", Unit: "count/op", Gate: true,
			Collection: "claims whose result the broker accepted",
			Read:       func() float64 { return float64(completed.Load()) },
		},
	}, Op: func(worker, _ int) error {
		server := servers[worker%len(servers)]
		// A claim may come back empty while other workers hold the jobs it
		// examined; a worker then asks again, as a runner does.
		var job *api.JobSpec
		for try := 0; ; try++ {
			var err error
			job, err = server.claim(ctx, f.workers[worker])
			if err != nil {
				return err
			}
			if job != nil {
				break
			}
			if try >= 200 {
				return fmt.Errorf("the worker was handed no job (pool at %d of %d live leases) after %d claims while %d jobs were open: %s",
					liveLeases(t, raw, f.scope, f.workers[worker]), held+workers, try+1, queued(t, raw, f.scope), whyUnclaimable(t, raw, f.scope, f.workers[worker]))
			}
			empties.Add(1)
		}
		if _, twice := seen.LoadOrStore(job.ID, true); twice {
			return fmt.Errorf("job %s was handed out twice", job.ID)
		}
		claimed.Add(1)
		if err := server.complete(ctx, f.workers[worker], api.ResultRequest{JobID: job.ID, Token: job.Token, Result: api.Result{Phase: api.PhaseSucceeded}}); err != nil {
			return fmt.Errorf("completing job %s: %w", job.ID, err)
		}
		completed.Add(1)
		return nil
	}})
	monitor.finish()
	w.Fact("max_advisory_lock_waiters_sampled", strconv.FormatInt(monitor.waiters.Load(), 10), "count")
	w.Fact("max_workers_with_two_live_leases_sampled", strconv.FormatInt(monitor.leases.Load(), 10), "count")

	var attempts int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND attempt>1 AND worker=ANY($2)`, f.scope, pq.Array(f.workers)).Scan(&attempts))
	total := int64(ops * reps)
	w.Check("every_claim_completed", err == nil && completed.Load() == total, "%d claims completed of %d (%v)", completed.Load(), total, err)
	w.Check("no_job_claimed_twice", err == nil && claimed.Load() == total, "%d distinct jobs claimed of %d", claimed.Load(), total)
	w.Check("no_worker_held_two_live_leases", err == nil && monitor.leases.Load() == 0, "a worker held %d live leases at once (sampled every 20ms)", monitor.leases.Load())
	w.Check("a_claim_used_one_attempt", attempts == 0, "%d jobs were claimed more than once", attempts)
	w.Check("lock_waits_were_sampled", monitor.samplingErrors.Load() == 0, "%d samples failed", monitor.samplingErrors.Load())
	require.NoError(t, err)
	require.Equal(t, total, completed.Load())
	require.Zero(t, monitor.leases.Load())
	require.Zero(t, attempts)
}

func measureSubmit(t *testing.T, s *harness.Session, ctx context.Context, counting, raw *sql.DB, counted *baselineDB, size int) {
	t.Helper()
	started := time.Now()
	f := seed(t, raw, size, 0, 1)
	reps, ops := s.Repetitions(3), s.Scale(50, 10)
	server, err := NewServer(counting, Config{Namespace: f.namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 1, MaxQueued: size + ops*reps + 1})
	require.NoError(t, err)
	w := s.Workload("broker_submit",
		"queues a new job while the pool holds its jobs, the path the executor plugin takes for each remote step it starts",
		harness.TrafficDisposablePostgreSQL,
		map[string]string{"jobs": strconv.Itoa(size), "workers": "1", "brokers": "1"})
	w.Repetitions = reps
	w.SetupDone(fmt.Sprintf("jobs=%d submit", size), time.Since(started).Seconds())
	w.Fact("queued_jobs_at_start", strconv.Itoa(f.queued), "count")
	var submitted atomic.Int64
	err = w.Run(harness.Run{Operations: ops, Probes: []harness.Probe{{
		Name: "sql_statements", Unit: "count/op", Gate: true,
		Collection: "SQL statements the broker ran through database/sql, counted by a driver connector that wraps pq; BEGIN, COMMIT and ROLLBACK each count",
		Read:       counted.statementCount,
	}}, Op: func(_, i int) error {
		in := submission{
			Workflow: api.WorkflowRef{UID: fmt.Sprintf("new-%d-%d", i, submitted.Load()), Name: "workflow", Namespace: f.namespace},
			Node:     "workflow.remote", TimeoutSeconds: 3600,
			Task: api.JobTemplate{Image: testImage}, Capabilities: []string{},
		}
		if _, err := server.submit(ctx, in); err != nil {
			return err
		}
		submitted.Add(1)
		return nil
	}})
	var queued int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL`, f.scope).Scan(&queued))
	w.Check("every_submission_is_queued", err == nil && queued == f.queued+ops*reps, "%d jobs queued, want %d (%v)", queued, f.queued+ops*reps, err)
	require.NoError(t, err)
	require.Equal(t, f.queued+ops*reps, queued)
}

// queued is how many jobs of the pool have no result.
// liveLeases is how many jobs of the pool hold a live lease.
func liveLeases(t *testing.T, raw *sql.DB, scope, worker string) int {
	t.Helper()
	var count int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL AND lease>clock_timestamp()`, scope).Scan(&count))
	return count
}

func queued(t *testing.T, raw *sql.DB, scope string) int {
	t.Helper()
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL`, scope).Scan(&n))
	return n
}

// whyUnclaimable reports, for the oldest open job, which claim condition
// fails for the worker: the instrumentation of a failing claim.
func whyUnclaimable(t *testing.T, raw *sql.DB, scope, worker string) string {
	t.Helper()
	var id string
	var attempt int
	err := raw.QueryRow(`SELECT id, attempt FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL ORDER BY created, id LIMIT 1`, scope).Scan(&id, &attempt)
	if err != nil {
		return "no open job: " + err.Error()
	}
	var (
		workerHeld string
		lease      sql.NullTime
		caps       string
		open       int
	)
	err = raw.QueryRow(`SELECT worker, lease, capabilities::text, (deadline>clock_timestamp()), (interest>clock_timestamp()) FROM runner_broker_jobs WHERE scope=$1 AND id=$2`, scope, id).
		Scan(&workerHeld, &lease, &caps, new(bool), new(bool))
	err = raw.QueryRow(`SELECT count(*) FROM runner_broker_workers WHERE scope=$1 AND id=$2 AND active AND NOT draining`, scope, worker).Scan(&open)
	return fmt.Sprintf("oldest open job %s (attempt %d) is held by %q with lease %v, capabilities %s; worker %s is active for %d rows (%v)", id, attempt, workerHeld, lease.Valid, caps, worker, open, err)
}
