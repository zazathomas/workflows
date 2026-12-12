package broker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// Administrative events and attempt history are additive PostgreSQL records.
// An event is one decision: who asked for it, under which broker identity, on
// which target, how it ended and why. An attempt is one claim of a job. Both
// are pool-scoped and are never joined to a credential value, a request body,
// a header or a log: the fields below are the whole record.
const (
	// DefaultAuditRetentionDays is how long events and attempt metadata are
	// kept when AuditRetentionDays is not configured.
	DefaultAuditRetentionDays = 30
	// correlationHeader carries the identifier argo-server generated for the
	// change it forwarded. The broker records it, never the rest of the request.
	correlationHeader = "X-Argo-Correlation-ID"
	// maxAuditActorBytes bounds the forwarded operator attribution.
	maxAuditActorBytes = 128
	// maxCorrelationBytes bounds a correlation identifier.
	maxCorrelationBytes = 64
	// maxAuditFieldBytes bounds every other free-text audit field.
	maxAuditFieldBytes = 256
	// auditPageDefault is how many records one read returns when the caller
	// names no limit, and auditPageMax is the largest page it may ask for.
	auditPageDefault = 200
	auditPageMax     = 1000
	// auditPruneBatch bounds one deletion statement of a maintenance pass, and
	// auditPrunePasses bounds how many batches one pass runs.
	auditPruneBatch  = 1000
	auditPrunePasses = 10
)

// The identity a decision was authenticated as, which is kept apart from the
// actor argo-server or the CLI forwarded.
const (
	// identityBrokerAdmin is a bearer token from the broker's admin API.
	identityBrokerAdmin = "broker-admin"
	// identityJoinToken is a single-use enrollment token.
	identityJoinToken = "join-token"
	// identityBroker is the broker process itself, such as a keyring reload.
	identityBroker = "broker"
)

// The outcome of a decision. A denial is recorded separately from the
// mutation it refused, and a mutation that did not commit records no success.
const (
	outcomeSuccess = "success"
	outcomeDenied  = "denied"
	outcomeFailed  = "failed"
)

// The operations an audit event can carry.
const (
	opWorkerEnrol         = "worker.enrol"
	opWorkerDrain         = "worker.drain"
	opWorkerResume        = "worker.resume"
	opWorkerRevoke        = "worker.revoke"
	opWorkerDelete        = "worker.delete"
	opTokenMint           = "token.mint"
	opTokenRevoke         = "token.revoke"
	opTokenList           = "token.list"
	opCredentialPut       = "credential.put"
	opCredentialRead      = "credential.read"
	opCredentialDelete    = "credential.delete"
	opCredentialRekey     = "credential.rekey"
	opCredentialKeyReload = "credential.key.reload"
	opFleetRead           = "fleet.read"
	opLogsRead            = "logs.read"
	opAuditRead           = "audit.read"
)

// The outcome of one attempt in a job's history. A phase the broker wrote is
// recorded as it is; anything else is not copied into the history.
const (
	attemptRunning   = "running"
	attemptAbandoned = "abandoned"
	attemptExpired   = "expired"
	attemptUnknown   = "unknown"
)

