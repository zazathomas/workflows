package broker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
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

// TestPluginForwardsCredentialsAndIdentity checks that validated credential
// names travel with the submission together with the workflow identity a
// credential allowlist is matched against: the service account, the template
// that started the workflow and the creator. The plugin holds no values, so
// none can leak.
func TestPluginForwardsCredentialsAndIdentity(t *testing.T) {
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
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(caFile, []byte(strings.Repeat(ca, 1+200000/len(ca))), 0600))
	t.Setenv("BROKER_CA_FILE", caFile)
	p := NewPluginEndpoint(h.URL, strings.Repeat("x", 40), tokenFile, "builds", "build", nil)
	runner := `,"node":"workflow.remote","credentials":["registry","prod-api"]`
	for name, tc := range map[string]struct {
		workflow         string
		sa, tpl, creator string
	}{
		"labels and service account": {`"metadata":{"namespace":"builds","uid":"wf","name":"workflow","labels":{"workflows.argoproj.io/workflow-template":"deploy","workflows.argoproj.io/creator":"alice"}},"spec":{"serviceAccountName":"build-bot"}`, "build-bot", "deploy", "alice"},
		"cron workflow label":        {`"metadata":{"namespace":"builds","uid":"wf","name":"workflow","labels":{"workflows.argoproj.io/cron-workflow":"nightly","workflows.argoproj.io/cluster-workflow-template":"release","workflows.argoproj.io/creator":"bob"}},"spec":{"serviceAccountName":"default"}`, "default", "release", "bob"},
		"nothing forwarded":          {`"metadata":{"namespace":"builds","uid":"wf","name":"workflow"}`, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"workflow":{` + tc.workflow + `},"template":{"plugin":{"runner":{"pool":"build","image":"` + testImage + `"` + runner + `}}}}`
			req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer argo-secret")
			w := httptest.NewRecorder()
			forwarded = submission{}
			p.ServeHTTP(w, req)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), `"phase":"Error"`, body)
			require.Equal(t, []string{"registry", "prod-api"}, forwarded.Credentials)
			require.Equal(t, "workflow.remote", forwarded.Node)
			assert.Equal(t, tc.sa, forwarded.ServiceAccount)
			assert.Equal(t, tc.tpl, forwarded.Template)
			assert.Equal(t, tc.creator, forwarded.Creator)
		})
	}
	// A payload with trailing data or no workflow is refused before the broker sees it.
	for _, body := range []string{`{"workflow":{}} {"template":{}}`, `{"template":{}}`} {
		req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer argo-secret")
		w := httptest.NewRecorder()
		p.ServeHTTP(w, req)
		require.Equal(t, http.StatusBadRequest, w.Code, body)
	}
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
	// Logs are stored as ordered chunks rather than rewritten in place.
	var logs string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT convert_from(string_agg(data, '' ORDER BY offset_bytes),'UTF8') FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt=$2`, j.ID, j.Attempt).Scan(&logs))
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
	adminAuth := mustAdmin(t, AdminConfig{Token: adminToken})
	newServer := func(keys *Keyring) (*Server, *httptest.Server) {
		s, err := NewServer(db, Config{Namespace: namespace, Pool: pool, PluginToken: pluginToken, Admin: adminAuth, Concurrency: 4, CredentialKeys: keys})
		require.NoError(t, err)
		h := httptest.NewTLSServer(s)
		t.Cleanup(h.Close)
		return s, h
	}
	keyed, h1 := newServer(testKeyring(t, "k7", 7))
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
	// rejected asserts that the store-level claim of the given worker fails
	// the queued job that can never receive its credentials instead of
	// handing it out, and returns whatever job the same claim moves on to.
	rejected := func(s *Server, workerID string) *api.JobSpec {
		job, err := s.claim(ctx, workerID)
		require.NoError(t, err)
		return job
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
	require.Equal(t, CredentialMetadata{Name: "registry", Keys: []string{"DOCKER_USER", "DOCKER_PASSWORD"}, Version: 1, KeyID: "k7", CreatedBy: "alice", UpdatedBy: "alice", CreatedAt: meta.CreatedAt, UpdatedAt: meta.UpdatedAt, AllowedServiceAccounts: []string{}, AllowedTemplates: []string{}}, meta)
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
	// claim moves on to the next job.
	submit("unknown", []string{"missing"}, nil)
	submit("plain", nil, nil)
	job = rejected(keyed, aID)
	failed("unknown", `credential "missing" is not registered for this pool`)
	require.NotNil(t, job, "the claim continues past the rejected job")
	require.Equal(t, "workflow.plain", job.NodeID)
	require.Nil(t, job.Credentials)
	require.Empty(t, job.Task.Env)
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))

	// Two requested credentials must not define the same variable, and the
	// injected variables count towards the job's env limit.
	put(keyed, "alpha", `{"entries":[{"name":"TOKEN","value":"a"}]}`, "")
	put(keyed, "beta", `{"entries":[{"name":"TOKEN","value":"b"}]}`, "")
	submit("twice", []string{"alpha", "beta"}, nil)
	require.Nil(t, rejected(keyed, aID))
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
	require.Nil(t, rejected(keyed, aID))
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
	require.Nil(t, rejected(plain, bID))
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
	require.Nil(t, rejected(keyed, aID))
	failed("deleted", `credential "registry" is not registered for this pool`)

	// An allowlist restricts a credential to workflows with a matching
	// identity. The plugin forwards the workflow's service account and
	// template labels, a mismatch is rejected at submit time with a reason
	// for the node message, and nothing is queued for it.
	put(keyed, "scoped", `{"entries":[{"name":"TOKEN","value":"scoped-value"}],"allowedServiceAccounts":["build-bot"],"allowedTemplates":["deploy"]}`, "")
	for _, path := range []string{"credentials", "credentials/scoped"} {
		rec = admin(keyed, http.MethodGet, path, "", "")
		require.Contains(t, rec.Body.String(), `"allowedServiceAccounts":["build-bot"],"allowedTemplates":["deploy"]`)
	}
	identity := func(sa, tpl string) map[string]any {
		return map[string]any{"metadata": map[string]any{"namespace": namespace, "uid": "wf-creds", "name": "workflow", "labels": map[string]string{"workflows.argoproj.io/workflow-template": tpl}}, "spec": map[string]any{"serviceAccountName": sa}}
	}
	pluginBody := func(node string) json.RawMessage {
		return json.RawMessage(string(mustJSON(t, map[string]any{"runner": map[string]any{"pool": pool, "image": testImage, "node": "workflow." + node, "credentials": []string{"scoped"}}})))
	}
	for _, tc := range []struct {
		node, sa, tpl, want string
	}{
		{"other-sa", "other-bot", "deploy", `credential "scoped" may only be requested by workflows running as one of its allowed service accounts`},
		{"other-tpl", "build-bot", "release", `credential "scoped" may only be requested by workflows started from one of its allowed templates`},
		{"anonymous", "", "", `credential "scoped" may only be requested by workflows running as one of its allowed service accounts`},
	} {
		payloads[tc.node] = string(mustJSON(t, map[string]any{"workflow": identity(tc.sa, tc.tpl), "template": map[string]any{"plugin": pluginBody(tc.node)}}))
		out := post(tc.node)
		require.Equal(t, wfv1.NodeError, out.Node.Phase, tc.node)
		require.Equal(t, "broker rejected the remote step: "+tc.want, out.Node.Message)
		var queued int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, keyed.scope, "workflow."+tc.node).Scan(&queued))
		require.Zero(t, queued, "a rejected submission is never queued")
	}
	// A matching identity is queued, with the identity in the request row,
	// and receives the values at claim time.
	payloads["allowed"] = string(mustJSON(t, map[string]any{"workflow": identity("build-bot", "deploy"), "template": map[string]any{"plugin": pluginBody("allowed")}}))
	require.Equal(t, "Running", string(post("allowed").Node.Phase))
	var queuedIdentity submission
	require.NoError(t, db.QueryRowContext(ctx, `SELECT request FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'='workflow.allowed'`, keyed.scope).Scan(&raw))
	require.NoError(t, json.Unmarshal(raw, &queuedIdentity))
	require.Equal(t, "build-bot", queuedIdentity.ServiceAccount)
	require.Equal(t, "deploy", queuedIdentity.Template)
	job = claim(a)
	require.NotNil(t, job)
	require.Equal(t, "workflow.allowed", job.NodeID)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "scoped-value", Secret: true, Credential: "scoped"}}, job.Task.Env)
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))
	require.Equal(t, wfv1.NodeSucceeded, post("allowed").Node.Phase)

	// Key rotation is online: the keyring gains k8 as its current key and
	// keeps k7, the running broker picks it up without a restart, rekey moves
	// every row under k8 in batches, and only then can k7 leave the ring.
	// The scope is full again once the scoped credential gives way to rot.
	require.Equal(t, http.StatusNoContent, admin(keyed, http.MethodDelete, "credentials/scoped", "", "").Code)
	require.Equal(t, "k7", put(keyed, "rot", `{"entries":[{"name":"TOKEN","value":"after-rotation"}]}`, "").KeyID)
	require.NoError(t, keyed.ReloadCredentialKeys(testKeyring(t, "k8", 8, 7)))
	submit("rotated", []string{"rot"}, nil)
	require.Equal(t, "Running", string(post("rotated").Node.Phase), "the submission check reads rows sealed under the previous key")
	moved, err := keyed.RekeyCredentials(ctx)
	require.NoError(t, err)
	require.Equal(t, api.MaxCredentialsPerScope, moved, "every stored credential moves to the current key")
	moved, err = keyed.RekeyCredentials(ctx)
	require.NoError(t, err)
	require.Zero(t, moved)
	var keyIDs []string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT array_agg(DISTINCT key_id) FROM runner_broker_credentials WHERE scope=$1`, keyed.scope).Scan(pq.Array(&keyIDs)))
	require.Equal(t, []string{"k8"}, keyIDs)
	var wrapped [][]byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT array_agg(wrapped_dek) FROM runner_broker_credentials WHERE scope=$1`, keyed.scope).Scan(pq.Array(&wrapped)))
	for _, w := range wrapped {
		require.Empty(t, w, "local mode stores no wrapped data key")
	}
	// A broker still holding only k7 cannot open the rekeyed rows. It delays
	// the job, visible with a reason and a retry time, rather than failing it
	// or blocking its own queue; the job stays queued with no attempt spent.
	stale, h3 := newServer(testKeyring(t, "k7", 7))
	c, _ := enroll(keyed, h3)
	res, err := c.Claim(ctx)
	require.NoError(t, err)
	require.Nil(t, res.Job, "a broker without the current key cannot hand out the job")
	var queued int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'='workflow.rotated' AND result IS NULL AND attempt=0`, keyed.scope).Scan(&queued))
	require.Equal(t, 1, queued, "the unreadable job stays queued")
	fleet, err := stale.Fleet(ctx)
	require.NoError(t, err)
	require.Len(t, fleet.ActiveJobs, 1)
	assert.Equal(t, blockedReasonKey, fleet.ActiveJobs[0].BlockedReason)
	require.NotNil(t, fleet.ActiveJobs[0].RetryAt)
	require.NoError(t, keyed.ReloadCredentialKeys(testKeyring(t, "k8", 8)))
	job = claim(a)
	require.NotNil(t, job)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "after-rotation", Secret: true, Credential: "rot"}}, job.Task.Env)
	require.NoError(t, a.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded}))
	require.Equal(t, wfv1.NodeSucceeded, post("rotated").Node.Phase)
	// A row sealed under a key that left the ring can be neither read nor
	// rekeyed, and the rekey says which credential and key.
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_credentials SET key_id='gone' WHERE scope=$1 AND name='rot'`, keyed.scope)
	require.NoError(t, err)
	_, err = keyed.RekeyCredentials(ctx)
	require.ErrorContains(t, err, `credential "rot": key "gone" is not in the credential keyring`)
}

func testServer(t *testing.T) *Server {
	t.Helper()
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4})
	require.NoError(t, err)
	return s
}

// validSubmission passes every broker rule; each case below breaks one.
func validSubmission() submission {
	return submission{
		Workflow:       api.WorkflowRef{UID: "wf-uid", Name: "workflow", Namespace: "builds"},
		Node:           "workflow.remote",
		TimeoutSeconds: 60,
		Task:           api.JobTemplate{Image: testImage},
		Inputs:         map[string][]byte{},
	}
}

// TestValidateNamesTheBrokenRule covers the F5 fix: every rejection is a
// validationError whose message names the rule or limit, never a value.
func TestValidateNamesTheBrokenRule(t *testing.T) {
	s := testServer(t)
	require.NoError(t, s.validate(validSubmission()))
	withInput := func(name string, data []byte) submission {
		in := validSubmission()
		in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: name, Path: "/work/in"}}
		in.Inputs[name] = data
		return in
	}
	for _, tc := range []struct {
		name   string
		mutate func(in *submission)
		want   string
	}{
		{"namespace", func(in *submission) { in.Workflow.Namespace = "other" }, `workflow namespace must be "builds"`},
		{"workflow name", func(in *submission) { in.Workflow.Name = "Not_Valid" }, "workflow name must be a DNS subdomain"},
		{"workflow uid", func(in *submission) { in.Workflow.UID = "" }, "workflow UID must be 1 to 128 bytes without NUL"},
		{"node empty", func(in *submission) { in.Node = "" }, "node must be 1 to 1024 bytes without NUL"},
		{"node outside the workflow", func(in *submission) { in.Node = "elsewhere" }, "node must be the workflow name or a child of it"},
		{"retry", func(in *submission) { in.Retry = 1001 }, "retry must be between 0 and 1000"},
		{"timeout", func(in *submission) { in.TimeoutSeconds = 3601 }, "timeoutSeconds must be between 1 and 3600"},
		{"image", func(in *submission) { in.Task.Image = "busybox:latest" }, "image must pin a digest"},
		{"credential names", func(in *submission) { in.Credentials = []string{"Bad_Name"} }, `invalid credentials: credential "Bad_Name" is not a valid DNS label`},
		{"env var count", func(in *submission) {
			for i := 0; i <= api.MaxEnvVars; i++ {
				in.Task.Env = append(in.Task.Env, api.EnvVar{Name: fmt.Sprintf("V%03d", i), Value: "v"})
			}
		}, fmt.Sprintf("runner template has %d env vars, limit is %d", api.MaxEnvVars+1, api.MaxEnvVars)},
		{"secretKeyRef", func(in *submission) {
			in.Task.Env = []api.EnvVar{{Name: "TOKEN", SecretKeyRef: &api.SecretKeySelector{Name: "s", Key: "k"}}}
		}, `env var "TOKEN" must not set secretKeyRef or credential`},
		{"too many artifacts", func(in *submission) {
			in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "a", Path: "/work/a"}, {Name: "b", Path: "/work/b"}, {Name: "c", Path: "/work/c"}}
			in.Task.Outputs.Artifacts = []api.JobArtifact{{Name: "d", Path: "/work/d"}, {Name: "e", Path: "/work/e"}}
		}, "a job declares at most 4 artifacts"},
		{"undeclared input", func(in *submission) { in.Inputs["extra"] = []byte("x") }, "every input artifact needs inline data, and nothing else may be supplied"},
		{"duplicate artifact", func(in *submission) {
			in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "a", Path: "/work/a"}, {Name: "a", Path: "/work/b"}}
			in.Inputs["a"], in.Inputs["b"] = []byte("x"), []byte("y")
		}, `artifact "a" is declared twice`},
		{"artifact name", func(in *submission) {
			in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "Bad_Name", Path: "/work/a"}}
			in.Inputs["Bad_Name"] = []byte("x")
		}, "artifact names must be DNS labels"},
		{"artifact path", func(in *submission) {
			in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "a", Path: "/etc/a"}}
			in.Inputs["a"] = []byte("x")
		}, `artifact "a" has an invalid path`},
		{"missing input data", func(in *submission) {
			in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "a", Path: "/work/a"}}
			in.Inputs["b"] = []byte("x")
		}, `input artifact "a" has no data`},
		{"oversized input", func(in *submission) { *in = withInput("a", bytes.Repeat([]byte("x"), maxInlineBytes+1)) }, fmt.Sprintf("inline input artifacts total at most %d bytes", maxInlineBytes)},
		{"duplicate output parameter", func(in *submission) {
			in.Task.Outputs.Parameters = []api.JobOutputParameter{{Name: "p", Path: "/work/p"}, {Name: "p", Path: "/work/q"}}
		}, `output parameter "p" is declared twice`},
		{"output parameter path", func(in *submission) {
			in.Task.Outputs.Parameters = []api.JobOutputParameter{{Name: "p", Path: "/tmp/p"}}
		}, `output parameter "p" has an invalid path`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validSubmission()
			tc.mutate(&in)
			err := s.validate(in)
			var ve validationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, tc.want, err.Error())
			assert.Equal(t, http.StatusBadRequest, rejectionStatus(err))
		})
	}
	// Values travel with the submission but never with its rejection.
	in := validSubmission()
	in.Task.Env = []api.EnvVar{{Name: "TOKEN", Value: "s3cr3t-value", SecretKeyRef: &api.SecretKeySelector{Name: "s", Key: "k"}}}
	in.Inputs["leak"] = []byte("inline-secret")
	err := s.validate(in)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cr3t-value")
	assert.NotContains(t, err.Error(), "inline-secret")
}

// rejectionStatus is the status writeError gives an error.
func rejectionStatus(err error) int {
	rec := httptest.NewRecorder()
	writeError(rec, err)
	return rec.Code
}

// TestSubmitRejectsInvalidSubmissionsWithReason checks the HTTP half of F5:
// the 400 body carries the rule that failed.
func TestSubmitRejectsInvalidSubmissionsWithReason(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		body, want string
	}{
		{`{"workflow":{"uid":"wf","name":"workflow","namespace":"other"},"node":"workflow.remote","timeoutSeconds":60,"task":{"image":"` + testImage + `"}}`, `workflow namespace must be "builds"`},
		{`{"workflow":{"uid":"wf","name":"workflow","namespace":"builds"},"node":"workflow.remote","timeoutSeconds":60,"task":{"image":"busybox:latest"}}`, "image must pin a digest"},
		{`{"workflow":{"uid":"wf","name":"workflow","namespace":"builds"},"node":"workflow.remote","timeoutSeconds":60,"task":{"image":"` + testImage + `"},"unknown":1}`, "invalid or unsupported remote step"},
		{`not json`, "invalid or unsupported remote step"},
	} {
		req := httptest.NewRequest(http.MethodPost, SubmitPath, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+s.pluginToken)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code, tc.body)
		assert.Contains(t, rec.Body.String(), tc.want)
	}
}

// TestPluginCopiesBrokerRejection covers the plugin half of F5: the node
// message carries the broker's reason, and falls back when there is none.
func TestPluginCopiesBrokerRejection(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"reason", "image must pin a digest\n", "broker rejected the remote step: image must pin a digest", http.StatusBadRequest},
		{"empty body", "", "broker rejected the remote step", http.StatusBadRequest},
		{"other rejection", "job state conflict", "broker rejected the remote step", http.StatusConflict},
		{"oversized reason", strings.Repeat("r", maxRejectionMessage*2), "broker rejected the remote step: " + strings.Repeat("r", maxRejectionMessage), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, tc.body, tc.status)
			}))
			defer h.Close()
			tokenFile := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(tokenFile, []byte("argo-secret\n"), 0600))
			p, err := NewPlugin(h.URL, strings.Repeat("x", 40), tokenFile, "builds", "build", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw})))
			require.NoError(t, err)
			body := `{"workflow":{"metadata":{"namespace":"builds","uid":"wf","name":"workflow"}},"template":{"plugin":{"runner":{"pool":"build","image":"` + testImage + `","node":"workflow.remote"}}}}`
			req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer argo-secret")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var out argo.ExecuteTemplateReply
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
			require.NotNil(t, out.Node)
			assert.Equal(t, wfv1.NodeError, out.Node.Phase)
			assert.Equal(t, tc.want, out.Node.Message)
		})
	}
}

// TestVerifyRotation covers the S6 fix: the new key is stored only on a
// request that proves possession of the matching private key, fresh enough
// not to be a replay.
func TestVerifyRotation(t *testing.T) {
	const runner = "r-0123456789abcdef0123456789abcdef"
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	newPub, newKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	otherPub, otherKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	valid, err := api.NewRotateRequest(newKey, runner, now)
	require.NoError(t, err)

	key, err := verifyRotation(runner, *valid, now)
	require.NoError(t, err)
	assert.True(t, newPub.Equal(key))

	stale, err := api.NewRotateRequest(newKey, runner, now.Add(-api.ProofTimestampWindow-time.Second))
	require.NoError(t, err)
	future, err := api.NewRotateRequest(newKey, runner, now.Add(api.ProofTimestampWindow+time.Second))
	require.NoError(t, err)
	wrongProof, err := api.NewRotateRequest(newKey, runner, now)
	require.NoError(t, err)
	wrongProof.Proof, err = api.BuildRotateProof(otherKey, runner, otherPub, now)
	require.NoError(t, err)
	byOtherKey, err := api.NewRotateRequest(otherKey, runner, now)
	require.NoError(t, err)
	byOtherKey.PublicKey = api.EncodePublicKey(newPub)

	for _, tc := range []struct {
		name string
		req  api.RotateRequest
		want error
	}{
		{"empty proof", api.RotateRequest{PublicKey: valid.PublicKey, Timestamp: valid.Timestamp}, errProof},
		{"malformed proof", api.RotateRequest{PublicKey: valid.PublicKey, Timestamp: valid.Timestamp, Proof: "not-a-jws"}, errProof},
		{"proof by another key", *wrongProof, errProof},
		{"proof for another key", *byOtherKey, errProof},
		{"stale timestamp", *stale, errProof},
		{"future timestamp", *future, errProof},
		{"malformed timestamp", api.RotateRequest{PublicKey: valid.PublicKey, Timestamp: "yesterday", Proof: valid.Proof}, errProof},
		{"malformed key", api.RotateRequest{PublicKey: "?", Timestamp: valid.Timestamp, Proof: valid.Proof}, errInvalidRotation},
		{"short key", api.RotateRequest{PublicKey: api.EncodePublicKey(newPub[:31]), Timestamp: valid.Timestamp, Proof: valid.Proof}, errInvalidRotation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := verifyRotation(runner, tc.req, now)
			assert.ErrorIs(t, err, tc.want)
		})
	}
	// A proof made for another runner does not transfer.
	_, err = verifyRotation("r-ffffffffffffffffffffffffffffff", *valid, now)
	assert.ErrorIs(t, err, errProof)
}

// TestInterestSecondsConfig covers F6: the interest window defaults to 900
// seconds and follows Config.
func TestInterestSecondsConfig(t *testing.T) {
	assert.Equal(t, 900, DefaultInterestSeconds)
	for _, tc := range []struct {
		configured, want int
	}{{0, DefaultInterestSeconds}, {-1, DefaultInterestSeconds}, {60, 60}, {3600, 3600}} {
		configured, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4, InterestSeconds: tc.configured})
		require.NoError(t, err)
		assert.Equal(t, tc.want, configured.interestSeconds)
	}
}

// postgresDB connects to the disposable test database and migrates it.
func postgresDB(t *testing.T) (*sql.DB, context.Context) {
	t.Helper()
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set BROKER_TEST_DATABASE_URL to a disposable PostgreSQL database")
	}
	ctx := t.Context()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, Migrate(ctx, db))
	return db, ctx
}

// postgresServer is one pool on the test database with an admin token.
func postgresServer(t *testing.T, db *sql.DB, prefix string) *Server {
	t.Helper()
	s, err := NewServer(db, Config{Namespace: prefix + api.RandomHex(6), Pool: "build", PluginToken: api.RandomHex(32), Admin: mustAdmin(t, AdminConfig{Token: api.RandomHex(32)}), Concurrency: 2})
	require.NoError(t, err)
	return s
}

// enrollWorker joins a worker to the pool behind h and returns a client
// signed with its key plus the runner ID.
func enrollWorker(t *testing.T, ctx context.Context, s *Server, h *httptest.Server) (*runner.Client, ed25519.PrivateKey, string) {
	t.Helper()
	j, err := s.Mint(ctx, time.Minute)
	require.NoError(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	unsigned, err := runner.NewClientWithTLS(h.URL, nil, "", h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	info, err := unsigned.Enrol(ctx, pub, j, "host", "test", "native", nil, nil)
	require.NoError(t, err)
	signed, err := runner.NewClientWithTLS(h.URL, key, info.RunnerID, h.Client().Transport.(*http.Transport).TLSClientConfig)
	require.NoError(t, err)
	return signed, key, info.RunnerID
}

// TestPostgresLogChunks covers P6 and F4 end to end: appends go to the chunk
// table, reads come back by offset range with rune-safe boundaries, retries
// are idempotent, legacy rows stay readable and a restarted attempt rewinds
// the reader.
func TestPostgresLogChunks(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "logs-")
	h := httptest.NewTLSServer(s)
	defer h.Close()
	w, _, _ := enrollWorker(t, ctx, s, h)
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	_, err := s.submit(ctx, in)
	require.NoError(t, err)
	claimed, err := w.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	j := claimed.Job
	read := func(offset int64) LogChunkResponse {
		t.Helper()
		chunk, err := s.JobLogs(ctx, in.Workflow.UID, in.Node, 0, offset)
		require.NoError(t, err)
		return chunk
	}
	require.Empty(t, read(0).Data, "a job that has not logged yet reads as empty, not 404")

	// Appends land in the chunk table, in order, never in the legacy column.
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 0, []byte("log ")))
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 4, []byte("\u4e2d!\n")))
	var legacy []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT logs FROM runner_broker_jobs WHERE id=$1`, j.ID).Scan(&legacy))
	require.Empty(t, legacy)
	got := read(0)
	require.Equal(t, "log \u4e2d!\n", got.Data)
	require.Equal(t, []byte("log \u4e2d!\n"), got.Raw)
	require.Equal(t, int64(9), got.NextOffset)
	require.False(t, got.Finished)
	require.Equal(t, "\u4e2d!\n", read(4).Data, "a read may start anywhere")

	// A retried chunk is idempotent; a diverging retry and a gap are conflicts.
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 4, []byte("\u4e2d!\n")))
	assert.Equal(t, http.StatusConflict, appendStatus(t, w, j, 4, []byte("x!\n")), "a diverging retry")
	assert.Equal(t, http.StatusConflict, appendStatus(t, w, j, 20, []byte("gap")), "a gap")
	require.Equal(t, int64(9), read(0).NextOffset)

	// F4: output ending inside a multi-byte rune is held back until the rest
	// arrives, so no poll ever carries half a character.
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 9, []byte("x\xe4\xb8")))
	split := read(0)
	require.Equal(t, "log \u4e2d!\nx", split.Data)
	require.Equal(t, int64(10), split.NextOffset)
	waiting := read(10)
	require.Empty(t, waiting.Data)
	require.Equal(t, int64(10), waiting.NextOffset)
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 12, []byte("\xad\n")))
	require.Equal(t, "log \u4e2d!\nx\u4e2d\n", read(0).Data)

	// A finished log delivers its final bytes untrimmed, and the phase.
	require.NoError(t, w.AppendLog(ctx, j.ID, j.Token, 14, []byte("y\xe4")))
	require.NoError(t, w.Result(ctx, j.ID, j.Token, api.Result{Phase: api.PhaseSucceeded}))
	done := read(14)
	require.Equal(t, []byte("y\xe4"), done.Raw)
	require.Equal(t, int64(16), done.NextOffset)
	require.True(t, done.Finished)
	require.Equal(t, api.PhaseSucceeded, done.Phase)
	require.Equal(t, j.RunnerID, done.WorkerID)

	// A finished log longer than one page is read in pages, and a character
	// straddling the page boundary is held back for the next one.
	big := validSubmission()
	big.Workflow.Namespace, big.Node = s.namespace, "workflow.big"
	_, err = s.submit(ctx, big)
	require.NoError(t, err)
	claimed, err = w.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	b := claimed.Job
	require.Equal(t, big.Node, b.NodeID)
	page := int64(maxLogReadBytes)
	require.NoError(t, w.AppendLog(ctx, b.ID, b.Token, 0, bytes.Repeat([]byte("a"), int(page)-1)))
	require.NoError(t, w.AppendLog(ctx, b.ID, b.Token, page-1, []byte("\u4e2d!")))
	require.NoError(t, w.Result(ctx, b.ID, b.Token, api.Result{Phase: api.PhaseSucceeded}))
	bigRead := func(offset int64) LogChunkResponse {
		t.Helper()
		chunk, err := s.JobLogs(ctx, big.Workflow.UID, big.Node, 0, offset)
		require.NoError(t, err)
		return chunk
	}
	first := bigRead(0)
	require.Len(t, first.Raw, int(page)-1, "the page stops before the split character")
	require.Equal(t, page-1, first.NextOffset)
	require.True(t, first.Finished)
	rest := bigRead(first.NextOffset)
	require.Equal(t, "\u4e2d!", rest.Data)
	require.Equal(t, page+3, rest.NextOffset)

	// Legacy fallback: an attempt that started before the chunk table existed
	// keeps its log in the old column until its next chunk moves it.
	legacyIn := validSubmission()
	legacyIn.Workflow.Namespace, legacyIn.Node = s.namespace, "workflow.legacy"
	_, err = s.submit(ctx, legacyIn)
	require.NoError(t, err)
	claimed, err = w.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	l := claimed.Job
	require.Equal(t, legacyIn.Node, l.NodeID)
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET logs=$2::bytea WHERE id=$1`, l.ID, []byte("legacy\n"))
	require.NoError(t, err)
	legacyRead, err := s.JobLogs(ctx, legacyIn.Workflow.UID, legacyIn.Node, 0, 0)
	require.NoError(t, err)
	require.Equal(t, "legacy\n", legacyRead.Data)
	require.Equal(t, int64(7), legacyRead.NextOffset)
	require.NoError(t, w.AppendLog(ctx, l.ID, l.Token, 7, []byte("more")))
	moved, err := s.JobLogs(ctx, legacyIn.Workflow.UID, legacyIn.Node, 0, 0)
	require.NoError(t, err)
	require.Equal(t, "legacy\nmore", moved.Data)
	require.Equal(t, int64(11), moved.NextOffset)
	var chunks int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_log_chunks WHERE job_id=$1 AND attempt=$2`, l.ID, l.Attempt).Scan(&chunks))
	require.Equal(t, 2, chunks, "the legacy bytes were moved into the table")

	// A restarted attempt (lease lost, same job) starts with an empty log and
	// clears the previous attempt's chunks; a reader left behind is rewound.
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET lease=clock_timestamp()-interval '1 second' WHERE id=$1`, l.ID)
	require.NoError(t, err)
	claimed, err = w.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, claimed.Job)
	require.Equal(t, l.ID, claimed.Job.ID)
	require.Equal(t, 2, claimed.Job.Attempt)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_log_chunks WHERE job_id=$1`, l.ID).Scan(&chunks))
	require.Zero(t, chunks)
	behind, err := s.JobLogs(ctx, legacyIn.Workflow.UID, legacyIn.Node, 0, 9)
	require.NoError(t, err)
	require.Empty(t, behind.Data)
	require.Nil(t, behind.Raw)
	require.Equal(t, int64(9), behind.Offset)
	require.Equal(t, int64(0), behind.NextOffset, "a reader past the new attempt's end is rewound to its start")
	require.NoError(t, w.AppendLog(ctx, claimed.Job.ID, claimed.Job.Token, 0, []byte("fresh")))
	fresh, err := s.JobLogs(ctx, legacyIn.Workflow.UID, legacyIn.Node, 0, 0)
	require.NoError(t, err)
	require.Equal(t, "fresh", fresh.Data)
}

