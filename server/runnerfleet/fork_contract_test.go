package runnerfleet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	forkcontracts "github.com/argoproj/argo-workflows/v4/hack/fork-contracts"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// TestForkContractRunnerFleet pins the Runner Fleet proxy: the fleet and log
// routes, their method handling, the snapshot wire shape and permissions, and
// the broker token that never reaches a response.
func TestForkContractRunnerFleet(t *testing.T) {
	doc, err := forkcontracts.Load("runner-fleet")
	require.NoError(t, err)

	fixed := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	heartbeat := fixed.Add(30 * time.Second)
	workerID := "r-11111111111111111111111111111111"
	snapshot := broker.FleetSnapshot{
		Namespace:   "builds",
		Pool:        "build",
		Concurrency: 4,
		Health: broker.PoolHealth{
			Status:          "healthy",
			EnrolledWorkers: 2,
			OnlineWorkers:   1,
			RevokedWorkers:  1,
			Concurrency:     4,
		},
		Workers: []broker.WorkerStatus{
			{
				ID: workerID, Hostname: "linux-gpu-1", Labels: []string{"gpu", "linux"},
				State: "online", Active: true, EnrolledAt: fixed, LastHeartbeat: &heartbeat,
			},
			{ID: "r-22222222222222222222222222222222", State: "revoked", EnrolledAt: fixed},
		},
		ActiveJobs: []broker.ActiveJob{{
			ID: "job-1", WorkflowUID: "uid-1", WorkflowName: "run", Namespace: "builds", NodeName: "run.step",
			Attempt: 1, WorkerID: workerID, CreatedAt: fixed.Add(-time.Minute),
			Deadline: fixed.Add(30 * time.Minute), LeaseUntil: ptrTime(fixed.Add(time.Minute)), State: "running",
		}},
		ServerTime: heartbeat,
	}

	for _, tc := range doc.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			brokerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, http.MethodGet, r.Method)
				require.Equal(t, "/v1/admin/fleet", r.URL.Path)
				require.Equal(t, "Bearer runner-admin-token-value", r.Header.Get("Authorization"))
				if tc.Setup == "offline" {
					http.Error(w, "boom", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				require.NoError(t, json.NewEncoder(w).Encode(snapshot))
			}))
			t.Cleanup(brokerServer.Close)

			handler := NewHandler([]BrokerEndpoint{{
				Namespace:  "builds",
				Pool:       "build",
				BaseURL:    brokerServer.URL,
				Mode:       ModeManaged,
				Token:      "runner-admin-token-value",
				WriteToken: "runner-admin-write-value",
				Client:     brokerServer.Client(),
			}}, "", nil)
			handler.can = func(context.Context, string, string, string) (bool, error) {
				return tc.Setup != "forbidden", nil
			}

			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), tc.Method, tc.Target, nil))

			observation := forkcontracts.Observation{Status: recorder.Code, Header: recorder.Header(), Body: recorder.Body.Bytes()}
			require.NoError(t, tc.Check(observation))
			require.NoError(t, forkcontracts.CheckExcluded(observation.Body, doc.ExcludedSensitive))
		})
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