// AuditEvent is one recorded administrative decision. Sequence orders events
// within a pool and is the cursor for paging.
type AuditEvent struct {
	Sequence    int64     `json:"sequence"`
	Time        time.Time `json:"time"`
	Operation   string    `json:"operation"`
	Outcome     string    `json:"outcome"`
	Identity    string    `json:"identity"`
	Actor       string    `json:"actor,omitempty"`
	Target      string    `json:"target,omitempty"`
	Correlation string    `json:"correlation,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	Detail      string    `json:"detail,omitempty"`
}

// AuditEventList is one bounded page of a pool's events, newest first. Next is
// the cursor to pass as Before for the following, older page; it is omitted
// when this page is the last one.
type AuditEventList struct {
	Namespace string       `json:"namespace"`
	Pool      string       `json:"pool"`
	Events    []AuditEvent `json:"events"`
	Next      int64        `json:"next,omitempty"`
}

// AttemptRecord is one claim of one job. It is metadata alone: no logs, no
// outputs and no request are stored, so it can outlive both.
type AttemptRecord struct {
	Sequence int64      `json:"sequence"`
	Job      string     `json:"job"`
	Attempt  int        `json:"attempt"`
	Worker   string     `json:"worker,omitempty"`
	Started  time.Time  `json:"started"`
	Ended    *time.Time `json:"ended,omitempty"`
	Outcome  string     `json:"outcome"`
}

// AttemptList is one bounded page of a pool's attempt history, newest first.
// Next is the cursor to pass as Before for the following, older page.
type AttemptList struct {
	Namespace string          `json:"namespace"`
	Pool      string          `json:"pool"`
	Attempts  []AttemptRecord `json:"attempts"`
	Next      int64           `json:"next,omitempty"`
}

// AuditQuery bounds one read of events or attempt history. A zero Limit
// selects auditPageDefault; Before is an exclusive cursor on Sequence.
type AuditQuery struct {
	Limit     int
	Before    int64
	Operation string
	Outcome   string
	Job       string
}

// auditEvent is one event as it is written. Only its fields are stored;
// normalized bounds each of them before the insert.
type auditEvent struct {
	operation   string
	outcome     string
	identity    string
	actor       string
	target      string
	correlation string
	reason      string
	detail      string
}

func (e auditEvent) normalized() auditEvent {
	e.operation = sanitizeAuditText(e.operation, 64)
	e.outcome = sanitizeAuditText(e.outcome, 16)
	e.identity = sanitizeAuditText(e.identity, 32)
	e.actor = sanitizeAuditText(e.actor, maxAuditActorBytes)
	e.target = sanitizeAuditText(e.target, maxAuditFieldBytes)
	e.correlation = sanitizeCorrelation(e.correlation)
	e.reason = sanitizeAuditText(e.reason, maxAuditFieldBytes)
	e.detail = sanitizeAuditText(e.detail, maxAuditFieldBytes)
	return e
}

// sanitizeAuditText trims a value and drops control characters, so a header
// cannot forge lines in an exported record. It truncates at limit bytes.
func sanitizeAuditText(s string, limit int) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			continue
		}
		if b.Len() >= limit {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// sanitizeCorrelation accepts a bounded identifier of letters, digits, dots,
// dashes, underscores and colons. Any other value is dropped whole, so a
// malformed header never becomes a truncated lookalike.
func sanitizeCorrelation(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxCorrelationBytes {
		return ""
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == ':':
		default:
			return ""
		}
	}
	return s
}

// auditAttribution is what one HTTP request forwards about its caller: the
// operator's name and the correlation identifier, both already sanitized.
type auditAttribution struct {
	actor       string
	correlation string
}

type auditAttributionKey struct{}

// withAuditAttribution attaches the sanitized attribution headers of one
// admin request to the context its handlers use.
func withAuditAttribution(ctx context.Context, r *http.Request) context.Context {
	return context.WithValue(ctx, auditAttributionKey{}, auditAttribution{
		actor:       sanitizeAuditText(r.Header.Get(actorHeader), maxAuditActorBytes),
		correlation: sanitizeCorrelation(r.Header.Get(correlationHeader)),
	})
}

func auditAttributionFrom(ctx context.Context) auditAttribution {
	attr, _ := ctx.Value(auditAttributionKey{}).(auditAttribution)
	return attr
}

// auditWriter is satisfied by *sql.DB and *sql.Tx, so an event can join the
// transaction that makes the change it records.
type auditWriter interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// recordAuditEvent writes one event. When q is the transaction of a
// mutation, the event commits only if the mutation does, which is what keeps
// a rolled-back change from appearing as a success.
func recordAuditEvent(ctx context.Context, q auditWriter, scope string, e auditEvent) error {
	e = e.normalized()
	_, err := q.ExecContext(ctx, `INSERT INTO runner_broker_events(scope,operation,outcome,identity,actor,target,correlation,reason,detail)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		scope, e.operation, e.outcome, e.identity, e.actor, e.target, e.correlation, e.reason, e.detail)
	return err
}

// recordEvent records an event outside any mutation. It is used where a
// change spans many transactions, such as a rekey or a keyring reload.
func (s *Server) recordEvent(ctx context.Context, e auditEvent) error {
	if s.auditSink == nil {
		return nil
	}
	return recordAuditEvent(ctx, s.auditSink, s.scope, e)
}

