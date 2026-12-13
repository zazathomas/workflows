package broker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

const (
	leaseSeconds = api.LeaseDurationSeconds
	// DefaultInterestSeconds is how long a job outlives Argo's last poll when
	// BROKER_INTEREST_SECONDS is unset. It is long enough for a controller
	// upgrade or leader election without failing every running remote step.
	DefaultInterestSeconds = 900
	defaultMaxQueued       = 2048
	defaultMaxClaimWaiters = 1024
	maxInlineBytes         = 256 << 10
	maxArtifactBytes       = 256 << 10
	// maxLogBytes caps the log one job attempt accumulates, and so the bytes
	// one log read can return before the caller paginates.
	maxLogBytes = 1 << 20
	// maxLogReadBytes is the most one JobLogs call returns, so a viewer's
	// poll stays small on a long log.
	maxLogReadBytes = 256 << 10
)

var (
	errConflict = errors.New("job state changed or request conflicts with existing state")
	errCapacity = errors.New("queue capacity reached")
)

const schema = `
CREATE TABLE IF NOT EXISTS runner_broker_tokens (
  hash text PRIMARY KEY, scope text NOT NULL, expires timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS runner_broker_workers (
  id text PRIMARY KEY, scope text NOT NULL, key bytea UNIQUE NOT NULL,
  labels text[] NOT NULL, active boolean NOT NULL DEFAULT true,
  draining boolean NOT NULL DEFAULT false,
  hostname text NOT NULL DEFAULT '',
  version text NOT NULL DEFAULT '',
  flavour text NOT NULL DEFAULT '',
  enrolled timestamptz NOT NULL DEFAULT clock_timestamp(),
  last_seen timestamptz
);
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS draining boolean NOT NULL DEFAULT false;
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS hostname text NOT NULL DEFAULT '';
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS version text NOT NULL DEFAULT '';
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS flavour text NOT NULL DEFAULT '';
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS enrolled timestamptz NOT NULL DEFAULT clock_timestamp();
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS last_seen timestamptz;
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS network jsonb NOT NULL DEFAULT '{}';
ALTER TABLE runner_broker_workers ADD COLUMN IF NOT EXISTS peer_ip text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS runner_broker_workers_scope_active ON runner_broker_workers(scope, active, draining, enrolled DESC, id);
CREATE TABLE IF NOT EXISTS runner_broker_proofs (
  worker text REFERENCES runner_broker_workers(id) ON DELETE CASCADE,
  nonce text NOT NULL, expires timestamptz NOT NULL, PRIMARY KEY(worker, nonce)
);
CREATE INDEX IF NOT EXISTS runner_broker_proofs_expiry ON runner_broker_proofs(expires);
CREATE TABLE IF NOT EXISTS runner_broker_identity_nonces (
  scope text NOT NULL, nonce text NOT NULL, expires timestamptz NOT NULL,
  PRIMARY KEY(scope, nonce)
);
CREATE INDEX IF NOT EXISTS runner_broker_identity_nonces_expiry ON runner_broker_identity_nonces(expires);
CREATE TABLE IF NOT EXISTS runner_broker_jobs (
  id text PRIMARY KEY, scope text NOT NULL, request jsonb NOT NULL,
  fingerprint text NOT NULL, capabilities text[] NOT NULL,
  created timestamptz NOT NULL DEFAULT clock_timestamp(),
  deadline timestamptz NOT NULL, interest timestamptz NOT NULL,
  attempt int NOT NULL DEFAULT 0, worker text NOT NULL DEFAULT '',
  token text NOT NULL DEFAULT '', lease timestamptz, result jsonb,
  finished timestamptz, logs bytea NOT NULL DEFAULT ''::bytea,
  log_bytes bigint NOT NULL DEFAULT 0
);
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS log_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS blocked_reason text NOT NULL DEFAULT '';
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS retry_at timestamptz;
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS retry_grant int NOT NULL DEFAULT 0;
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS worker_reported boolean;
ALTER TABLE runner_broker_jobs ADD COLUMN IF NOT EXISTS execution_id uuid NOT NULL DEFAULT gen_random_uuid();
CREATE INDEX IF NOT EXISTS runner_broker_queue ON runner_broker_jobs(scope, created) WHERE result IS NULL;
CREATE INDEX IF NOT EXISTS runner_broker_finished ON runner_broker_jobs(scope, finished) WHERE finished IS NOT NULL;
CREATE INDEX IF NOT EXISTS runner_broker_jobs_active_worker ON runner_broker_jobs(scope, worker) WHERE result IS NULL AND lease IS NOT NULL;
CREATE INDEX IF NOT EXISTS runner_broker_jobs_caps ON runner_broker_jobs USING gin (capabilities) WHERE result IS NULL;
CREATE TABLE IF NOT EXISTS runner_broker_outputs (
  job text REFERENCES runner_broker_jobs(id) ON DELETE CASCADE,
  attempt int NOT NULL, name text NOT NULL, content bytea NOT NULL,
  PRIMARY KEY(job, attempt, name)
);
CREATE TABLE IF NOT EXISTS runner_broker_credentials (
  scope text NOT NULL, name text NOT NULL, version int NOT NULL DEFAULT 1,
  nonce bytea NOT NULL, ciphertext bytea NOT NULL, keys text[] NOT NULL,
  created_by text NOT NULL DEFAULT '', updated_by text NOT NULL DEFAULT '',
  created timestamptz NOT NULL DEFAULT clock_timestamp(), updated timestamptz NOT NULL DEFAULT clock_timestamp(),
  allowed_service_accounts text[] NOT NULL DEFAULT '{}', allowed_templates text[] NOT NULL DEFAULT '{}',
  key_id text NOT NULL DEFAULT 'default', wrapped_dek bytea,
  PRIMARY KEY(scope, name)
);
ALTER TABLE runner_broker_credentials ADD COLUMN IF NOT EXISTS allowed_service_accounts text[] NOT NULL DEFAULT '{}';
ALTER TABLE runner_broker_credentials ADD COLUMN IF NOT EXISTS allowed_templates text[] NOT NULL DEFAULT '{}';
ALTER TABLE runner_broker_credentials ADD COLUMN IF NOT EXISTS key_id text NOT NULL DEFAULT 'default';
ALTER TABLE runner_broker_credentials ADD COLUMN IF NOT EXISTS wrapped_dek bytea;
CREATE TABLE IF NOT EXISTS runner_broker_log_chunks (
  job_id text NOT NULL REFERENCES runner_broker_jobs(id) ON DELETE CASCADE,
  attempt int NOT NULL, offset_bytes bigint NOT NULL, data bytea NOT NULL,
  PRIMARY KEY(job_id, attempt, offset_bytes)
);
CREATE TABLE IF NOT EXISTS runner_broker_events (
  seq bigserial PRIMARY KEY, scope text NOT NULL,
  created timestamptz NOT NULL DEFAULT clock_timestamp(),
  operation text NOT NULL, outcome text NOT NULL,
  identity text NOT NULL DEFAULT '', actor text NOT NULL DEFAULT '',
  target text NOT NULL DEFAULT '', correlation text NOT NULL DEFAULT '',
  reason text NOT NULL DEFAULT '', detail text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS runner_broker_events_scope_seq ON runner_broker_events(scope, seq DESC);
CREATE INDEX IF NOT EXISTS runner_broker_events_scope_created ON runner_broker_events(scope, created);
CREATE TABLE IF NOT EXISTS runner_broker_attempts (
  seq bigserial UNIQUE NOT NULL, job text NOT NULL, scope text NOT NULL,
  attempt int NOT NULL, worker text NOT NULL DEFAULT '',
  started timestamptz NOT NULL DEFAULT clock_timestamp(), ended timestamptz,
  outcome text NOT NULL DEFAULT '',
  execution_id uuid NOT NULL,
  PRIMARY KEY(scope, execution_id, attempt)
);
-- Old installations keyed history by logical job only. Link retained rows to
-- the current job only when the attempt started during its lifetime. Group
-- older, orphaned rows separately; already overwritten history is unrecoverable.
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid='runner_broker_attempts'::regclass
                 AND attname='execution_id' AND NOT attisdropped) THEN
    ALTER TABLE runner_broker_attempts ADD COLUMN execution_id uuid;
    UPDATE runner_broker_attempts a SET execution_id=j.execution_id FROM runner_broker_jobs j
      WHERE j.scope=a.scope AND j.id=a.job AND j.created<=a.started;
    WITH legacy AS (SELECT scope,job,gen_random_uuid() AS execution_id
                    FROM runner_broker_attempts WHERE execution_id IS NULL GROUP BY scope,job)
    UPDATE runner_broker_attempts a SET execution_id=l.execution_id FROM legacy l
      WHERE a.execution_id IS NULL AND a.scope=l.scope AND a.job=l.job;
    ALTER TABLE runner_broker_attempts DROP CONSTRAINT runner_broker_attempts_pkey,
      ADD PRIMARY KEY(scope, execution_id, attempt);
  END IF;
END $$;
ALTER TABLE runner_broker_attempts ADD COLUMN IF NOT EXISTS workflow_uid text;
ALTER TABLE runner_broker_attempts ADD COLUMN IF NOT EXISTS node_name text;
ALTER TABLE runner_broker_attempts ADD COLUMN IF NOT EXISTS authorized_at timestamptz;
UPDATE runner_broker_attempts a SET workflow_uid=j.request->'workflow'->>'uid',node_name=j.request->>'node'
 FROM runner_broker_jobs j WHERE a.scope=j.scope AND a.execution_id=j.execution_id AND a.workflow_uid IS NULL;
CREATE INDEX IF NOT EXISTS runner_broker_attempts_node ON runner_broker_attempts(scope,workflow_uid,node_name,seq DESC);
CREATE INDEX IF NOT EXISTS runner_broker_attempts_scope_job ON runner_broker_attempts(scope, job, seq DESC);
CREATE INDEX IF NOT EXISTS runner_broker_attempts_scope_seq ON runner_broker_attempts(scope, seq DESC);
CREATE INDEX IF NOT EXISTS runner_broker_attempts_scope_started ON runner_broker_attempts(scope, started);`

