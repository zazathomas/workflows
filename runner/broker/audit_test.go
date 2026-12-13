package broker

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

func TestSanitizeAuditFields(t *testing.T) {
	assert.Equal(t, "alice@example.com", sanitizeAuditText("  alice@example.com\n", maxAuditActorBytes))
	assert.Equal(t, "ab", sanitizeAuditText("a\x00\x07b", maxAuditActorBytes))
	assert.Len(t, sanitizeAuditText(strings.Repeat("x", 300), maxAuditActorBytes), maxAuditActorBytes)

	// A correlation identifier is kept whole or dropped whole: it is a trace
	// key, so a truncated near-match would be worse than no value.
	assert.Equal(t, "srv-1a2b:c.3_d", sanitizeCorrelation(" srv-1a2b:c.3_d "))
	assert.Equal(t, "", sanitizeCorrelation("has space"))
	assert.Equal(t, "", sanitizeCorrelation("line\nbreak"))
	assert.Equal(t, "", sanitizeCorrelation(strings.Repeat("a", maxCorrelationBytes+1)))
	assert.Equal(t, "", sanitizeCorrelation(""))

	// An event normalizes every field it stores, so no caller can widen a column.
	e := auditEvent{operation: "worker.drain", outcome: outcomeSuccess, identity: identityBrokerAdmin, actor: "a\nb", correlation: "bad value", target: strings.Repeat("t", 400), reason: "r", detail: "d"}.normalized()
	assert.Equal(t, "ab", e.actor)
	assert.Equal(t, "", e.correlation)
	assert.Len(t, e.target, maxAuditFieldBytes)
}

func TestAdminAuditRoutes(t *testing.T) {
	for _, tc := range []struct {
		rest, method string
		scope        Scope
		status       int
	}{
		{"audit", http.MethodGet, ScopeAuditRead, 0},
		{"audit/events", http.MethodGet, ScopeAuditRead, 0},
		{"audit/attempts", http.MethodGet, ScopeAuditRead, 0},
		{"audit/other", http.MethodGet, "", http.StatusNotFound},
		{"audit", http.MethodPost, "", http.StatusMethodNotAllowed},
		{"audit/attempts", http.MethodDelete, "", http.StatusMethodNotAllowed},
	} {
		scope, status := adminRoute(tc.rest, tc.method)
		assert.Equal(t, tc.scope, scope, tc.method+" "+tc.rest)
		assert.Equal(t, tc.status, status, tc.method+" "+tc.rest)
	}
	// A denial names the operation its successful mutation would carry and its
	// scoped target, and never the request path or a token value.
	assert.Equal(t, opCredentialPut, adminOperation("credentials/registry", http.MethodPut))
	assert.Equal(t, opWorkerDrain, adminOperation("workers/r-x/drain", http.MethodPost))
	assert.Equal(t, opAuditRead, adminOperation("audit/attempts", http.MethodGet))
	assert.Equal(t, "registry", adminTarget("credentials/registry"))
	assert.Equal(t, "r-x", adminTarget("workers/r-x/drain"))
	assert.Equal(t, "digest", adminTarget("tokens/digest"))
	assert.Equal(t, "", adminTarget("fleet"))
}

// TestAdminAuditNeedsScope covers the authorization of the audit reader on a
// server without a database: a token without audit:read learns only the scope
// it lacks, and recording that denial has nowhere to write and must not fail.
func TestAdminAuditNeedsScope(t *testing.T) {
	reader := strings.Repeat("r", 40)
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		Admin:       mustAdmin(t, AdminConfig{TokensFile: testTokens(t, AdminTokenEntry{Token: reader, Scopes: []Scope{ScopeFleetRead}})}),
		Concurrency: 4,
	})
	require.NoError(t, err)
	req := adminRequest(reader, http.MethodGet, "audit", "")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "scope audit:read")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, adminRequest(reader, http.MethodPost, "audit", ""))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

