package broker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

// The key management service stands in has two keys, named so that a row's
// key ID is never mistaken for a keyring key.
const (
	kmsKeyA = "kms:key-a"
	kmsKeyB = "kms:key-b"
	// kmsDetail is the kind of text a provider's error carries. It must never
	// reach the fleet view.
	kmsDetail = "internal detail: /srv/kms/master.pem"
)

// testKMS stands in for a key management service that holds several keys. A
// key can be switched off, so that unwrapping fails the way it does for a
// disabled or unreachable key, and a call can be held, so a test can act
// while a claim is inside one. It is safe for concurrent use.
type testKMS struct {
	mu      sync.Mutex
	current string
	off     map[string]bool
	wraps   int
	unwraps map[string]int
	hooks   map[string]func(ctx context.Context) error
	// onCall, when set, runs around every Wrap and Unwrap, outside the lock.
	onCall func()
}

func newTestKMS(keys ...string) *testKMS {
	return &testKMS{current: keys[0], off: map[string]bool{}, unwraps: map[string]int{}, hooks: map[string]func(context.Context) error{}}
}

// use makes key the one new data keys are wrapped with.
func (k *testKMS) use(key string) {
	k.mu.Lock()
	k.current = key
	k.mu.Unlock()
}

func (k *testKMS) turnOff(key string) {
	k.mu.Lock()
	k.off[key] = true
	k.mu.Unlock()
}

func (k *testKMS) turnOn(key string) {
	k.mu.Lock()
	delete(k.off, key)
	k.mu.Unlock()
}

// calls is how many times Unwrap asked for key.
func (k *testKMS) calls(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.unwraps[key]
}

func (k *testKMS) wrapped() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.wraps
}

// hook makes every Unwrap of key run fn first.
func (k *testKMS) hook(key string, fn func(ctx context.Context) error) {
	k.mu.Lock()
	k.hooks[key] = fn
	k.mu.Unlock()
}

func (k *testKMS) unhook(key string) {
	k.mu.Lock()
	delete(k.hooks, key)
	k.mu.Unlock()
}

// hold makes the next n Unwrap calls for key signal entered once and then
// wait until release is closed, so a test can act while a claim is inside a
// key management call.
func (k *testKMS) hold(key string, n int) (entered chan struct{}, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	left := atomic.Int32{}
	left.Store(int32(n))
	k.hook(key, func(ctx context.Context) error {
		if left.Add(-1) < 0 {
			return nil
		}
		once.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return entered, release
}

// pad is what stands in for the wrapping: each key XORs its data key with a
// byte of its own.
func (k *testKMS) pad(key string) byte {
	var b byte = 1
	for i := 0; i < len(key); i++ {
		b += key[i]
	}
	return b
}

func (k *testKMS) KeyID() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.current
}

func (k *testKMS) Wrap(_ context.Context, dek, _ []byte) ([]byte, string, error) {
	k.mu.Lock()
	key := k.current
	k.wraps++
	k.mu.Unlock()
	if k.onCall != nil {
		k.onCall()
	}
	wrapped := make([]byte, len(dek))
	for i, b := range dek {
		wrapped[i] = b ^ k.pad(key)
	}
	return wrapped, key, nil
}

func (k *testKMS) Unwrap(ctx context.Context, wrapped []byte, keyID string, _ []byte) ([]byte, error) {
	k.mu.Lock()
	k.unwraps[keyID]++
	off, hook := k.off[keyID], k.hooks[keyID]
	k.mu.Unlock()
	if k.onCall != nil {
		k.onCall()
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return nil, err
		}
	}
	if off {
		return nil, errors.New("key " + keyID + " is disabled (" + kmsDetail + ")")
	}
	dek := make([]byte, len(wrapped))
	for i, b := range wrapped {
		dek[i] = b ^ k.pad(keyID)
	}
	return dek, nil
}

// retryPool is one pool served by two broker replicas that share a key
// management service and a database, with one enrolled worker per replica.
type retryPool struct {
	t        *testing.T
	ctx      context.Context
	db       *sql.DB
	kms      *testKMS
	admin    string
	replicas [2]*Server
	workers  [2]*runner.Client
	ids      [2]string
}

func newRetryPool(t *testing.T) *retryPool {
	t.Helper()
	db, ctx := postgresDB(t)
	kms, admin := newTestKMS(kmsKeyA, kmsKeyB), api.RandomHex(32)
	namespace := "retry-" + api.RandomHex(6)
	p := &retryPool{t: t, ctx: ctx, db: db, kms: kms, admin: admin}
	for i := range p.replicas {
		s, err := NewServer(db, Config{
			Namespace:      namespace,
			Pool:           "build",
			PluginToken:    api.RandomHex(32),
			Admin:          mustAdmin(t, AdminConfig{Token: admin}),
			Concurrency:    2,
			CredentialKeys: testKeyring(t, "k1", 1),
			CredentialKMS:  kms,
		})
		require.NoError(t, err)
		h := httptest.NewTLSServer(s)
		t.Cleanup(h.Close)
		p.replicas[i] = s
		p.workers[i], _, p.ids[i] = enrollWorker(t, ctx, s, h)
	}
	return p
}

