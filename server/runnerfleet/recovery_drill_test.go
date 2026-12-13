//go:build recoverydrill

package runnerfleet

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

const recoveryFleetImage = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"

func recoveryFleetMetric(name string, value float64, unit string) {
	fmt.Printf("RECOVERY_METRIC %s=%.3f unit=%s\n", name, value, unit)
}

func recoveryFleetTokens(t *testing.T, path string, entries []broker.AdminTokenEntry) {
	t.Helper()
	raw, err := json.Marshal(entries)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

func recoveryFleetEnroll(t *testing.T, ctx context.Context, s *broker.Server, h *httptest.Server) (*runner.Client, ed25519.PrivateKey, string) {
	t.Helper()
	join, err := s.Mint(ctx, time.Minute)
	require.NoError(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	tlsConfig := h.Client().Transport.(*http.Transport).TLSClientConfig
	unsigned, err := runner.NewClientWithTLS(h.URL, nil, "", tlsConfig)
	require.NoError(t, err)
	info, err := unsigned.Enrol(ctx, pub, join, "host", "test", "native", nil, nil)
	require.NoError(t, err)
	signed, err := runner.NewClientWithTLS(h.URL, key, info.RunnerID, tlsConfig)
	require.NoError(t, err)
	return signed, key, info.RunnerID
}

// recoveryFleetSubmit sends one remote step through the broker's real plugin
// submission route and returns its acknowledged job ID.
func recoveryFleetSubmit(t *testing.T, ctx context.Context, db *sql.DB, h *httptest.Server, pluginToken, namespace, uid, node string) string {
	t.Helper()
	body := fmt.Sprintf(`{"workflow":{"uid":%q,"name":"workflow","namespace":%q},"node":%q,"timeoutSeconds":60,"task":{"image":%q}}`, uid, namespace, node, recoveryFleetImage)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+broker.SubmitPath, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+pluginToken)
	res, err := h.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, res.StatusCode, string(raw))
	var id string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, namespace+"/build", node).Scan(&id))
	return id
}

func recoveryFleetAdmin(t *testing.T, ctx context.Context, h *httptest.Server, token, method, path string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, h.URL+broker.AdminPathPrefix+path, body)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := h.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, raw
}

func recoveryFleetJobs(resp FleetResponse) []string {
	nodes := []string{}
	for _, pool := range resp.Pools {
		for _, job := range pool.ActiveJobs {
			nodes = append(nodes, job.NodeName)
		}
	}
	return nodes
}