// TestPostgresAuditHistory covers 2.5 end to end against a disposable
// database: events commit with their mutation, denials are recorded
// separately, a rolled-back change leaves no success, attempt history survives
// retries, retention is bounded and independent of jobs, and a pool can export
// neither another pool's events nor another pool's attempts.
func TestPostgresAuditHistory(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BROKER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx := t.Context()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, Migrate(ctx, db))

	const pool = "build"
	namespace := "audit-" + api.RandomHex(6)
	readToken, writeToken, auditToken := api.RandomHex(32), api.RandomHex(32), api.RandomHex(32)
	admin, err := NewAdminAuthorizer(AdminConfig{TokensFile: testTokens(t,
		AdminTokenEntry{Token: readToken, Scopes: []Scope{ScopeFleetRead, ScopeCredentialsRead}},
		AdminTokenEntry{Token: writeToken, Scopes: []Scope{ScopeFleetWrite, ScopeCredentialsWrite, ScopeTokensWrite}},
		AdminTokenEntry{Token: auditToken, Scopes: []Scope{ScopeAuditRead}},
	)})
	require.NoError(t, err)
	cfg := Config{Namespace: namespace, Pool: pool, PluginToken: api.RandomHex(32), Admin: admin, Concurrency: 4, CredentialKeys: testKeyring(t, "k9", 9)}
	s, err := NewServer(db, cfg)
	require.NoError(t, err)
	h := httptest.NewTLSServer(s)
	defer h.Close()

	adminCall := func(token, method, path, body, actor, correlation string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, AdminPathPrefix+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if actor != "" {
			req.Header.Set(actorHeader, actor)
		}
		if correlation != "" {
			req.Header.Set(correlationHeader, correlation)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	find := func(operation, correlation string) AuditEvent {
		t.Helper()
		list, err := s.AuditEvents(ctx, AuditQuery{Limit: auditPageMax})
		require.NoError(t, err)
		for _, e := range list.Events {
			if e.Operation == operation && (correlation == "" || e.Correlation == correlation) {
				return e
			}
		}
		t.Fatalf("no %q event with correlation %q in %+v", operation, correlation, list.Events)
		return AuditEvent{}
	}

	// Enroll, so a worker can claim and its lifecycle can be audited.
	join, err := s.Mint(ctx, time.Minute)
	require.NoError(t, err)
	pub, workerKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	unsigned, err := runner.NewClientWithTLS(h.URL, nil, "", h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	info, err := unsigned.Enrol(ctx, pub, join, "host", "test", "native", nil, nil)
	require.NoError(t, err)
	workerID := info.RunnerID

	enrolEvent := find(opWorkerEnrol, "")
	assert.Equal(t, identityJoinToken, enrolEvent.Identity)
	assert.Equal(t, outcomeSuccess, enrolEvent.Outcome)
	assert.Equal(t, workerID, enrolEvent.Target)
	mintEvent := find(opTokenMint, "")
	assert.Equal(t, identityBrokerAdmin, mintEvent.Identity)

	// Attempt history: one successful attempt, then one abandoned attempt
	// followed by the retry that reported the result.
	sub := submission{
		Workflow:       api.WorkflowRef{UID: "wf-audit-" + api.RandomHex(4), Name: "audit-workflow", Namespace: namespace},
		Node:           "audit-workflow.remote",
		TimeoutSeconds: 60,
		Task:           api.JobTemplate{Image: testImage},
		Inputs:         map[string][]byte{},
	}
	_, err = s.submit(ctx, sub)
	require.NoError(t, err)
	first, err := s.claim(ctx, workerID)
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NoError(t, s.complete(ctx, workerID, api.ResultRequest{JobID: first.ID, Token: first.Token, Result: api.Result{Phase: api.PhaseSucceeded}}))

	retried := sub
	retried.Workflow.UID = "wf-audit-" + api.RandomHex(4)
	retried.Node = "audit-workflow.other"
	_, err = s.submit(ctx, retried)
	require.NoError(t, err)
	abandoned, err := s.claim(ctx, workerID)
	require.NoError(t, err)
	require.NotNil(t, abandoned)
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=clock_timestamp()-interval '1 second' WHERE id=$1`, abandoned.ID)
	require.NoError(t, err)
	current, err := s.claim(ctx, workerID)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, abandoned.ID, current.ID)
	require.Equal(t, 2, current.Attempt)
	require.NoError(t, s.complete(ctx, workerID, api.ResultRequest{JobID: current.ID, Token: current.Token, Result: api.Result{Phase: api.PhaseFailed, Message: "boom"}}))

	history, err := s.AttemptHistory(ctx, AuditQuery{Job: current.ID})
	require.NoError(t, err)
	require.Len(t, history.Attempts, 2)
	assert.Equal(t, 2, history.Attempts[0].Attempt)
	assert.Equal(t, api.PhaseFailed, history.Attempts[0].Outcome)
	require.NotNil(t, history.Attempts[0].Ended)
	assert.Equal(t, 1, history.Attempts[1].Attempt)
	assert.Equal(t, attemptAbandoned, history.Attempts[1].Outcome)
	require.NotNil(t, history.Attempts[1].Ended)
	done, err := s.AttemptHistory(ctx, AuditQuery{Job: first.ID})
	require.NoError(t, err)
	require.Len(t, done.Attempts, 1)
	assert.Equal(t, api.PhaseSucceeded, done.Attempts[0].Outcome)

	// Lifecycle decisions carry the forwarded actor and correlation but the
	// broker-admin identity, because the broker authenticated its own token.
	rec := adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/drain", `{"draining":true}`, "alice@example.com", "corr-drain")
	require.Equal(t, http.StatusOK, rec.Code)
	drain := find(opWorkerDrain, "corr-drain")
	assert.Equal(t, "alice@example.com", drain.Actor)
	assert.Equal(t, identityBrokerAdmin, drain.Identity)
	assert.Equal(t, outcomeSuccess, drain.Outcome)
	assert.Equal(t, workerID, drain.Target)

	rec = adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/drain", `{"draining":false}`, "alice@example.com", "corr-resume")
	require.Equal(t, http.StatusOK, rec.Code)
	find(opWorkerResume, "corr-resume")

	// Rollback: when the event insert is refused, the mutation rolls back with
	// it, so there is neither a changed worker nor a recorded success. The
	// trigger filters on this test's scope only.
	suffix := api.RandomHex(6)
	fn := "audit_refuse_" + suffix
	trigger := "audit_refuse_" + suffix
	_, err = db.ExecContext(ctx, `CREATE OR REPLACE FUNCTION `+fn+`() RETURNS trigger AS $$
BEGIN
  IF NEW.scope = TG_ARGV[0] THEN
    RAISE EXCEPTION 'event insert refused';
  END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TRIGGER `+trigger+` BEFORE INSERT ON runner_broker_events FOR EACH ROW EXECUTE FUNCTION `+fn+`('`+s.scope+`')`)
	require.NoError(t, err)
	dropped := false
	drop := func() {
		if dropped {
			return
		}
		dropped = true
		_, _ = db.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS `+trigger+` ON runner_broker_events`)
		_, _ = db.ExecContext(context.Background(), `DROP FUNCTION IF EXISTS `+fn+`()`)
	}
	defer drop()
	client, err := runner.NewClientWithTLS(h.URL, workerKey, workerID, h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	_, nextKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	require.Error(t, client.Rotate(ctx, nextKey))
	var currentKey []byte
	require.NoError(t, db.QueryRowContext(ctx, "SELECT key FROM runner_broker_workers WHERE id=$1", workerID).Scan(&currentKey))
	require.Equal(t, []byte(pub), currentKey, "audit failure must roll back key rotation")
	rec = adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/drain", `{"draining":true}`, "carol", "corr-rollback")
	assert.NotEqual(t, http.StatusOK, rec.Code)
	var draining bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT draining FROM runner_broker_workers WHERE id=$1 AND scope=$2`, workerID, s.scope).Scan(&draining))
	assert.False(t, draining, "a refused event must roll the drain back")
	var falseSuccess int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_events WHERE scope=$1 AND operation=$2 AND correlation=$3`, s.scope, opWorkerDrain, "corr-rollback").Scan(&falseSuccess))
	assert.Zero(t, falseSuccess, "a rolled-back mutation records no success")
	drop()

	rec = adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/drain", `{"draining":true}`, "alice", "corr-drain-2")
	require.Equal(t, http.StatusOK, rec.Code)
	rec = adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/revoke", "", "alice", "corr-revoke")
	require.Equal(t, http.StatusOK, rec.Code)
	find(opWorkerRevoke, "corr-revoke")
	rec = adminCall(writeToken, http.MethodPost, "workers/"+workerID+"/delete", "", "alice", "corr-delete")
	require.Equal(t, http.StatusNoContent, rec.Code)
	find(opWorkerDelete, "corr-delete")

	// Credential changes: the event names the credential, its version and the
	// key that sealed it, never an entry or a value.
	const secret = "sup3r-s3cret-value"
	rec = adminCall(writeToken, http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"`+secret+`"}]}`, "  bob\x00 ", "corr-cred")
	require.Equal(t, http.StatusOK, rec.Code)
	put := find(opCredentialPut, "corr-cred")
	assert.Equal(t, "bob", put.Actor)
	assert.Equal(t, "registry", put.Target)
	assert.Contains(t, put.Detail, "version 1")
	assert.Contains(t, put.Detail, "key k9")
	rec = adminCall(writeToken, http.MethodPost, "rekey", "", "bob", "corr-rekey")
	require.Equal(t, http.StatusOK, rec.Code)
	rekey := find(opCredentialRekey, "corr-rekey")
	assert.Equal(t, "moved 0", rekey.Detail)
	rec = adminCall(writeToken, http.MethodDelete, "credentials/registry", "", "bob", "corr-delete-cred")
	require.Equal(t, http.StatusNoContent, rec.Code)
	find(opCredentialDelete, "corr-delete-cred")

	// Keyring changes are process actions: the identity is the broker itself,
	// and only the current key identifier is recorded, never key material.
	require.NoError(t, s.RecordKeyReload(ctx, "k9", nil))
	reload := find(opCredentialKeyReload, "")
	assert.Equal(t, outcomeSuccess, reload.Outcome)
	assert.Equal(t, identityBroker, reload.Identity)
	assert.Equal(t, "current key k9", reload.Detail)
	require.NoError(t, s.RecordKeyReload(ctx, "", errors.New("unreadable")))
	var failedReason, failedDetail string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT reason,detail FROM runner_broker_events WHERE scope=$1 AND operation=$2 AND outcome=$3`, s.scope, opCredentialKeyReload, outcomeFailed).Scan(&failedReason, &failedDetail))
	assert.Contains(t, failedReason, "keyring unchanged")
	assert.Empty(t, failedDetail)

	// Denials are recorded separately from mutations, with the scope that was
	// missing and no token value.
	rec = adminCall(readToken, http.MethodPut, "credentials/registry", `{"entries":[]}`, "mallory", "corr-denied")
	require.Equal(t, http.StatusForbidden, rec.Code)
	denied := find(opCredentialPut, "corr-denied")
	assert.Equal(t, outcomeDenied, denied.Outcome)
	assert.Equal(t, "missing scope credentials:write", denied.Reason)
	assert.Equal(t, "mallory", denied.Actor)
	assert.Equal(t, "registry", denied.Target)
	rec = adminCall(readToken, http.MethodGet, "audit", "", "", "")
	require.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, outcomeDenied, find(opAuditRead, "").Outcome)

	// No event column ever holds a credential value, a bearer token or a body.
	var stored string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT coalesce(string_agg(concat_ws(' ',operation,outcome,identity,actor,target,correlation,reason,detail),' '),'') FROM runner_broker_events WHERE scope=$1`, s.scope).Scan(&stored))
	for _, forbidden := range []string{secret, readToken, writeToken, auditToken, "entries", "Bearer"} {
		assert.NotContains(t, stored, forbidden)
	}

	// A pool exports its own records alone, both through the reader and over
	// the audit route, and the other pool keeps its own.
	other, err := NewServer(db, Config{Namespace: namespace + "-other", Pool: pool, PluginToken: api.RandomHex(32), Concurrency: 1})
	require.NoError(t, err)
	require.NoError(t, other.recordEvent(ctx, auditEvent{operation: opWorkerDrain, outcome: outcomeSuccess, identity: identityBrokerAdmin, target: "r-other-pool"}))
	own, err := s.AuditEvents(ctx, AuditQuery{})
	require.NoError(t, err)
	for _, e := range own.Events {
		assert.NotEqual(t, "r-other-pool", e.Target)
		assert.Equal(t, namespace, own.Namespace)
		assert.Equal(t, pool, own.Pool)
	}
	theirs, err := other.AuditEvents(ctx, AuditQuery{})
	require.NoError(t, err)
	require.Len(t, theirs.Events, 1)
	assert.Equal(t, "r-other-pool", theirs.Events[0].Target)
	ownAttempts, err := s.AttemptHistory(ctx, AuditQuery{})
	require.NoError(t, err)
	assert.NotEmpty(t, ownAttempts.Attempts)
	otherAttempts, err := other.AttemptHistory(ctx, AuditQuery{})
	require.NoError(t, err)
	assert.Empty(t, otherAttempts.Attempts)

	rec = adminCall(auditToken, http.MethodGet, "audit?limit=2", "", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var page AuditEventList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	require.Len(t, page.Events, 2)
	require.NotZero(t, page.Next)
	for _, e := range page.Events {
		assert.NotEqual(t, "r-other-pool", e.Target)
	}
	rec = adminCall(auditToken, http.MethodGet, "audit?limit=2&before="+strconv.FormatInt(page.Next, 10), "", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var older AuditEventList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &older))
	require.NotEmpty(t, older.Events)
	assert.Less(t, older.Events[0].Sequence, page.Next)
	rec = adminCall(auditToken, http.MethodGet, "audit/attempts?job="+current.ID, "", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var attempts AttemptList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &attempts))
	require.Len(t, attempts.Attempts, 2)
	for _, a := range attempts.Attempts {
		assert.Equal(t, current.ID, a.Job)
	}

	// Retention is batch-pruned on its own clock. The old attempt belongs to no
	// job row at all, which shows attempt history does not depend on job rows.
	_, err = db.ExecContext(ctx, `INSERT INTO runner_broker_events(scope,created,operation,outcome,identity) VALUES($1,clock_timestamp()-interval '40 days',$2,$3,$4)`, s.scope, "test.old", outcomeSuccess, identityBrokerAdmin)
	require.NoError(t, err)
	oldJob := "old-" + api.RandomHex(6)
	_, err = db.ExecContext(ctx, `INSERT INTO runner_broker_attempts(job,scope,execution_id,attempt,worker,started,ended,outcome) VALUES($1,$2,gen_random_uuid(),1,'r-old',clock_timestamp()-interval '40 days',clock_timestamp()-interval '40 days',$3)`, oldJob, s.scope, api.PhaseSucceeded)
	require.NoError(t, err)
	retentioner, err := NewServer(db, Config{
		Namespace: namespace, Pool: pool, PluginToken: cfg.PluginToken, Admin: admin,
		Concurrency: 4, CredentialKeys: testKeyring(t, "k9", 9), AuditRetentionDays: 1,
	})
	require.NoError(t, err)
	require.NoError(t, retentioner.Maintain(ctx))
	var oldEvents, oldAttempts int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_events WHERE scope=$1 AND operation='test.old'`, s.scope).Scan(&oldEvents))
	assert.Zero(t, oldEvents)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_attempts WHERE scope=$1 AND job=$2`, s.scope, oldJob).Scan(&oldAttempts))
	assert.Zero(t, oldAttempts)
	recent, err := s.AuditEvents(ctx, AuditQuery{})
	require.NoError(t, err)
	assert.NotEmpty(t, recent.Events, "retention must keep recent events")
	recentAttempts, err := s.AttemptHistory(ctx, AuditQuery{Job: current.ID})
	require.NoError(t, err)
	assert.Len(t, recentAttempts.Attempts, 2, "retention must keep recent attempt metadata")
}