// credential stores a one-entry credential under the key the service
// currently wraps with.
func (p *retryPool) credential(name, key, value string) {
	p.t.Helper()
	p.kms.use(key)
	_, err := p.replicas[0].PutCredential(p.ctx, name, PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: value}}}, "")
	require.NoError(p.t, err)
}

// submit queues a job for the pool's workflow and returns its ID. Jobs are
// queued in call order.
func (p *retryPool) submit(node string, credentials ...string) string {
	p.t.Helper()
	in := validSubmission()
	in.Workflow.Namespace, in.Node, in.Credentials = p.replicas[0].namespace, "workflow."+node, credentials
	_, err := p.replicas[0].submit(p.ctx, in)
	require.NoError(p.t, err)
	var id string
	require.NoError(p.t, p.db.QueryRowContext(p.ctx, `SELECT id FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, p.replicas[0].scope, in.Node).Scan(&id))
	return id
}

// claim claims through replica i for that replica's worker at the store
// level, which answers at once when there is nothing to claim.
func (p *retryPool) claim(replica int) (*api.JobSpec, error) {
	return p.replicas[replica].claim(p.ctx, p.ids[replica])
}

// claimAll claims once for each worker through each replica at the same
// time, and returns the jobs handed out.
func (p *retryPool) claimAll() []*api.JobSpec {
	p.t.Helper()
	type attempt struct {
		replica, worker int
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		jobs  []*api.JobSpec
		begin = make(chan struct{})
	)
	for a := range 4 {
		wg.Add(1)
		go func(replica, worker int) {
			defer wg.Done()
			<-begin
			job, err := p.replicas[replica].claim(p.ctx, p.ids[worker])
			if err != nil {
				p.t.Errorf("claim through replica %d for worker %d: %v", replica, worker, err)
				return
			}
			if job != nil {
				mu.Lock()
				jobs = append(jobs, job)
				mu.Unlock()
			}
		}(a/2, a%2)
	}
	close(begin)
	wg.Wait()
	return jobs
}

// retryJob is the stored state of one job a credential delay is recorded in.
type retryJob struct {
	attempt int
	worker  string
	lease   sql.NullTime
	result  sql.NullString
	blocked string
	retryAt sql.NullTime
	deadline,
	created time.Time
}

func (p *retryPool) job(id string) retryJob {
	p.t.Helper()
	var j retryJob
	require.NoError(p.t, p.db.QueryRowContext(p.ctx, `SELECT attempt, worker, lease, result::text, blocked_reason, retry_at, deadline, created
		FROM runner_broker_jobs WHERE id=$1`, id).Scan(&j.attempt, &j.worker, &j.lease, &j.result, &j.blocked, &j.retryAt, &j.deadline, &j.created))
	return j
}

// now is the database's clock, so comparisons with stored times hold.
func (p *retryPool) now() time.Time {
	p.t.Helper()
	var now time.Time
	require.NoError(p.t, p.db.QueryRowContext(p.ctx, `SELECT clock_timestamp()`).Scan(&now))
	return now
}

// pass makes a job's credential retry due now.
func (p *retryPool) pass(id string) {
	p.t.Helper()
	_, err := p.db.ExecContext(p.ctx, `UPDATE runner_broker_jobs SET retry_at=clock_timestamp()-interval '1 second' WHERE id=$1`, id)
	require.NoError(p.t, err)
}

func (p *retryPool) succeed(job *api.JobSpec, replica int) {
	p.t.Helper()
	require.NoError(p.t, p.replicas[replica].complete(p.ctx, job.RunnerID, api.ResultRequest{JobID: job.ID, Token: job.Token, Result: api.Result{Phase: api.PhaseSucceeded}}))
}

// activeJob reads one job from the fleet view, which the replica that did
// not handle the job computes.
func (p *retryPool) activeJob(id string) ActiveJob {
	p.t.Helper()
	p.replicas[1].invalidateFleet()
	snap, err := p.replicas[1].Fleet(p.ctx)
	require.NoError(p.t, err)
	for _, job := range snap.ActiveJobs {
		if job.ID == id {
			return job
		}
	}
	p.t.Fatalf("job %s is not in the fleet view", id)
	return ActiveJob{}
}

// fleetJSON is the admin API's fleet view as argo-server reads it.
func (p *retryPool) fleetJSON() string {
	p.t.Helper()
	req := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
	req.Header.Set("Authorization", "Bearer "+p.admin)
	rec := httptest.NewRecorder()
	p.replicas[1].invalidateFleet()
	p.replicas[1].ServeHTTP(rec, req)
	require.Equal(p.t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

// poolLockHeld reports whether a session other than the caller's holds this
// pool's advisory lock. Only a claim, a submission or an administrative
// write takes it.
func poolLockHeld(ctx context.Context, db *sql.DB, scope string) bool {
	var held bool
	_ = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND granted AND pid<>pg_backend_pid()
		AND classid::bigint = ((hashtextextended($1, 1771685703) >> 32) & 4294967295)
		AND objid::bigint = (hashtextextended($1, 1771685703) & 4294967295) AND objsubid = 1)`, scope).Scan(&held)
	return held
}

// wait waits until cond holds, or fails the test after limit.
func wait(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestPostgresCredentialRetryIsolatesBlockedJob queues a job whose data key
// a selectively failing key management service does not return, ahead of a
// job that needs no credential and one that needs a healthy key. The
// blocked job is delayed and shown as such; the other two run; and the
// blocked job resumes once the service recovers, with no attempt spent.
func TestPostgresCredentialRetryIsolatesBlockedJob(t *testing.T) {
	p := newRetryPool(t)
	p.credential("registry", kmsKeyA, "registry-value")
	p.credential("healthy", kmsKeyB, "healthy-value")
	blocked, plain, healthy := p.submit("blocked", "registry"), p.submit("plain"), p.submit("healthy", "healthy")
	p.kms.turnOff(kmsKeyA)

	// The first job of the queue cannot be read; the claim moves on.
	job, err := p.claim(0)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, "workflow.plain", job.NodeID, "the job behind the blocked one is claimed")
	first := p.job(blocked)
	assert.Equal(t, blockedReasonProvider, first.blocked)
	require.True(t, first.retryAt.Valid, "the delay records when the job is tried again")
	assert.Zero(t, first.attempt, "a credential failure spends no attempt")
	assert.Empty(t, first.worker)
	assert.False(t, first.lease.Valid, "a blocked job holds no lease")
	assert.False(t, first.result.Valid)
	waitLeft := first.retryAt.Time.Sub(p.now())
	assert.Positive(t, waitLeft, "the retry is in the future")
	assert.LessOrEqual(t, waitLeft, credentialRetryDelay, "the first wait is bounded")

	// The fleet view, computed by the other replica, shows the job queued
	// with the reason and the retry time, and nothing a provider said.
	view := p.activeJob(blocked)
	assert.Equal(t, "queued", view.State)
	assert.Equal(t, blockedReasonProvider, view.BlockedReason, "the credential context stays on the job")
	assert.Equal(t, reasonRetryDelayed, view.SchedulingReason, "a pending retry deadline is the immediate reason")
	require.NotNil(t, view.RetryAt)
	assert.True(t, view.RetryAt.Equal(first.retryAt.Time))
	raw := p.fleetJSON()
	assert.Contains(t, raw, `"blockedReason":"`+blockedReasonProvider+`"`)
	assert.Contains(t, raw, `"retryAt":"`+view.RetryAt.Format(time.RFC3339Nano)+`"`)
	assert.Contains(t, raw, `"schedulingReason":"`+reasonRetryDelayed+`"`)
	for _, leak := range []string{kmsDetail, "registry-value", "registry"} {
		assert.NotContains(t, raw, leak, "the fleet view carries a fixed reason only")
	}
	// A running job carries neither field.
	p.succeed(job, 0)

	// A worker behind another replica claims the job on the healthy key in
	// the meantime, and no claim asks for the blocked job's key again while
	// it waits.
	job, err = p.claim(1)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, "workflow.healthy", job.NodeID)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "healthy-value", Secret: true, Credential: "healthy"}}, job.Task.Env)
	p.succeed(job, 1)
	for replica := range p.replicas {
		job, err = p.claim(replica)
		require.NoError(t, err)
		assert.Nil(t, job, "nothing else is claimable while the blocked job waits")
	}
	assert.Equal(t, 1, p.kms.calls(kmsKeyA), "the blocked job's key is not asked for again during the wait")

	// The wait ends and the service still fails: the job waits longer, with
	// still no attempt spent.
	wait(t, credentialRetryDelay+2*time.Second, "the first retry time", func() bool { return !p.job(blocked).retryAt.Time.After(p.now()) })
	// Once the deadline has passed and before a worker claims it, the same
	// persisted row still carries its credential reason and now reads as
	// credential-unavailable rather than retry-delayed.
	due := p.activeJob(blocked)
	assert.Equal(t, blockedReasonProvider, due.BlockedReason)
	assert.Equal(t, reasonCredentialUnavailable, due.SchedulingReason)
	job, err = p.claim(0)
	require.NoError(t, err)
	require.Nil(t, job)
	second := p.job(blocked)
	assert.Equal(t, 2, p.kms.calls(kmsKeyA))
	assert.Equal(t, blockedReasonProvider, second.blocked)
	assert.Zero(t, second.attempt)
	secondWait := second.retryAt.Time.Sub(p.now())
	assert.Greater(t, secondWait, credentialRetryMaxDelay/2, "a repeated failure backs off further")
	assert.LessOrEqual(t, secondWait, credentialRetryMaxDelay)

	// The service recovers. The next claim, through the other replica and
	// over HTTP, hands the job out with its credentials and ends the delay.
	p.kms.turnOn(kmsKeyA)
	p.pass(blocked)
	claimed, err := p.workers[1].Claim(p.ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.Equal(t, blocked, claimed.Job.ID)
	require.Equal(t, 1, claimed.Job.Attempt)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "registry-value", Secret: true, Credential: "registry"}}, claimed.Job.Task.Env)
	recovered := p.job(blocked)
	assert.Empty(t, recovered.blocked)
	assert.False(t, recovered.retryAt.Valid)
	require.NoError(t, p.workers[1].Result(p.ctx, claimed.Job.ID, claimed.Job.Token, api.Result{Phase: api.PhaseSucceeded}))

	// No job is left: the blocked one ran, and none of the three needed a
	// second attempt.
	for _, id := range []string{blocked, plain, healthy} {
		j := p.job(id)
		assert.Equal(t, 1, j.attempt, id)
		assert.Equal(t, api.PhaseSucceeded, jsonPhase(t, j.result.String))
	}
}