// TestPostgresRotate covers S6 over HTTP: the broker stores a new worker key
// only with a fresh proof of possession by the matching private key.
func TestPostgresWorkerLifecycle(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "meta-")
	other := postgresServer(t, db, "other-")
	h := httptest.NewTLSServer(s)
	defer h.Close()
	w, _, id := enrollWorker(t, ctx, s, h)
	hostname := "builder-2"
	labels := []string{"gpu"}
	require.NoError(t, w.Update(ctx, api.UpdateMetadata{Hostname: &hostname, Labels: &labels}))
	network := api.RunnerNetwork{PrivateIP: "10.0.0.7", NATIP: "203.0.113.7", MACAddress: "02:00:00:00:00:07"}
	w.SetNetwork(network)
	_, err := w.Claim(ctx)
	require.NoError(t, err)
	snap, err := s.Fleet(ctx)
	require.NoError(t, err)
	require.Len(t, snap.Workers, 1)
	worker := snap.Workers[0]
	assert.Equal(t, id, worker.ID)
	assert.Equal(t, hostname, worker.Hostname)
	assert.Equal(t, network, worker.RunnerNetwork)
	assert.Equal(t, "127.0.0.1", worker.PeerIP)
	assert.Equal(t, labels, worker.Labels)
	require.NotNil(t, worker.LastSeen)
	assert.WithinDuration(t, time.Now(), *worker.LastSeen, api.DefaultHeartbeatInterval)
	require.Error(t, s.DeleteRevokedWorker(ctx, id))
	require.NoError(t, s.Revoke(ctx, id))
	require.Error(t, w.Update(ctx, api.UpdateMetadata{Labels: &labels}))
	require.Error(t, other.DeleteRevokedWorker(ctx, id))
	require.NoError(t, s.DeleteRevokedWorker(ctx, id))
	snap, err = s.Fleet(ctx)
	require.NoError(t, err)
	assert.Empty(t, snap.Workers)
	token, err := s.Mint(ctx, time.Minute)
	require.NoError(t, err)
	list, err := s.OutstandingTokens(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, api.HashToken(token), list[0].ID)
	require.Error(t, other.RevokeToken(ctx, list[0].ID))
	require.NoError(t, s.RevokeToken(ctx, list[0].ID))
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, err = w.Enrol(ctx, pub, token, "host", "test", "native", nil, nil)
	require.ErrorContains(t, err, "401")
	list, err = s.OutstandingTokens(ctx)
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestPluginConfigurationNodeError(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("local"), 0600))
	t.Setenv("BROKER_CA_FILE", tokenFile+".missing")
	p := NewPluginEndpoint("https://test.example", strings.Repeat("x", 40), tokenFile, "builds", "build", nil)
	req := httptest.NewRequest(http.MethodPost, PluginPath, strings.NewReader(`{"workflow":{},"template":{"plugin":{"runner":{}}}}`))
	req.Header.Set("Authorization", "Bearer local")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, req)
	assert.Equal(t, 200, w.Code)
	assert.Contains(t, w.Body.String(), "BROKER_CA_FILE")
	assert.Contains(t, w.Body.String(), `"phase":"Error"`)
}