// Migrate initializes the broker tables in a dedicated PostgreSQL database.
func Migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1771685703)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	return tx.Commit()
}

type submission struct {
	RetryPolicy    string            `json:"retryPolicy,omitempty"`
	OperationKey   string            `json:"operationKey,omitempty"`
	Workflow       api.WorkflowRef   `json:"workflow"`
	Node           string            `json:"node"`
	Retry          int               `json:"retry"`
	Task           api.JobTemplate   `json:"task"`
	Capabilities   []string          `json:"capabilities"`
	TimeoutSeconds int               `json:"timeoutSeconds"`
	Inputs         map[string][]byte `json:"inputs,omitempty"`
	// Credentials names the broker credentials to inject at claim time. Only
	// the names travel with the submission; values never do.
	Credentials []string `json:"credentials,omitempty"`
	// ServiceAccount is the workflow's spec.serviceAccountName, Template the
	// WorkflowTemplate, ClusterWorkflowTemplate or CronWorkflow that started
	// the workflow and Creator the user who submitted it. The plugin forwards
	// them so a credential can restrict itself to specific ones; an empty
	// value (a plugin or controller that does not send it) matches nothing.
	ServiceAccount string `json:"serviceAccount,omitempty"`
	Template       string `json:"template,omitempty"`
	Creator        string `json:"creator,omitempty"`
}