// jsonPhase is the phase of a stored result document.
func jsonPhase(t *testing.T, result string) string {
	t.Helper()
	var res api.Result
	require.NoError(t, json.Unmarshal([]byte(result), &res))
	return string(res.Phase)
}

// TestPostgresCredentialRetryStaleCandidates covers the races a claim can
// meet between examining a job and acting on it. Every key management call
// is checked against the pool's advisory lock, so none may run under it.
func TestPostgresCredentialRetryStaleCandidates(t *testing.T) {
	// unlocked fails the test when the key management service is reached
	// while a claim holds the pool lock.
	unlocked := func(t *testing.T, p *retryPool) *atomic.Int32 {
		t.Helper()
		var underLock atomic.Int32
		p.kms.onCall = func() {
			if poolLockHeld(p.ctx, p.db, p.replicas[0].scope) {
				underLock.Add(1)
			}
		}
		t.Cleanup(func() { p.kms.onCall = nil })
		return &underLock
	}

	t.Run("a credential replaced since the claim unwrapped it is unwrapped again, outside the lock", func(t *testing.T) {
		p := newRetryPool(t)
		underLock := unlocked(t, p)
		p.credential("healthy", kmsKeyB, "first-value")
		id := p.submit("rotated", "healthy")
		entered, release := p.kms.hold(kmsKeyB, 1)
		done := make(chan struct{})
		var (
			job *api.JobSpec
			err error
		)
		go func() { defer close(done); job, err = p.claim(0) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the claim did not unwrap the credential")
		}
		// The credential is replaced while the claim holds the old data key.
		p.credential("healthy", kmsKeyB, "second-value")
		close(release)
		waitDone(t, done)
		require.NoError(t, err)
		require.NotNil(t, job)
		require.Equal(t, id, job.ID)
		require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "second-value", Secret: true, Credential: "healthy"}}, job.Task.Env, "the job receives the values in force when it is claimed")
		assert.Equal(t, 2, p.kms.calls(kmsKeyB), "the replaced credential is unwrapped once more")
		assert.Equal(t, 1, p.job(id).attempt, "the extra unwrap costs no attempt")
		assert.Zero(t, underLock.Load(), "no key management call ran under the pool lock")
	})

	t.Run("a job claimed by another worker since the probe is left alone", func(t *testing.T) {
		p := newRetryPool(t)
		underLock := unlocked(t, p)
		p.credential("healthy", kmsKeyB, "healthy-value")
		id := p.submit("raced", "healthy")
		entered, release := p.kms.hold(kmsKeyB, 1)
		done := make(chan struct{})
		var (
			slow *api.JobSpec
			err  error
		)
		go func() { defer close(done); slow, err = p.claim(0) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the claim did not unwrap the credential")
		}
		// The other worker, through the other replica, claims meanwhile.
		fast, err := p.claim(1)
		require.NoError(t, err)
		require.NotNil(t, fast)
		require.Equal(t, id, fast.ID)
		close(release)
		waitDone(t, done)
		require.NoError(t, err)
		assert.Nil(t, slow, "the slower claim finds the job taken and hands out nothing")
		j := p.job(id)
		assert.Equal(t, 1, j.attempt, "one claim, one lease, one attempt")
		assert.Equal(t, p.ids[1], j.worker)
		assert.Zero(t, underLock.Load())
	})

	t.Run("a job that ended since its credentials failed is not delayed", func(t *testing.T) {
		p := newRetryPool(t)
		p.credential("registry", kmsKeyA, "registry-value")
		id := p.submit("ended", "registry")
		p.kms.turnOff(kmsKeyA)
		entered, release := p.kms.hold(kmsKeyA, 1)
		done := make(chan struct{})
		var (
			job *api.JobSpec
			err error
		)
		go func() { defer close(done); job, err = p.claim(0) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the claim did not call the key management service")
		}
		// Argo stops polling the step, and maintenance expires the job.
		_, execErr := p.db.ExecContext(p.ctx, `UPDATE runner_broker_jobs SET result='{"phase":"Error","message":"Argo stopped polling the remote step"}'::jsonb, finished=clock_timestamp() WHERE id=$1`, id)
		require.NoError(t, execErr)
		close(release)
		waitDone(t, done)
		require.NoError(t, err)
		assert.Nil(t, job)
		j := p.job(id)
		assert.Empty(t, j.blocked, "a finished job carries no delay")
		assert.False(t, j.retryAt.Valid)
	})

	t.Run("a credential repaired since it failed is not recorded as blocked", func(t *testing.T) {
		p := newRetryPool(t)
		p.credential("registry", kmsKeyA, "first-value")
		id := p.submit("repaired", "registry")
		p.kms.turnOff(kmsKeyA)
		entered, release := p.kms.hold(kmsKeyA, 1)
		done := make(chan struct{})
		var (
			job *api.JobSpec
			err error
		)
		go func() { defer close(done); job, err = p.claim(0) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the claim did not call the key management service")
		}
		// An operator stores the credential again under a working key.
		p.credential("registry", kmsKeyB, "second-value")
		close(release)
		waitDone(t, done)
		require.NoError(t, err)
		require.NotNil(t, job, "the claim finds the credential usable on its next pass")
		require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "second-value", Secret: true, Credential: "registry"}}, job.Task.Env)
		j := p.job(id)
		assert.Empty(t, j.blocked)
		assert.False(t, j.retryAt.Valid)
		assert.Equal(t, 1, j.attempt)
	})

	t.Run("a credential is unwrapped before the pool lock is taken", func(t *testing.T) {
		p := newRetryPool(t)
		p.credential("healthy", kmsKeyB, "healthy-value")
		id := p.submit("outside", "healthy")
		// Another session holds the pool lock, as a claim on a peer does.
		holder, err := p.db.Conn(p.ctx)
		require.NoError(t, err)
		defer func() { _ = holder.Close() }()
		held, err := holder.BeginTx(p.ctx, nil)
		require.NoError(t, err)
		defer func() { _ = held.Rollback() }()
		_, err = held.ExecContext(p.ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1771685703))`, p.replicas[0].scope)
		require.NoError(t, err)
		require.True(t, poolLockHeld(p.ctx, p.db, p.replicas[0].scope), "the lock probe sees the lock another session holds")
		entered, release := p.kms.hold(kmsKeyB, 1)
		done := make(chan struct{})
		var (
			job *api.JobSpec
			cl  error
		)
		go func() { defer close(done); job, cl = p.claim(0) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the claim did not unwrap the credential while another session held the pool lock")
		}
		close(release)
		require.NoError(t, held.Rollback(), "release the pool lock")
		waitDone(t, done)
		require.NoError(t, cl)
		require.NotNil(t, job)
		require.Equal(t, id, job.ID)
	})
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the claim did not finish")
	}
}

// TestPostgresCredentialRetryHangingProvider covers a key management
// service that answers a claim slowly or not at all: the call is cut off
// before the claim's request runs out of time, the job is delayed, and the
// claim still moves on to the next job.
func TestPostgresCredentialRetryHangingProvider(t *testing.T) {
	p := newRetryPool(t)
	previous := prewarmTimeout
	prewarmTimeout = 200 * time.Millisecond
	t.Cleanup(func() { prewarmTimeout = previous })
	p.credential("registry", kmsKeyA, "registry-value")
	blocked := p.submit("blocked", "registry")
	p.submit("plain")
	p.kms.hook(kmsKeyA, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	started := time.Now()
	job, err := p.claim(0)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, "workflow.plain", job.NodeID, "the job behind the blocked one is still claimed")
	assert.Less(t, time.Since(started), prewarmTimeout+3*time.Second, "the claim does not wait for the provider's own timeout")
	j := p.job(blocked)
	assert.Equal(t, blockedReasonProvider, j.blocked)
	assert.Zero(t, j.attempt)
}

// TestPostgresCredentialRetryCancellation checks that a claim cancelled
// while it waits for a key management call records nothing: neither a delay
// nor a failure.
func TestPostgresCredentialRetryCancellation(t *testing.T) {
	p := newRetryPool(t)
	p.credential("healthy", kmsKeyB, "healthy-value")
	id := p.submit("cancelled", "healthy")
	entered := make(chan struct{})
	p.kms.hook(kmsKeyB, func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	done := make(chan struct{})
	var err error
	go func() { defer close(done); _, err = p.claimWith(ctx, 0) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the claim did not call the key management service")
	}
	cancel()
	waitDone(t, done)
	require.ErrorIs(t, err, context.Canceled)
	j := p.job(id)
	assert.Empty(t, j.blocked, "a cancelled claim delays nothing")
	assert.False(t, j.retryAt.Valid)
	assert.Zero(t, j.attempt)
	// The job is intact and is claimed once the worker asks again.
	p.kms.unhook(kmsKeyB)
	job, err := p.claim(0)
	require.NoError(t, err)
	require.NotNil(t, job)
	require.Equal(t, id, job.ID)
}

// claimWith claims through replica i with a context of the caller's choosing.
func (p *retryPool) claimWith(ctx context.Context, replica int) (*api.JobSpec, error) {
	return p.replicas[replica].claim(ctx, p.ids[replica])
}

// TestPostgresCredentialRetryExpiry checks that a credential delay changes
// neither of the two ways a queued job ends: its deadline and Argo's
// interest in the step keep running, and maintenance fails the job as it
// would any other, with no attempt spent.
func TestPostgresCredentialRetryExpiry(t *testing.T) {
	p := newRetryPool(t)
	p.credential("registry", kmsKeyA, "registry-value")
	p.kms.turnOff(kmsKeyA)
	byDeadline := p.submit("deadline", "registry")
	byInterest := p.submit("interest", "registry")

	// A retry never reaches past the job's deadline.
	_, err := p.db.ExecContext(p.ctx, `UPDATE runner_broker_jobs SET deadline=clock_timestamp()+interval '1 second' WHERE id=$1`, byDeadline)
	require.NoError(t, err)
	job, err := p.claim(0)
	require.NoError(t, err)
	require.Nil(t, job)
	j := p.job(byDeadline)
	require.True(t, j.retryAt.Valid)
	assert.True(t, !j.retryAt.Time.After(j.deadline), "the retry is capped at the deadline")
	assert.True(t, j.retryAt.Time.After(p.now()))
	// The second job is delayed by the same pass, bounded by the first wait.
	k := p.job(byInterest)
	assert.Equal(t, blockedReasonProvider, k.blocked)
	assert.LessOrEqual(t, k.retryAt.Time.Sub(p.now()), credentialRetryDelay)

	// The deadline passes: maintenance fails the job as any queued job.
	_, err = p.db.ExecContext(p.ctx, `UPDATE runner_broker_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, byDeadline)
	require.NoError(t, err)
	require.NoError(t, p.replicas[1].Maintain(p.ctx))
	j = p.job(byDeadline)
	assert.Equal(t, "remote deadline expired", jsonMessage(t, j.result.String))
	assert.Zero(t, j.attempt)

	// Argo stops polling the other step: the interest window runs out too.
	_, err = p.db.ExecContext(p.ctx, `UPDATE runner_broker_jobs SET interest=clock_timestamp()-interval '1 second' WHERE id=$1`, byInterest)
	require.NoError(t, err)
	require.NoError(t, p.replicas[0].Maintain(p.ctx))
	k = p.job(byInterest)
	assert.Equal(t, "Argo stopped polling the remote step", jsonMessage(t, k.result.String))
	assert.Zero(t, k.attempt)
	// Neither job is active any more, so the fleet view drops them.
	snap, err := p.replicas[1].Fleet(p.ctx)
	require.NoError(t, err)
	assert.Empty(t, snap.ActiveJobs)
}

