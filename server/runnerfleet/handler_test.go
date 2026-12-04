package runnerfleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	fakewf "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authTypes "github.com/argoproj/argo-workflows/v4/server/auth/types"
)

func TestParseBrokersValidation(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(strings.Repeat("t", 40)+"\n"), 0o600))

	eps, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","tokenFile":"` + tokenFile + `"}]`)
	require.NoError(t, err)
	require.Len(t, eps, 1)
	assert.Equal(t, "builds", eps[0].Namespace)
	assert.Equal(t, "build", eps[0].Pool)
	assert.Equal(t, "https://broker.example:8443", eps[0].BaseURL)

	// Empty is allowed (disabled)
	eps, err = ParseBrokers("")
	require.NoError(t, err)
	assert.Nil(t, eps)

	// HTTP (non-HTTPS) rejected
	_, err = ParseBrokers(`[{"namespace":"builds","pool":"build","url":"http://broker.example","token":"` + strings.Repeat("t", 40) + `"}]`)
	require.Error(t, err)

	// Duplicate namespace/pool rejected
	_, err = ParseBrokers(`[
		{"namespace":"builds","pool":"build","url":"https://a.example","token":"` + strings.Repeat("t", 40) + `"},
		{"namespace":"builds","pool":"build","url":"https://b.example","token":"` + strings.Repeat("t", 40) + `"}
	]`)
	require.Error(t, err)
}

func TestFleetOperatorAuthAndActions(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	workerID := "r-" + strings.Repeat("1", 32)
	var drained atomic.Bool
	var revoked atomic.Bool

	brokerSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+adminToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == broker.AdminPathPrefix+"fleet":
			now := time.Now().UTC()
			_ = json.NewEncoder(w).Encode(broker.FleetSnapshot{
				Namespace:   "builds",
				Pool:        "build",
				Concurrency: 4,
				Health: broker.PoolHealth{
					Status:          "healthy",
					EnrolledWorkers: 1,
					OnlineWorkers:   1,
					Concurrency:     4,
				},
				Workers: []broker.WorkerStatus{{
					ID:            workerID,
					Hostname:      "linux-gpu-1",
					Labels:        []string{"gpu", "linux"},
					State:         "online",
					Active:        true,
					Draining:      drained.Load(),
					EnrolledAt:    now.Add(-time.Hour),
					LastHeartbeat: &now,
				}},
				ActiveJobs: []broker.ActiveJob{},
				ServerTime: now,
			})
		case r.Method == http.MethodPost && r.URL.Path == broker.AdminPathPrefix+"workers/"+workerID+"/drain":
			var req broker.DrainRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			val := true
			if req.Draining != nil {
				val = *req.Draining
			}
			drained.Store(val)
			_ = json.NewEncoder(w).Encode(broker.WorkerStatus{
				ID:       workerID,
				Active:   true,
				Draining: val,
				State:    "draining",
			})
		case r.Method == http.MethodPost && r.URL.Path == broker.AdminPathPrefix+"workers/"+workerID+"/revoke":
			revoked.Store(true)
			_ = json.NewEncoder(w).Encode(broker.WorkerStatus{
				ID:     workerID,
				Active: false,
				State:  "revoked",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer brokerSrv.Close()

	ep := BrokerEndpoint{
		Namespace: "builds",
		Pool:      "build",
		BaseURL:   brokerSrv.URL,
		Token:     adminToken,
		Client:    brokerSrv.Client(),
	}

	t.Run("unconfigured returns configured=false", func(t *testing.T) {
		h := NewHandler(nil, "")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var resp FleetResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.False(t, resp.Configured)
		assert.Empty(t, resp.Pools)
	})

	t.Run("non-operator gets 403", func(t *testing.T) {
		h := NewHandler([]BrokerEndpoint{ep}, "")
		h.canOperate = func(context.Context, string) (bool, error) { return false, nil }
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil))
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})

	t.Run("operator lists fleet and drains/revokes worker", func(t *testing.T) {
		h := NewHandler([]BrokerEndpoint{ep}, "")
		h.canOperate = func(context.Context, string) (bool, error) { return true, nil }

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix+"?namespace=builds", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var resp FleetResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.True(t, resp.Configured)
		require.Len(t, resp.Pools, 1)
		assert.Equal(t, "healthy", resp.Pools[0].Health.Status)
		require.Len(t, resp.Pools[0].Workers, 1)
		assert.Equal(t, "linux-gpu-1", resp.Pools[0].Workers[0].Hostname)

		drainReq := httptest.NewRequest(http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":true}`))
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, drainReq)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, drained.Load())

		revokeReq := httptest.NewRequest(http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/revoke", nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, revokeReq)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, revoked.Load())
	})
}

