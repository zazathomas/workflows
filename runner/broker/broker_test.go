package broker

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	argo "github.com/argoproj/argo-workflows/v4/pkg/plugins/executor"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
)

const testImage = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"

func TestPluginAuthAndRouting(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("argo-secret\n"), 0600))
	p, err := NewPlugin("https://broker.example", strings.Repeat("x", 40), tokenFile, "builds", "build")
	require.NoError(t, err)
	for _, tc := range []struct {
		token, body string
		code        int
		response    string
	}{
		{"bad", `{}`, 403, "forbidden"},
		{"argo-secret", `{"workflow":{"metadata":{}},"template":{"plugin":{"another":{}}}}`, 200, `{}`},
		{"argo-secret", `{"workflow":{"metadata":{"namespace":"elsewhere"}},"template":{"plugin":{"runner":{"pool":"build","image":"` + testImage + `","node":"wf"}}}}`, 200, `"phase":"Error"`},
		// Credential names are validated by api.RunnerTemplate.Validate before anything reaches the broker.
		{"argo-secret", `{"workflow":{"metadata":{"namespace":"builds"}},"template":{"plugin":{"runner":{"pool":"build","image":"` + testImage + `","node":"wf","credentials":["Bad_Name"]}}}}`, 200, `"invalid runner template"`},
	} {
		req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		require.Equal(t, tc.code, w.Code)
		require.Contains(t, w.Body.String(), tc.response)
	}
}

// TestPluginForwardsCredentialNames checks that validated credential names
// travel with the submission. The plugin holds no values, so none can.
func TestPluginForwardsCredentialNames(t *testing.T) {
	var forwarded submission
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, SubmitPath, r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&forwarded))
		reply(w, 200, outcome{})
	}))
	defer h.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("argo-secret\n"), 0600))
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw}))
	p, err := NewPlugin(h.URL, strings.Repeat("x", 40), tokenFile, "builds", "build", ca)
	require.NoError(t, err)
	body := `{"workflow":{"metadata":{"namespace":"builds","uid":"wf","name":"workflow"}},"template":{"plugin":{"runner":{"pool":"build","image":"` + testImage + `","node":"workflow.remote","credentials":["registry","prod-api"]}}}}`
	req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer argo-secret")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Equal(t, []string{"registry", "prod-api"}, forwarded.Credentials)
	require.Equal(t, "workflow.remote", forwarded.Node)
}

