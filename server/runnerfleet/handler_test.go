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
	"strconv"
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

	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	fakewf "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
	authTypes "github.com/argoproj/argo-workflows/v4/server/auth/types"
	"github.com/argoproj/argo-workflows/v4/util/file"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/workflow/hydrator"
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
					EnrolledWorkers: 2,
					RevokedWorkers:  1,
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
				}, {ID: "old-worker", State: "revoked"}},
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
		h := NewHandler(nil, "", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var resp FleetResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.False(t, resp.Configured)
		assert.Empty(t, resp.Pools)
	})

	t.Run("a caller who may not view the pool gets 403", func(t *testing.T) {
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		h.can = permit(false)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil))
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "operator permission required (get runnerpools)", errorMessageOf(t, rec))
	})

	// S7: the review runs in the namespace of the request path before the pool is resolved, so
	// a caller without the permission cannot tell a configured pool from an unconfigured one by
	// the status code, and nothing reaches the broker.
	t.Run("a viewer gets 403 for worker actions on any pool", func(t *testing.T) {
		ctx, reviews := newCaller(t, fleetGrant{"get", "runnerpools", "builds"})
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		for _, pool := range []string{"build", "unconfigured"} {
			for _, action := range []string{"drain", "revoke"} {
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, PathPrefix+"/pools/builds/"+pool+"/workers/"+workerID+"/"+action, nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				assert.Equal(t, http.StatusForbidden, rec.Code, pool+" "+action)
				assert.Equal(t, "operator permission required (update runnerpools)", errorMessageOf(t, rec), pool+" "+action)
			}
		}
		assert.False(t, drained.Load(), "no action reached the broker")
		assert.False(t, revoked.Load(), "no action reached the broker")
		// Each attempt asked about update on runnerpools in builds, and about nothing else.
		assert.Equal(t, []string{
			`update argoproj.io/runnerpools builds name=""`, `update argoproj.io/runnerpools builds name=""`,
			`update argoproj.io/runnerpools builds name=""`, `update argoproj.io/runnerpools builds name=""`,
		}, reviews.all())
	})

	t.Run("an operator lists the fleet with its permissions and drains or revokes workers", func(t *testing.T) {
		ctx, _ := newCaller(t, everyFleetGrant("builds")...)
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, PathPrefix+"?namespace=builds", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var resp FleetResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.True(t, resp.Configured)
		require.Len(t, resp.Pools, 1)
		assert.Equal(t, Permissions{ManageWorkers: true, ReadCredentials: true, WriteCredentials: true, ManageEnrollment: true}, resp.Pools[0].Permissions)
		assert.Equal(t, "healthy", resp.Pools[0].Health.Status)
		require.Len(t, resp.Pools[0].Workers, 1)
		assert.Equal(t, "linux-gpu-1", resp.Pools[0].Workers[0].Hostname)
		assert.Equal(t, 1, resp.Pools[0].Health.EnrolledWorkers)
		assert.Equal(t, 1, resp.Pools[0].Health.RevokedWorkers)

		drainReq := httptest.NewRequestWithContext(ctx, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":true}`))
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, drainReq)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, drained.Load())

		revokeReq := httptest.NewRequestWithContext(ctx, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/revoke", nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, revokeReq)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, revoked.Load())

		// An operator does learn that a pool is not configured.
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, PathPrefix+"/pools/builds/other/workers/"+workerID+"/drain", nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)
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
	h := NewHandler([]BrokerEndpoint{ep}, "", nil, WithPollInterval(5*time.Millisecond, 5*time.Millisecond))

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
	correlation string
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
			correlation: r.Header.Get(correlationHeader),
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

	grant, deny := permit(true), permit(false)
	failing := failingCheck()
	// setup starts a fresh fake broker for one subtest, so the calls it records do
	// not leak into the next one, and returns a handler constructor bound to it.
	setup := func(t *testing.T) (newHandler func(managedNamespace string, can canFunc) *Handler, calls func() []brokerCall, forceReply func(status int, body string)) {
		brokerSrv, calls, forceReply := newCredentialBroker(t, adminToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: brokerSrv.URL, Token: adminToken, Client: brokerSrv.Client()}
		return func(managedNamespace string, can canFunc) *Handler {
			h := NewHandler([]BrokerEndpoint{ep}, managedNamespace, nil)
			h.can = can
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

	t.Run("listing needs get on runnercredentials", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", deny)
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "operator permission required (get runnercredentials)", messageOf(t, rec))
		assert.Empty(t, calls())
	})

	t.Run("a write needs update on runnercredentials, and a reader cannot write", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", holding("get runnercredentials"))
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			rec := serve(h, nil, method, route+"/regcred", `{}`)
			assert.Equal(t, http.StatusForbidden, rec.Code, method)
			assert.Equal(t, "operator permission required (update runnercredentials)", messageOf(t, rec), method)
		}
		assert.Empty(t, calls())

		// Neither permission implies the other: a writer who cannot list credentials still writes
		// one and receives the metadata of the credential it replaced.
		h = newHandler("", holding("update runnercredentials"))
		rec := serve(h, nil, http.MethodGet, route+"/regcred", "")
		assert.Equal(t, http.StatusForbidden, rec.Code)
		rec = serve(h, nil, http.MethodPut, route+"/regcred", `{}`)
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Len(t, calls(), 1)
	})

	t.Run("gate failures are 500", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		rec := serve(newHandler("", failing), nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "could not verify operator permissions", messageOf(t, rec))

		rec = serve(newHandler("", failing), nil, http.MethodDelete, route+"/regcred", "")
		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, "could not verify operator permissions", messageOf(t, rec))
		assert.Empty(t, calls())
	})

	t.Run("proxies the method, body, admin token and actor", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant)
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

		got := calls()
		for i := range got {
			assert.NotEmpty(t, got[i].correlation, "every forwarded change carries a correlation identifier")
			assert.NotContains(t, got[i].correlation, " ", "a correlation identifier is a safe token")
			got[i].correlation = ""
		}
		assert.Equal(t, []brokerCall{
			{method: http.MethodGet, path: credentialsPath, authorized: true, actor: "alice@example.com"},
			{method: http.MethodGet, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com"},
			{method: http.MethodPut, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com", contentType: "application/json", body: payload},
			{method: http.MethodDelete, path: credentialsPath + "/regcred", authorized: true, actor: "alice@example.com"},
		}, got)
	})

	t.Run("escapes the credential name in the broker path", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant)
		// The fake broker does not know this credential, but the request reached it.
		rec := serve(h, nil, http.MethodGet, route+"/a%20b", "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		require.Len(t, calls(), 1)
		assert.Equal(t, credentialsPath+"/a b", calls()[0].path)
		// Without claims in the context no actor header is sent.
		assert.Empty(t, calls()[0].actor)
		assert.NotEmpty(t, calls()[0].correlation)
	})

	t.Run("relays broker statuses and messages", func(t *testing.T) {
		newHandler, _, forceReply := setup(t)
		h := newHandler("", grant)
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
		h := NewHandler([]BrokerEndpoint{{Namespace: "builds", Pool: "build", BaseURL: closed.URL, Token: adminToken, Client: closed.Client()}}, "", nil)
		h.can = grant
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusBadGateway, rec.Code)
		assert.Equal(t, "runner broker unreachable", messageOf(t, rec))
	})

	t.Run("unmanaged namespace and unknown pool are 404", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("other-ns", grant)
		rec := serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "namespace not managed by this server", messageOf(t, rec))
		assert.Empty(t, calls())

		h = newHandler("builds", grant)
		rec = serve(h, nil, http.MethodGet, PathPrefix+"/pools/builds/other/credentials", "")
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "runner pool is not configured", messageOf(t, rec))
		assert.Empty(t, calls())

		rec = serve(h, nil, http.MethodGet, route, "")
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("method mismatches are 405", func(t *testing.T) {
		newHandler, calls, _ := setup(t)
		h := newHandler("", grant)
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
		h := newHandler("", grant)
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

func TestCorrelationIdentifier(t *testing.T) {
	// Mirrors the broker's sanitizer: a bounded token is kept whole and any
	// other value is replaced rather than truncated.
	for input, want := range map[string]string{
		"":                  "",
		"  trace-1a.2_b:c ": "trace-1a.2_b:c",
		"has space":         "",
		"line\nbreak":       "",
		strings.Repeat("a", maxCorrelationBytes+1): "",
	} {
		assert.Equal(t, want, sanitizeCorrelation(input), "%q", input)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(correlationHeader, "caller-trace-1")
	assert.Equal(t, "caller-trace-1", correlationFor(req))
	req.Header.Set(correlationHeader, "not a token")
	assert.True(t, strings.HasPrefix(correlationFor(req), "srv-"), "a malformed identifier is replaced")
}

// TestWorkerActionForwardsAttribution covers 2.5's forwarding rule for worker
// lifecycle calls: the broker receives the sanitized caller identity and a
// correlation identifier, so its event names the operator behind the change.
func TestWorkerActionForwardsAttribution(t *testing.T) {
	workerID := "r-" + strings.Repeat("1", 32)
	adminToken := strings.Repeat("a", 40)
	var (
		mu          sync.Mutex
		actor       string
		correlation string
	)
	brokerSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		actor, correlation = r.Header.Get(actorHeader), r.Header.Get(correlationHeader)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(broker.WorkerStatus{ID: workerID, Active: true, Draining: true, State: "draining"})
	}))
	defer brokerSrv.Close()

	ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: brokerSrv.URL, Token: adminToken, Client: brokerSrv.Client()}
	h := NewHandler([]BrokerEndpoint{ep}, "", nil)
	h.can = permit(true)
	ctx := context.WithValue(logging.TestContext(t.Context()), auth.ClaimsKey, &authTypes.Claims{Claims: jwt.Claims{Subject: "  alice@example.com\n"}})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/drain", strings.NewReader(`{"draining":true}`))
	req.Header.Set(correlationHeader, "caller-trace-7")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, "alice@example.com", actor)
	assert.Equal(t, "caller-trace-7", correlation)
}

