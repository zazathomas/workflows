package broker

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// identityServer starts one pool with external verification enabled.
func identityServer(t *testing.T, db *sql.DB, namespace, pool, token string, issuer *httptest.Server, keys *IdentityKeys) *Server {
	t.Helper()
	s, err := NewServer(db, Config{
		Namespace:   namespace,
		Pool:        pool,
		PluginToken: token,
		Concurrency: 2,
		Identity: &IdentityConfig{
			Issuer:    issuer.URL,
			Audience:  "runner-broker",
			Keys:      keys,
			Token:     "issuer-shared-token",
			TrustedCA: testIdentityCA(t, issuer),
		},
	})
	require.NoError(t, err)
	return s
}

// postSubmission drives the real plugin submit entry point with the plugin
// bearer credential, exactly like the stock agent's sidecar.
func postSubmission(t *testing.T, s *Server, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, SubmitPath, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.pluginToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func identityJobCount(t *testing.T, ctx context.Context, db *sql.DB, s *Server, node string) int {
	t.Helper()
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, s.scope, node).Scan(&count))
	return count
}

func identityRecordFor(s *Server, in submission, body []byte) identityRecord {
	return identityRecord{
		Namespace: s.namespace, Name: in.Workflow.Name, Pool: s.pool, Node: in.Node,
		Operation: in.OperationKey, ServiceAccount: in.ServiceAccount, Template: in.Template, Creator: in.Creator,
		Digest: api.BodyHash(body),
	}
}

// TestPostgresIdentitySubmissionPollsAndWorkerIsolation exercises the real
// broker entry point against an independent TLS issuer: a verified submission
// is queued once, idempotent polls get fresh assertions, and neither the
// stored request nor the claimed worker job carries an assertion.
func TestPostgresIdentitySubmissionPollsAndWorkerIsolation(t *testing.T) {
	db, ctx := postgresDB(t)
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, map[string]identityRecord{})
	issuerSrv := issuer.start()
	defer issuerSrv.Close()
	keys := testIdentityKeys(t, "k1", key)
	s := identityServer(t, db, "identity-"+api.RandomHex(6), "build", api.RandomHex(32), issuerSrv, keys)

	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	in.ServiceAccount, in.Template, in.Creator = "build-bot", "deploy", "alice"
	in.OperationKey = "operation-1"
	in.Task.Env = []api.EnvVar{{Name: "TOKEN", Value: "top-secret-payload"}}
	body := mustJSON(t, in)
	issuer.records = map[string]identityRecord{in.Workflow.UID: identityRecordFor(s, in, body)}

	first := postSubmission(t, s, body)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))

	// The plugin polls every few seconds. Every poll obtains a fresh assertion,
	// so the idempotent submission stays one job and its interest is renewed.
	second := postSubmission(t, s, body)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))
	require.Len(t, mustIssuerRequests(t, issuer), 2)
	var nonces int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_identity_nonces WHERE scope=$1`, s.scope).Scan(&nonces))
	assert.Equal(t, 2, nonces, "each fresh assertion consumes its own nonce")

	// The issuer exchange carries metadata and a digest only, never the inline
	// environment value or the submission body, and it is authenticated with
	// the broker's issuer token.
	_, bodies := issuer.snapshot()
	require.Len(t, bodies, 2)
	assert.Equal(t, "Bearer issuer-shared-token", issuer.authorization())
	for _, sent := range bodies {
		assert.NotContains(t, string(sent), "top-secret-payload")
	}

	// The stored request and the claimed job contain no assertion material.
	var stored string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT request::text FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, s.scope, in.Node).Scan(&stored))
	assert.NotContains(t, stored, "assertion")
	assert.NotContains(t, stored, issuerSrv.URL)
	var storedNonce string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT nonce FROM runner_broker_identity_nonces WHERE scope=$1 LIMIT 1`, s.scope).Scan(&storedNonce))
	assert.NotContains(t, stored, storedNonce)

	h := httptest.NewTLSServer(s)
	defer h.Close()
	worker, _, _ := enrollWorker(t, ctx, s, h)
	claimed, err := worker.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	rawJob := string(mustJSON(t, claimed.Job))
	assert.NotContains(t, rawJob, "assertion")
	assert.NotContains(t, rawJob, issuerSrv.URL)
	assert.NotContains(t, rawJob, storedNonce)
	assert.NotContains(t, rawJob, "issuer-shared-token")
	assert.NotContains(t, stored, "issuer-shared-token")
	// Claiming, heartbeating and completing do not consult the issuer.
	assert.Len(t, mustIssuerRequests(t, issuer), 2)
}