func TestPostgresBrokerLifecycle(t *testing.T) {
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
	namespace := "test-" + api.RandomHex(6)
	token := api.RandomHex(32)
	cfg := Config{Namespace: namespace, Pool: "build", PluginToken: token, Concurrency: 1}
	first, err := NewServer(db, cfg)
	require.NoError(t, err)
	second, err := NewServer(db, cfg)
	require.NoError(t, err)
	h1, h2 := httptest.NewTLSServer(first), httptest.NewTLSServer(second)
	defer h1.Close()
	defer h2.Close()
	enroll := func(h *httptest.Server) (*runner.Client, ed25519.PrivateKey, string) {
		j, err := first.Mint(ctx, time.Minute)
		require.NoError(t, err)
		pub, key, err := ed25519.GenerateKey(nil)
		require.NoError(t, err)
		unsigned, err := runner.NewClientWithTLS(h.URL, nil, "", h.Client().Transport.(*http.Transport).TLSClientConfig)
		require.NoError(t, err)
		info, err := unsigned.Enrol(ctx, pub, j, "host", "test", "native", nil, nil)
		require.NoError(t, err)
		_, err = unsigned.Enrol(ctx, pub, j, "host", "test", "native", nil, nil)
		require.Error(t, err)
		signed, err := runner.NewClientWithTLS(h.URL, key, info.RunnerID, h.Client().Transport.(*http.Transport).TLSClientConfig)
		require.NoError(t, err)
		return signed, key, info.RunnerID
	}
	a, _, _ := enroll(h1)
	b, _, _ := enroll(h2)
	tokenFile := filepath.Join(t.TempDir(), "argo-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("argo-token"), 0600))
	plugin, err := NewPlugin(h1.URL, token, tokenFile, namespace, cfg.Pool)
	require.NoError(t, err)
	plugin.client = h1.Client()
	payload := `{"workflow":{"metadata":{"namespace":"` + namespace + `","uid":"wf-test","name":"workflow"}},"template":{"inputs":{"artifacts":[{"name":"source","path":"/work/in","raw":{"data":"hello"}}]},"outputs":{"parameters":[{"name":"message","valueFrom":{"path":"/work/msg"}}],"artifacts":[{"name":"report","path":"/work/out"}]},"plugin":{"runner":{"pool":"build","image":"` + testImage + `","node":"workflow.remote","timeout":"5m"}}}}`
	poll := func() argo.ExecuteTemplateReply {
		req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer argo-token")
		w := httptest.NewRecorder()
		plugin.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		var out argo.ExecuteTemplateReply
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotNil(t, out.Node)
		return out
	}
	require.Equal(t, "Running", string(poll().Node.Phase))
	require.Equal(t, "Running", string(poll().Node.Phase))
	c, err := a.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, c.Job)
	require.Equal(t, 1, c.Job.Attempt)
	// An unknown worker has no eligible work, so the claim returns nothing
	// before taking the pool lock.
	none, err := second.claim(ctx, "nonexistent")
	require.NoError(t, err)
	require.Nil(t, none)
	sealed, err := b.Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, sealed.Job)
	// Simulate an interrupted worker and reclaim the same job through a different broker instance.
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=clock_timestamp()-interval '1 second' WHERE id=$1`, c.Job.ID)
	require.NoError(t, err)
	current, err := b.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, current.Job)
	require.Equal(t, c.Job.ID, current.Job.ID)
	require.Equal(t, 2, current.Job.Attempt)
	old, err := a.Heartbeat(ctx, c.Job.ID, c.Job.Token)
	require.NoError(t, err)
	require.False(t, old.Continue)
	require.NoError(t, a.Result(ctx, c.Job.ID, c.Job.Token, api.Result{Phase: api.PhaseError, Message: "discard me"}))
	require.Equal(t, "Running", string(poll().Node.Phase))
	j := current.Job
	var input bytes.Buffer
	require.NoError(t, b.DownloadArtifact(ctx, j.ID, j.Token, "source", &input))
	require.Equal(t, "hello", input.String())
	require.NoError(t, b.AppendLog(ctx, j.ID, j.Token, 0, []byte("log")))
	require.NoError(t, b.AppendLog(ctx, j.ID, j.Token, 0, []byte("log")))
	require.NoError(t, b.UploadArtifact(ctx, j.ID, j.Token, "report", strings.NewReader("report"), 6))
	result := api.Result{Phase: api.PhaseSucceeded, OutputParameters: []api.OutputParameter{{Name: "message", Value: "done"}}}
	require.NoError(t, b.Result(ctx, j.ID, j.Token, result))
	require.NoError(t, b.Result(ctx, j.ID, j.Token, result))
	out := poll()
	require.Equal(t, "Succeeded", string(out.Node.Phase))
	require.Equal(t, "done", out.Node.Outputs.Parameters[0].Value.String())
	require.Equal(t, "report", out.Node.Outputs.Artifacts[0].Raw.Data)
	var logs string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT convert_from(logs,'UTF8') FROM runner_broker_jobs WHERE id=$1`, j.ID).Scan(&logs))
	require.Equal(t, "log", logs)

	// Once Argo stops renewing its interest, an otherwise valid worker
	// can neither extend the lease nor complete the step.
	cancelled := strings.ReplaceAll(payload, "workflow.remote", "workflow.cancelled")
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(cancelled))
	req.Header.Set("Authorization", "Bearer argo-token")
	plugin.ServeHTTP(w, req)
	require.Contains(t, w.Body.String(), "\"phase\":\"Running\"")
	abandoned, err := a.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, abandoned.Job)
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET interest=clock_timestamp()-interval '1 second' WHERE id=$1`, abandoned.Job.ID)
	require.NoError(t, err)
	stopped, err := a.Heartbeat(ctx, abandoned.Job.ID, abandoned.Job.Token)
	require.NoError(t, err)
	require.False(t, stopped.Continue)
	require.NoError(t, first.Maintain(ctx))
	var message string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT result->>'message' FROM runner_broker_jobs WHERE id=$1`, abandoned.Job.ID).Scan(&message))
	require.Equal(t, "Argo stopped polling the remote step", message)
}