type outcome struct {
	Evidence  string            `json:"evidence,omitempty"`
	Result    *api.Result       `json:"result,omitempty"`
	Artifacts map[string][]byte `json:"artifacts,omitempty"`
}

func (s *Server) lock(ctx context.Context, tx *sql.Tx) error {
	start := time.Now()
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1771685703))`, s.scope)
	// The statement returns once the lock is granted, so its duration is the
	// pool's lock wait plus one round trip. It is one pool-scoped number, not
	// a per-scope label.
	s.scheduling.observeLock(time.Since(start))
	return err
}

func (s *Server) expire(ctx context.Context, tx *sql.Tx) (int64, error) {
	r, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET
		result=jsonb_build_object('phase','Error','message',CASE WHEN deadline<=clock_timestamp() THEN 'remote deadline expired'
		WHEN interest<=clock_timestamp() THEN 'Argo stopped polling the remote step' WHEN request->>'retryPolicy'='none' THEN 'worker lease lost; outcome uncertain; retry disabled' ELSE 'runner attempts exhausted' END),
		finished=clock_timestamp(),worker_reported=false
		WHERE scope=$1 AND result IS NULL AND (deadline<=clock_timestamp() OR interest<=clock_timestamp() OR ((attempt >= $2 OR request->>'retryPolicy'='none') AND lease<=clock_timestamp()))`, s.scope, api.MaxAttempts)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	// An attempt whose job ended without reporting a result is closed as
	// expired, so its history never reads as still running.
	if _, err := tx.ExecContext(ctx, `UPDATE runner_broker_attempts a SET ended=clock_timestamp(), outcome=$2
		FROM runner_broker_jobs j
		WHERE a.scope=$1 AND a.scope=j.scope AND a.execution_id=j.execution_id AND a.ended IS NULL AND j.result IS NOT NULL`, s.scope, attemptExpired); err != nil {
		return 0, err
	}
	return n, nil
}

// interestRefreshThreshold returns how many seconds of remaining interest
// justify skipping an UPDATE on a 5-second plugin status poll. Short windows
// (such as tests) always refresh; production windows (e.g. 900s) refresh only
// once a third of the window has elapsed.
func interestRefreshThreshold(window int) int {
	if window <= 30 {
		return window
	}
	return (window * 2) / 3
}

