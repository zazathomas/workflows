package broker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func brokerComponent(report ComponentHealthReport, component string) ComponentHealth {
	for _, c := range report.Components {
		if c.Component == component {
			return c
		}
	}
	return ComponentHealth{}
}

// closedDatabase returns a database handle that is closed before any
// connection is made, so a test can inject a database failure without a
// server or a network call.
func closedDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "postgres://127.0.0.1:1/health")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	return db
}

func healthServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	cfg.Namespace, cfg.Pool = "builds", "build"
	cfg.PluginToken, cfg.Concurrency = strings.Repeat("p", 40), 4
	if cfg.Admin == nil {
		cfg.Admin = mustAdmin(t, AdminConfig{Token: strings.Repeat("a", 40)})
	}
	if cfg.CredentialKeys == nil && cfg.CredentialKMS == nil {
		cfg.CredentialKeys = testKeyring(t, "k7", 7)
	}
	s, err := NewServer(closedDatabase(t), cfg)
	require.NoError(t, err)
	return s
}

// TestComponentHealthStates covers the classification: a database that does
// not answer is failed while a credential store the deployment does not
// configure is disabled, and neither state leaks the other.
func TestComponentHealthStates(t *testing.T) {
	s, err := NewServer(closedDatabase(t), Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4})
	require.NoError(t, err)
	report := s.ComponentHealth(t.Context())
	require.Equal(t, "builds/build", report.Scope)
	require.Len(t, report.Components, 2)
	database := brokerComponent(report, "database")
	assert.Equal(t, ComponentFailed, database.State)
	assert.Equal(t, "broker database is unavailable", database.Reason)
	assert.Equal(t, ComponentDisabled, brokerComponent(report, "credential-provider").State)

	raw, err := json.Marshal(report)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "database is closed", "the driver's error text is not copied into the report")
}

// TestComponentHealthLocalKeyring reports a configured local credential store
// as healthy without a remote provider call.
func TestComponentHealthLocalKeyring(t *testing.T) {
	s := healthServer(t, Config{})
	health := brokerComponent(s.ComponentHealth(t.Context()), "credential-provider")
	assert.Equal(t, ComponentOK, health.State)
	assert.Equal(t, "local credential keyring is loaded", health.Reason)
}

type probeWrapper struct {
	id       string
	err      error
	mismatch bool
	calls    atomic.Int32
}

func (w *probeWrapper) KeyID() string { return w.id }

func (w *probeWrapper) Wrap(_ context.Context, dek, _ []byte) ([]byte, string, error) {
	w.calls.Add(1)
	if w.err != nil {
		return nil, "", w.err
	}
	return append([]byte("wrapped:"), dek...), w.id, nil
}

func (w *probeWrapper) Unwrap(_ context.Context, wrapped []byte, _ string, _ []byte) ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.mismatch {
		return make([]byte, credentialKeyBytes), nil
	}
	return []byte(strings.TrimPrefix(string(wrapped), "wrapped:")), nil
}

// TestComponentHealthCredentialProvider wraps a probe key through the
// configured provider, so reachability and permission are tested without
// reading a stored credential.
func TestComponentHealthCredentialProvider(t *testing.T) {
	provider := &probeWrapper{id: "vault:mount/keys/health"}
	s := healthServer(t, Config{CredentialKMS: provider, CredentialKeys: nil})
	health := brokerComponent(s.ComponentHealth(t.Context()), "credential-provider")
	assert.Equal(t, ComponentOK, health.State)
	assert.Equal(t, int32(1), provider.calls.Load())

	// A second view inside the cache window does not call the provider again.
	s.ComponentHealth(t.Context())
	assert.Equal(t, int32(1), provider.calls.Load())
}

func TestComponentHealthCredentialProviderFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		want   ComponentState
		reason string
	}{
		{"unavailable", errors.New("vault transit encrypt: HTTP 503: sealed"), ComponentFailed, "credential provider is unavailable"},
		{"timeout", context.DeadlineExceeded, ComponentFailed, "credential provider check timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := healthServer(t, Config{CredentialKMS: &probeWrapper{id: "k", err: tc.err}, CredentialKeys: nil})
			health := brokerComponent(s.ComponentHealth(t.Context()), "credential-provider")
			assert.Equal(t, tc.want, health.State)
			assert.Equal(t, tc.reason, health.Reason, "the provider's error text never reaches the report")
			assert.NotContains(t, health.Reason, "sealed")
		})
	}
	s := healthServer(t, Config{CredentialKMS: &probeWrapper{id: "k", mismatch: true}, CredentialKeys: nil})
	health := brokerComponent(s.ComponentHealth(t.Context()), "credential-provider")
	assert.Equal(t, ComponentFailed, health.State)
	assert.Equal(t, "credential provider returned a different data key", health.Reason)
}

// TestComponentHealthAdminRoute covers access: the route needs an admin token
// and the fleet:read scope, and a denial names the scope, never the token.
func TestComponentHealthAdminRoute(t *testing.T) {
	reader := strings.Repeat("r", 40)
	s := healthServer(t, Config{Admin: mustAdmin(t, AdminConfig{TokensFile: testTokens(t, AdminTokenEntry{Token: reader, Scopes: []Scope{ScopeFleetRead}})})})
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)

	get := func(authorization string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.URL+AdminPathPrefix+"health", nil)
		require.NoError(t, err)
		if authorization != "" {
			req.Header.Set("Authorization", "Bearer "+authorization)
		}
		res, err := h.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		return res.StatusCode, string(body)
	}
	status, _ := get("")
	assert.Equal(t, http.StatusUnauthorized, status)
	status, body := get(reader)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `"scope":"builds/build"`)
	assert.Contains(t, body, `"component":"database"`)

	denied := healthServer(t, Config{Admin: mustAdmin(t, AdminConfig{TokensFile: testTokens(t, AdminTokenEntry{Token: reader, Scopes: []Scope{ScopeLogsRead}})})})
	deniedServer := httptest.NewServer(denied)
	t.Cleanup(deniedServer.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, deniedServer.URL+AdminPathPrefix+"health", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+reader)
	res, err := deniedServer.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	deniedBody, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	assert.Contains(t, string(deniedBody), string(ScopeFleetRead))
	assert.NotContains(t, string(deniedBody), reader)

	scope, status := adminRoute("health", http.MethodGet)
	assert.Equal(t, ScopeFleetRead, scope)
	assert.Zero(t, status)
	_, status = adminRoute("health", http.MethodPost)
	assert.Equal(t, http.StatusMethodNotAllowed, status)
}

// TestPostgresComponentHealth checks the report against a real broker
// database, then against a broker whose database is gone: the database state
// changes alone and the credential state stays independent.
func TestPostgresComponentHealth(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "health-")
	report := s.ComponentHealth(ctx)
	require.Len(t, report.Components, 2)
	assert.Equal(t, ComponentOK, brokerComponent(report, "database").State)
	assert.Equal(t, ComponentDisabled, brokerComponent(report, "credential-provider").State)
	assert.NotZero(t, report.CheckedAt)

	// The report is cached, so repeated views do not ping the database.
	again := s.ComponentHealth(ctx)
	assert.Equal(t, report.CheckedAt, again.CheckedAt)

	broken, err := sql.Open("postgres", os.Getenv("BROKER_TEST_DATABASE_URL"))
	require.NoError(t, err)
	brokenServer := postgresServer(t, broken, "health-broken-")
	require.NoError(t, broken.Close())
	brokenReport := brokenServer.ComponentHealth(ctx)
	assert.Equal(t, ComponentFailed, brokerComponent(brokenReport, "database").State)
	assert.Equal(t, ComponentDisabled, brokerComponent(brokenReport, "credential-provider").State, "a database failure says nothing about the credential provider")
	assert.Less(t, len(brokerComponent(brokenReport, "database").Reason), 80)

	// The healthy pool keeps working while another pool's database fails.
	_, err = s.Mint(ctx, time.Minute)
	require.NoError(t, err)
}