// TestPostgresCredentials covers the credential store end to end: admin
// writes, claim-time injection, every rejection path, the scope limit,
// deletion and key rotation.
func TestPostgresCredentials(t *testing.T) {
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
	namespace := "creds-" + api.RandomHex(6)
	pluginToken, adminToken := api.RandomHex(32), api.RandomHex(32)
	newServer := func(key []byte) (*Server, *httptest.Server) {
		s, err := NewServer(db, Config{Namespace: namespace, Pool: pool, PluginToken: pluginToken, AdminToken: adminToken, Concurrency: 4, CredentialKey: key})
		require.NoError(t, err)
		h := httptest.NewTLSServer(s)
		t.Cleanup(h.Close)
		return s, h
	}
	keyed, h1 := newServer(testCredentialKey(7))
	plain, h2 := newServer(nil)
	// enroll returns a signed client plus the runner ID, for store-level claims.
	enroll := func(mint *Server, h *httptest.Server) (*runner.Client, string) {
		j, err := mint.Mint(ctx, time.Minute)
		require.NoError(t, err)
		pub, key, err := ed25519.GenerateKey(nil)
		require.NoError(t, err)
		unsigned, err := runner.NewClientWithTLS(h.URL, nil, "", h.Client().Transport.(*http.Transport).TLSClientConfig)
		require.NoError(t, err)
		info, err := unsigned.Enrol(ctx, pub, j, "host", "test", "native", nil, nil)
		require.NoError(t, err)
		signed, err := runner.NewClientWithTLS(h.URL, key, info.RunnerID, h.Client().Transport.(*http.Transport).TLSClientConfig)
		require.NoError(t, err)
		return signed, info.RunnerID
	}
	a, aID := enroll(keyed, h1)
	b, bID := enroll(plain, h2)
	admin := func(s *Server, method, path, body, actor string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, AdminPathPrefix+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set(actorHeader, actor)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	put := func(s *Server, name, body, actor string) CredentialMetadata {
		rec := admin(s, http.MethodPut, "credentials/"+name, body, actor)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var meta CredentialMetadata
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &meta))
		return meta
	}
	tokenFile := filepath.Join(t.TempDir(), "argo-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("argo-token"), 0600))
	plugin, err := NewPlugin(h1.URL, pluginToken, tokenFile, namespace, pool)
	require.NoError(t, err)
	plugin.client = h1.Client()
	payloads := map[string]string{}
	// template renders a runner plugin body; identical bodies keep the
	// submission fingerprint stable across polls.
	template := func(node string, credentials []string, env []api.EnvVar) string {
		body := map[string]any{"pool": pool, "image": testImage, "node": "workflow." + node}
		if credentials != nil {
			body["credentials"] = credentials
		}
		if env != nil {
			body["env"] = env
		}
		runnerBody, err := json.Marshal(map[string]any{"runner": body})
		require.NoError(t, err)
		payload, err := json.Marshal(map[string]any{
			"workflow": map[string]any{"metadata": map[string]any{"namespace": namespace, "uid": "wf-creds", "name": "workflow"}},
			"template": map[string]any{"plugin": json.RawMessage(runnerBody)},
		})
		require.NoError(t, err)
		return string(payload)
	}
	post := func(node string) argo.ExecuteTemplateReply {
		req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(payloads[node]))
		req.Header.Set("Authorization", "Bearer argo-token")
		w := httptest.NewRecorder()
		plugin.ServeHTTP(w, req)
		require.Equal(t, 200, w.Code, w.Body.String())
		var out argo.ExecuteTemplateReply
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotNil(t, out.Node)
		return out
	}
	submit := func(node string, credentials []string, env []api.EnvVar) {
		payloads[node] = template(node, credentials, env)
		out := post(node)
		require.Equal(t, "Running", string(out.Node.Phase), out.Node.Message)
	}
	claim := func(c *runner.Client) *api.JobSpec {
		res, err := c.Claim(ctx)
		require.NoError(t, err)
		return res.Job
	}
	// rejected asserts the store-level claim hands nothing out for the
	// queued job; the HTTP claim loop then moves on within the same poll.
	rejected := func(s *Server, workerID string) {
		job, err := s.claim(ctx, workerID)
		require.NoError(t, err)
		require.Nil(t, job)
	}
	// failed asserts the job for a node was terminalised with an Error result
	// instead of being handed out, and that the plugin reports it.
	failed := func(node, message string) {
		var phase, got string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT result->>'phase', result->>'message' FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, keyed.scope, "workflow."+node).Scan(&phase, &got))
		require.Equal(t, api.PhaseError, phase)
		require.Equal(t, message, got)
		out := post(node)
		require.Equal(t, wfv1.NodeError, out.Node.Phase)
		require.Equal(t, message, out.Node.Message)
	}

	// Create, then replace: the version increments, the creation metadata stays.
	rec := admin(keyed, http.MethodPut, "credentials/registry", `{"entries":[{"name":"DOCKER_USER","value":"deploy"},{"name":"DOCKER_PASSWORD","value":"first-value"}]}`, "alice")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var meta CredentialMetadata
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &meta))
	require.Equal(t, CredentialMetadata{Name: "registry", Keys: []string{"DOCKER_USER", "DOCKER_PASSWORD"}, Version: 1, CreatedBy: "alice", UpdatedBy: "alice", CreatedAt: meta.CreatedAt, UpdatedAt: meta.UpdatedAt}, meta)
	require.False(t, meta.CreatedAt.IsZero())
	created := meta.CreatedAt
	meta = put(keyed, "registry", `{"entries":[{"name":"DOCKER_PASSWORD","value":"rotated-value"}]}`, "bob")
	require.Equal(t, "registry", meta.Name)
	require.Equal(t, []string{"DOCKER_PASSWORD"}, meta.Keys)
	require.Equal(t, 2, meta.Version)
	require.Equal(t, "alice", meta.CreatedBy)
	require.Equal(t, "bob", meta.UpdatedBy)
	require.True(t, meta.CreatedAt.Equal(created), "a replace keeps the creation time")
	require.False(t, meta.UpdatedAt.Before(created))
	for _, path := range []string{"credentials", "credentials/registry"} {
		rec = admin(keyed, http.MethodGet, path, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `"name":"registry"`)
		require.NotContains(t, rec.Body.String(), "rotated-value")
		require.NotContains(t, rec.Body.String(), "first-value")
	}
	require.Equal(t, http.StatusNotFound, admin(keyed, http.MethodGet, "credentials/nope", "", "").Code)

	// A job that requests the credential receives the current values as secret
	// env vars tagged with the credential; a job variable of the same name is
	// dropped. The request row keeps only what the workflow author wrote.
	submit("injected", []string{"registry"}, []api.EnvVar{{Name: "FOO", Value: "bar"}, {Name: "DOCKER_PASSWORD", Value: "job-value"}})
	job := claim(a)
	require.NotNil(t, job)
	require.Equal(t, []string{"registry"}, job.Credentials)
	require.Equal(t, []api.EnvVar{{Name: "FOO", Value: "bar"}, {Name: "DOCKER_PASSWORD", Value: "rotated-value", Secret: true, Credential: "registry"}}, job.Task.Env)
	var raw []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT request FROM runner_broker_jobs WHERE id=$1`, job.ID).Scan(&raw))
	var stored submission
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.Equal(t, []string{"registry"}, stored.Credentials)
	require.Equal(t, []api.EnvVar{{Name: "FOO", Value: "bar"}, {Name: "DOCKER_PASSWORD", Value: "job-value"}}, stored.Task.Env, "the request row keeps what the workflow author wrote")
	require.NotContains(t, string(raw), "rotated-value")
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))
	require.Equal(t, wfv1.NodeSucceeded, post("injected").Node.Phase)

	// An unknown name fails the job instead of handing it out, and the same
	// claim loop goes on to the next job.
	submit("unknown", []string{"missing"}, nil)
	submit("plain", nil, nil)
	rejected(keyed, aID)
	failed("unknown", `credential "missing" is not registered for this pool`)
	job = claim(a)
	require.NotNil(t, job)
	require.Equal(t, "workflow.plain", job.NodeID)
	require.Nil(t, job.Credentials)
	require.Empty(t, job.Task.Env)
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))

	// Two requested credentials must not define the same variable, and the
	// injected variables count towards the job's env limit.
	put(keyed, "alpha", `{"entries":[{"name":"TOKEN","value":"a"}]}`, "")
	put(keyed, "beta", `{"entries":[{"name":"TOKEN","value":"b"}]}`, "")
	submit("twice", []string{"alpha", "beta"}, nil)
	rejected(keyed, aID)
	failed("twice", `credentials define environment variable "TOKEN" twice`)
	var wide []api.EnvVar
	for i := 0; i < 100; i++ {
		wide = append(wide, api.EnvVar{Name: fmt.Sprintf("W%03d", i), Value: "v"})
	}
	raw, err = json.Marshal(PutCredentialRequest{Entries: wide})
	require.NoError(t, err)
	put(keyed, "wide", string(raw), "")
	var env []api.EnvVar
	for i := 0; i < 50; i++ {
		env = append(env, api.EnvVar{Name: fmt.Sprintf("J%03d", i), Value: "v"})
	}
	submit("overflow", []string{"wide"}, env)
	rejected(keyed, aID)
	failed("overflow", "job exceeds the 128 environment variable limit with credentials")

	// A broker without a key serves no credentials and fails jobs that need
	// them, while jobs that need none still run.
	for _, tc := range []struct {
		method, path string
	}{{http.MethodGet, "credentials"}, {http.MethodGet, "credentials/registry"}, {http.MethodPut, "credentials/registry"}, {http.MethodDelete, "credentials/registry"}} {
		rec = admin(plain, tc.method, tc.path, `{"entries":[{"name":"TOKEN","value":"v"}]}`, "")
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, tc.method+" "+tc.path)
		require.Contains(t, rec.Body.String(), errCredentialsUnavailable.Error())
	}
	submit("nokey", []string{"registry"}, nil)
	rejected(plain, bID)
	failed("nokey", "runner credentials are not configured on this broker")
	submit("unlocked", nil, nil)
	job = claim(b)
	require.NotNil(t, job)
	require.Nil(t, job.Credentials)
	require.NoError(t, b.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))

	// The scope holds at most MaxCredentialsPerScope credentials. Replacing an
	// existing one is always allowed.
	for i := 0; i < api.MaxCredentialsPerScope; i++ {
		rec = admin(keyed, http.MethodPut, fmt.Sprintf("credentials/c%02d", i), `{"entries":[{"name":"TOKEN","value":"v"}]}`, "")
		if i < api.MaxCredentialsPerScope-4 {
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		} else {
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		}
	}
	put(keyed, "registry", `{"entries":[{"name":"DOCKER_PASSWORD","value":"rotated-value"}]}`, "alice")
	rec = admin(keyed, http.MethodGet, "credentials", "", "")
	var list CredentialList
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Credentials, api.MaxCredentialsPerScope)

	// Delete answers 204 once, then 404, and a job asking for the credential fails.
	require.Equal(t, http.StatusNoContent, admin(keyed, http.MethodDelete, "credentials/registry", "", "").Code)
	require.Equal(t, http.StatusNotFound, admin(keyed, http.MethodGet, "credentials/registry", "", "").Code)
	require.Equal(t, http.StatusNotFound, admin(keyed, http.MethodDelete, "credentials/registry", "", "").Code)
	submit("deleted", []string{"registry"}, nil)
	rejected(keyed, aID)
	failed("deleted", `credential "registry" is not registered for this pool`)

	// Rotation re-seals every credential under the new key. The old key then
	// fails to decrypt, which leaves the job queued rather than failing it,
	// and a broker holding the new key hands it out.
	put(keyed, "rot", `{"entries":[{"name":"TOKEN","value":"after-rotation"}]}`, "")
	require.NoError(t, keyed.RotateCredentialKey(ctx, testCredentialKey(8)))
	submit("rotated", []string{"rot"}, nil)
	_, err = a.Claim(ctx)
	require.Error(t, err)
	var queued int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'='workflow.rotated' AND result IS NULL AND attempt=0`, keyed.scope).Scan(&queued))
	require.Equal(t, 1, queued)
	err = keyed.RotateCredentialKey(ctx, testCredentialKey(8))
	require.Error(t, err, "the running broker still holds the old key")
	_, h3 := newServer(testCredentialKey(8))
	c, _ := enroll(keyed, h3)
	job = claim(c)
	require.NotNil(t, job)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "after-rotation", Secret: true, Credential: "rot"}}, job.Task.Env)
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))
}