// jsonMessage is the message of a stored result document.
func jsonMessage(t *testing.T, result string) string {
	t.Helper()
	var res api.Result
	require.NoError(t, json.Unmarshal([]byte(result), &res))
	return res.Message
}

// TestPostgresCredentialRetryDatabaseError checks that a database failure
// during a claim is returned to the worker, and neither delays nor fails
// the job.
func TestPostgresCredentialRetryDatabaseError(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "dberr-")
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	_, err := s.submit(ctx, in)
	require.NoError(t, err)
	closed, err := sql.Open("postgres", os.Getenv("BROKER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	s.db = closed
	job, err := s.claim(ctx, "r-any")
	require.Error(t, err, "a database failure is reported, not swallowed")
	assert.Nil(t, job)
	var attempt int
	var blocked string
	var retryAt sql.NullTime
	require.NoError(t, db.QueryRowContext(ctx, `SELECT attempt, blocked_reason, retry_at FROM runner_broker_jobs WHERE scope=$1`, s.scope).Scan(&attempt, &blocked, &retryAt))
	assert.Zero(t, attempt)
	assert.Empty(t, blocked)
	assert.False(t, retryAt.Valid)

	// The same holds inside the retry path: an error of the transaction
	// that would record the delay is returned as it is.
	st := testServer(t)
	st.db = closed
	fail := &credentialUnavailable{reason: blockedReasonProvider, name: "registry", keyID: kmsKeyA}
	_, more, err := st.credentialRetryPass(ctx, "r-job", claimCandidate{id: "job"}, fail)
	require.Error(t, err)
	assert.False(t, more)
}

// TestPostgresCredentialRetryConcurrentWorkers runs two workers against two
// replicas at once: one job is handed out exactly once, and two jobs go to
// two workers, one each, with one active lease per job.
func TestPostgresCredentialRetryConcurrentWorkers(t *testing.T) {
	p := newRetryPool(t)
	p.credential("healthy", kmsKeyB, "healthy-value")
	only := p.submit("only", "healthy")
	first := p.claimAll()
	require.Len(t, first, 1, "four concurrent claims hand the job out once")
	require.Equal(t, only, first[0].ID)
	j := p.job(only)
	assert.Equal(t, 1, j.attempt)
	require.True(t, j.lease.Valid)
	// Concurrent claims unwrap the data key before they compete for the lock,
	// so each replica asks for it at most once per claim it serves; later
	// claims find it cached and ask no more.
	unwrapped := p.kms.calls(kmsKeyB)
	assert.Positive(t, unwrapped)
	assert.LessOrEqual(t, unwrapped, 4, "one unwrap per concurrent claim at most")
	assert.Equal(t, 1, p.activeLeases(), "the job holds one active lease")

	// Two more jobs, one worker still busy: the free worker takes one.
	second := p.submit("second", "healthy")
	jobs := p.claimAll()
	require.Len(t, jobs, 1)
	require.Equal(t, second, jobs[0].ID)
	require.NotEqual(t, j.worker, p.job(second).worker, "the busy worker is handed nothing")
	assert.Equal(t, 2, p.activeLeases())

	// With both workers busy, no claim hands out a third job.
	third, fourth := p.submit("third", "healthy"), p.submit("fourth", "healthy")
	require.Empty(t, p.claimAll(), "no worker is handed a second job while it holds one")
	assert.Equal(t, 2, p.activeLeases())

	// Once the workers finish their jobs, each queued job goes to a
	// different worker, and each is handed out once.
	p.succeed(first[0], 0)
	p.succeed(jobs[0], 1)
	jobs = p.claimAll()
	require.Len(t, jobs, 2)
	owners := map[string]bool{}
	for _, job := range jobs {
		assert.Contains(t, []string{third, fourth}, job.ID)
		owners[job.RunnerID] = true
		require.Equal(t, 1, p.job(job.ID).attempt)
	}
	assert.Len(t, owners, 2, "each job goes to a different worker")
	for _, id := range []string{only, second, third, fourth} {
		assert.Equal(t, 1, p.job(id).attempt, id)
	}
	// Each replica unwraps an unchanged data key once and serves every later
	// claim of the pool from its cache.
	assert.LessOrEqual(t, p.kms.calls(kmsKeyB), 2, "one unwrap per replica for an unchanged credential")
	assert.GreaterOrEqual(t, p.kms.calls(kmsKeyB), unwrapped)
}

// activeLeases is how many jobs in the pool hold a live lease.
func (p *retryPool) activeLeases() int {
	p.t.Helper()
	var n int
	require.NoError(p.t, p.db.QueryRowContext(p.ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL AND lease>clock_timestamp()`, p.replicas[0].scope).Scan(&n))
	return n
}

// TestPostgresCredentialRetryPolicyNotMasked checks that a provider
// failure cannot hide a job that can never run: while one credential's key
// is unavailable, a missing credential or an allowlist that excludes the
// submission still fails the job with the claim's own reason.
func TestPostgresCredentialRetryPolicyNotMasked(t *testing.T) {
	p := newRetryPool(t)
	p.credential("registry", kmsKeyA, "registry-value")
	p.credential("restricted", kmsKeyB, "scoped-value")
	missing := p.submit("missing", "registry", "absent")
	in := validSubmission()
	in.Workflow.Namespace, in.Node, in.Credentials, in.ServiceAccount = p.replicas[0].namespace, "workflow.denied", []string{"registry", "restricted"}, "other-bot"
	_, err := p.replicas[0].submit(p.ctx, in)
	require.NoError(t, err)
	var denied string
	require.NoError(t, p.db.QueryRowContext(p.ctx, `SELECT id FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, p.replicas[0].scope, in.Node).Scan(&denied))
	// The allowlist is tightened after the job was queued, as it is for a
	// credential an operator restricts while jobs wait.
	p.kms.use(kmsKeyB)
	_, err = p.replicas[0].PutCredential(p.ctx, "restricted", PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: "scoped-value"}}, AllowedServiceAccounts: []string{"build-bot"}}, "")
	require.NoError(t, err)
	p.kms.turnOff(kmsKeyA)

	job, err := p.claim(0)
	require.NoError(t, err)
	require.Nil(t, job)
	for id, want := range map[string]string{
		missing: `credential "absent" is not registered for this pool`,
		denied:  `credential "restricted" may only be requested by workflows running as one of its allowed service accounts`,
	} {
		j := p.job(id)
		assert.Equal(t, want, jsonMessage(t, j.result.String), "the job is failed, not delayed")
		assert.Zero(t, j.attempt)
		assert.Empty(t, j.blocked)
		assert.False(t, j.retryAt.Valid)
	}
	assert.Equal(t, 2, p.kms.calls(kmsKeyA), "the provider is asked once per job and pass")
}