func mustIssuerRequests(t *testing.T, issuer *testIdentityIssuer) []identityRequest {
	t.Helper()
	requests, _ := issuer.snapshot()
	return requests
}

// TestPostgresIdentityRejectsWithoutQueueChanges covers spoofed identities,
// modified assertions, expiry, wrong audience or pool, a removed key and an
// issuer outage: each fails closed, changes no queue state and never falls
// back to unverified operation.
func TestPostgresIdentityRejectsWithoutQueueChanges(t *testing.T) {
	db, ctx := postgresDB(t)
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, map[string]identityRecord{})
	issuerSrv := issuer.start()
	defer issuerSrv.Close()
	keys := testIdentityKeys(t, "k1", key)
	s := identityServer(t, db, "identity-"+api.RandomHex(6), "build", api.RandomHex(32), issuerSrv, keys)

	base := validSubmission()
	base.Workflow.Namespace = s.namespace
	base.ServiceAccount, base.Template, base.Creator = "build-bot", "deploy", "alice"
	base.OperationKey = "operation-1"
	base.Node = "workflow.denied"
	approved := mustJSON(t, base)
	record := identityRecordFor(s, base, approved)
	reset := func() {
		issuer.mutate, issuer.forgeAssertion, issuer.status = nil, nil, 0
		issuer.kid, issuer.key, issuer.records = "k1", key, map[string]identityRecord{base.Workflow.UID: record}
	}
	for name, tc := range map[string]struct {
		submit func(*submission)
		setup  func()
		status int
	}{
		"spoofed service account": {
			submit: func(in *submission) { in.ServiceAccount = "attacker" },
			status: http.StatusForbidden,
		},
		"modified image": {
			submit: func(in *submission) { in.Task.Image = "docker.io/library/busybox@sha256:" + strings.Repeat("0", 64) },
			status: http.StatusForbidden,
		},
		"modified command": {
			submit: func(in *submission) { in.Task.Args = []string{"tampered"} },
			status: http.StatusForbidden,
		},
		"modified credential request": {
			submit: func(in *submission) { in.Credentials = []string{"registry"} },
			status: http.StatusForbidden,
		},
		"assertion echoes a forged identity": {
			setup:  func() { issuer.mutate = func(c *identityClaims) { c.ServiceAccount = "attacker" } },
			status: http.StatusForbidden,
		},
		"modified digest": {
			setup:  func() { issuer.mutate = func(c *identityClaims) { c.Digest = strings.Repeat("0", 64) } },
			status: http.StatusForbidden,
		},
		"wrong audience": {
			setup:  func() { issuer.mutate = func(c *identityClaims) { c.Audience = "someone-else" } },
			status: http.StatusForbidden,
		},
		"wrong pool": {
			setup:  func() { issuer.mutate = func(c *identityClaims) { c.Pool = "gpu" } },
			status: http.StatusForbidden,
		},
		"expired assertion": {
			setup: func() {
				issuer.mutate = func(c *identityClaims) {
					c.IssuedAt = time.Now().Add(-time.Hour).Unix()
					c.ExpiresAt = time.Now().Add(-time.Minute).Unix()
				}
			},
			status: http.StatusForbidden,
		},
		"removed signing key": {
			setup:  func() { issuer.kid = "removed" },
			status: http.StatusForbidden,
		},
		"issuer outage": {
			setup:  func() { issuer.status = http.StatusServiceUnavailable },
			status: http.StatusServiceUnavailable,
		},
	} {
		t.Run(name, func(t *testing.T) {
			reset()
			if tc.setup != nil {
				tc.setup()
			}
			in := base
			if tc.submit != nil {
				tc.submit(&in)
			}
			rec := postSubmission(t, s, mustJSON(t, in))
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Zero(t, identityJobCount(t, ctx, db, s, base.Node))
		})
	}

	// The same request succeeds once the issuer is healthy again: an outage is
	// a failure, not a permanent rejection or a fallback.
	reset()
	rec := postSubmission(t, s, mustJSON(t, base))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, base.Node))

	// A failed poll neither creates nor refreshes a job: interest is untouched
	// because submit is never reached.
	var before time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT interest FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, s.scope, base.Node).Scan(&before))
	issuer.status = http.StatusServiceUnavailable
	rec = postSubmission(t, s, mustJSON(t, base))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	var after time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT interest FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, s.scope, base.Node).Scan(&after))
	assert.WithinDuration(t, before, after, 0)

	// A required pool rejects a submission with no operationKey before it
	// contacts the issuer, so the signed operation cannot be empty.
	noOperation := base
	noOperation.Node = "workflow.no-operation"
	noOperation.OperationKey = ""
	requests := len(mustIssuerRequests(t, issuer))
	rec = postSubmission(t, s, mustJSON(t, noOperation))
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "operationKey is required")
	assert.Len(t, mustIssuerRequests(t, issuer), requests)
	assert.Zero(t, identityJobCount(t, ctx, db, s, noOperation.Node))
}