func TestStreamRemoteLogs(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	var polls atomic.Int32
	brokerSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+adminToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path != broker.AdminPathPrefix+"logs" {
			http.NotFound(w, r)
			return
		}
		assert.Equal(t, "wf-uid-1", r.URL.Query().Get("workflowUID"))
		assert.Equal(t, "mixed.remote", r.URL.Query().Get("node"))
		w.Header().Set("Content-Type", "application/json")
		call := polls.Add(1)
		switch call {
		case 1:
			_ = json.NewEncoder(w).Encode(broker.LogChunkResponse{
				Data:       "line one\npartial ",
				Offset:     0,
				NextOffset: 17,
				Finished:   false,
			})
		default:
			_ = json.NewEncoder(w).Encode(broker.LogChunkResponse{
				Data:       "line two\nfinal line",
				Offset:     17,
				NextOffset: 36,
				Finished:   true,
				Phase:      "Succeeded",
			})
		}
	}))
	defer brokerSrv.Close()

	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mixed",
			Namespace: "builds",
			UID:       types.UID("wf-uid-1"),
		},
		Spec: wfv1.WorkflowSpec{
			Templates: []wfv1.Template{{
				Name: "remote",
				Plugin: &wfv1.Plugin{
					Object: wfv1.Object{Value: []byte(`{"runner":{"pool":"build","image":"busybox@sha256:abc","node":"mixed.remote"}}`)},
				},
			}},
		},
		Status: wfv1.WorkflowStatus{
			Nodes: wfv1.Nodes{
				"node-1": {
					ID:           "node-1",
					Name:         "mixed.remote",
					DisplayName:  "remote",
					Type:         wfv1.NodeTypePlugin,
					TemplateName: "remote",
					Phase:        wfv1.NodeRunning,
				},
			},
		},
	}

	wfClient := fakewf.NewSimpleClientset(wf)
	ep := BrokerEndpoint{
		Namespace: "builds",
		Pool:      "build",
		BaseURL:   brokerSrv.URL,
		Token:     adminToken,
		Client:    brokerSrv.Client(),
	}
	h := NewHandler([]BrokerEndpoint{ep}, "")
	h.pollInterval = 5 * time.Millisecond

	ctx := context.WithValue(t.Context(), auth.WfKey, wfClient)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, PathPrefix+"/logs?namespace=builds&workflow=mixed&nodeId=node-1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	body := rec.Body.String()
	assert.Contains(t, body, `"content":"line one"`)
	assert.Contains(t, body, `"content":"partial line two"`)
	assert.Contains(t, body, `"content":"final line"`)
	assert.Contains(t, body, `"podName":"remote"`)
	assert.Contains(t, body, "event: done")
}

// brokerCall is one request the fake credential broker received.
type brokerCall struct {
	method      string
	path        string
	body        string
	authorized  bool
	contentType string
	actor       string
}