// TestRetryWait pins the schedule of the retry delay.
func TestRetryWait(t *testing.T) {
	seen := map[time.Duration]bool{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		first, again := retryWait(id, false), retryWait(id, true)
		assert.GreaterOrEqual(t, first, credentialRetryDelay/2)
		assert.Less(t, first, credentialRetryDelay)
		assert.GreaterOrEqual(t, again, credentialRetryMaxDelay/2)
		assert.Less(t, again, credentialRetryMaxDelay)
		assert.Equal(t, first, retryWait(id, false), "the delay of a job is fixed by its ID")
		seen[first] = true
	}
	assert.Greater(t, len(seen), 1, "jobs do not all retry together")
	// A smaller configured delay keeps the same shape.
	assert.Equal(t, credentialRetryDelay, time.Duration(2)*time.Second)
	assert.Equal(t, credentialRetryMaxDelay, time.Duration(30)*time.Second)
}

// TestCredentialUnavailableNamesNoDetail checks the text of a failed
// credential: it carries a fixed reason and never the provider's message.
func TestCredentialUnavailableNamesNoDetail(t *testing.T) {
	cause := errors.New("vault transit decrypt: HTTP 503 (" + kmsDetail + ")")
	fail := &credentialUnavailable{reason: blockedReasonProvider, name: "registry", keyID: kmsKeyA, wrapped: []byte("w"), cause: cause}
	assert.Equal(t, `credential "registry" is unavailable: credential provider unavailable`, fail.Error())
	assert.NotContains(t, fail.Error(), kmsDetail)
	assert.ErrorIs(t, fail, cause, "the cause stays reachable for diagnosis")
	var target *credentialUnavailable
	assert.ErrorAs(t, error(&credentialUnavailable{reason: blockedReasonKey}), &target)
}