// fakeHydrator stands in for the workflow hydrator; Hydrate reports err.
type fakeHydrator struct{ err error }

func (f fakeHydrator) IsHydrated(*wfv1.Workflow) bool                  { return true }
func (f fakeHydrator) Hydrate(context.Context, *wfv1.Workflow) error   { return f.err }
func (f fakeHydrator) Dehydrate(context.Context, *wfv1.Workflow) error { return nil }
func (f fakeHydrator) HydrateWithNodes(*wfv1.Workflow, wfv1.Nodes)     {}

// logBroker fakes the broker's admin log API for one job. It serves log in pages of
// pageSize bytes from the offset each poll asks for and records when every poll arrived.
// Unlike the broker it never holds back a character split at a page edge, and legacy
// leaves Raw out so the reader has to fall back to Data. The first emptyPages polls are
// answered with an empty page, as for a job that has not logged yet, and a poll waits
// for block to close when it is set.
type logBroker struct {
	mu         sync.Mutex
	log        []byte
	pageSize   int
	emptyPages int
	legacy     bool
	block      chan struct{}
	polls      []time.Time
}

func newLogBroker(log string, pageSize, emptyPages int) *logBroker {
	return &logBroker{log: []byte(log), pageSize: pageSize, emptyPages: emptyPages}
}

