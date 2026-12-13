package broker

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/stretchr/testify/require"
)

func TestPostgresIdentityTransfer(t *testing.T) {
	db, ctx := postgresDB(t)
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	for _, tc := range []struct {
		mode   string
		status int
	}{{"timeout", 503}, {"reset", 503}, {"oversize", 403}, {"malformed", 403}} {
		t.Run(tc.mode, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.mode == "reset" {
					w.Header().Set("Content-Length", "1024")
				}
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				switch tc.mode {
				case "timeout":
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
				case "oversize":
					_, _ = w.Write(make([]byte, maxIdentityResponseBytes+1))
				default:
					_, _ = w.Write([]byte("{"))
				}
			}))
			defer srv.Close()
			s := identityServer(t, db, "transfer-"+api.RandomHex(4), "build", api.RandomHex(32), srv, testIdentityKeys(t, "k1", key))
			s.identity.timeout = 250 * time.Millisecond
			in := validSubmission()
			in.Workflow.Namespace = s.namespace
			in.OperationKey = "deploy"
			require.Equal(t, tc.status, postSubmission(t, s, mustJSON(t, in)).Code)
			require.Zero(t, identityJobCount(t, ctx, db, s, in.Node))
			status := s.ComponentHealth(ctx).Identity
			require.Equal(t, "required", status.Mode)
			require.Zero(t, status.Accepted)
			if tc.status == 503 {
				require.EqualValues(t, 1, status.Unavailable)
			} else {
				require.EqualValues(t, 1, status.Rejected)
			}
		})
	}
}

func TestStrictAssertionShape(t *testing.T) {
	raw, err := json.Marshal(identityClaims{})
	require.NoError(t, err)
	var c identityClaims
	require.True(t, exactIdentityJSON(raw, &c, true))
	for _, change := range []string{"", `"retry":null,`, `"Retry":0,`, `"retry":0,"retry":0,`, `"retry":0,"extra":1,`} {
		require.False(t, exactIdentityJSON([]byte(strings.Replace(string(raw), `"retry":0,`, change, 1)), &c, true))
	}
	require.False(t, exactIdentityJSON([]byte(strings.Replace(string(raw), `"uid":"",`, "", 1)), &c, true))
}

// Each manifest row comes from the test plan before the first request. The
// actual HTTPS handler has no signing fallback for an unknown submission.
func pilot(t testing.TB, db *sql.DB, size int) (*Server, [][]byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	namespace := "pilot-" + api.RandomHex(5)
	var approvals []any
	var bodies [][]byte
	for i := range size {
		in := validSubmission()
		in.Workflow.Namespace = namespace
		in.Workflow.UID = fmt.Sprint("wf-", i)
		in.OperationKey = "deploy"
		in.TimeoutSeconds = 3600
		body, err := json.Marshal(in)
		require.NoError(t, err)
		bodies = append(bodies, body)
		approved := identityRequest{Namespace: namespace, Pool: "build", Workflow: in.Workflow, Operation: in.OperationKey, Node: in.Node, Digest: api.BodyHash(body)}
		approvals = append(approvals, map[string]any{"expires": time.Now().Add(time.Hour), "request": approved})
	}
	manifest, err := json.Marshal(approvals)
	require.NoError(t, err)
	tokenFile := filepath.Join(t.TempDir(), "issuer-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(api.RandomHex(32)), 0600))
	srv := httptest.NewUnstartedServer(nil)
	t.Cleanup(srv.Close)
	endpoint := "https://" + srv.Listener.Addr().String() + "/v1/assert"
	srv.Config.Handler, err = NewRecordIssuer(endpoint, "pilot", "key1", key, manifest, tokenFile)
	require.NoError(t, err)
	srv.StartTLS()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	keys, err := ParseIdentityKeys("key1:" + base64.StdEncoding.EncodeToString(pub))
	require.NoError(t, err)
	s, err := NewServer(db, Config{Namespace: namespace, Pool: "build", Concurrency: 4, MaxQueued: size + 1, PluginToken: api.RandomHex(32), Identity: &IdentityConfig{Issuer: endpoint, Audience: "pilot", Keys: keys, TokenFile: tokenFile, TrustedCA: ca}})
	require.NoError(t, err)
	return s, bodies
}

func pilotPoll(s *Server, body []byte) int {
	req := httptest.NewRequest(http.MethodPost, SubmitPath, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+s.pluginToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code
}
func TestPostgresRecordIssuer(t *testing.T) {
	db, ctx := postgresDB(t)
	s, bodies := pilot(t, db, 1)
	for range cap(s.identity.slots) {
		s.identity.slots <- struct{}{}
	}
	require.Equal(t, 429, pilotPoll(s, bodies[0]))
	require.Empty(t, s.slots)
	// Saturating the issuer must not strand an already assigned attempt.
	workerServer := httptest.NewTLSServer(s)
	defer workerServer.Close()
	client, _, _ := enrollWorker(t, ctx, s, workerServer)
	for range cap(s.identity.slots) {
		<-s.identity.slots
	}
	require.Equal(t, 403, pilotPoll(s, append(bodies[0], ' ')))
	for range 2 {
		require.Equal(t, 200, pilotPoll(s, bodies[0]))
	}
	require.Equal(t, 1, identityJobCount(t, ctx, db, s, "workflow.remote"))
	job, err := client.Claim(ctx)
	require.NoError(t, err)
	require.NotNil(t, job.Job)
	for range cap(s.identity.slots) {
		s.identity.slots <- struct{}{}
	}
	beat, err := client.Heartbeat(ctx, job.Job.ID, job.Job.Token)
	require.NoError(t, err)
	require.True(t, beat.Continue)
	require.NoError(t, client.Result(ctx, job.Job.ID, job.Job.Token, api.Result{Phase: api.PhaseSucceeded}))
	for range cap(s.identity.slots) {
		<-s.identity.slots
	}
	info := s.ComponentHealth(ctx).Identity
	require.EqualValues(t, 2, info.Accepted)
	require.EqualValues(t, 1, info.ConfiguredKeys)
	require.EqualValues(t, 1, info.Busy)
	require.Positive(t, info.LastSuccess)
	require.NoError(t, s.ReloadIdentityKeys(s.identity.keys.Load()))
	require.Positive(t, s.ComponentHealth(ctx).Identity.LastReload)
	require.Equal(t, "off", postgresServer(t, db, "legacy-").ComponentHealth(ctx).Identity.Mode)
}

func BenchmarkVerifiedPolling(b *testing.B) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		b.Skip("requires disposable PostgreSQL")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(b, err)
	defer db.Close()
	require.NoError(b, Migrate(b.Context(), db))
	for _, size := range []int{100, 500, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s, bodies := pilot(b, db, size)
			for _, body := range bodies {
				require.Equal(b, 200, pilotPoll(s, body))
			}
			b.Run("serial", func(b *testing.B) {
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					if code := pilotPoll(s, bodies[i%size]); code != 200 {
						b.Fatal(code)
					}
					i++
				}
			})
			b.Run("parallel", func(b *testing.B) {
				b.ReportAllocs()
				before := s.identity.status().Accepted
				var index atomic.Uint64
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if code := pilotPoll(s, bodies[index.Add(1)%uint64(size)]); code != 200 {
							b.Errorf("poll HTTP %d", code)
						}
					}
				})
				require.EqualValues(b, b.N, s.identity.status().Accepted-before)
			})
		})
	}
}
