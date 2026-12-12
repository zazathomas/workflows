package broker

import (
	"context"
	"database/sql"
	"encoding/json"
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
// decrypted delays the job, for the worker that asked. The caller must have
// released the pool lock.
func (s *Server) credentialRetryPass(ctx context.Context, worker string, cand claimCandidate, err error) (*api.JobSpec, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	var unavailable *credentialUnavailable
	switch {
	case errors.Is(err, errCredentialNotCached):
		return nil, true, nil
	case errors.As(err, &unavailable):
		if err := s.delayJob(ctx, worker, cand, unavailable); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	default:
		return nil, false, err
	}
}

// delayJob postpones one job whose credentials worker could not decrypt.
// Under the pool lock it rechecks everything a claim checks before it acts
// on a job: the job is still the candidate the claim examined (attempts
// left, inside its deadline and interest window, no live lease, not already
// waiting, matched by the labels of a worker that is active and not
// draining), the worker has a free slot, and the credential that failed is
// still stored as it was. It then applies the policy a claim applies, so a
// credential the pool does not hold, or one whose allowlists exclude the
// submission, fails the job instead of waiting behind a provider failure.
// Anything that changed since the claim examined the job is left for the
// next claim to examine afresh.
func (s *Server) delayJob(ctx context.Context, worker string, cand claimCandidate, fail *credentialUnavailable) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lock(ctx, tx); err != nil {
		return err
	}
	var (
		raw     []byte
		blocked string
	)
	err = tx.QueryRowContext(ctx, `SELECT j.request, j.blocked_reason `+candidateJoin+` WHERE `+claimable+` AND j.id=$4
	AND EXISTS (SELECT 1 FROM runner_broker_credentials WHERE scope=$1 AND name=$5 AND key_id=$6 AND wrapped_dek IS NOT DISTINCT FROM $7) FOR UPDATE OF j`,
		s.scope, worker, api.MaxAttempts, cand.id, fail.name, fail.keyID, fail.wrapped).Scan(&raw, &blocked)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	var in submission
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	rejected, err := s.credentialRejection(ctx, tx, &in)
	if err != nil {
		return err
	}
	if rejected != nil {
		return s.failQueued(ctx, tx, cand.id, rejected.message)
	}
	room, err := s.hasRoom(ctx, tx, worker)
	if err != nil {
		return err
	}
	if !room {
		return tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `UPDATE runner_broker_jobs SET blocked_reason=$3, retry_at=LEAST(deadline, clock_timestamp()+make_interval(secs=>$4)) WHERE scope=$1 AND id=$2`,
		s.scope, cand.id, fail.reason, retryWait(cand.id, blocked != "").Seconds())
	if err != nil {
		return err
	}
	return tx.Commit()
}

// credentialRejection returns why a submission can never receive the
// credentials it requested, or nil when the pool holds each of them and
// their allowlists admit the submission. It reads metadata alone, so it
// needs nothing decrypted and is safe to apply while a provider is failing.
func (s *Server) credentialRejection(ctx context.Context, tx *sql.Tx, in *submission) (*rejectedJob, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name, allowed_service_accounts, allowed_templates FROM runner_broker_credentials WHERE scope=$1 AND name=ANY($2)`, s.scope, textArray(in.Credentials))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	stored := map[string]CredentialMetadata{}
	for rows.Next() {
		var (
			name    string
			meta    CredentialMetadata
			allowed []string
		)
		if err := rows.Scan(&name, pgArray(&allowed), pgArray(&meta.AllowedTemplates)); err != nil {
			return nil, err
		}
		meta.Name, meta.AllowedServiceAccounts = name, allowed
		stored[name] = meta
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, name := range in.Credentials {
		meta, ok := stored[name]
		if !ok {
			return &rejectedJob{fmt.Sprintf("credential %q is not registered for this pool", name)}, nil
		}
		if err := credentialAllowed(meta, in); err != nil {
			return &rejectedJob{err.Error()}, nil
		}
	}
	return nil, nil
}

// retryWait is how long a job waits before its credentials are tried
// again: a first failure waits up to credentialRetryDelay, a repeated one up
// to credentialRetryMaxDelay. Up to half of that is subtracted, by a jitter
// fixed by the job ID, so the jobs of one workflow that fail together do not
// all retry at the same instant.
func retryWait(id string, repeated bool) time.Duration {
	base := uint64(credentialRetryDelay)
	if repeated {
		base = uint64(credentialRetryMaxDelay)
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return time.Duration(base/2 + h.Sum64()%(base/2))
}
