package runnerfleet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	fakewf "github.com/argoproj/argo-workflows/v4/pkg/client/clientset/versioned/fake"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
	"github.com/argoproj/argo-workflows/v4/server/auth"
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