func (b *logBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != broker.AdminPathPrefix+"logs" {
		http.NotFound(w, r)
		return
	}
	b.mu.Lock()
	b.polls = append(b.polls, time.Now())
	call := len(b.polls) - 1
	block := b.block
	b.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-r.Context().Done():
			return
		}
	}
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	var page, raw []byte
	if call >= b.emptyPages && offset < int64(len(b.log)) {
		page = b.log[offset:min(offset+int64(b.pageSize), int64(len(b.log)))]
	}
	if !b.legacy {
		raw = page
	}
	finished := call >= b.emptyPages && offset+int64(len(page)) >= int64(len(b.log))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(broker.LogChunkResponse{
		Data:       string(page),
		Raw:        raw,
		Offset:     offset,
		NextOffset: offset + int64(len(page)),
		Finished:   finished,
		Phase:      "Succeeded",
	})
}

func (b *logBroker) pollTimes() []time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.polls)
}

// remoteLogWorkflow is a Workflow with one running remote runner step on pool "build".
func remoteLogWorkflow() *wfv1.Workflow {
	return &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: "mixed", Namespace: "builds", UID: types.UID("wf-uid-1")},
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
}

func logEndpoint(t *testing.T, b *logBroker) BrokerEndpoint {
	t.Helper()
	srv := httptest.NewTLSServer(b)
	t.Cleanup(srv.Close)
	return BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Token: strings.Repeat("a", 40), Client: srv.Client()}
}

// streamRemoteLogs requests the log of the workflow's remote step, carrying a logger
// the way the gatekeeper does, since the hydrator logs through the context.
func streamRemoteLogs(t *testing.T, h *Handler, wf *wfv1.Workflow) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(logging.TestContext(t.Context()), auth.WfKey, fakewf.NewSimpleClientset(wf))
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, PathPrefix+"/logs?namespace=builds&workflow=mixed&nodeId=node-1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRemoteAttemptsBindWorkflowAndNode(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, broker.AdminPathPrefix+"attempts", r.URL.Path)
		assert.Equal(t, "wf-uid-1", r.URL.Query().Get("workflowUID"))
		assert.Equal(t, "mixed.remote", r.URL.Query().Get("node"))
		assert.Empty(t, r.URL.Query().Get("job"))
		_, _ = io.WriteString(w, `{"attempts":[{"worker":"r-1","outcome":"abandoned","detail":"private-marker"}]}`)
	}))
	defer upstream.Close()
	ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: upstream.URL, Token: strings.Repeat("a", 40), Client: upstream.Client()}
	h := NewHandler([]BrokerEndpoint{ep}, "builds", nil)
	ctx := context.WithValue(logging.TestContext(t.Context()), auth.WfKey, fakewf.NewSimpleClientset(remoteLogWorkflow()))
	get := func(uid string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, "GET", PathPrefix+"/attempts?namespace=builds&workflow=mixed&nodeId=node-1&node=wrong&job=wrong&uid="+uid, nil)
		h.ServeHTTP(w, req)
		return w
	}
	require.Equal(t, 409, get("old-uid").Code)
	require.Zero(t, calls.Load())
	result := get("wf-uid-1")
	require.Equal(t, 200, result.Code)
	require.Contains(t, result.Body.String(), "abandoned")
	require.NotContains(t, result.Body.String(), "private-marker")
	require.EqualValues(t, 1, calls.Load())
}