func TestPostgresRotate(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "rot-")
	h := httptest.NewTLSServer(s)
	defer h.Close()
	w, oldKey, runnerID := enrollWorker(t, ctx, s, h)
	signedPost := func(key ed25519.PrivateKey, path string, body []byte) int {
		t.Helper()
		proof, err := api.BuildProof(key, http.MethodPost, api.APIPathPrefix+path, "", body, time.Now(), api.NewProofNonce())
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodPost, h.URL+api.APIPathPrefix+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set(api.RunnerIDHeader, runnerID)
		req.Header.Set(api.ProofHeader, proof)
		res, err := h.Client().Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		return res.StatusCode
	}
	// signedHeartbeat authenticates like any worker request and is answered at
	// once (400 for its empty body), unlike /claim which long-polls.
	signedHeartbeat := func(key ed25519.PrivateKey) int {
		return signedPost(key, "/heartbeat", nil)
	}
	newPub, newKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, otherKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	stale, err := api.NewRotateRequest(newKey, runnerID, time.Now().Add(-api.ProofTimestampWindow-time.Minute))
	require.NoError(t, err)
	byOther, err := api.NewRotateRequest(otherKey, runnerID, time.Now())
	require.NoError(t, err)
	byOther.PublicKey = api.EncodePublicKey(newPub)
	for name, body := range map[string][]byte{
		"no proof":      mustJSON(t, api.RotateRequest{PublicKey: api.EncodePublicKey(newPub)}),
		"stale proof":   mustJSON(t, *stale),
		"foreign proof": mustJSON(t, *byOther),
	} {
		assert.Equal(t, http.StatusUnauthorized, signedPost(oldKey, "/rotate", body), name)
		// The current key keeps authenticating: nothing was stored.
		assert.Equal(t, http.StatusBadRequest, signedHeartbeat(oldKey), name)
	}
	badKey := mustJSON(t, api.RotateRequest{PublicKey: "?"})
	assert.Equal(t, http.StatusBadRequest, signedPost(oldKey, "/rotate", badKey), "malformed key")

	// A valid rotation is accepted: the old key stops authenticating and the
	// new one works.
	require.NoError(t, w.Rotate(ctx, newKey))
	assert.Equal(t, http.StatusUnauthorized, signedHeartbeat(oldKey))
	var stored []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT key FROM runner_broker_workers WHERE id=$1`, runnerID).Scan(&stored))
	assert.True(t, newPub.Equal(ed25519.PublicKey(stored)))
	assert.Equal(t, http.StatusBadRequest, signedHeartbeat(newKey), "the new key authenticates")
	events, err := s.AuditEvents(ctx, AuditQuery{Operation: opWorkerRotate})
	require.NoError(t, err)
	require.Len(t, events.Events, 1, "invalid rotations must not record success")
	event := events.Events[0]
	assert.Equal(t, identityWorker, event.Identity)
	assert.Equal(t, runnerID, event.Target)
	assert.Equal(t, outcomeSuccess, event.Outcome)
	assert.NotEmpty(t, event.Correlation)
	assert.Empty(t, event.Detail)
	assert.NotContains(t, string(mustJSON(t, event)), api.EncodePublicKey(newPub))
}

// appendStatus is the HTTP status of one log append through the runner client.
func appendStatus(t *testing.T, w *runner.Client, j *api.JobSpec, offset int64, data []byte) int {
	t.Helper()
	err := w.AppendLog(context.Background(), j.ID, j.Token, offset, data)
	var httpErr *runner.HTTPError
	require.ErrorAs(t, err, &httpErr)
	return httpErr.Status
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}

// TestPostgresSubmitRefreshPath covers P3: polling an existing job neither
// runs the expiry sweep nor waits for the scope-wide lock; only an insert does.
func TestPostgresSubmitRefreshPath(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "lock-")
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	_, err := s.submit(ctx, in)
	require.NoError(t, err)

	// Lapsed interest is refreshed by the next poll rather than terminalising
	// the job: expiry is Maintain's job.
	_, err = db.ExecContext(ctx, `UPDATE runner_broker_jobs SET interest=clock_timestamp()-interval '1 second' WHERE scope=$1`, s.scope)
	require.NoError(t, err)
	_, err = s.submit(ctx, in)
	require.NoError(t, err)
	var fresh, open bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT interest>clock_timestamp(), result IS NULL FROM runner_broker_jobs WHERE scope=$1`, s.scope).Scan(&fresh, &open))
	assert.True(t, fresh, "the poll renewed the interest")
	assert.True(t, open, "the poll did not expire the job")

	// Another session holding the scope lock does not block the refresh path.
	other, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	held, err := other.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = held.Rollback() }()
	_, err = held.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1771685703))`, s.scope)
	require.NoError(t, err)
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = s.submit(bounded, in)
	require.NoError(t, err, "a refresh must not wait for the scope lock")

	// An insert must: it waits for the lock, and goes through once released.
	next := in
	next.Node = "workflow.next"
	_, err = s.submit(bounded, next)
	require.Error(t, err)
	var queued int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM runner_broker_jobs WHERE scope=$1 AND request->>'node'=$2`, s.scope, next.Node).Scan(&queued))
	assert.Zero(t, queued)
	require.NoError(t, held.Rollback())
	_, err = s.submit(ctx, next)
	require.NoError(t, err)
}