// auditSinkFor returns the writer events go to. A database handle that was
// never opened, as a routing or reload test builds, has no driver and cannot
// record anything; a zero *sql.DB panics on access, so this one-time probe at
// construction is where that test double is told apart from a real handle.
func auditSinkFor(db *sql.DB) (sink auditWriter) {
	if db == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			sink = nil
		}
	}()
	if db.Driver() == nil {
		return nil
	}
	return db
}

// recordDenial records a refused admin request. It is best effort on purpose:
// failing to write the record must not change the authorization answer the
// caller receives. A server built without a usable database has no audit
// sink, so it records nothing.
func (s *Server) recordDenial(ctx context.Context, r *http.Request, needed Scope) {
	if s.auditSink == nil {
		return
	}
	rest, _ := strings.CutPrefix(r.URL.Path, AdminPathPrefix)
	attr := auditAttributionFrom(ctx)
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = recordAuditEvent(bounded, s.auditSink, s.scope, auditEvent{
		operation:   adminOperation(rest, r.Method),
		outcome:     outcomeDenied,
		identity:    identityBrokerAdmin,
		actor:       attr.actor,
		correlation: attr.correlation,
		target:      adminTarget(rest),
		reason:      "missing scope " + string(needed),
	})
}

// adminOperation names the decision a route performs, so a denial carries the
// same operation its successful mutation would. It never echoes the path.
func adminOperation(rest, method string) string {
	switch {
	case rest == "tokens":
		switch method {
		case http.MethodPost:
			return opTokenMint
		case http.MethodGet:
			return opTokenList
		}
	case strings.HasPrefix(rest, "tokens/"):
		if method == http.MethodDelete {
			return opTokenRevoke
		}
	case rest == "rekey":
		return opCredentialRekey
	case rest == "credentials" || strings.HasPrefix(rest, "credentials/"):
		switch method {
		case http.MethodPut:
			return opCredentialPut
		case http.MethodDelete:
			return opCredentialDelete
		case http.MethodGet:
			return opCredentialRead
		}
	case strings.HasPrefix(rest, "workers/"):
		switch rest[strings.LastIndex(rest, "/")+1:] {
		case "drain":
			return opWorkerDrain
		case "revoke":
			return opWorkerRevoke
		case "delete":
			return opWorkerDelete
		}
	case rest == "fleet":
		return opFleetRead
	case rest == "logs":
		return opLogsRead
	case rest == "audit" || strings.HasPrefix(rest, "audit/"):
		return opAuditRead
	}
	return ""
}

// adminTarget names the scoped object a route acts on: a worker ID, a
// credential name or a join token identifier. It never names a token value.
func adminTarget(rest string) string {
	switch {
	case strings.HasPrefix(rest, "workers/"):
		parts := strings.Split(strings.TrimPrefix(rest, "workers/"), "/")
		if len(parts) > 0 {
			return sanitizeAuditText(parts[0], maxAuditFieldBytes)
		}
	case strings.HasPrefix(rest, "credentials/"):
		return sanitizeAuditText(strings.TrimPrefix(rest, "credentials/"), maxAuditFieldBytes)
	case strings.HasPrefix(rest, "tokens/"):
		return sanitizeAuditText(strings.TrimPrefix(rest, "tokens/"), maxAuditFieldBytes)
	}
	return ""
}

// RecordKeyReload records the outcome of re-reading the credential keyring,
// which the process does on SIGHUP. It stores the current key's identifier on
// success and a fixed reason on failure, never key material or file content.
func (s *Server) RecordKeyReload(ctx context.Context, currentKey string, reloadErr error) error {
	e := auditEvent{
		operation: opCredentialKeyReload,
		outcome:   outcomeSuccess,
		identity:  identityBroker,
		detail:    "current key " + currentKey,
	}
	if reloadErr != nil {
		e.outcome = outcomeFailed
		e.reason = "keyring unchanged: the new configuration could not be read or applied"
		e.detail = ""
	}
	return s.recordEvent(ctx, e)
}