// loadOutcome reads the finished result and output artifacts for a completed job.
func (s *Server) loadOutcome(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, id string, attempt int, result []byte) (outcome, error) {
	var out outcome
	if len(result) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(result, &out.Result); err != nil {
		return outcome{}, err
	}
	if out.Result.Phase == api.PhaseSucceeded {
		rows, err := q.QueryContext(ctx, `SELECT name,content FROM runner_broker_outputs WHERE job=$1 AND attempt=$2`, id, attempt)
		if err != nil {
			return outcome{}, err
		}
		defer func() { _ = rows.Close() }()
		out.Artifacts = map[string][]byte{}
		for rows.Next() {
			var name string
			var data []byte
			if err := rows.Scan(&name, &data); err != nil {
				return outcome{}, err
			}
			out.Artifacts[name] = data
		}
		if err := rows.Err(); err != nil {
			return outcome{}, err
		}
	}
	return out, nil
}

// submit records a submission or refreshes the interest of an identical one.
// The plugin polls it every few seconds for every running remote node, so the
// frequent refresh path avoids transactions, row locks, and redundant writes
// while interest is still fresh; the scope-wide advisory lock is taken only
// when a new job is inserted.
func (s *Server) submit(ctx context.Context, in submission) (outcome, error) {
	id := api.HashToken(fmt.Sprintf("%s\x00%s\x00%s\x00%d", s.scope, in.Workflow.UID, in.Node, in.Retry))
	raw, err := json.Marshal(in)
	if err != nil {
		return outcome{}, err
	}
	hash := api.BodyHash(raw)

	// Fast lock-free path for existing jobs (the common 5-second plugin poll).
	var (
		fingerprint                            string
		result                                 []byte
		attempt, grant                         int
		needsRefresh, lost, uncertain, expired bool
	)
	threshold := interestRefreshThreshold(s.interestSeconds)
	err = s.db.QueryRowContext(ctx, `SELECT fingerprint, result, attempt, (interest <= clock_timestamp() + make_interval(secs=>$3)),coalesce(lease<=clock_timestamp(),false),worker_reported IS FALSE,
		retry_grant,deadline<=clock_timestamp() OR interest<=clock_timestamp()
		FROM runner_broker_jobs WHERE id=$1 AND scope=$2`, id, s.scope, threshold).
		Scan(&fingerprint, &result, &attempt, &needsRefresh, &lost, &uncertain, &grant, &expired)
	if err == nil {
		if fingerprint != hash {
			return outcome{}, errConflict
		}
		if len(result) > 0 {
			out, err := s.loadOutcome(ctx, s.db, id, attempt, result)
			out.Evidence = in.evidence(s.scope, id, attempt, uncertain, true, "")
			return out, err
		}
		if needsRefresh {
			if _, err = s.db.ExecContext(ctx, `UPDATE runner_broker_jobs SET interest=clock_timestamp()+make_interval(secs=>$3) WHERE id=$1 AND scope=$2 AND result IS NULL`, id, s.scope, s.interestSeconds); err != nil {
				return outcome{}, err
			}
		}
		return outcome{Evidence: in.evidence(s.scope, id, attempt, lost, false, lostRetryState(in.RetryPolicy, attempt, grant, expired))}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return outcome{}, err
	}

	// New submission: check credential allowlists before queueing so disallowed
	// steps fail fast with the reason in the node message.
	if len(in.Credentials) > 0 {
		if err := s.checkCredentialAccess(ctx, &in); err != nil {
			return outcome{}, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return outcome{}, err
	}
	defer func() { _ = tx.Rollback() }()
	// A concurrent submit may be inserting this very job: it holds the
	// scope lock until it commits, so look again once the lock is ours.
	if err := s.lock(ctx, tx); err != nil {
		return outcome{}, err
	}
	const selectJob = `SELECT fingerprint,result,attempt FROM runner_broker_jobs WHERE id=$1 AND scope=$2 FOR UPDATE`
	err = tx.QueryRowContext(ctx, selectJob, id, s.scope).Scan(&fingerprint, &result, &attempt)
	inserted := false
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL`, s.scope).Scan(&count); err != nil {
			return outcome{}, err
		}
		if count >= s.maxQueued {
			return outcome{}, errCapacity
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO runner_broker_jobs(id,scope,request,fingerprint,capabilities,deadline,interest)
		VALUES($1,$2,$3,$4,$5,clock_timestamp()+make_interval(secs=>$6),clock_timestamp()+make_interval(secs=>$7))`, id, s.scope, string(raw), hash, textArray(in.Capabilities), in.TimeoutSeconds, s.interestSeconds)
		inserted = err == nil
	case err != nil:
		return outcome{}, err
	case fingerprint != hash:
		return outcome{}, errConflict
	case len(result) == 0:
		_, err = tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET interest=clock_timestamp()+make_interval(secs=>$2) WHERE id=$1`, id, s.interestSeconds)
	}
	if err != nil {
		return outcome{}, err
	}
	out, err := s.loadOutcome(ctx, tx, id, attempt, result)
	if err != nil {
		return outcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return outcome{}, err
	}
	if inserted {
		s.notifyWorkCluster(ctx)
	}
	return out, nil
}

func (s *Server) touchWorker(ctx context.Context, worker string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE runner_broker_workers SET last_seen=clock_timestamp()
		WHERE id=$1 AND scope=$2 AND (last_seen IS NULL OR last_seen < clock_timestamp() - interval '15 seconds')`, worker, s.scope)
	return err
}

