//go:build recoverydrill

package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

// The recovery drill uses the real broker handlers and real PostgreSQL. Each
// measurement below is printed in one sanitized line so the shell driver can
// publish it and enforce the agreed budgets without scraping test prose.
func recoveryMetric(name string, value float64, unit string) {
	fmt.Printf("RECOVERY_METRIC %s=%.3f unit=%s\n", name, value, unit)
}

func recoveryStateDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("RECOVERY_STATE_DIR")
	if dir == "" {
		return t.TempDir()
	}
	require.NoError(t, os.MkdirAll(dir, 0o700))
	return dir
}

func recoveryOpen(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.PingContext(t.Context()))
	return db
}

// recoveryVerifyDisposable proves that both the broker DSN and the control
// DSN point at the drill's disposable database before fault injection changes
// a connection limit or terminates a backend.
func recoveryVerifyDisposable(t *testing.T, ctx context.Context, db, control *sql.DB) {
	t.Helper()
	marker := os.Getenv("RECOVERY_DISPOSABLE_MARKER")
	require.NotEmpty(t, marker, "the drill must set RECOVERY_DISPOSABLE_MARKER")
	read := func(db *sql.DB) (string, int) {
		var database string
		var found int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&database))
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_recovery_marker WHERE marker=$1`, marker).Scan(&found))
		return database, found
	}
	brokerDatabase, brokerMarker := read(db)
	controlDatabase, controlMarker := read(control)
	require.Equal(t, 1, brokerMarker, "refusing fault injection without the drill marker")
	require.Equal(t, 1, controlMarker, "refusing fault injection without the drill marker on the control session")
	require.Equal(t, brokerDatabase, controlDatabase, "the control session must target the same database")
}

// recoveryRandomKey returns per-run key material. A drill must never depend on
// a key committed to the repository, and the unauthorized key must use the same
// identifier with different bytes so the failure really comes from decryption.
func recoveryRandomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, credentialKeyBytes)
	_, err := rand.Read(key)
	require.NoError(t, err)
	return key
}

func recoveryKeyring(t *testing.T, current string, keys map[string][]byte) *Keyring {
	t.Helper()
	ring, err := NewKeyring(current, keys)
	require.NoError(t, err)
	return ring
}

func recoveryWriteTokens(t *testing.T, path string, entries []AdminTokenEntry) {
	t.Helper()
	raw, err := json.Marshal(entries)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// recoveryAdmin performs one admin API request and returns its status and body.
func recoveryAdmin(t *testing.T, ctx context.Context, h *httptest.Server, token, method, path string, body io.Reader) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, h.URL+AdminPathPrefix+path, body)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := h.Client().Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, raw
}

func recoveryFleet(t *testing.T, ctx context.Context, h *httptest.Server, token string) (FleetSnapshot, error) {
	t.Helper()
	code, raw := recoveryAdmin(t, ctx, h, token, http.MethodGet, "fleet", nil)
	if code != http.StatusOK {
		return FleetSnapshot{}, fmt.Errorf("fleet returned %d", code)
	}
	var snap FleetSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return FleetSnapshot{}, err
	}
	return snap, nil
}

func recoveryHasJob(snap FleetSnapshot, id string) bool {
	for _, job := range snap.ActiveJobs {
		if job.ID == id {
			return true
		}
	}
	return false
}

type recoverySnapshotState struct {
	Namespace      string         `json:"namespace"`
	Pool           string         `json:"pool"`
	Scope          string         `json:"scope"`
	Credential     string         `json:"credential"`
	CredentialHash string         `json:"credentialHash"`
	DoneNode       string         `json:"doneNode"`
	DonePhase      string         `json:"donePhase"`
	QueuedNode     string         `json:"queuedNode"`
	Digest         string         `json:"digest"`
	Counts         map[string]int `json:"counts"`
}

// recoveryDigest is a canonical fingerprint of the rows the drill expects a
// restore to preserve. It covers jobs, credentials, attempts and audit events,
// all scoped to one pool, so a partial restore fails even when counts match.
func recoveryDigest(t *testing.T, ctx context.Context, db *sql.DB, scope string) (string, map[string]int) {
	t.Helper()
	// Include every column, with JSON framing and deterministic row order.
	// Only the final digest and counts leave this process.
	hash := sha256.New()
	counts := map[string]int{}
	for _, table := range []string{"jobs", "workers", "attempts", "credentials", "events", "tokens", "proofs", "identity_nonces", "outputs", "log_chunks"} {
		where := "scope=$1"
		switch table {
		case "outputs":
			where = "job IN (SELECT id FROM runner_broker_jobs WHERE scope=$1)"
		case "log_chunks":
			where = "job_id IN (SELECT id FROM runner_broker_jobs WHERE scope=$1)"
		case "proofs":
			where = "worker IN (SELECT id FROM runner_broker_workers WHERE scope=$1)"
		}
		rows, err := db.QueryContext(ctx, "SELECT to_jsonb(t)::text FROM runner_broker_"+table+" t WHERE "+where+" ORDER BY 1", scope)
		require.NoError(t, err)
		for rows.Next() {
			var row string
			require.NoError(t, rows.Scan(&row))
			fmt.Fprintf(hash, "%s:%d:%s", table, len(row), row)
			counts[table]++
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		require.Positive(t, counts[table], "missing fixture for %s", table)
	}
	return hex.EncodeToString(hash.Sum(nil)), counts
}

func recoveryWriteKeyring(t *testing.T, path, current string, keys map[string][]byte) {
	t.Helper()
	encoded := make(map[string]string, len(keys))
	for id, key := range keys {
		encoded[id] = base64.StdEncoding.EncodeToString(key)
	}
	raw, err := json.Marshal(struct {
		Current string            `json:"current"`
		Keys    map[string]string `json:"keys"`
	}{Current: current, Keys: encoded})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// recoverySnapshot writes the durable rows a restore must preserve: one
// completed job with its result and attempt, one queued job, an enrolled
// worker and an encrypted credential. It then records the expected counts,
// digest and key files beside the drill state, never in the database backup.
func recoverySnapshot(t *testing.T, ctx context.Context, db *sql.DB, admin *AdminAuthorizer, stateDir string) recoverySnapshotState {
	t.Helper()
	namespace := "restore-" + api.RandomHex(4)
	authorizedKey := recoveryRandomKey(t)
	unauthorizedKey := recoveryRandomKey(t)
	ring := recoveryKeyring(t, "k1", map[string][]byte{"k1": authorizedKey})
	s, err := NewServer(db, Config{
		Namespace:      namespace,
		Pool:           "build",
		PluginToken:    api.RandomHex(32),
		Admin:          admin,
		Concurrency:    2,
		CredentialKeys: ring,
	})
	require.NoError(t, err)
	h := httptest.NewTLSServer(s)
	defer h.Close()
	w, _, workerID := enrollWorker(t, ctx, s, h)
	_, rotated, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	require.NoError(t, w.Rotate(ctx, rotated))
	w, err = runner.NewClientWithTLS(h.URL, rotated, workerID, h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	_, _, revoked := enrollWorker(t, ctx, s, h)
	require.NoError(t, s.Revoke(ctx, revoked))
	_, err = s.Mint(ctx, time.Hour)
	require.NoError(t, err)
	require.NoError(t, s.consumeIdentityNonce(ctx, identityGrant{nonce: "recovery-test-nonce", expires: time.Now().Add(time.Hour)}))

	// Finish one job so the snapshot carries a result and an attempt.
	done := validSubmission()
	done.Workflow.Namespace, done.Workflow.UID, done.Node = namespace, "wf-restore-done", "workflow.done"
	done.Task.Outputs.Artifacts = []api.JobArtifact{{Name: "report", Path: "/work/report"}}
	_, err = s.submit(ctx, done)
	require.NoError(t, err)
	claimed, err := w.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.NoError(t, w.AppendLog(ctx, claimed.Job.ID, claimed.Job.Token, 0, []byte("recovery-log")))
	require.NoError(t, w.UploadArtifact(ctx, claimed.Job.ID, claimed.Job.Token, "report", strings.NewReader("recovery-output"), 15))
	require.NoError(t, w.Result(ctx, claimed.Job.ID, claimed.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	// Keep an uncertain manual hold and a granted retry in the snapshot.
	for _, node := range []string{"workflow.held", "workflow.authorized"} {
		in := validSubmission()
		in.Workflow.Namespace = namespace
		in.Node = node
		in.TimeoutSeconds = 3600
		in.RetryPolicy = "manual"
		_, err = s.submit(ctx, in)
		require.NoError(t, err)
		job, err := s.claim(ctx, workerID)
		require.NoError(t, err)
		require.NotNil(t, job)
		_, err = db.ExecContext(ctx, "UPDATE runner_broker_jobs SET lease=now()-interval '1 minute' WHERE id=$1", job.ID)
		require.NoError(t, err)
		if node == "workflow.authorized" {
			execution, _, _ := strings.Cut(job.AttemptID, ":")
			require.NoError(t, s.grantRetry(ctx, job.ID, execution, 1))
		}
	}
	delayed := validSubmission()
	delayed.Workflow.Namespace = namespace
	delayed.Node = "workflow.delayed"
	delayed.TimeoutSeconds = 3600
	_, err = s.submit(ctx, delayed)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "UPDATE runner_broker_jobs SET blocked_reason=$2,retry_at=now()+interval '1 hour' WHERE scope=$1 AND request->>'node'='workflow.delayed'", s.scope, blockedReasonProvider)
	require.NoError(t, err)

	// Keep one job queued and one credential encrypted under the keyring's
	// current key. The value itself is never written to the state file.
	value := "snapshot-" + api.RandomHex(8)
	_, err = s.PutCredential(ctx, "snapshot-secret", PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: value}}}, "recovery")
	require.NoError(t, err)
	queued := validSubmission()
	queued.TimeoutSeconds = 3600
	queued.Workflow.Namespace, queued.Workflow.UID, queued.Node = namespace, "wf-restore-queued", "workflow.queued"
	_, err = s.submit(ctx, queued)
	require.NoError(t, err)

	digest, counts := recoveryDigest(t, ctx, db, s.scope)
	valueHash := sha256.Sum256([]byte(value))
	state := recoverySnapshotState{
		Namespace:      namespace,
		Pool:           "build",
		Scope:          s.scope,
		Credential:     "snapshot-secret",
		CredentialHash: hex.EncodeToString(valueHash[:]),
		DoneNode:       done.Node,
		DonePhase:      api.PhaseSucceeded,
		QueuedNode:     queued.Node,
		Digest:         digest,
		Counts:         counts,
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(stateDir, "state.json"), raw, 0o600))
	recoveryWriteKeyring(t, filepath.Join(stateDir, "authorized-keyring.json"), "k1", map[string][]byte{"k1": authorizedKey})
	recoveryWriteKeyring(t, filepath.Join(stateDir, "unauthorized-keyring.json"), "k1", map[string][]byte{"k1": unauthorizedKey})
	return state
}

// TestRecoveryFailover rehearses a two-broker failover on one disposable
// PostgreSQL database: concurrent migrations, an acknowledged write served by
// the surviving replica after the first listener stops, a process restart
// during work, a database outage and reconnect, stale-lease fencing, uncertain
// outcomes, token reload, key rotation, revocation and cleanup.
func TestRecoveryFailover(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	controlDSN := os.Getenv("RECOVERY_CONTROL_DATABASE_URL")
	require.NotEmpty(t, dsn, "the drill must supply BROKER_TEST_DATABASE_URL")
	require.NotEmpty(t, controlDSN, "the drill must supply RECOVERY_CONTROL_DATABASE_URL")
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	dbA := recoveryOpen(t, dsn)
	dbB := recoveryOpen(t, dsn)
	controlDB := recoveryOpen(t, controlDSN)
	recoveryVerifyDisposable(t, ctx, dbA, controlDB)

	// Two replicas start at once; the advisory lock in Migrate makes one wait
	// for the other instead of racing the schema.
	migrateStart := time.Now()
	errs := make(chan error, 2)
	var group sync.WaitGroup
	for _, db := range []*sql.DB{dbA, dbB} {
		group.Add(1)
		go func(db *sql.DB) {
			defer group.Done()
			errs <- Migrate(ctx, db)
		}(db)
	}
	group.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	recoveryMetric("migration_race_seconds", time.Since(migrateStart).Seconds(), "s")

	namespace := "recovery-" + api.RandomHex(4)
	pluginToken := api.RandomHex(32)
	dir := recoveryStateDir(t)
	tokensPath := filepath.Join(t.TempDir(), "tokens.json")
	operator, viewer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	recoveryWriteTokens(t, tokensPath, []AdminTokenEntry{
		{Token: operator, Scopes: AdminScopes},
		{Token: viewer, Scopes: []Scope{ScopeFleetRead, ScopeLogsRead}},
	})
	adminA, err := NewAdminAuthorizer(AdminConfig{TokensFile: tokensPath})
	require.NoError(t, err)
	adminB, err := NewAdminAuthorizer(AdminConfig{TokensFile: tokensPath})
	require.NoError(t, err)
	cfgA := Config{Namespace: namespace, Pool: "build", PluginToken: pluginToken, Admin: adminA, Concurrency: 4, InterestSeconds: 60, RetentionHours: 1}
	cfgB := cfgA
	cfgB.Admin = adminB
	first, err := NewServer(dbA, cfgA)
	require.NoError(t, err)
	second, err := NewServer(dbB, cfgB)
	require.NoError(t, err)
	h1 := httptest.NewTLSServer(first)
	h2 := httptest.NewTLSServer(second)
	defer h2.Close()

	_, key1, id1 := enrollWorker(t, ctx, first, h1)
	// The same signed identity works against either replica because the
	// worker key and scope live in the shared database, not in one process.
	client2, err := runner.NewClientWithTLS(h2.URL, key1, id1, h2.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)

	// One acknowledged write is made through replica A, then A stops.
	ack := validSubmission()
	ack.Workflow.Namespace, ack.Workflow.UID, ack.Node = namespace, "wf-acknowledged", "workflow.acknowledged"
	_, err = first.submit(ctx, ack)
	require.NoError(t, err)
	var ackID string
	require.NoError(t, dbA.QueryRowContext(ctx, `SELECT id FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, first.scope, ack.Node).Scan(&ackID))

	disrupted := time.Now()
	h1.Close()
	for {
		snap, err := recoveryFleet(t, ctx, h2, operator)
		if err == nil && recoveryHasJob(snap, ackID) {
			break
		}
		if time.Since(disrupted) > 60*time.Second {
			t.Fatalf("the surviving broker did not serve the acknowledged write within 60s: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Service is not usable until a signed worker can claim the acknowledged
	// job and its result is persisted, so the failover clock runs that far.
	claimed, err := client2.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.Equal(t, ackID, claimed.Job.ID)
	require.NoError(t, client2.Result(ctx, claimed.Job.ID, claimed.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	var ackPhase string
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT result->>'phase' FROM runner_broker_jobs WHERE id=$1`, ackID).Scan(&ackPhase))
	require.Equal(t, api.PhaseSucceeded, ackPhase, "the acknowledged write was lost or unusable")
	failover := time.Since(disrupted)
	if failover > 60*time.Second {
		t.Fatalf("failover through claim and result took %s, budget is 60s", failover)
	}
	recoveryMetric("failover_seconds", failover.Seconds(), "s")

	// Leave a second acknowledged job executing on the surviving replica, then
	// restart replica A. The restarted process returns the completed result and
	// renews and accepts the in-flight attempt through the shared database.
	running := validSubmission()
	running.Workflow.Namespace, running.Workflow.UID, running.Node = namespace, "wf-executing", "workflow.executing"
	_, err = second.submit(ctx, running)
	require.NoError(t, err)
	active, err := client2.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, active.Job)
	require.Equal(t, running.Node, active.Job.NodeID)
	restartStart := time.Now()
	dbA2 := recoveryOpen(t, dsn)
	restarted, err := NewServer(dbA2, cfgA)
	require.NoError(t, err)
	h1b := httptest.NewTLSServer(restarted)
	defer h1b.Close()
	for {
		out, err := restarted.submit(ctx, ack)
		if err == nil && out.Result != nil && out.Result.Phase == api.PhaseSucceeded {
			break
		}
		if time.Since(restartStart) > 60*time.Second {
			t.Fatalf("the restarted broker did not return the acknowledged result within 60s: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Restart service is measured through the signed heartbeat and persisted
	// result for the attempt that was already executing, not the first read.
	clientA2, err := runner.NewClientWithTLS(h1b.URL, key1, id1, h1b.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	heartbeat, err := clientA2.Heartbeat(ctx, active.Job.ID, active.Job.Token)
	require.NoError(t, err)
	require.True(t, heartbeat.Continue, "the restarted replica must renew the in-flight lease")
	require.NoError(t, clientA2.Result(ctx, active.Job.ID, active.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	var runningPhase string
	require.NoError(t, dbA2.QueryRowContext(ctx, `SELECT result->>'phase' FROM runner_broker_jobs WHERE id=$1`, active.Job.ID).Scan(&runningPhase))
	require.Equal(t, api.PhaseSucceeded, runningPhase)
	restart := time.Since(restartStart)
	if restart > 60*time.Second {
		t.Fatalf("restart through claim and result took %s, budget is 60s", restart)
	}
	recoveryMetric("restart_seconds", restart.Seconds(), "s")
	recoveryMetric("restart_during_execution", 1, "count")

	// A manual-retry job loses its lease. The broker exposes the uncertain
	// outcome, requires an authorized grant, fences the old worker's result and
	// lets a second worker take the next attempt.
	uncertain := validSubmission()
	uncertain.Workflow.Namespace, uncertain.Workflow.UID, uncertain.Node = namespace, "wf-uncertain", "workflow.uncertain"
	uncertain.RetryPolicy = "manual"
	_, err = second.submit(ctx, uncertain)
	require.NoError(t, err)
	stale, err := client2.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, stale.Job)
	require.Equal(t, "workflow.uncertain", stale.Job.NodeID)
	_, err = dbB.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=clock_timestamp()-interval '1 second' WHERE id=$1`, stale.Job.ID)
	require.NoError(t, err)
	out, err := second.submit(ctx, uncertain)
	require.NoError(t, err)
	require.Contains(t, out.Evidence, "uncertain")
	fleet, err := second.computeFleet(ctx)
	require.NoError(t, err)
	var queuedJob ActiveJob
	for _, job := range fleet.ActiveJobs {
		if job.ID == stale.Job.ID {
			queuedJob = job
		}
	}
	require.Equal(t, reasonManualRetry, queuedJob.RetryState)
	execution, _, ok := strings.Cut(stale.Job.AttemptID, ":")
	require.True(t, ok)
	code, raw := recoveryAdmin(t, ctx, h2, operator, http.MethodPost, "retry", strings.NewReader(fmt.Sprintf(`{"jobID":%q,"executionID":%q,"attempt":1}`, stale.Job.ID, execution)))
	require.Equal(t, http.StatusNoContent, code, string(raw))
	w2, _, id2 := enrollWorker(t, ctx, second, h2)
	next, err := w2.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, next.Job)
	require.Equal(t, 2, next.Job.Attempt)
	require.ErrorIs(t, second.complete(ctx, id1, api.ResultRequest{JobID: stale.Job.ID, Token: stale.Job.Token, Result: api.Result{Phase: api.PhaseSucceeded}}), errConflict)
	var stillOpen bool
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT result IS NULL FROM runner_broker_jobs WHERE id=$1`, stale.Job.ID).Scan(&stillOpen))
	require.True(t, stillOpen, "a stale lease must not write a result")
	require.NoError(t, w2.Result(ctx, next.Job.ID, next.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	recoveryMetric("stale_lease_fenced", 1, "count")
	recoveryMetric("uncertain_outcomes_visible", 1, "count")

	// Reload the admin token list as a SIGHUP would: the old token stops
	// working, the new token works, and a viewer still cannot mutate.
	oldOperator, newOperator := operator, strings.Repeat("c", 40)
	newViewer := strings.Repeat("d", 40)
	recoveryWriteTokens(t, tokensPath, []AdminTokenEntry{
		{Token: newOperator, Scopes: AdminScopes},
		{Token: newViewer, Scopes: []Scope{ScopeFleetRead}},
	})
	reloadStart := time.Now()
	require.NoError(t, adminA.Reload())
	require.NoError(t, adminB.Reload())
	code, _ = recoveryAdmin(t, ctx, h2, oldOperator, http.MethodGet, "fleet", nil)
	require.Equal(t, http.StatusUnauthorized, code)
	code, _ = recoveryAdmin(t, ctx, h2, newViewer, http.MethodPost, "workers/"+id1+"/drain", nil)
	require.Equal(t, http.StatusForbidden, code)
	code, _ = recoveryAdmin(t, ctx, h2, newOperator, http.MethodGet, "fleet", nil)
	require.Equal(t, http.StatusOK, code)
	recoveryMetric("admin_token_rotation_seconds", time.Since(reloadStart).Seconds(), "s")

	// Interrupt database connectivity for both brokers, then restore it. A
	// broker must fail cleanly while the database is unavailable and reconnect
	// without a restart. The marker check above proves both URLs target the
	// drill's disposable database before a connection limit is changed.
	control, err := controlDB.Conn(ctx)
	require.NoError(t, err)
	var database string
	require.NoError(t, control.QueryRowContext(ctx, `SELECT current_database()`).Scan(&database))
	t.Cleanup(func() { _ = control.Close() })
	t.Cleanup(func() {
		// A failed assertion must not leave the disposable database refusing
		// connections for the cleanup checks that follow this test.
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = control.ExecContext(cleanupCtx, fmt.Sprintf(`ALTER DATABASE %s CONNECTION LIMIT -1`, pq.QuoteIdentifier(database)))
	})
	outage := time.Now()
	_, err = control.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid<>pg_backend_pid()`, database)
	require.NoError(t, err)
	_, err = control.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s CONNECTION LIMIT 0`, pq.QuoteIdentifier(database)))
	require.NoError(t, err)
	// Hold the outage long enough to be a real interval rather than a single
	// failed round trip, while the control connection stays open.
	time.Sleep(time.Second)
	short, shortCancel := context.WithTimeout(ctx, 3*time.Second)
	_, err = second.Mint(short, time.Minute)
	shortCancel()
	require.Error(t, err, "a broker must not claim success while the database refuses connections")
	_, err = control.ExecContext(ctx, fmt.Sprintf(`ALTER DATABASE %s CONNECTION LIMIT -1`, pq.QuoteIdentifier(database)))
	require.NoError(t, err)
	reconnectStart := time.Now()
	for {
		probe, probeCancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = second.Mint(probe, time.Minute)
		probeCancel()
		if err == nil {
			break
		}
		if time.Since(reconnectStart) > 30*time.Second {
			t.Fatalf("the broker did not reconnect within 30s: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	recoveryMetric("db_outage_seconds", time.Since(outage).Seconds(), "s")
	recoveryMetric("db_reconnect_seconds", time.Since(reconnectStart).Seconds(), "s")
	var acknowledgedPhase string
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT result->>'phase' FROM runner_broker_jobs WHERE id=$1`, ackID).Scan(&acknowledgedPhase))
	require.Equal(t, api.PhaseSucceeded, acknowledgedPhase, "acknowledged data was lost across the database outage")
	acknowledged := []string{ackID, active.Job.ID, next.Job.ID}
	var recovered int
	require.NoError(t, dbB.QueryRowContext(ctx, "SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND id=ANY($2) AND result->>'phase'=$3", second.scope, pq.Array(acknowledged), api.PhaseSucceeded).Scan(&recovered))
	recoveryMetric("acknowledged_writes", float64(len(acknowledged)), "count")
	recoveryMetric("recovered_writes", float64(recovered), "count")
	require.Equal(t, len(acknowledged), recovered)

	// Rotate the credential keyring online: new writes use the new key, rekey
	// moves old rows, and a broker holding only the retired key cannot read
	// them. A credential backup is therefore useful only with its key.
	rotateNamespace := "rotate-" + api.RandomHex(4)
	oldKey, newKey := recoveryRandomKey(t), recoveryRandomKey(t)
	rotated, err := NewServer(dbB, Config{Namespace: rotateNamespace, Pool: "build", PluginToken: api.RandomHex(32), Admin: adminB, Concurrency: 2, CredentialKeys: recoveryKeyring(t, "k1", map[string][]byte{"k1": oldKey})})
	require.NoError(t, err)
	hr := httptest.NewTLSServer(rotated)
	defer hr.Close()
	_, err = rotated.PutCredential(ctx, "rotated-secret", PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: "before-rotation"}}}, "recovery")
	require.NoError(t, err)
	rotationStart := time.Now()
	require.NoError(t, rotated.ReloadCredentialKeys(recoveryKeyring(t, "k2", map[string][]byte{"k2": newKey, "k1": oldKey})))
	_, err = rotated.PutCredential(ctx, "new-secret", PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: "after-rotation"}}}, "recovery")
	require.NoError(t, err)
	moved, err := rotated.RekeyCredentials(ctx)
	require.NoError(t, err)
	require.Positive(t, moved)
	var keyIDs []string
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT array_agg(DISTINCT key_id) FROM runner_broker_credentials WHERE scope=$1`, rotated.scope).Scan(pq.Array(&keyIDs)))
	require.Equal(t, []string{"k2"}, keyIDs)
	var keyID string
	var nonce, ciphertext, wrapped []byte
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT key_id,nonce,ciphertext,wrapped_dek FROM runner_broker_credentials WHERE scope=$1 AND name='rotated-secret'`, rotated.scope).Scan(&keyID, &nonce, &ciphertext, &wrapped))
	currentCipher, err := rotated.credentialCipher()
	require.NoError(t, err)
	entries, err := currentCipher.open(ctx, "rotated-secret", sealedCredential{keyID: keyID, wrappedDEK: wrapped, nonce: nonce, ciphertext: ciphertext})
	require.NoError(t, err)
	require.Equal(t, "before-rotation", entries[0].Value)
	retired, err := NewServer(dbB, Config{Namespace: rotateNamespace, Pool: "build", PluginToken: api.RandomHex(32), Admin: adminB, Concurrency: 2, CredentialKeys: recoveryKeyring(t, "k1", map[string][]byte{"k1": oldKey})})
	require.NoError(t, err)
	retiredCipher, err := retired.credentialCipher()
	require.NoError(t, err)
	_, err = retiredCipher.open(ctx, "rotated-secret", sealedCredential{keyID: keyID, wrappedDEK: wrapped, nonce: nonce, ciphertext: ciphertext})
	require.Error(t, err, "a broker without the current key must not decrypt the rotated row")
	recoveryMetric("key_rotation_seconds", time.Since(rotationStart).Seconds(), "s")

	// Revoke, delete and clean up. The revoked identity loses access at once,
	// its retained row can be removed, and finished jobs leave under the
	// configured retention.
	code, raw = recoveryAdmin(t, ctx, h2, newOperator, http.MethodPost, "workers/"+id2+"/revoke", nil)
	require.Equal(t, http.StatusOK, code, string(raw))
	require.Error(t, w2.Update(ctx, api.UpdateMetadata{}))
	code, raw = recoveryAdmin(t, ctx, h2, newOperator, http.MethodPost, "workers/"+id2+"/delete", nil)
	require.Equal(t, http.StatusNoContent, code, string(raw))
	var workers int
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_workers WHERE scope=$1 AND id=$2`, second.scope, id2).Scan(&workers))
	require.Zero(t, workers)
	require.NoError(t, rotated.DeleteCredential(ctx, "rotated-secret"))
	require.NoError(t, rotated.DeleteCredential(ctx, "new-secret"))
	// Age finished work past the configured retention and let maintenance
	// prune it, as the production broker does on its periodic tick.
	_, err = dbB.ExecContext(ctx, `UPDATE runner_broker_jobs SET finished=clock_timestamp()-interval '2 hours' WHERE scope=$1 AND result IS NOT NULL`, second.scope)
	require.NoError(t, err)
	require.NoError(t, second.Maintain(ctx))
	var finished int
	require.NoError(t, dbB.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND result IS NOT NULL`, second.scope).Scan(&finished))
	require.Zero(t, finished, "finished jobs must leave under the configured retention")
	recoveryMetric("revocation_cleanup", 1, "count")

	// Persist a restore fixture last, so the snapshot reflects a settled
	// database rather than one of the fault-injection windows.
	state := recoverySnapshot(t, ctx, dbB, adminB, dir)
	t.Logf("restore fixture scope %s digest %s", state.Scope, state.Digest)
}