// startAttempt appends an attempt to the job's history. Any earlier attempt
// that never reported a result is closed as abandoned first, so a worker that
// left its lease behind shows up as a retry. When a pruned job ID is submitted
// again, the row for the same attempt number describes the current incarnation.
func startAttempt(ctx context.Context, tx *sql.Tx, scope, job string, attempt int, worker string) error {
	if err := closeOpenAttempts(ctx, tx, job, attempt, attemptAbandoned); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO runner_broker_attempts(job,scope,attempt,worker,outcome)
		VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(job,attempt) DO UPDATE SET scope=EXCLUDED.scope, worker=EXCLUDED.worker,
		started=clock_timestamp(), ended=NULL, outcome=EXCLUDED.outcome`,
		job, scope, attempt, worker, attemptRunning)
	return err
}

// finishAttempt closes the attempt a result belongs to. An attempt that was
// already closed, such as an abandoned one, keeps its record.
func finishAttempt(ctx context.Context, tx *sql.Tx, job string, attempt int, phase string) error {
	_, err := tx.ExecContext(ctx, `UPDATE runner_broker_attempts SET ended=clock_timestamp(), outcome=$3
		WHERE job=$1 AND attempt=$2 AND ended IS NULL`, job, attempt, attemptOutcome(phase))
	return err
}

// closeOpenAttempts closes every attempt of a job that has no end yet, except
// the attempt the caller keeps. It records that the job was retried or ended
// without that attempt reporting a result.
func closeOpenAttempts(ctx context.Context, tx *sql.Tx, job string, keep int, outcome string) error {
	_, err := tx.ExecContext(ctx, `UPDATE runner_broker_attempts SET ended=clock_timestamp(), outcome=$3
		WHERE job=$1 AND attempt<>$2 AND ended IS NULL`, job, keep, outcome)
	return err
}

// attemptOutcome keeps a result phase that the broker defines and reports any
// other value as unknown, so the history never stores arbitrary text.
func attemptOutcome(phase string) string {
	switch phase {
	case api.PhaseSucceeded, api.PhaseFailed, api.PhaseError:
		return phase
	}
	return attemptUnknown
}

// AuditEvents returns one bounded page of this pool's events, newest first.
func (s *Server) AuditEvents(ctx context.Context, q AuditQuery) (AuditEventList, error) {
	limit := boundedAuditLimit(q.Limit)
	where := []string{"scope=$1"}
	args := []any{s.scope}
	if q.Before > 0 {
		args = append(args, q.Before)
		where = append(where, fmt.Sprintf("seq<$%d", len(args)))
	}
	if op := sanitizeAuditText(q.Operation, 64); op != "" {
		args = append(args, op)
		where = append(where, fmt.Sprintf("operation=$%d", len(args)))
	}
	if outcome := sanitizeAuditText(q.Outcome, 16); outcome != "" {
		args = append(args, outcome)
		where = append(where, fmt.Sprintf("outcome=$%d", len(args)))
	}
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT seq,created,operation,outcome,identity,actor,target,correlation,reason,detail
		FROM runner_broker_events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return AuditEventList{}, err
	}
	defer func() { _ = rows.Close() }()
	list := AuditEventList{Namespace: s.namespace, Pool: s.pool, Events: []AuditEvent{}}
	for rows.Next() {
		var e AuditEvent
		if err := rows.Scan(&e.Sequence, &e.Time, &e.Operation, &e.Outcome, &e.Identity, &e.Actor, &e.Target, &e.Correlation, &e.Reason, &e.Detail); err != nil {
			return AuditEventList{}, err
		}
		e.Time = e.Time.UTC()
		list.Events = append(list.Events, e)
	}
	if err := rows.Err(); err != nil {
		return AuditEventList{}, err
	}
	if len(list.Events) > limit {
		list.Events = list.Events[:limit]
		list.Next = list.Events[limit-1].Sequence
	}
	return list, nil
}

// AttemptHistory returns one bounded page of this pool's attempts, newest
// first, optionally restricted to one job.
func (s *Server) AttemptHistory(ctx context.Context, q AuditQuery) (AttemptList, error) {
	limit := boundedAuditLimit(q.Limit)
	where := []string{"scope=$1"}
	args := []any{s.scope}
	if q.Before > 0 {
		args = append(args, q.Before)
		where = append(where, fmt.Sprintf("seq<$%d", len(args)))
	}
	if job := sanitizeAuditText(q.Job, 128); job != "" {
		args = append(args, job)
		where = append(where, fmt.Sprintf("job=$%d", len(args)))
	}
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, `SELECT seq,job,attempt,worker,started,ended,outcome
		FROM runner_broker_attempts WHERE `+strings.Join(where, " AND ")+` ORDER BY seq DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return AttemptList{}, err
	}
	defer func() { _ = rows.Close() }()
	list := AttemptList{Namespace: s.namespace, Pool: s.pool, Attempts: []AttemptRecord{}}
	for rows.Next() {
		var (
			a     AttemptRecord
			ended sql.NullTime
		)
		if err := rows.Scan(&a.Sequence, &a.Job, &a.Attempt, &a.Worker, &a.Started, &ended, &a.Outcome); err != nil {
			return AttemptList{}, err
		}
		a.Started = a.Started.UTC()
		if ended.Valid {
			t := ended.Time.UTC()
			a.Ended = &t
		}
		list.Attempts = append(list.Attempts, a)
	}
	if err := rows.Err(); err != nil {
		return AttemptList{}, err
	}
	if len(list.Attempts) > limit {
		list.Attempts = list.Attempts[:limit]
		list.Next = list.Attempts[limit-1].Sequence
	}
	return list, nil
}