// TestPostgresFleetSnapshotCache covers P1: the snapshot projects only each
// job's identity and is cached briefly, until a worker mutation invalidates it.
func TestPostgresFleetSnapshotCache(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "fleet-")
	h := httptest.NewTLSServer(s)
	defer h.Close()
	_, _, workerID := enrollWorker(t, ctx, s, h)
	in := validSubmission()
	in.Workflow.Namespace = s.namespace
	in.Task.Inputs.Artifacts = []api.JobArtifact{{Name: "source", Path: "/work/in"}}
	in.Inputs["source"] = bytes.Repeat([]byte("i"), 100<<10)
	_, err := s.submit(ctx, in)
	require.NoError(t, err)
	fleet := func() FleetSnapshot {
		t.Helper()
		snap, err := s.Fleet(ctx)
		require.NoError(t, err)
		return snap
	}
	first := fleet()
	require.Len(t, first.ActiveJobs, 1)
	job := first.ActiveJobs[0]
	assert.Equal(t, ActiveJob{ID: job.ID, WorkflowUID: "wf-uid", WorkflowName: "workflow", Namespace: s.namespace, NodeName: "workflow.remote", Attempt: 0, Capabilities: []string{}, CreatedAt: job.CreatedAt, Deadline: job.Deadline, State: "queued"}, job)
	assert.False(t, job.CreatedAt.IsZero())
	assert.Len(t, first.Workers, 1)
	assert.Equal(t, workerID, first.Workers[0].ID)
	assert.Equal(t, "online", first.Workers[0].State, "enrolment records the first heartbeat")

	// Within the TTL every viewer shares one snapshot; after it, a new one.
	assert.Equal(t, first.ServerTime, fleet().ServerTime)
	s.fleetMu.Lock()
	s.fleetExpiry = time.Now().Add(-time.Second)
	s.fleetMu.Unlock()
	third := fleet()
	assert.False(t, third.ServerTime.Equal(first.ServerTime))

	// Worker mutations show on the very next poll.
	_, err = s.setWorkerDraining(ctx, workerID, true)
	require.NoError(t, err)
	drained := fleet()
	assert.Equal(t, "draining", drained.Workers[0].State)
	assert.Equal(t, 1, drained.Health.DrainingWorkers)
	_, err = s.revokeWorker(ctx, workerID)
	require.NoError(t, err)
	revoked := fleet()
	assert.Empty(t, revoked.Workers)
	assert.Zero(t, revoked.Health.EnrolledWorkers)
	assert.Equal(t, 1, revoked.Health.RevokedWorkers)
	_, _, second := enrollWorker(t, ctx, s, h)
	after := fleet()
	require.Len(t, after.Workers, 1, "only the new enrollment is visible")
	assert.Equal(t, second, after.Workers[0].ID)
}