// TestRecoveryRestore verifies a real pg_dump/pg_restore round trip: the
// restored schema, rows and audit history match the snapshot, the encrypted
// credential opens with its authorized key, and any other key fails.
func TestRecoveryRestore(t *testing.T) {
	dsn := os.Getenv("BROKER_RESTORE_DATABASE_URL")
	require.NotEmpty(t, dsn, "the drill must supply BROKER_RESTORE_DATABASE_URL")
	stateDir := os.Getenv("RECOVERY_STATE_DIR")
	require.NotEmpty(t, stateDir, "RECOVERY_STATE_DIR must name the drill state directory")
	raw, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	require.NoError(t, err)
	var state recoverySnapshotState
	require.NoError(t, json.Unmarshal(raw, &state))

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	db := recoveryOpen(t, dsn)
	restoreStart := time.Now()
	require.NoError(t, Migrate(ctx, db))
	digest, counts := recoveryDigest(t, ctx, db, state.Scope)
	require.Equal(t, state.Digest, digest, "the restored rows differ from the snapshot")
	require.Equal(t, state.Counts, counts)

	authorized, err := os.ReadFile(filepath.Join(stateDir, "authorized-keyring.json"))
	require.NoError(t, err)
	ring, err := ParseKeyring(string(authorized))
	require.NoError(t, err)
	server, err := NewServer(db, Config{Namespace: state.Namespace, Pool: state.Pool, PluginToken: api.RandomHex(32), Concurrency: 1, CredentialKeys: ring})
	require.NoError(t, err)
	var keyID string
	var nonce, ciphertext, wrapped []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT key_id,nonce,ciphertext,wrapped_dek FROM runner_broker_credentials WHERE scope=$1 AND name=$2`, state.Scope, state.Credential).Scan(&keyID, &nonce, &ciphertext, &wrapped))
	cipher, err := server.credentialCipher()
	require.NoError(t, err)
	entries, err := cipher.open(ctx, state.Credential, sealedCredential{keyID: keyID, wrappedDEK: wrapped, nonce: nonce, ciphertext: ciphertext})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	valueHash := sha256.Sum256([]byte(entries[0].Value))
	require.Equal(t, state.CredentialHash, hex.EncodeToString(valueHash[:]))
	require.NotContains(t, string(ciphertext), entries[0].Value)

	unauthorized, err := os.ReadFile(filepath.Join(stateDir, "unauthorized-keyring.json"))
	require.NoError(t, err)
	wrongRing, err := ParseKeyring(string(unauthorized))
	require.NoError(t, err)
	wrongServer, err := NewServer(db, Config{Namespace: state.Namespace, Pool: state.Pool, PluginToken: api.RandomHex(32), Concurrency: 1, CredentialKeys: wrongRing})
	require.NoError(t, err)
	wrongCipher, err := wrongServer.credentialCipher()
	require.NoError(t, err)
	_, err = wrongCipher.open(ctx, state.Credential, sealedCredential{keyID: keyID, wrappedDEK: wrapped, nonce: nonce, ciphertext: ciphertext})
	require.Error(t, err, "an unauthorized key must not decrypt the restored credential")

	var donePhase string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT result->>'phase' FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, state.Scope, state.DoneNode).Scan(&donePhase))
	require.Equal(t, state.DonePhase, donePhase)
	var queuedOpen bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT result IS NULL FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, state.Scope, state.QueuedNode).Scan(&queuedOpen))
	require.True(t, queuedOpen)

	// A restored database is not verified until a real signed worker can claim
	// its queued job and the result is persisted there.
	h := httptest.NewTLSServer(server)
	defer h.Close()
	worker, _, _ := enrollWorker(t, ctx, server, h)
	claimed, err := worker.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.Equal(t, "workflow.authorized", claimed.Job.NodeID)
	require.Equal(t, 2, claimed.Job.Attempt)
	require.NoError(t, worker.Result(ctx, claimed.Job.ID, claimed.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	claimed, err = worker.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.Equal(t, state.QueuedNode, claimed.Job.NodeID)
	require.NoError(t, worker.Result(ctx, claimed.Job.ID, claimed.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	var restoredPhase string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT result->>'phase' FROM runner_broker_jobs WHERE id=$1`, claimed.Job.ID).Scan(&restoredPhase))
	require.Equal(t, api.PhaseSucceeded, restoredPhase)
	require.ErrorIs(t, server.consumeIdentityNonce(ctx, identityGrant{nonce: "recovery-test-nonce", expires: time.Now().Add(time.Hour)}), errIdentityRejected)
	log, err := server.JobLogs(ctx, "wf-restore-done", state.DoneNode, 0, 0)
	require.NoError(t, err)
	require.Equal(t, "recovery-log", log.Data)
	var output string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT convert_from(o.content,'UTF8') FROM runner_broker_outputs o JOIN runner_broker_jobs j ON j.id=o.job WHERE j.scope=$1 AND o.name='report'", state.Scope).Scan(&output))
	require.Equal(t, "recovery-output", output)
	waiting, err := server.computeFleet(ctx)
	require.NoError(t, err)
	require.Len(t, waiting.ActiveJobs, 2)
	for _, job := range waiting.ActiveJobs {
		switch job.NodeName {
		case "workflow.held":
			require.Equal(t, reasonManualRetry, job.RetryState)
		case "workflow.delayed":
			require.NotNil(t, job.RetryAt)
		default:
			t.Fatal("unexpected restored job")
		}
	}
	recoveryMetric("restore_tables_verified", float64(len(counts)), "count")
	recoveryMetric("restore_verified_seconds", time.Since(restoreStart).Seconds(), "s")
}
