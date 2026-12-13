package main

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/stretchr/testify/require"
)

func TestAuditRequest(t *testing.T) {
	// --attempts selects the history route, and the filters become a bounded
	// query; nothing is sent when an argument is malformed.
	path, attempts, flags, err := auditRequest([]string{"--attempts", "--job", "j1", "--limit", "5", "--json"})
	require.NoError(t, err)
	require.True(t, attempts)
	require.NotNil(t, flags["json"])
	require.Equal(t, "audit/attempts?job=j1&limit=5", path)

	path, attempts, _, err = auditRequest(nil)
	require.NoError(t, err)
	require.False(t, attempts)
	require.Equal(t, "audit", path)

	for _, args := range [][]string{{"extra"}, {"--unknown"}, {"--limit", "1", "--limit", "2"}, {"--limit"}} {
		_, _, _, err := auditRequest(args)
		require.Error(t, err, args)
	}
}

// Operator commands need only the remote origin, its CA, and a single token.
// In particular the command process does not get the broker's DSN or keyring.
func TestPostgresOperatorCLI(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	ctx := t.Context()
	// Other packages exercise live claims and logs in the same disposable
	// database. Never take migration locks on their worker and proof tables.
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := "operator_cli_" + api.RandomHex(8)
	_, err = admin.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() {
		_, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
		require.NoError(t, err)
	}()
	// Set search_path on every pooled connection, not just the first one.
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		require.NoError(t, err)
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, broker.Migrate(ctx, db))
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		return path
	}
	reader, writer := api.RandomHex(32), api.RandomHex(32)
	entries, err := json.Marshal([]broker.AdminTokenEntry{{Token: reader, Scopes: []broker.Scope{broker.ScopeFleetRead, broker.ScopeCredentialsRead}}, {Token: writer, Scopes: broker.AdminScopes}})
	require.NoError(t, err)
	auth, err := broker.NewAdminAuthorizer(broker.AdminConfig{TokensFile: file("tokens", string(entries))})
	require.NoError(t, err)
	b, err := broker.NewServer(db, broker.Config{Namespace: "cli-" + api.RandomHex(5), Pool: "build", PluginToken: api.RandomHex(32), Admin: auth, CredentialKeys: testRing(t, 5), Concurrency: 1})
	require.NoError(t, err)
	h := httptest.NewTLSServer(b)
	defer h.Close()
	t.Setenv("BROKER_URL", h.URL)
	t.Setenv("BROKER_CA_FILE", file("ca", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw}))))
	t.Setenv("BROKER_CA_PEM", "")
	t.Setenv("BROKER_ADMIN_TOKEN_FILE", file("reader", reader))
	t.Setenv("BROKER_DATABASE_URL", "")
	var out bytes.Buffer
	cli := func(args ...string) error { out.Reset(); return runAdmin(ctx, args[0], args[1:], &out) }
	id := "r-" + api.RandomHex(16)
	for _, args := range [][]string{{"drain", id}, {"revoke", id}, {"delete-worker", id}, {"mint", "15m"}, {"revoke-token", "absent"}, {"credential", "set", "one", "--entry", "TEST=value"}, {"credential", "delete", "one"}, {"credential", "rekey"}} {
		require.ErrorContains(t, cli(args...), "403", args)
		require.Empty(t, out.String())
	}
	require.NoError(t, cli("tokens", "list"))
	require.JSONEq(t, "[]", out.String())
	require.NoError(t, cli("credential", "list"))
	t.Setenv("BROKER_ADMIN_TOKEN_FILE", file("writer", writer))
	for _, action := range []string{"revoke", "drain"} {
		err := cli(action, id)
		require.ErrorContains(t, err, "404")
		require.ErrorContains(t, err, id)
		require.Empty(t, out.String())
	}
	require.NoError(t, cli("mint", "15m"))
	join := strings.TrimSpace(out.String())
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	client, err := runner.NewClientWithTLS(h.URL, nil, "", h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	worker, err := client.Enrol(ctx, pub, join, "host", "test", "native", nil, nil)
	require.NoError(t, err)
	id = worker.RunnerID
	for _, action := range []string{"drain", "revoke", "delete-worker"} {
		require.NoError(t, cli(action, id))
		require.Contains(t, out.String(), id)
	}
	require.NoError(t, cli("mint", "15m"))
	digest := api.HashToken(strings.TrimSpace(out.String()))
	require.NoError(t, cli("revoke-token", digest))
	require.NoError(t, cli("tokens", "list"))
	require.JSONEq(t, "[]", out.String())
	require.NoError(t, cli("credential", "set", "one", "--entry", "TEST=value"))
	require.NoError(t, cli("credential", "list", "--json"))
	require.NotContains(t, out.String(), "value")
	require.NoError(t, cli("credential", "rekey"))
	require.NoError(t, cli("credential", "delete", "one"))
}