// TestStreamRemoteLogsHydratesCompressedNodes covers F1: the controller stores large
// node status compressed and offloads what is still too big, so a Workflow fetched from
// the API server has to be hydrated before its nodes can be found.
func TestStreamRemoteLogsHydratesCompressedNodes(t *testing.T) {
	b := newLogBroker("hydrated line\n", 64, 0)
	fast := WithPollInterval(5*time.Millisecond, 5*time.Millisecond)

	// compress replaces the node status with the compressed form the controller writes.
	compress := func(t *testing.T, wf *wfv1.Workflow) hydrator.Interface {
		raw, err := json.Marshal(wf.Status.Nodes)
		require.NoError(t, err)
		wf.Status.CompressedNodes = file.CompressEncodeString(logging.TestContext(t.Context()), string(raw))
		wf.Status.Nodes = nil
		return hydrator.New(nil)
	}
	// offload moves the node status to the offload repository the controller uses.
	offload := func(t *testing.T, wf *wfv1.Workflow) hydrator.Interface {
		repo := &mocks.OffloadNodeStatusRepo{}
		repo.On("Get", "wf-uid-1", "offload-v1").Return(wf.Status.Nodes, nil).Once()
		wf.Status.OffloadNodeStatusVersion = "offload-v1"
		wf.Status.Nodes = nil
		return hydrator.New(repo)
	}

	t.Run("compressed and offloaded nodes are expanded before the node is looked up", func(t *testing.T) {
		for name, dehydrate := range map[string]func(*testing.T, *wfv1.Workflow) hydrator.Interface{"compressed": compress, "offloaded": offload} {
			t.Run(name, func(t *testing.T) {
				wf := remoteLogWorkflow()
				h := NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", dehydrate(t, wf), fast)
				rec := streamRemoteLogs(t, h, wf)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
				assert.Contains(t, rec.Body.String(), `"content":"hydrated line"`)
				assert.Contains(t, rec.Body.String(), "event: done")
			})
		}
	})

	t.Run("without a hydrator the node is not found", func(t *testing.T) {
		wf := remoteLogWorkflow()
		compress(t, wf)
		rec := streamRemoteLogs(t, NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", nil, fast), wf)
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Contains(t, rec.Body.String(), "workflow node not found")
	})

	t.Run("a hydration failure is reported, not streamed as an empty log", func(t *testing.T) {
		fresh := newLogBroker("never streamed\n", 64, 0)
		wf := remoteLogWorkflow()
		h := NewHandler([]BrokerEndpoint{logEndpoint(t, fresh)}, "", fakeHydrator{err: errors.New("offload database unavailable")}, fast)
		rec := streamRemoteLogs(t, h, wf)
		assert.Equal(t, http.StatusBadGateway, rec.Code)
		assert.Contains(t, rec.Body.String(), "could not read workflow node status")
		assert.Empty(t, fresh.pollTimes(), "no broker call was made")
	})
}

// TestStreamRemoteLogsJoinsSplitUTF8 covers F4: a page can end inside a multi-byte
// character, and the stream must cut lines on the newline byte rather than on whatever
// a text conversion does with a partial character.
func TestStreamRemoteLogsJoinsSplitUTF8(t *testing.T) {
	const log = "前半行\nsecond line €100 😀 done\r\n" + "tail 中文"
	// A page of 7 bytes splits the CJK lead bytes, the euro sign, and the emoji.
	b := newLogBroker(log, 7, 0)
	h := NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", nil, WithPollInterval(5*time.Millisecond, 5*time.Millisecond))
	rec := streamRemoteLogs(t, h, remoteLogWorkflow())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Greater(t, len(b.pollTimes()), 3, "the log was paged")
	body := rec.Body.String()
	assert.Contains(t, body, `"content":"前半行"`)
	assert.Contains(t, body, `"content":"second line €100 😀 done"`, "the CR of a CRLF line ending is dropped")
	assert.Contains(t, body, `"content":"tail 中文"`, "the unfinished last line is flushed as is")
	assert.NotContains(t, body, "\ufffd", "no character was corrupted at a page boundary")
	assert.Contains(t, body, "event: done")

	// A broker that predates Raw is still read through Data.
	b = newLogBroker("legacy one\nlegacy two\n", 64, 0)
	b.legacy = true
	h = NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", nil, WithPollInterval(5*time.Millisecond, 5*time.Millisecond))
	rec = streamRemoteLogs(t, h, remoteLogWorkflow())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"content":"legacy one"`)
	assert.Contains(t, rec.Body.String(), `"content":"legacy two"`)
}

// TestStreamRemoteLogsCapsStreams covers P2: beyond the cap a stream is refused with
// 429 before it touches Kubernetes or a broker, and the slot is released when a
// stream ends.
func TestStreamRemoteLogsCapsStreams(t *testing.T) {
	b := newLogBroker("first stream\n", 64, 0)
	b.block = make(chan struct{})
	h := NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", nil, WithMaxLogStreams(1), WithPollInterval(5*time.Millisecond, 5*time.Millisecond))

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- streamRemoteLogs(t, h, remoteLogWorkflow()) }()
	require.Eventually(t, func() bool { return len(b.pollTimes()) == 1 }, 5*time.Second, time.Millisecond, "the first stream holds the only slot")

	rec := streamRemoteLogs(t, h, remoteLogWorkflow())
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))
	assert.JSONEq(t, `{"message":"too many remote log streams are open on this server, retry shortly"}`, rec.Body.String())
	assert.Len(t, b.pollTimes(), 1, "the refused stream never reached the broker")

	close(b.block)
	require.Eventually(t, func() bool {
		select {
		case rec := <-first:
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), `"content":"first stream"`)
			return true
		default:
			return false
		}
	}, 5*time.Second, time.Millisecond)

	// The finished stream gave its slot back.
	b.block = nil
	rec = streamRemoteLogs(t, h, remoteLogWorkflow())
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestLogHubUnsubscribeIsIdempotent(t *testing.T) {
	b := newLogBroker("line\n", 64, 0)
	b.block = make(chan struct{})
	defer close(b.block)
	ep := logEndpoint(t, b)
	hub := newRemoteLogHub()
	s1, unsub1 := hub.subscribe(ep, "wf-uid-1", "mixed.remote", 0, false, 5*time.Millisecond, 5*time.Millisecond)
	s2, unsub2 := hub.subscribe(ep, "wf-uid-1", "mixed.remote", 0, false, 5*time.Millisecond, 5*time.Millisecond)
	require.Same(t, s1, s2)

	unsub1()
	unsub1()
	s1.mu.Lock()
	viewers := s1.viewers
	closed := s1.closed
	s1.mu.Unlock()
	assert.Equal(t, 1, viewers, "a second unsubscribe must not decrement another viewer")
	assert.False(t, closed, "the remaining viewer's stream must stay open")

	unsub2()
	s1.mu.Lock()
	viewers = s1.viewers
	closed = s1.closed
	s1.mu.Unlock()
	assert.Equal(t, 0, viewers)
	assert.True(t, closed)
}

func TestLogHubBoundsBufferedData(t *testing.T) {
	s := &sharedLogStream{notify: make(chan struct{})}
	old := strings.Repeat("a", 100)
	chunk := strings.Repeat("b", maxLogBufferBytes-50)
	tail := "final-line\n"

	s.mu.Lock()
	s.appendDataLocked([]byte(old))
	s.mu.Unlock()
	first, gen, pos, rewound, _, _ := s.snapshot(0, 0)
	require.False(t, rewound)
	require.Equal(t, old, string(first))
	require.EqualValues(t, 100, pos)

	s.mu.Lock()
	s.appendDataLocked([]byte(chunk))
	s.mu.Unlock()
	require.Len(t, s.data, maxLogBufferBytes)
	assert.EqualValues(t, 0, s.generation)
	assert.EqualValues(t, 50, s.baseOffset)
	assert.Equal(t, old[50:]+chunk, string(s.data))

	// A caught-up viewer receives only the new bytes without rewinding or duplicating the 1 MiB buffer.
	second, gen, pos, rewound, _, _ := s.snapshot(gen, pos)
	assert.False(t, rewound, "a caught-up viewer must not rewind on buffer trim")
	assert.Equal(t, chunk, string(second))

	s.mu.Lock()
	s.appendDataLocked([]byte(tail))
	s.mu.Unlock()
	third, _, _, rewound, _, _ := s.snapshot(gen, pos)
	assert.False(t, rewound)
	assert.Equal(t, tail, string(third))

	// A viewer whose cursor fell behind baseOffset rewinds to the retained tail.
	lagged, _, _, rewound, _, _ := s.snapshot(0, 10)
	assert.True(t, rewound, "a lagging viewer behind baseOffset must rewind")
	assert.Len(t, lagged, maxLogBufferBytes)

	s = &sharedLogStream{notify: make(chan struct{})}
	big := strings.Repeat("c", maxLogBufferBytes+25)
	s.mu.Lock()
	s.appendDataLocked([]byte(big))
	s.mu.Unlock()
	require.Len(t, s.data, maxLogBufferBytes)
	assert.EqualValues(t, 0, s.generation)
	assert.EqualValues(t, 25, s.baseOffset)
	assert.Equal(t, big[25:], string(s.data))
	_, _, _, rewound, _, _ = s.snapshot(0, 0)
	assert.True(t, rewound, "dropping bytes ahead of offset 0 must rewind offset-0 viewers")
}

// TestStreamRemoteLogsBacksOffEmptyPolls covers P2: while the broker has nothing new
// the poll delay doubles up to the maximum, and the first output resets it.
func TestStreamRemoteLogsBacksOffEmptyPolls(t *testing.T) {
	const base = 40 * time.Millisecond
	// Four empty polls, then one page with the first line, then the finished page.
	b := newLogBroker("line one\nline two\n", len("line one\n"), 4)
	h := NewHandler([]BrokerEndpoint{logEndpoint(t, b)}, "", nil, WithPollInterval(base, 4*base))
	rec := streamRemoteLogs(t, h, remoteLogWorkflow())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"content":"line one"`)
	assert.Contains(t, rec.Body.String(), `"content":"line two"`)

	polls := b.pollTimes()
	require.Len(t, polls, 6)
	// gaps[i] is how long the handler waited before poll i+1.
	gaps := make([]float64, 0, len(polls)-1)
	for i := 1; i < len(polls); i++ {
		gaps = append(gaps, float64(polls[i].Sub(polls[i-1])))
	}
	// A timer never fires early, however
	// loaded the machine is, so each wait is checked from below against the delay the handler asked
	// for: base, 2*base, 4*base (the maximum), the maximum again, then base after output arrived.
	// The cap and the reset are checked from above against the delay the handler would have asked
	// for without them.
	const slack = 0.9
	baseMs := float64(base)
	assert.Greater(t, gaps[0], slack*baseMs, "the first wait is the base interval")
	assert.Greater(t, gaps[1], slack*2*baseMs, "the wait doubles")
	assert.Greater(t, gaps[2], slack*4*baseMs, "the wait doubles again to the maximum")
	assert.Greater(t, gaps[3], slack*4*baseMs, "the wait stays at the maximum")
	assert.Less(t, gaps[3], slack*8*baseMs, "the wait is capped at the maximum")
	assert.Greater(t, gaps[4], slack*baseMs, "the wait after output is at least the base interval")
	assert.Less(t, gaps[4], slack*4*baseMs, "output resets the wait")
}