func boundedAuditLimit(limit int) int {
	switch {
	case limit <= 0:
		return auditPageDefault
	case limit > auditPageMax:
		return auditPageMax
	}
	return limit
}

// serveAdminAudit serves one pool's events (GET /v1/admin/audit) and attempt
// history (GET /v1/admin/audit/attempts). Both read this broker's own scope
// alone, so a token for one pool can never export another pool's records.
func (s *Server) serveAdminAudit(w http.ResponseWriter, r *http.Request, rest string) {
	q, err := auditQueryFrom(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch rest {
	case "", "/events":
		list, err := s.AuditEvents(r.Context(), q)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, list)
	case "/attempts":
		list, err := s.AttemptHistory(r.Context(), q)
		if err != nil {
			writeError(w, err)
			return
		}
		reply(w, http.StatusOK, list)
	default:
		http.NotFound(w, r)
	}
}

// auditQueryFrom parses the bounded paging and filter parameters of the audit
// routes. A limit above auditPageMax is clamped, never rejected, so an export
// can always ask for as much as the broker is willing to return.
func auditQueryFrom(r *http.Request) (AuditQuery, error) {
	var q AuditQuery
	values := r.URL.Query()
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return q, errors.New("limit must be a positive integer")
		}
		q.Limit = n
	}
	if raw := values.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return q, errors.New("before must be a non-negative cursor")
		}
		q.Before = n
	}
	q.Operation = values.Get("operation")
	q.Outcome = values.Get("outcome")
	q.Job = values.Get("job")
	return q, nil
}

// pruneAudit deletes events and attempt metadata older than the configured
// retention, in bounded batches. It is independent of the finished-job
// retention: attempt history outlives the job rows and logs it describes.
func (s *Server) pruneAudit(ctx context.Context) error {
	if s.auditRetentionDays <= 0 {
		return nil
	}
	for _, table := range []struct{ name, age string }{
		{"runner_broker_events", "created"},
		{"runner_broker_attempts", "started"},
	} {
		if err := s.pruneAuditTable(ctx, table.name, table.age); err != nil {
			return err
		}
	}
	return nil
}

// pruneAuditTable deletes up to auditPruneBatch rows per statement and stops
// once a batch is short, so maintenance never holds a lock over the whole table.
func (s *Server) pruneAuditTable(ctx context.Context, table, ageColumn string) error {
	for range auditPrunePasses {
		// table and ageColumn are fixed identifiers from pruneAudit, never input.
		r, err := s.db.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE seq IN (
			SELECT seq FROM %s WHERE scope=$1 AND %s < clock_timestamp() - make_interval(days=>$2) LIMIT %d
		)`, table, table, ageColumn, auditPruneBatch), s.scope, s.auditRetentionDays)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n < auditPruneBatch {
			return nil
		}
	}
	return nil
}