// TestPostgresIdentityRotationAndLegacyRollback rotates keys with overlap,
// rejects a removed key, and shows an explicitly legacy broker still accepting
// submissions without ever contacting the issuer.
func TestPostgresIdentityRotationAndLegacyRollback(t *testing.T) {
	db, ctx := postgresDB(t)
	_, first, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, second, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", first, map[string]identityRecord{})
	issuerSrv := issuer.start()
	defer issuerSrv.Close()
	namespace, pool, token := "identity-"+api.RandomHex(6), "build", api.RandomHex(32)
	s := identityServer(t, db, namespace, pool, token, issuerSrv, testIdentityKeys(t, "k1", first))
	submitNode := func(node string) *httptest.ResponseRecorder {
		t.Helper()
		in := validSubmission()
		in.Workflow.Namespace = s.namespace
		in.ServiceAccount, in.Template, in.Creator = "build-bot", "deploy", "alice"
		in.OperationKey = "operation-1"
		in.Node = node
		body := mustJSON(t, in)
		issuer.records = map[string]identityRecord{in.Workflow.UID: identityRecordFor(s, in, body)}
		return postSubmission(t, s, body)
	}
	require.Equal(t, http.StatusOK, submitNode("workflow.rotate1").Code)

	// Add the new key beside the old one before the issuer switches.
	require.NoError(t, s.ReloadIdentityKeys(testIdentityKeys(t, "k1", first, "k2", second)))
	issuer.kid, issuer.key = "k2", second
	require.Equal(t, http.StatusOK, submitNode("workflow.rotate2").Code)

	// Remove the old key: an issuer still signing with it is refused.
	require.NoError(t, s.ReloadIdentityKeys(testIdentityKeys(t, "k2", second)))
	issuer.kid, issuer.key = "k1", first
	rec := submitNode("workflow.rotate3")
	assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Zero(t, identityJobCount(t, ctx, db, s, "workflow.rotate3"))
	issuer.kid, issuer.key = "k2", second
	require.Equal(t, http.StatusOK, submitNode("workflow.rotate3").Code)

	// Explicit legacy rollback: the same pool and database keep working with a
	// broker that has no Identity configured, and it contacts no issuer.
	before := len(mustIssuerRequests(t, issuer))
	legacy, err := NewServer(db, Config{Namespace: namespace, Pool: pool, PluginToken: token, Concurrency: 2})
	require.NoError(t, err)
	in := validSubmission()
	in.Workflow.Namespace = namespace
	in.Node = "workflow.legacy"
	rec = postSubmission(t, legacy, mustJSON(t, in))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, legacy, "workflow.legacy"))
	assert.Len(t, mustIssuerRequests(t, issuer), before, "legacy mode never calls the issuer")
}