// TestFleetFetchesPoolsConcurrently covers P5: every authorized broker is asked at the
// same time, a broker that does not answer in time is reported offline without holding
// up the rest, and the response keeps the configured pool order.
func TestFleetFetchesPoolsConcurrently(t *testing.T) {
	token := strings.Repeat("a", 40)
	// fleetBroker starts a broker that answers its fleet with the given pool name once
	// block is closed, after calling onArrive as the request comes in. A block that is
	// never closed stands for a broker that does not answer.
	fleetBroker := func(t *testing.T, pool string, block <-chan struct{}, onArrive func()) BrokerEndpoint {
		t.Helper()
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if onArrive != nil {
				onArrive()
			}
			select {
			case <-block:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(broker.FleetSnapshot{Namespace: "builds", Pool: pool, Health: broker.PoolHealth{Status: "healthy"}})
		}))
		t.Cleanup(srv.Close)
		return BrokerEndpoint{Namespace: "builds", Pool: pool, BaseURL: srv.URL, Token: token, Client: srv.Client()}
	}
	closedChannel := func() <-chan struct{} {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	listFleet := func(h *Handler) FleetResponse {
		h.can = permit(true)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp FleetResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}

	t.Run("brokers are asked in parallel and answered in configured order", func(t *testing.T) {
		// Each broker answers only once all three have been asked, which only happens
		// when the requests run at the same time; a sequential fan-out would time out.
		var arrived sync.WaitGroup
		arrived.Add(3)
		release := make(chan struct{})
		go func() {
			arrived.Wait()
			close(release)
		}()
		endpoints := []BrokerEndpoint{
			fleetBroker(t, "third", release, arrived.Done),
			fleetBroker(t, "first", release, arrived.Done),
			fleetBroker(t, "second", release, arrived.Done),
		}
		const timeout = 4 * time.Second
		h := NewHandler(endpoints, "", nil, WithFleetTimeout(timeout))
		start := time.Now()
		resp := listFleet(h)
		assert.Less(t, time.Since(start), timeout, "no broker waited for the full timeout")
		require.Len(t, resp.Pools, 3)
		pools := make([]string, 0, len(resp.Pools))
		for _, p := range resp.Pools {
			assert.Equal(t, "healthy", p.Health.Status, p.Pool)
			assert.Empty(t, p.Error, p.Pool)
			pools = append(pools, p.Pool)
		}
		assert.Equal(t, []string{"third", "first", "second"}, pools, "the configured order is preserved")
	})

	t.Run("a broker that does not answer in time is offline on its own", func(t *testing.T) {
		const timeout = 100 * time.Millisecond
		never := make(chan struct{})
		endpoints := []BrokerEndpoint{fleetBroker(t, "slow", never, nil), fleetBroker(t, "quick", closedChannel(), nil), fleetBroker(t, "slow-again", never, nil)}
		h := NewHandler(endpoints, "", nil, WithFleetTimeout(timeout))
		start := time.Now()
		resp := listFleet(h)
		// Two slow brokers, one timeout window: they were waited for together.
		assert.Less(t, time.Since(start), 4*timeout)
		require.Len(t, resp.Pools, 3)
		assert.Equal(t, "offline", resp.Pools[0].Health.Status)
		assert.Equal(t, "runner broker did not respond in time", resp.Pools[0].Error)
		assert.Equal(t, "healthy", resp.Pools[1].Health.Status)
		assert.Empty(t, resp.Pools[1].Error)
		assert.Equal(t, "offline", resp.Pools[2].Health.Status)
		assert.Equal(t, "runner broker did not respond in time", resp.Pools[2].Error)
		assert.Equal(t, []string{"slow", "quick", "slow-again"}, []string{resp.Pools[0].Pool, resp.Pools[1].Pool, resp.Pools[2].Pool})
	})

	t.Run("a broker that rejects the admin token is reported without its reply", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "token scope fleet:read missing for token abc123", http.StatusForbidden)
		}))
		t.Cleanup(srv.Close)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Token: token, Client: srv.Client()}
		resp := listFleet(NewHandler([]BrokerEndpoint{ep}, "", nil))
		require.Len(t, resp.Pools, 1)
		assert.Equal(t, "offline", resp.Pools[0].Health.Status)
		assert.Equal(t, "the admin token configured on this server is not allowed to do that on the runner broker", resp.Pools[0].Error)
	})
}