// claimable is what makes a job eligible for worker $2 of scope $1, in the
// lock-free probe and in the locked recheck alike: queued, with attempts
// left, inside its deadline and interest window, free of a live lease, not
// waiting for a credential retry, and matched by the active worker's
// labels. $3 is api.MaxAttempts. One predicate for both reads is what lets
// a claim lock and recheck the exact job it examined.
const claimable = `j.scope=$1 AND j.result IS NULL AND j.attempt<$3 AND j.deadline>clock_timestamp() AND j.interest>clock_timestamp()
AND (j.attempt=0 OR COALESCE(j.request->>'retryPolicy','automatic')='automatic' OR (j.request->>'retryPolicy'='manual' AND j.retry_grant=j.attempt))
AND (j.lease IS NULL OR j.lease<=clock_timestamp()) AND (j.retry_at IS NULL OR j.retry_at<=clock_timestamp())
AND j.capabilities <@ w.labels AND w.id=$2 AND w.scope=$1 AND w.active AND NOT w.draining`

const candidateJoin = `FROM runner_broker_jobs j JOIN runner_broker_workers w ON w.id=$2 AND w.scope=$1`

// claimCandidate is the first job a worker may claim, as read outside any
// lock. credentials are the names the job requests; a claim unwraps their
// data keys before it takes the pool lock.
type claimCandidate struct {
	id string
	// attempt is the job's attempt count when the claim examined it: a job
	// that was claimed and released since then is not the same candidate.
	attempt     int
	credentials []string
}

// claim hands the worker one job it may run, or nil when there is none for
// it right now. Each pass examines the first eligible job: it unwraps any
// key-management-wrapped data key before taking the pool lock, then locks,
// rechecks that exact job, and claims, fails or delays it. A pass that fails
// or delays a job, or finds a credential changed since it was unwrapped, looks
// again, so a job whose credentials cannot be read never holds back the
// jobs behind it.
func (s *Server) claim(ctx context.Context, worker string) (*api.JobSpec, error) {
	s.scheduling.claims.Add(1)
	for range maxClaimPasses {
		job, more, err := s.claimPass(ctx, worker)
		if err != nil || job != nil {
			return job, err
		}
		if !more {
			break
		}
	}
	s.scheduling.emptyClaims.Add(1)
	return nil, nil
}