// TestPostgresIdentityReplayAcrossReplicas consumes a nonce on one replica and
// rejects the same assertion on another, while a fresh assertion for the same
// idempotent poll is accepted.
func TestPostgresIdentityReplayAcrossReplicas(t *testing.T) {
	db, ctx := postgresDB(t)
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, map[string]identityRecord{})
	issuerSrv := issuer.start()
	defer issuerSrv.Close()
	keys := testIdentityKeys(t, "k1", key)
	namespace, pool, token := "identity-"+api.RandomHex(6), "build", api.RandomHex(32)
	first := identityServer(t, db, namespace, pool, token, issuerSrv, keys)
	second := identityServer(t, db, namespace, pool, token, issuerSrv, keys)

	in := validSubmission()
	in.Workflow.Namespace = namespace
	in.ServiceAccount, in.Template, in.Creator = "build-bot", "deploy", "alice"
	in.OperationKey = "operation-1"
	body := mustJSON(t, in)
	issuer.records = map[string]identityRecord{in.Workflow.UID: identityRecordFor(first, in, body)}
	// Fix the challenge and the issuer's nonce so both replicas see exactly
	// the assertion an attacker would replay.
	challenge := strings.Repeat("c", 64)
	nonce := api.RandomHex(16)
	first.identity.newChallenge = func() string { return challenge }
	second.identity.newChallenge = func() string { return challenge }
	issuer.nonce = func() string { return nonce }

	require.Equal(t, http.StatusOK, postSubmission(t, first, body).Code)
	assert.Equal(t, 1, identityJobCount(t, ctx, db, first, in.Node))

	replay := postSubmission(t, second, body)
	assert.Equal(t, http.StatusForbidden, replay.Code, replay.Body.String())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, first, in.Node), "a replay changes no queue state")

	// A fresh assertion for the same poll is allowed and stays idempotent.
	issuer.nonce = func() string { return api.RandomHex(16) }
	require.Equal(t, http.StatusOK, postSubmission(t, second, body).Code)
	assert.Equal(t, 1, identityJobCount(t, ctx, db, first, in.Node))
}

// TestPostgresIdentityTokenFileRotation rotates the issuer credential through
// the real plugin submit path and recovers after the file is briefly unusable.
func TestPostgresIdentityTokenFileRotation(t *testing.T) {
	db, ctx := postgresDB(t)
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, map[string]identityRecord{})
	issuerSrv := issuer.start()
	defer issuerSrv.Close()
	keys := testIdentityKeys(t, "k1", key)
	tokenFile := filepath.Join(t.TempDir(), "issuer-token")
	write := func(content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(tokenFile, []byte(content), 0o600))
	}
	write("first-token\n")
	s, err := NewServer(db, Config{
		Namespace:   "identity-" + api.RandomHex(6),
		Pool:        "build",
		PluginToken: api.RandomHex(32),
		Concurrency: 2,
		Identity: &IdentityConfig{
			Issuer:    issuerSrv.URL,
			Audience:  "runner-broker",
			Keys:      keys,
			TokenFile: tokenFile,
			TrustedCA: testIdentityCA(t, issuerSrv),
		},
	})
	require.NoError(t, err)
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	in.ServiceAccount, in.Template, in.Creator = "build-bot", "deploy", "alice"
	in.OperationKey = "operation-1"
	body := mustJSON(t, in)
	issuer.records = map[string]identityRecord{in.Workflow.UID: identityRecordFor(s, in, body)}

	require.Equal(t, http.StatusOK, postSubmission(t, s, body).Code)
	assert.Equal(t, "Bearer first-token", issuer.authorization())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))

	write("second-token\n")
	require.Equal(t, http.StatusOK, postSubmission(t, s, body).Code)
	assert.Equal(t, "Bearer second-token", issuer.authorization())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))

	requests := len(mustIssuerRequests(t, issuer))
	require.NoError(t, os.Remove(tokenFile))
	rec := postSubmission(t, s, body)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Len(t, mustIssuerRequests(t, issuer), requests)
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))

	write("\n")
	rec = postSubmission(t, s, body)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	assert.Len(t, mustIssuerRequests(t, issuer), requests)

	write("third-token\n")
	require.Equal(t, http.StatusOK, postSubmission(t, s, body).Code)
	assert.Equal(t, "Bearer third-token", issuer.authorization())
	assert.Equal(t, 1, identityJobCount(t, ctx, db, s, in.Node))
}

// TestPostgresIdentityMaintenancePrunesNonces keeps the shared replay table
// bounded like the worker proof table.
func TestPostgresIdentityMaintenancePrunesNonces(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "nonce-")
	_, err := db.ExecContext(ctx, `INSERT INTO runner_broker_identity_nonces(scope,nonce,expires) VALUES($1,$2,clock_timestamp()-interval '1 minute')`, s.scope, api.RandomHex(16))
	require.NoError(t, err)
	require.NoError(t, s.Maintain(ctx))
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_identity_nonces WHERE scope=$1`, s.scope).Scan(&count))
	assert.Zero(t, count)
}