func TestMaxLogStreamsFromEnv(t *testing.T) {
	t.Setenv(maxLogStreamsEnv, "")
	n, err := MaxLogStreamsFromEnv()
	require.NoError(t, err)
	assert.Equal(t, DefaultMaxLogStreams, n)
	assert.Equal(t, 64, DefaultMaxLogStreams)

	t.Setenv(maxLogStreamsEnv, " 8 ")
	n, err = MaxLogStreamsFromEnv()
	require.NoError(t, err)
	assert.Equal(t, 8, n)

	for _, invalid := range []string{"0", "-4", "many", "1.5"} {
		t.Setenv(maxLogStreamsEnv, invalid)
		_, err = MaxLogStreamsFromEnv()
		require.EqualError(t, err, maxLogStreamsEnv+" must be a positive integer; got \""+invalid+"\"")
	}
}

// tokenCall is one request the token broker received.
type tokenCall struct {
	method string
	path   string
	token  string
}

// newTokenBroker fakes a broker that accepts the given tokens and records which one
// authorized each request; any other token is refused with refuseStatus. Replies are
// minimal but shaped like the broker's.
func newTokenBroker(t *testing.T, refuseStatus int, tokens ...string) (*httptest.Server, func() []tokenCall) {
	t.Helper()
	accepted := map[string]bool{}
	for _, tok := range tokens {
		accepted[tok] = true
	}
	var mu sync.Mutex
	var calls []tokenCall
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		mu.Lock()
		calls = append(calls, tokenCall{method: r.Method, path: r.URL.Path, token: token})
		mu.Unlock()
		if !accepted[token] {
			http.Error(w, "forbidden", refuseStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == broker.AdminPathPrefix+"fleet":
			_, _ = fmt.Fprint(w, `{"namespace":"builds","pool":"build"}`)
		case r.Method == http.MethodGet && r.URL.Path == broker.AdminPathPrefix+"logs":
			_, _ = fmt.Fprint(w, `{"data":"","offset":0,"nextOffset":0,"finished":true}`)
		case r.Method == http.MethodGet && r.URL.Path == broker.AdminPathPrefix+"credentials":
			_, _ = fmt.Fprint(w, `{"credentials":[]}`)
		case r.Method == http.MethodPut && r.URL.Path == broker.AdminPathPrefix+"credentials/regcred":
			_, _ = fmt.Fprint(w, `{"name":"regcred"}`)
		case r.Method == http.MethodDelete && r.URL.Path == broker.AdminPathPrefix+"credentials/regcred":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, broker.AdminPathPrefix+"workers/"):
			_, _ = fmt.Fprint(w, `{"id":"r-x"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []tokenCall {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

// TestBrokerTokens covers S5: reads go out with the primary token and state-changing
// calls with the write token, which falls back to the primary token. A 401 or 403 from
// the broker is about argo-server's token, never the caller, and is reported as such.
func TestBrokerTokens(t *testing.T) {
	const (
		readToken  = "read-token-00000000000000000000000000"
		writeToken = "write-token-0000000000000000000000000"
	)
	workerID := "r-" + strings.Repeat("1", 32)
	grant := permit(true)
	serve := func(h *Handler, method, target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		return rec
	}
	tokensOf := func(calls []tokenCall) []string {
		tokens := make([]string, 0, len(calls))
		for _, c := range calls {
			tokens = append(tokens, c.token)
		}
		return tokens
	}

	t.Run("reads use the primary token and writes the write token", func(t *testing.T) {
		srv, calls := newTokenBroker(t, http.StatusForbidden, readToken, writeToken)
		ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: readToken, WriteToken: writeToken, Client: srv.Client()}
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		h.can = grant

		assert.Equal(t, http.StatusOK, serve(h, http.MethodGet, PathPrefix).Code)
		assert.Equal(t, http.StatusOK, serve(h, http.MethodGet, PathPrefix+"/pools/builds/build/credentials").Code)
		assert.Equal(t, http.StatusOK, serve(h, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/drain").Code)
		assert.Equal(t, http.StatusOK, serve(h, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/revoke").Code)
		assert.Equal(t, http.StatusOK, serve(h, http.MethodPut, PathPrefix+"/pools/builds/build/credentials/regcred").Code)
		assert.Equal(t, http.StatusNoContent, serve(h, http.MethodDelete, PathPrefix+"/pools/builds/build/credentials/regcred").Code)
		// Log pages are read with the primary token too; TestStreamRemoteLogs covers that.

		received := calls()
		require.Len(t, received, 6)
		assert.Equal(t, []string{
			"GET " + broker.AdminPathPrefix + "fleet", "GET " + broker.AdminPathPrefix + "credentials",
			"POST " + broker.AdminPathPrefix + "workers/" + workerID + "/drain", "POST " + broker.AdminPathPrefix + "workers/" + workerID + "/revoke",
			"PUT " + broker.AdminPathPrefix + "credentials/regcred", "DELETE " + broker.AdminPathPrefix + "credentials/regcred",
		}, methodPaths(received))
		assert.Equal(t, []string{readToken, readToken, writeToken, writeToken, writeToken, writeToken}, tokensOf(received))
	})

	t.Run("the write token falls back to the primary token", func(t *testing.T) {
		srv, calls := newTokenBroker(t, http.StatusForbidden, readToken)
		// The endpoint comes from the configuration parser, which applies the fallback.
		endpoints, err := ParseBrokers(`[{"namespace":"builds","pool":"build","url":"https://broker.example:8443","token":"` + readToken + `"}]`)
		require.NoError(t, err)
		ep := endpoints[0]
		ep.BaseURL, ep.Client = srv.URL, srv.Client()
		h := NewHandler([]BrokerEndpoint{ep}, "", nil)
		h.can = grant
		assert.Equal(t, http.StatusOK, serve(h, http.MethodPost, PathPrefix+"/pools/builds/build/workers/"+workerID+"/drain").Code)
		assert.Equal(t, http.StatusOK, serve(h, http.MethodGet, PathPrefix+"/pools/builds/build/credentials").Code)
		assert.Equal(t, []string{readToken, readToken}, tokensOf(calls()))
	})

	t.Run("a broker 401 or 403 is a server token problem, not the caller's", func(t *testing.T) {
		for _, tc := range []struct {
			status  int
			message string
		}{
			{http.StatusUnauthorized, "runner broker rejected the admin token configured on this server"},
			{http.StatusForbidden, "the admin token configured on this server is not allowed to do that on the runner broker"},
		} {
			// The broker accepts a token argo-server does not have, so every call is refused.
			srv, _ := newTokenBroker(t, tc.status, "unrelated-token-000000000000000000000")
			ep := BrokerEndpoint{Namespace: "builds", Pool: "build", BaseURL: srv.URL, Mode: ModeManaged, Token: writeToken, WriteToken: writeToken, Client: srv.Client()}
			h := NewHandler([]BrokerEndpoint{ep}, "", nil)
			h.can = grant
			for _, route := range []struct{ method, target string }{
				{http.MethodPost, PathPrefix + "/pools/builds/build/workers/" + workerID + "/drain"},
				{http.MethodGet, PathPrefix + "/pools/builds/build/credentials"},
				{http.MethodPut, PathPrefix + "/pools/builds/build/credentials/regcred"},
			} {
				rec := serve(h, route.method, route.target)
				assert.Equal(t, http.StatusBadGateway, rec.Code, route.method+" "+route.target)
				assert.Equal(t, tc.message, errorMessageOf(t, rec), route.method+" "+route.target)
				assert.NotContains(t, rec.Body.String(), "forbidden", "the broker's reply is not relayed")
			}
		}
	})
}

func methodPaths(calls []tokenCall) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.method+" "+c.path)
	}
	return out
}

// errorMessageOf decodes the {"message": ...} body that writeJSONError produces.
func errorMessageOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload), rec.Body.String())
	return payload.Message
}
