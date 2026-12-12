package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// A job can fail to receive its credentials for reasons that are not its
// own: the key management service does not answer, a key left the keyring, a
// row was sealed under a key the broker no longer holds. Such a job waits
// for a bounded time and the claim moves on to the jobs behind it. The wait
// consumes none of the job's attempts, and the job's deadline and interest
// window keep running, so a credential nobody repairs ends with the job
// expiring like any other queued job.
const (
	// credentialRetryDelay bounds the wait after a job's credentials first
	// fail to decrypt, and credentialRetryMaxDelay the wait after each
	// further failure.
	credentialRetryDelay    = 2 * time.Second
	credentialRetryMaxDelay = 30 * time.Second
	// maxClaimPasses bounds how many candidates one claim examines before it
	// returns empty-handed. A pass claims, fails or delays one job, or
	// retries one whose credential changed under it.
	maxClaimPasses = 64
)

// prewarmTimeout bounds each call the claim path makes to the key
// management service. It is shorter than the request timeout of a claim, so
// a provider that hangs is reported as a failure of this job's credential,
// and the job is delayed, before the request itself runs out of time.
var prewarmTimeout = 5 * time.Second

// The reason a delayed job carries in the fleet view. Each is a fixed text
// that names neither a credential nor a value.
const (
	// blockedReasonProvider: the key management service did not return a
	// data key.
	blockedReasonProvider = "credential provider unavailable"
	// blockedReasonKey: a stored row could not be opened with the keys the
	// broker holds.
	blockedReasonKey = "credential key unavailable"
)

// credentialUnavailable reports a credential whose entries could not be
// decrypted for a reason outside the job. The job that requested it is
// delayed, never failed. The error text carries the reason alone: the cause
// is a provider's or a cipher's message and is reachable through Unwrap only.
type credentialUnavailable struct {
	reason string
	// name, keyID and wrapped identify the stored row that failed, so that
	// a delay is recorded only while the credential is still stored as it was.
	name    string
	keyID   string
	wrapped []byte
	cause   error
}

func (e *credentialUnavailable) Error() string {
	return fmt.Sprintf("credential %q is unavailable: %s", e.name, e.reason)
}

func (e *credentialUnavailable) Unwrap() error { return e.cause }

// prewarmCandidate unwraps the data keys of a candidate's credentials
// outside every transaction and within prewarmTimeout.
func (s *Server) prewarmCandidate(ctx context.Context, names []string) error {
	bounded, cancel := context.WithTimeout(ctx, prewarmTimeout)
	defer cancel()
	return s.prewarmCredentials(bounded, names)
}

// credentialRetryPass settles a candidate whose credentials could not be
// read. A cancelled claim records nothing and returns the cancellation; a
// database error is returned as it is; a credential that changed since the
// candidate was unwrapped is unwrapped again; a credential that cannot be
// decrypted delays the job. The caller must have released the pool lock.
func (s *Server) credentialRetryPass(ctx context.Context, cand claimCandidate, err error) (*api.JobSpec, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	var unavailable *credentialUnavailable
	switch {
	case errors.Is(err, errCredentialNotCached):
		return nil, true, nil
	case errors.As(err, &unavailable):
		return nil, true, s.delayJob(ctx, cand, unavailable)
	default:
		return nil, false, err
	}
}

// delayJob postpones one job whose credentials could not be decrypted. Under
// the pool lock it checks that the job is still what the claim examined —
// queued, unexpired, free of a live lease and not already waiting — and that
// the credential that failed is still stored as it was. A job or credential
// that changed in the meantime is left for the next claim to examine afresh.
func (s *Server) delayJob(ctx context.Context, cand claimCandidate, fail *credentialUnavailable) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lock(ctx, tx); err != nil {
		return err
	}
	var blocked string
	err = tx.QueryRowContext(ctx, `SELECT blocked_reason FROM runner_broker_jobs WHERE `+waiting+`
	AND EXISTS (SELECT 1 FROM runner_broker_credentials WHERE scope=$1 AND name=$4 AND key_id=$5 AND wrapped_dek IS NOT DISTINCT FROM $6) FOR UPDATE`,
		s.scope, cand.id, api.MaxAttempts, fail.name, fail.keyID, fail.wrapped).Scan(&blocked)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET blocked_reason=$3, retry_at=LEAST(deadline, clock_timestamp()+make_interval(secs=>$4)) WHERE scope=$1 AND id=$2`,
		s.scope, cand.id, fail.reason, retryWait(cand.id, blocked != "").Seconds())
	if err != nil {
		return err
	}
	return tx.Commit()
}

// waiting is what keeps a job a candidate for a credential delay, checked
// under the pool lock: $1 is the scope, $2 the job ID and $3
// api.MaxAttempts. A job that was claimed, finished or expired since the
// claim examined it, or that another replica delayed meanwhile, no longer
// matches.
const waiting = `scope=$1 AND id=$2 AND result IS NULL AND attempt<$3 AND deadline>clock_timestamp() AND interest>clock_timestamp()
AND (lease IS NULL OR lease<=clock_timestamp()) AND (retry_at IS NULL OR retry_at<=clock_timestamp())`

// retryWait is how long a job waits before its credentials are tried
// again: a first failure waits up to credentialRetryDelay, a repeated one up
// to credentialRetryMaxDelay. Up to half of that is subtracted, by a jitter
// fixed by the job ID, so the jobs of one workflow that fail together do not
// all retry at the same instant.
func retryWait(id string, repeated bool) time.Duration {
	base := credentialRetryDelay
	if repeated {
		base = credentialRetryMaxDelay
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return base/2 + time.Duration(h.Sum32()%uint32(base/2))
}