// TestRecoveryFleetFailover runs two real Runner Fleet handlers against two
// real broker replicas with independent database connections. It uses the
// handler's real SelfSubjectAccessReview path for simulated callers, stops the
// first broker, and measures the surviving handler serving fresh traffic and
// persisted writes within the 60 second budget before restarting the replica.
func TestRecoveryFleetFailover(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BROKER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	dbA, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = dbA.Close() }()
	dbB, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = dbB.Close() }()
	require.NoError(t, broker.Migrate(ctx, dbA))
	require.NoError(t, broker.Migrate(ctx, dbB))

	namespace := "fleet-" + api.RandomHex(4)
	tokensPath := filepath.Join(t.TempDir(), "tokens.json")
	readToken, writeToken := strings.Repeat("r", 40), strings.Repeat("w", 40)
	recoveryFleetTokens(t, tokensPath, []broker.AdminTokenEntry{
		{Token: readToken, Scopes: broker.AdminScopes},
		{Token: writeToken, Scopes: broker.AdminScopes},
	})
	adminA, err := broker.NewAdminAuthorizer(broker.AdminConfig{TokensFile: tokensPath})
	require.NoError(t, err)
	adminB, err := broker.NewAdminAuthorizer(broker.AdminConfig{TokensFile: tokensPath})
	require.NoError(t, err)
	pluginToken := api.RandomHex(32)
	cfg := broker.Config{Namespace: namespace, Pool: "build", PluginToken: pluginToken, Concurrency: 4, InterestSeconds: 60}
	cfg.Admin = adminA
	first, err := broker.NewServer(dbA, cfg)
	require.NoError(t, err)
	cfg.Admin = adminB
	second, err := broker.NewServer(dbB, cfg)
	require.NoError(t, err)
	h1 := httptest.NewTLSServer(first)
	h2 := httptest.NewTLSServer(second)
	defer h2.Close()

	_, _, workerID := recoveryFleetEnroll(t, ctx, first, h1)
	epA := BrokerEndpoint{Namespace: namespace, Pool: "build", BaseURL: h1.URL, Mode: ModeManaged, Token: readToken, WriteToken: writeToken, Client: h1.Client()}
	epB := BrokerEndpoint{Namespace: namespace, Pool: "build", BaseURL: h2.URL, Mode: ModeManaged, Token: readToken, WriteToken: writeToken, Client: h2.Client()}

	operator, _ := newCaller(t, everyFleetGrant(namespace)...)
	viewer, _ := newCaller(t, fleetGrant{"get", resourceRunnerPools, namespace})

	recoveryFleetSubmit(t, ctx, dbA, h1, pluginToken, namespace, "wf-fleet-ack", "workflow.ack")
	handlerA := NewHandler([]BrokerEndpoint{epA}, "", nil)
	handlerB := NewHandler([]BrokerEndpoint{epB}, "", nil)
	status, fleetA := listFleet(t, handlerA, operator, PathPrefix+"?namespace="+namespace)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, recoveryFleetJobs(fleetA), "workflow.ack")
	status, fleetB := listFleet(t, handlerB, operator, PathPrefix+"?namespace="+namespace)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, recoveryFleetJobs(fleetB), "workflow.ack", "the second replica must serve the acknowledged write")

	// A viewer may read the pool but not mutate it; the operator's drain is a
	// real mutation and is checked in PostgreSQL, not only in a reply.
	req := httptest.NewRequestWithContext(viewer, http.MethodPost, PathPrefix+"/pools/"+namespace+"/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":true}`))
	rec := httptest.NewRecorder()
	handlerB.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)
	var draining bool
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT draining FROM runner_broker_workers WHERE id=$1`, workerID).Scan(&draining))
	require.False(t, draining)
	req = httptest.NewRequestWithContext(operator, http.MethodPost, PathPrefix+"/pools/"+namespace+"/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":true}`))
	rec = httptest.NewRecorder()
	handlerB.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT draining FROM runner_broker_workers WHERE id=$1`, workerID).Scan(&draining))
	require.True(t, draining, "the handler's mutation must reach the broker's database")

	// Start the failover clock before the shutdown and keep using the
	// surviving handler B. A real resume mutation invalidates its fleet cache,
	// so the evidence comes from fresh broker traffic rather than a cached
	// snapshot.
	disrupted := time.Now()
	h1.Close()
	recoveryFleetSubmit(t, ctx, dbB, h2, pluginToken, namespace, "wf-fleet-next", "workflow.next")
	req = httptest.NewRequestWithContext(operator, http.MethodPost, PathPrefix+"/pools/"+namespace+"/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":false}`))
	rec = httptest.NewRecorder()
	handlerB.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var failover time.Duration
	for {
		status, resp := listFleet(t, handlerB, operator, PathPrefix+"?namespace="+namespace)
		if status == http.StatusOK && len(resp.Pools) == 1 && resp.Pools[0].Error == "" {
			nodes := recoveryFleetJobs(resp)
			if contains(nodes, "workflow.next") && contains(nodes, "workflow.ack") {
				failover = time.Since(disrupted)
				break
			}
		}
		if time.Since(disrupted) > 60*time.Second {
			t.Fatalf("the surviving handler did not serve fresh traffic within 60s")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if failover > 60*time.Second {
		t.Fatalf("fleet failover took %s, budget is 60s", failover)
	}
	recoveryFleetMetric("fleet_failover_seconds", failover.Seconds(), "s")
	recoveryFleetMetric("fleet_handlers", 2, "count")
	recoveryFleetMetric("fleet_brokers", 2, "count")

	// A handler pointed at the stopped replica reports that pool offline
	// rather than reusing a healthy cached snapshot.
	offline := NewHandler([]BrokerEndpoint{epA}, "", nil)
	offlineStart := time.Now()
	status, resp := listFleet(t, offline, operator, PathPrefix+"?namespace="+namespace)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, resp.Pools, 1)
	require.NotEmpty(t, resp.Pools[0].Error)
	require.Equal(t, "offline", resp.Pools[0].Health.Status)
	recoveryFleetMetric("fleet_offline_detection_seconds", time.Since(offlineStart).Seconds(), "s")

	// Restart replica A with fresh database connections and point a new
	// handler at it. Both writes must be visible without a restart of B.
	restartStart := time.Now()
	dbA2, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer func() { _ = dbA2.Close() }()
	cfg.Admin = adminA
	restarted, err := broker.NewServer(dbA2, cfg)
	require.NoError(t, err)
	h1b := httptest.NewTLSServer(restarted)
	defer h1b.Close()
	epA2 := BrokerEndpoint{Namespace: namespace, Pool: "build", BaseURL: h1b.URL, Mode: ModeManaged, Token: readToken, WriteToken: writeToken, Client: h1b.Client()}
	restartedHandler := NewHandler([]BrokerEndpoint{epA2}, "", nil)
	var restart time.Duration
	for {
		status, resp := listFleet(t, restartedHandler, operator, PathPrefix+"?namespace="+namespace)
		if status == http.StatusOK && len(resp.Pools) == 1 && resp.Pools[0].Error == "" {
			nodes := recoveryFleetJobs(resp)
			if contains(nodes, "workflow.next") && contains(nodes, "workflow.ack") {
				restart = time.Since(restartStart)
				break
			}
		}
		if time.Since(restartStart) > 60*time.Second {
			t.Fatalf("the restarted replica did not return to service within 60s")
		}
		time.Sleep(100 * time.Millisecond)
	}
	recoveryFleetMetric("fleet_restart_seconds", restart.Seconds(), "s")
	expected := []string{"workflow.ack", "workflow.next"}
	var recovered int
	require.NoError(t, dbA2.QueryRowContext(ctx, "SELECT count(DISTINCT request->>'node') FROM runner_broker_jobs WHERE scope=$1 AND request->>'node' IN ($2,$3)", namespace+"/build", expected[0], expected[1]).Scan(&recovered))
	recoveryFleetMetric("fleet_acknowledged_writes", float64(len(expected)), "count")
	recoveryFleetMetric("fleet_recovered_writes", float64(recovered), "count")
	require.Equal(t, len(expected), recovered)

	// Revoke and delete the worker through the surviving handler and the
	// broker's scoped admin API, then confirm the persisted cleanup.
	req = httptest.NewRequestWithContext(operator, http.MethodPost, PathPrefix+"/pools/"+namespace+"/build/workers/"+workerID+"/revoke", nil)
	rec = httptest.NewRecorder()
	handlerB.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var active bool
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT active FROM runner_broker_workers WHERE id=$1`, workerID).Scan(&active))
	require.False(t, active)
	code, raw := recoveryFleetAdmin(t, ctx, h2, writeToken, http.MethodPost, "workers/"+workerID+"/delete", nil)
	require.Equal(t, http.StatusNoContent, code, string(raw))
	var workers int
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_workers WHERE scope=$1`, namespace+"/build").Scan(&workers))
	require.Zero(t, workers)
	status, resp = listFleet(t, handlerB, operator, PathPrefix+"?namespace="+namespace)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, resp.Pools, 1)
	require.Empty(t, resp.Pools[0].Workers)
	recoveryFleetMetric("fleet_revocation_cleanup", 1, "count")
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