// claimPass examines the first job the worker may claim. more reports that
// the pass changed the queue, or found the candidate changed under it, so
// another pass may find work.
func (s *Server) claimPass(ctx context.Context, worker string) (job *api.JobSpec, more bool, err error) {
	cand, err := s.claimCandidate(ctx, worker)
	if err != nil || cand.id == "" {
		return nil, false, err
	}
	// Remote work stays outside every transaction: unwrapping the
	// candidate's data keys now leaves the locked section below with local
	// decryptions alone.
	if c := s.cipher.Load(); c != nil && c.wrapper != nil && len(cand.credentials) > 0 {
		if err := s.prewarmCandidate(ctx, cand.credentials); err != nil {
			return s.credentialRetryPass(ctx, worker, cand, err)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	txStart := time.Now()
	defer func() {
		s.scheduling.observeTransaction(time.Since(txStart))
		_ = tx.Rollback()
	}()
	if err := s.lock(ctx, tx); err != nil {
		return nil, false, err
	}
	var allowed, draining bool
	if err := tx.QueryRowContext(ctx, `SELECT active, draining FROM runner_broker_workers WHERE id=$1 AND scope=$2 FOR SHARE`, worker, s.scope).Scan(&allowed, &draining); err != nil {
		return nil, false, err
	}
	if !allowed {
		return nil, false, errProof
	}
	if draining {
		return nil, false, tx.Commit()
	}
	room, err := s.hasRoom(ctx, tx, worker)
	if err != nil {
		return nil, false, err
	}
	if !room {
		return nil, false, tx.Commit()
	}
	// The pool lock serialises claims, so only a result or a completion can
	// have touched the candidate since the probe. The row is rechecked
	// against the same eligibility, with the worker's current labels, and
	// locked for the rest of the transaction.
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT j.request `+candidateJoin+` WHERE `+claimable+` AND j.id=$4 AND j.attempt=$5 FOR UPDATE OF j`, s.scope, worker, api.MaxAttempts, cand.id, cand.attempt).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		// Claimed, finished, expired or delayed since the probe: look again.
		return nil, true, tx.Commit()
	}
	if err != nil {
		return nil, false, err
	}
	var in submission
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, false, err
	}
	job = &api.JobSpec{Token: api.RandomHex(32)}
	job.Workflow, job.NodeID, job.Task, job.RunnerID, job.Pool = in.Workflow, in.Node, in.Task, worker, s.pool
	if len(in.Credentials) > 0 {
		// The values join the claim response only. A request that can never
		// be satisfied fails here without an attempt, instead of occupying a
		// worker. A credential that cannot be read right now releases the
		// lock before the job is delayed; a database failure or a cancelled
		// claim leaves the job as it was.
		if err := s.injectCredentials(ctx, tx, job, &in); err != nil {
			var rejected *rejectedJob
			if errors.As(err, &rejected) {
				return nil, true, s.failQueued(ctx, tx, cand.id, rejected.message)
			}
			_ = tx.Rollback()
			return s.credentialRetryPass(ctx, worker, cand, err)
		}
	}
	// A claim ends any credential delay the job accumulated. The deadline and
	// the interest window are checked once more in the same statement, as
	// time passes while the credentials are resolved.
	var executionID string
	err = tx.QueryRowContext(ctx, `UPDATE runner_broker_jobs SET attempt=attempt+1, worker=$2, token=$3, lease=LEAST(deadline,clock_timestamp()+make_interval(secs=>$4)),logs=''::bytea,log_bytes=0,
	blocked_reason='', retry_at=NULL
	WHERE scope=$1 AND id=$5 AND result IS NULL AND deadline>clock_timestamp() AND interest>clock_timestamp()
	RETURNING id,attempt,deadline,execution_id`, s.scope, worker, api.HashToken(job.Token), leaseSeconds, cand.id).Scan(&job.ID, &job.Attempt, &job.Deadline, &executionID)
	if errors.Is(err, sql.ErrNoRows) {
		// The job expired while its credentials were resolved: it is left for
		// maintenance to end, like any other queued job past its time.
		return nil, true, tx.Commit()
	}
	if err != nil {
		return nil, false, err
	}
	job.OperationID = in.operationID(s.scope)
	job.AttemptID = fmt.Sprintf("%s:%d", executionID, job.Attempt)
	// No previous artifacts or attempts exist on a first claim, even when
	// this logical job was pruned and submitted again.
	if job.Attempt > 1 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM runner_broker_outputs WHERE job=$1 AND attempt<$2`, job.ID, job.Attempt); err != nil {
			return nil, false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt<$2`, job.ID, job.Attempt); err != nil {
			return nil, false, err
		}
		if err := closeOpenAttempts(ctx, tx, s.scope, job.ID, attemptAbandoned); err != nil {
			return nil, false, err
		}
	}
	// The claim is one attempt in the job's history, recorded in the same
	// transaction, so a rolled-back claim leaves no attempt behind.
	if err := startAttempt(ctx, tx, s.scope, job.ID, executionID, job.Attempt, worker, in.Workflow.UID, in.Node); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return job, false, nil
}

// hasRoom reports whether worker, whose row the caller holds FOR SHARE, may
// take a job now: the pool is below its concurrency and the worker holds no
// live lease.
func (s *Server) hasRoom(ctx context.Context, tx *sql.Tx, worker string) (bool, error) {
	var count, owned int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE worker=$2) FROM runner_broker_jobs WHERE scope=$1 AND result IS NULL AND lease>clock_timestamp()`, s.scope, worker).Scan(&count, &owned); err != nil {
		return false, err
	}
	return count < s.concurrency && owned == 0, nil
}

// claimCandidate returns the first job the worker may claim with the names
// of the credentials it requests, reading outside any lock: an idle worker
// polling /claim neither waits for the pool advisory lock nor takes a row
// lock. The pass that follows rechecks the job under the lock, so nothing
// here has to be exact.
func (s *Server) claimCandidate(ctx context.Context, worker string) (claimCandidate, error) {
	var (
		cand     claimCandidate
		credJSON []byte
	)
	err := s.db.QueryRowContext(ctx, `SELECT j.id, j.attempt, coalesce(j.request->'credentials', '[]'::jsonb) `+candidateJoin+` WHERE `+claimable+` ORDER BY j.created, j.id LIMIT 1`, s.scope, worker, api.MaxAttempts).Scan(&cand.id, &cand.attempt, &credJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return claimCandidate{}, nil
	}
	if err != nil {
		return claimCandidate{}, err
	}
	// A submission's credential names are validated when it is queued; a list
	// that does not decode is left to the locked pass, which reads the whole
	// request.
	_ = json.Unmarshal(credJSON, &cand.credentials)
	return cand, nil
}

// failQueued terminates a job the broker selected but can never hand out,
// such as one that requests a credential the pool does not hold. The row is
// locked and has no result, so the failure is written exactly once. Nothing
// ran for the job, so it keeps the attempts it had. Committing lets the
// worker's claim move on to the next job.
func (s *Server) failQueued(ctx context.Context, tx *sql.Tx, jobID, message string) error {
	result, err := json.Marshal(api.Result{Phase: api.PhaseError, Message: message})
	if err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET result=$3, finished=clock_timestamp(), worker_reported=false, blocked_reason='', retry_at=NULL
	WHERE scope=$1 AND id=$2 AND result IS NULL`, s.scope, jobID, string(result))
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errConflict
	}
	// Nothing ran for the job, so it adds no attempt; an attempt that was
	// already open when its lease ran out is closed rather than left running.
	if err := closeOpenAttempts(ctx, tx, s.scope, jobID, attemptAbandoned); err != nil {
		return err
	}
	return tx.Commit()
}

const live = `scope=$1 AND id=$2 AND worker=$3 AND token=$4 AND result IS NULL AND lease>clock_timestamp()
AND deadline>clock_timestamp() AND interest>clock_timestamp()
AND EXISTS (SELECT 1 FROM runner_broker_workers WHERE id=$3 AND scope=$1 AND active)`

// appendLog stores one ordered chunk of a live job attempt's log in
// runner_broker_log_chunks. A chunk extends the log (its offset equals the
// bytes stored so far) or repeats, byte for byte, a chunk already stored at
// that offset, so a retried request never duplicates output. A gap, a
// diverging retry or a log past maxLogBytes is a conflict. The job row is
// locked first, which keeps the stored length consistent with the insert.
func (s *Server) appendLog(ctx context.Context, job, worker, token string, offset int64, data []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var attempt int
	var legacyLen, total int64
	err = tx.QueryRowContext(ctx, `SELECT attempt,octet_length(logs),log_bytes FROM runner_broker_jobs WHERE `+live+` FOR UPDATE`, s.scope, job, worker, api.HashToken(token)).Scan(&attempt, &legacyLen, &total)
	if errors.Is(err, sql.ErrNoRows) {
		return errConflict
	}
	if err != nil {
		return err
	}
	if total == 0 {
		// Reconcile once if an in-flight job accumulated chunks before log_bytes existed.
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(octet_length(data)),0) FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt=$2`, job, attempt).Scan(&total); err != nil {
			return err
		}
		if total == 0 && legacyLen > 0 {
			// An attempt that started before the chunk table existed keeps its log
			// in the legacy column; move it so the table is the single source.
			var legacy []byte
			if err := tx.QueryRowContext(ctx, `SELECT logs FROM runner_broker_jobs WHERE id=$1`, job).Scan(&legacy); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO runner_broker_log_chunks(job_id,attempt,offset_bytes,data) VALUES($1,$2,0,$3)`, job, attempt, legacy); err != nil {
				return err
			}
			total = int64(len(legacy))
			if _, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET log_bytes=$2 WHERE id=$1`, job, total); err != nil {
				return err
			}
		} else if total > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET log_bytes=$2 WHERE id=$1`, job, total); err != nil {
				return err
			}
		}
	}
	switch {
	case offset == total:
		newTotal := total + int64(len(data))
		if newTotal > maxLogBytes {
			return errConflict
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO runner_broker_log_chunks(job_id,attempt,offset_bytes,data) VALUES($1,$2,$3,$4)`, job, attempt, offset, data); err != nil {
			return err
		}
		if len(data) > 0 {
			_, err = tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET log_bytes=$2 WHERE id=$1`, job, newTotal)
		}
	case offset < total:
		var stored []byte
		err = tx.QueryRowContext(ctx, `SELECT data FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt=$2 AND offset_bytes=$3`, job, attempt, offset).Scan(&stored)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !bytes.Equal(stored, data)) {
			return errConflict
		}
	default:
		return errConflict
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// logRange reads up to limit bytes of a job attempt's log starting at from,
// and the log's total length. knownTotal carries runner_broker_jobs.log_bytes
// so steady-state reads avoid scanning every prior chunk with SUM(octet_length).
func (s *Server) logRange(ctx context.Context, job string, attempt int, knownTotal, from, limit int64) ([]byte, int64, error) {
	total := knownTotal
	if total == 0 {
		if err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(octet_length(data)),0) FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt=$2`, job, attempt).Scan(&total); err != nil {
			return nil, 0, err
		}
		if total == 0 {
			var legacy []byte
			err := s.db.QueryRowContext(ctx, `SELECT substring(logs FROM ($2::int + 1) FOR $3::int), octet_length(logs) FROM runner_broker_jobs WHERE id=$1 AND scope=$4`, job, from, limit, s.scope).Scan(&legacy, &total)
			return legacy, total, err
		}
	}
	if from >= total {
		return nil, total, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT offset_bytes, data FROM runner_broker_log_chunks
	WHERE job_id=$1 AND attempt=$2 AND offset_bytes < $3 AND offset_bytes + octet_length(data) > $4 ORDER BY offset_bytes`, job, attempt, from+limit, from)
	if err != nil {
		return nil, total, err
	}
	defer func() { _ = rows.Close() }()
	var data []byte
	for rows.Next() {
		var start int64
		var chunk []byte
		if err := rows.Scan(&start, &chunk); err != nil {
			return nil, total, err
		}
		if start < from {
			chunk = chunk[from-start:]
		}
		// The last chunk selected may reach past the page: cut it at the limit.
		if room := limit - int64(len(data)); int64(len(chunk)) > room {
			chunk = chunk[:room]
		}
		data = append(data, chunk...)
	}
	return data, total, rows.Err()
}

func (s *Server) heartbeat(ctx context.Context, worker string, in api.HeartbeatRequest) (bool, error) {
	r, err := s.db.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=LEAST(deadline,clock_timestamp()+make_interval(secs=>$5)) WHERE `+live, s.scope, in.JobID, worker, api.HashToken(in.Token), leaseSeconds)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func (s *Server) complete(ctx context.Context, worker string, in api.ResultRequest) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	args := []any{s.scope, in.JobID, worker, api.HashToken(in.Token)}
	var raw, old []byte
	var attempt int
	var fresh bool
	err = tx.QueryRowContext(ctx, `SELECT request,result,attempt,(lease>clock_timestamp() AND interest>clock_timestamp() AND deadline>clock_timestamp()) FROM runner_broker_jobs
	WHERE scope=$1 AND id=$2 AND worker=$3 AND token=$4 AND EXISTS (SELECT 1 FROM runner_broker_workers WHERE id=$3 AND active) FOR UPDATE`, args...).Scan(&raw, &old, &attempt, &fresh)
	if errors.Is(err, sql.ErrNoRows) {
		return errConflict
	}
	if err != nil {
		return err
	}
	result, err := json.Marshal(in.Result)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		var previous api.Result
		if err := json.Unmarshal(old, &previous); err != nil {
			return err
		}
		canonical, err := json.Marshal(previous)
		if err != nil {
			return err
		}
		if bytes.Equal(canonical, result) {
			return tx.Commit()
		}
		return errConflict
	}
	if !fresh {
		return errConflict
	}
	var request submission
	if err := json.Unmarshal(raw, &request); err != nil {
		return err
	}
	declared := map[string]bool{}
	for _, p := range request.Task.Outputs.Parameters {
		declared[p.Name] = true
	}
	for _, p := range in.Result.OutputParameters {
		if !declared[p.Name] {
			return errConflict
		}
		delete(declared, p.Name)
	}
	if in.Result.Phase == api.PhaseSucceeded {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_outputs WHERE job=$1 AND attempt=$2`, in.JobID, attempt).Scan(&count); err != nil {
			return err
		}
		if len(declared) > 0 || count != len(request.Task.Outputs.Artifacts) {
			return errConflict
		}
	}
	r, err := tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET result=$5,finished=clock_timestamp(),worker_reported=true WHERE `+live, append(args, string(result))...)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errConflict
	}
	if err := finishAttempt(ctx, tx, s.scope, in.JobID, attempt, in.Result.Phase); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifyWorkCluster(ctx)
	return nil
}
