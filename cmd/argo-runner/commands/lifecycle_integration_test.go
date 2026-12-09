package commands

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// Exercise the stock agent RPC contract through the real plugin, PostgreSQL,
// runner commands and Docker. Neither fake claims nor a host socket are used.
func TestIntegrationRunnerLifecycle(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" || os.Getenv("RUNNER_DOCKER_INTEGRATION") == "" {
		t.Skip("requires disposable PostgreSQL and Docker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, broker.Migrate(ctx, db))
	ns := "e2e-" + api.RandomHex(5)
	token := api.RandomHex(32)
	b, err := broker.NewServer(db, broker.Config{Namespace: ns, Pool: "build", PluginToken: token, Concurrency: 1})
	require.NoError(t, err)
	var claims atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == api.APIPathPrefix+"/claim" {
			claims.Add(1)
		}
		b.ServeHTTP(w, r)
	}))
	defer server.Close()
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		return path
	}
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	t.Setenv("BROKER_CA_FILE", file("ca", strings.Repeat(ca, 1+200000/len(ca))))
	t.Setenv("BROKER_CA_PEM", "")
	join, err := b.Mint(ctx, time.Minute)
	require.NoError(t, err)
	joinFile := file("join", join)
	t.Setenv("ARGO_RUNNER_JOIN_TOKEN_FILE", joinFile)
	t.Setenv("ARGO_RUNNER_CREDENTIALS_DIR", filepath.Join(dir, "state"))
	cli := func(args ...string) {
		t.Helper()
		c := NewCommand()
		c.SetArgs(args)
		require.NoError(t, c.ExecuteContext(ctx))
	}
	cli("enrol", "--server", server.URL)
	require.NoError(t, os.Remove(joinFile))
	snap, err := b.Fleet(ctx)
	require.NoError(t, err)
	require.Len(t, snap.Workers, 1)
	host, err := os.Hostname()
	require.NoError(t, err)
	require.Equal(t, host, snap.Workers[0].Hostname)
	id := snap.Workers[0].ID
	cli("update", "--labels", "test", "--hostname", "worker-1")
	snap, err = b.Fleet(ctx)
	require.NoError(t, err)
	require.Len(t, snap.Workers, 1)
	require.Equal(t, id, snap.Workers[0].ID)
	require.Equal(t, "worker-1", snap.Workers[0].Hostname)
	p := broker.NewPluginEndpoint(server.URL, token, file("rpc", "local"), ns, "build", nil)
	body := `{"workflow":{"metadata":{"uid":"uid","namespace":"` + ns + `","name":"wf"}},"template":{"plugin":{"runner":{"pool":"build","node":"wf.remote","runsOn":["test"],"image":"docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec","command":["sh","-ec"],"args":["echo hello > /work/out"]}},"outputs":{"parameters":[{"name":"message","valueFrom":{"path":"/work/out"}}]}}}`
	execute := func() string {
		req := httptest.NewRequest(http.MethodPost, broker.PluginPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
		return rec.Body.String()
	}
	require.Contains(t, execute(), `"phase":"Running"`)
	strict := NewCommand()
	strict.SetArgs([]string{"run", "--once", "--policy", file("policy", `{"allowedRegistries":["docker.io"],"workspaceMB":1024}`)})
	require.ErrorContains(t, strict.ExecuteContext(ctx), "workspaceMB=1024")
	require.Zero(t, claims.Load(), "must not claim and fail an already queued job")
	cli("run", "--once", "--policy", file("policy", `{"allowedRegistries":["docker.io"],"workspaceMB":1024,"allowUnenforcedWorkspaceQuota":true}`))
	var reply struct {
		Node struct {
			Phase   string
			Outputs struct {
				Parameters []struct{ Name, Value string }
			}
		}
	}
	require.NoError(t, json.Unmarshal([]byte(execute()), &reply))
	require.Equal(t, "Succeeded", reply.Node.Phase)
	require.Len(t, reply.Node.Outputs.Parameters, 1)
	require.Equal(t, "hello", strings.TrimSpace(reply.Node.Outputs.Parameters[0].Value))
}