// TestPostgresEnvelopeRekey covers the migration to envelope encryption:
// rows sealed under a keyring key are rekeyed under a KMS in batches, a
// broker holding both reads either kind meanwhile, and afterwards a broker
// with the KMS alone serves them. Re-encrypting a second time is a no-op.
func TestPostgresEnvelopeRekey(t *testing.T) {
	db, ctx := postgresDB(t)
	namespace := "envelope-" + api.RandomHex(6)
	kms := &fakeWrapper{id: "vault:transit/keys/broker"}
	local, err := NewServer(db, Config{Namespace: namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 2, CredentialKeys: testKeyring(t, "k7", 7)})
	require.NoError(t, err)
	both, err := NewServer(db, Config{Namespace: namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 2, CredentialKeys: testKeyring(t, "k7", 7), CredentialKMS: kms})
	require.NoError(t, err)
	kmsOnly, err := NewServer(db, Config{Namespace: namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 2, CredentialKMS: kms})
	require.NoError(t, err)
	// a is written by the KMS-only broker and b by one holding both keys and
	// the KMS (envelope rows); c is written by the local-only broker (a direct
	// row under k7).
	for _, tc := range []struct {
		name string
		s    *Server
	}{{"a", kmsOnly}, {"b", both}, {"c", local}} {
		_, err := tc.s.PutCredential(ctx, tc.name, PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: tc.name}}}, "")
		require.NoError(t, err)
	}
	meta, err := local.GetCredential(ctx, "a")
	require.NoError(t, err)
	require.Equal(t, "vault:transit/keys/broker", meta.KeyID, "the last writer was the KMS-only broker")
	var wrapped, direct int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE wrapped_dek IS NOT NULL), count(*) FILTER (WHERE wrapped_dek IS NULL) FROM runner_broker_credentials WHERE scope=$1`, local.scope).Scan(&wrapped, &direct))
	require.Equal(t, 2, wrapped)
	require.Equal(t, 1, direct)

	// Reading through any of the three brokers works, since every row is
	// either direct under k7 or wrapped by the KMS both of them hold.
	list, err := local.ListCredentials(ctx)
	require.NoError(t, err)
	require.Len(t, list.Credentials, 3)
	// Rekey moves the remaining direct row and leaves envelope rows alone.
	before := kms.wraps
	moved, err := both.RekeyCredentials(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, moved, "only row c was still sealed under a keyring key")
	require.Equal(t, before+1, kms.wraps)
	moved, err = kmsOnly.RekeyCredentials(ctx)
	require.NoError(t, err)
	require.Zero(t, moved, "nothing is left to move")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE wrapped_dek IS NOT NULL), count(*) FILTER (WHERE key_id='vault:transit/keys/broker') FROM runner_broker_credentials WHERE scope=$1`, local.scope).Scan(&wrapped, &direct))
	require.Equal(t, 3, wrapped)
	require.Equal(t, 3, direct)
	for _, s := range []*Server{both, kmsOnly} {
		list, err := s.ListCredentials(ctx)
		require.NoError(t, err)
		require.Len(t, list.Credentials, 3)
	}
	// A local-only broker reports that the rows need a KMS rather than
	// misreading them as direct rows.
	_, err = local.RekeyCredentials(ctx)
	require.ErrorContains(t, err, "no BROKER_CREDENTIAL_KMS is configured")
	// A broker configured with another KMS key sees every row as stale, and
	// its rekey fails on the first row it cannot unwrap, naming the credential.
	other := &fakeWrapper{id: "vault:transit/keys/previous", refuse: errors.New("not the key that wrapped this blob")}
	older, err := NewServer(db, Config{Namespace: namespace, Pool: "build", PluginToken: api.RandomHex(32), Concurrency: 2, CredentialKMS: other})
	require.NoError(t, err)
	_, err = older.RekeyCredentials(ctx)
	require.ErrorContains(t, err, `unwrap data key of credential "a"`)
}