// newCredentialBroker fakes the broker's /v1/admin/credentials API. The first returned
// function reports the requests received so far; the second makes every later request
// get a fixed status and plain-text body (pass 0 to restore normal replies).
func newCredentialBroker(t *testing.T, token string) (*httptest.Server, func() []brokerCall, func(status int, body string)) {
	t.Helper()
	const credentialsPath = broker.AdminPathPrefix + "credentials"
	var (
		mu     sync.Mutex
		calls  []brokerCall
		forced struct {
			status int
			body   string
		}
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call := brokerCall{
			method:      r.Method,
			path:        r.URL.Path,
			body:        string(body),
			authorized:  r.Header.Get("Authorization") == "Bearer "+token,
			contentType: r.Header.Get("Content-Type"),
			actor:       r.Header.Get(actorHeader),
		}
		mu.Lock()
		calls = append(calls, call)
		status, msg := forced.status, forced.body
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case status != 0:
			http.Error(w, msg, status)
		case !call.authorized:
			http.Error(w, "forbidden", http.StatusForbidden)
		case call.method == http.MethodGet && call.path == credentialsPath:
			_, _ = fmt.Fprint(w, `{"credentials":[{"name":"regcred","keys":["USER","PASSWORD"],"version":2,"updatedAt":"2026-12-04T09:00:00Z"}]}`)
		case call.method == http.MethodGet && call.path == credentialsPath+"/regcred":
			_, _ = fmt.Fprint(w, `{"name":"regcred","keys":["USER","PASSWORD"],"version":2,"updatedAt":"2026-12-04T09:00:00Z"}`)
		case call.method == http.MethodPut && call.path == credentialsPath+"/regcred":
			_, _ = fmt.Fprint(w, `{"name":"regcred","keys":["USER","PASSWORD"],"version":3,"updatedAt":"2026-12-04T10:00:00Z"}`)
		case call.method == http.MethodDelete && call.path == credentialsPath+"/regcred":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	received := func() []brokerCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
	return srv, received, func(status int, body string) {
		mu.Lock()
		defer mu.Unlock()
		forced.status, forced.body = status, body
	}
}

func TestCredentialRoutes(t *testing.T) {
	adminToken := strings.Repeat("c", 40)
	const (
		credentialsPath = broker.AdminPathPrefix + "credentials"
		route           = PathPrefix + "/pools/builds/build/credentials"
	)

	allow := func(ok bool) func(context.Context, string) (bool, error) {
		return func(context.Context, string) (bool, error) { return ok, nil }
	}
	grant, deny := allow(true), allow(false)
	failing := func(context.Context, string) (bool, error) { return false, errors.New("api server unavailable") }
	// setup starts a fresh fake broker for one subtest, so the calls it records do
	// not leak into the next one, and returns a handler constructor bound to it.
	setup := func(t *testing.T) (newHandler func(managedNamespace string, operate, manage func(context.Context, string) (bool, error)) *Handler, calls func() []brokerCall, forceReply func(status int, body string)) {
		brokerSrv, calls, forceReply := newCredentialBroker(t, adminToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: brokerSrv.URL, Token: adminToken, Client: brokerSrv.Client()}
		return func(managedNamespace string, operate, manage func(context.Context, string) (bool, error)) *Handler {
			h := NewHandler([]BrokerEndpoint{ep}, managedNamespace)
			h.canOperate, h.canManageCredentials = operate, manage
			return h
		}, calls, forceReply
	}
	// serve sends a request through the handler, carrying claims in the context the
	// way the gatekeeper does.
	serve := func(h *Handler, claims *authTypes.Claims, method, target, body string) *httptest.ResponseRecorder {
		ctx := t.Context()
		if claims != nil {
			ctx = context.WithValue(ctx, auth.ClaimsKey, claims)
		}
		req := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	messageOf := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var payload struct {
			Message string `json:"message"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), rec.Body.String())
		return payload.Message
	}
	operator := &authTypes.Claims{Claims: jwt.Claims{Subject: "  alice@example.com\n"}}

	t.Run("list needs the fleet gate", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", deny, grant)
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "operator permission required (update workflowtasksets)", messageOf(t, rec))
		assert.Empty(t, calls())
	})

	t.Run("writes need the secrets gate on top of the fleet gate", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", deny, grant)
		rec := serve(h, nil, http.MethodPut, route+"/regcred", `{}`)
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "operator permission required (update workflowtasksets)", messageOf(t, rec))

		h = newHandler("", grant, deny)
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			rec := serve(h, nil, method, route+"/regcred", `{}`)
			assert.Equal(t, http.StatusForbidden, rec.Code, method)
			assert.Equal(t, "operator permission required (update secrets)", messageOf(t, rec), method)
		}
		assert.Empty(t, calls())

		// Reads only need the fleet gate.
		rec = serve(h, nil, http.MethodGet, route+"/regcred", "")
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("gate failures are 500", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		rec := serve(newHandler("", failing, grant), nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "could not verify operator permissions", messageOf(t, rec))

		rec = serve(newHandler("", grant, failing), nil, http.MethodDelete, route+"/regcred", "")
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "could not verify operator permissions", messageOf(t, rec))
		assert.Empty(t, calls())
	})

	t.Run("proxies the method, body, admin token and actor", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant, grant)
		rec := serve(h, operator, http.MethodGet, route, "")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.JSONEq(t, `{"credentials":[{"name":"regcred","keys":["USER","PASSWORD"],"version":2,"updatedAt":"2026-12-04T09:00:00Z"}]}`, rec.Body.String())

		rec = serve(h, operator, http.MethodGet, route+"/regcred", "")
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"name":"regcred","keys":["USER","PASSWORD"],"version":2,"updatedAt":"2026-12-04T09:00:00Z"}`, rec.Body.String())

		const payload = `{"entries":[{"name":"USER","value":"deploy"},{"name":"PASSWORD","value":"s3cr3t"}]}`
		rec = serve(h, operator, http.MethodPut, route+"/regcred", payload)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"name":"regcred","keys":["USER","PASSWORD"],"version":3,"updatedAt":"2026-12-04T10:00:00Z"}`, rec.Body.String())

		rec = serve(h, operator, http.MethodDelete, route+"/regcred", "")
		assert.Equal(t, http.StatusNoContent, rec.Code)

		assert.Equal(t, []brokerCall{
			{method: http.MethodGet, path: credentialsPath, authorized: true, actor: "alice@example.com"},
			{method: http.MethodGet, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com"},
			{method: http.MethodPut, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com", contentType: "application/json", body: payload},
			{method: http.MethodDelete, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com"},
		}, calls())
	})

	t.Run("escapes the credential name in the broker path", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant, grant)
		// The fake broker does not know this credential, but the request reached it.
		rec := serve(h, nil, http.MethodGet, route+"/a%20b", "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		require.Len(t, calls(), 1)
		assert.Equal(t, credentialsPath+"/a b", calls()[0].path)
		// Without claims in the context no actor header is sent.
		assert.Empty(t, calls()[0].actor)
	})

	t.Run("relays broker statuses and messages", func(t *testing.T) {
		newHandler, _, forceReply := setup(t)
		h := newHandler("", grant, grant)
		for _, tc := range []struct {
			status  int
			body    string
			want    int
			message string
		}{
			{http.StatusServiceUnavailable, "runner credentials are not configured on this broker", http.StatusServiceUnavailable, "runner credentials are not configured on this broker"},
			{http.StatusConflict, "credential limit reached", http.StatusConflict, "credential limit reached"},
			{http.StatusNotFound, "not found", http.StatusNotFound, "not found"},
			{http.StatusBadRequest, "invalid credential", http.StatusBadRequest, "invalid credential"},
			{http.StatusConflict, "", http.StatusConflict, "Conflict"},
			{http.StatusInternalServerError, "boom", http.StatusBadGateway, "runner broker unreachable"},
			{http.StatusBadGateway, "boom", http.StatusBadGateway, "runner broker unreachable"},
		} {
			forceReply(tc.status, tc.body)
			rec := serve(h, nil, http.MethodPut, route+"/regcred", `{}`)
			assert.Equal(t, tc.want, rec.Code, tc.status)
			assert.Equal(t, tc.message, messageOf(t, rec), tc.status)
		}
		forceReply(0, "")
	})

	t.Run("unreachable broker is 502", func(t *testing.T) {
		closed, _, _ := newCredentialBroker(t, adminToken)
		closed.Close()
		h := NewHandler([]BrokerEndpoint{{Namespace: "builds", Pool: "build", BaseURL: closed.URL, Token: adminToken, Client: closed.Client()}}, "")
		h.canOperate, h.canManageCredentials = grant, grant
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusBadGateway, rec.Code)
		assert.Equal(t, "runner broker unreachable", messageOf(t, rec))
	})

	t.Run("unmanaged namespace and unknown pool are 404", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("other-ns", grant, grant)
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "namespace not managed by this server", messageOf(t, rec))
		assert.Empty(t, calls())

		h = newHandler("builds", grant, grant)
		rec = serve(h, nil, http.MethodGet, PathPrefix+"/pools/builds/other/credentials", "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "runner pool is not configured", messageOf(t, rec))
		assert.Empty(t, calls())

		rec = serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("method mismatches are 405", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant, grant)
		for _, tc := range []struct{ method, target, allow string }{
			{http.MethodPost, route, http.MethodGet},
			{http.MethodPatch, route + "/regcred", "GET, PUT, DELETE"},
			{http.MethodGet, PathPrefix + "/pools/builds/build/workers/r-" + strings.Repeat("1", 32) + "/drain", http.MethodPost},
		} {
			rec := serve(h, nil, tc.method, tc.target, "")
			assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, tc.method+" "+tc.target)
			assert.Equal(t, tc.allow, rec.Header().Get("Allow"), tc.method+" "+tc.target)
		}
		for _, target := range []string{route + "/", route + "/regcred/extra", route + "/regcred/extra/x"} {
			rec := serve(h, nil, http.MethodGet, target, "")
			assert.Equal(t, http.StatusNotFound, rec.Code, target)
		}
		assert.Empty(t, calls())
	})

	t.Run("oversized PUT body is 413", func(t *testing.T) {
		newHandler, _, _ := setup(t)
		h := newHandler("", grant, grant)
		rec := serve(h, nil, http.MethodPut, route+"/regcred", strings.Repeat("a", 512<<10+4096))
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		assert.Equal(t, "request body too large", messageOf(t, rec))
	})
}

func TestSanitizeActor(t *testing.T) {
	// Mirrors the broker's trimMeta: surrounding space and control characters are
	// dropped, other Unicode is kept.
	for input, want := range map[string]string{
		"":                              "",
		"  alice@example.com\n":         "alice@example.com",
		"alice\u0000\u007fbob":          "alicebob",
		"alice\u200bbob":                "alice\u200bbob",
		"system:serviceaccount:argo:ui": "system:serviceaccount:argo:ui",
	} {
		assert.Equal(t, want, sanitizeActor(input), "%q", input)
	}
	// The cap is checked before each rune is written, so a multi-byte rune can
	// take the result just past 128 bytes, exactly as in the broker.
	assert.Equal(t, strings.Repeat("a", 127)+"é", sanitizeActor(strings.Repeat("a", 127)+"é"))
	assert.Equal(t, strings.Repeat("a", 128), sanitizeActor(strings.Repeat("a", 200)))
	assert.Equal(t, strings.Repeat("é", 64), sanitizeActor(strings.Repeat("é", 200)))
}
