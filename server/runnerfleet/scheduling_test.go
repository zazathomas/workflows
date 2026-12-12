package runnerfleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

func TestNormalizeFleetSnapshotForOlderBrokers(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 30, 0, time.UTC)
	older := broker.FleetSnapshot{
		Namespace:   "builds",
		Pool:        "build",
		Concurrency: 4,
		Health:      broker.PoolHealth{Concurrency: 4},
		ServerTime:  now,
		ActiveJobs:  []broker.ActiveJob{{ID: "job", State: "queued", CreatedAt: now.Add(-45 * time.Second)}},
	}
	normalizeFleetSnapshot(&older)
	assert.Nil(t, older.Scheduling, "an older broker's reply gains no diagnostics it did not send")
	assert.Equal(t, 4, older.Health.EffectiveCapacity, "capacity falls back to the configured concurrency")
	assert.Equal(t, 45.0, older.Health.QueueAgeSeconds)
	assert.Empty(t, older.ActiveJobs[0].SchedulingReason, "no reason is invented for an older broker")

	// A current broker states both values itself, including a zero that means
	// no online worker or an empty queue.
	current := broker.FleetSnapshot{
		Namespace:   "builds",
		Pool:        "build",
		Concurrency: 4,
		Health:      broker.PoolHealth{Concurrency: 4},
		Scheduling:  &broker.SchedulingDiagnostics{},
	}
	normalizeFleetSnapshot(&current)
	assert.Zero(t, current.Health.EffectiveCapacity)
	assert.Zero(t, current.Health.QueueAgeSeconds)
}

func TestFleetPassesSchedulingFieldsAndOlderBrokers(t *testing.T) {
	token := strings.Repeat("a", 40)
	now := time.Date(2026, 4, 1, 12, 0, 30, 0, time.UTC)
	brokerFor := func(pool string, snap broker.FleetSnapshot) BrokerEndpoint {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(snap)
		}))
		t.Cleanup(srv.Close)
		return BrokerEndpoint{Namespace: "builds", Pool: pool, BaseURL: srv.URL, Token: token, Client: srv.Client()}
	}
	current := broker.FleetSnapshot{
		Namespace:   "builds",
		Pool:        "current",
		Concurrency: 4,
		Health: broker.PoolHealth{
			Status: "healthy", ActiveJobs: 1, QueuedJobs: 2, Concurrency: 4,
			EffectiveCapacity: 1, QueueAgeSeconds: 42.5,
		},
		ServerTime: now,
		ActiveJobs: []broker.ActiveJob{{
			ID: "job", State: "queued", CreatedAt: now.Add(-time.Minute),
			SchedulingReason: "pool-full",
		}},
		Scheduling: &broker.SchedulingDiagnostics{
			LockWaitMillis: 12.5, LockAcquisitions: 3, Claims: 7, EmptyClaims: 2,
			ActiveLeases: 1, Reasons: map[string]int{"pool-full": 2},
		},
	}
	// The older broker omits the scheduling object and the new health fields.
	older := broker.FleetSnapshot{
		Namespace:   "builds",
		Pool:        "older",
		Concurrency: 2,
		Health:      broker.PoolHealth{Status: "healthy", Concurrency: 2},
		ServerTime:  now,
		ActiveJobs:  []broker.ActiveJob{{ID: "job", State: "queued", CreatedAt: now.Add(-10 * time.Second)}},
	}

	h := NewHandler([]BrokerEndpoint{brokerFor("current", current), brokerFor("older", older)}, "", nil)
	ctx, _ := newCaller(t, fleetGrant{"get", resourceRunnerPools, "builds"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, PathPrefix, nil).WithContext(ctx))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp FleetResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Pools, 2)

	got := resp.Pools[0]
	assert.Equal(t, 1, got.Health.EffectiveCapacity)
	assert.Equal(t, 42.5, got.Health.QueueAgeSeconds)
	require.NotNil(t, got.Scheduling)
	assert.Equal(t, int64(7), got.Scheduling.Claims)
	assert.Equal(t, 2, got.Scheduling.Reasons["pool-full"])
	assert.Equal(t, "pool-full", got.ActiveJobs[0].SchedulingReason)

	old := resp.Pools[1]
	assert.Nil(t, old.Scheduling, "an older broker leaves the diagnostics out")
	assert.Equal(t, 2, old.Health.EffectiveCapacity)
	assert.Equal(t, 10.0, old.Health.QueueAgeSeconds)
	assert.Equal(t, "job", old.ActiveJobs[0].ID)
	assert.Empty(t, old.ActiveJobs[0].SchedulingReason)
}