// TestActiveJobRetryFields pins the wire shape of the fleet view: a job
// without a delay carries neither of the two optional fields, a blocked one
// both, and its state stays queued.
func TestActiveJobRetryFields(t *testing.T) {
	raw, err := json.Marshal(ActiveJob{ID: "job", State: "queued"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"job","workflowUID":"","workflowName":"","namespace":"","nodeName":"","retry":0,"attempt":0,"createdAt":"0001-01-01T00:00:00Z","deadline":"0001-01-01T00:00:00Z","state":"queued"}`, string(raw))
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	raw, err = json.Marshal(ActiveJob{ID: "job", State: "queued", BlockedReason: blockedReasonProvider, RetryAt: &at})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"job","workflowUID":"","workflowName":"","namespace":"","nodeName":"","retry":0,"attempt":0,"createdAt":"0001-01-01T00:00:00Z","deadline":"0001-01-01T00:00:00Z","state":"queued","blockedReason":"credential provider unavailable","retryAt":"2026-05-01T12:00:00Z"}`, string(raw))
	var back ActiveJob
	require.NoError(t, json.Unmarshal([]byte(`{"id":"job","state":"queued"}`), &back))
	assert.Empty(t, back.BlockedReason)
	assert.Nil(t, back.RetryAt)
}
