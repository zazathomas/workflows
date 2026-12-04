package broker

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputeWorkerState(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-30 * time.Second)
	stale := now.Add(-2 * time.Minute)

	assert.Equal(t, "revoked", computeWorkerState(WorkerStatus{Active: false, Draining: false, LastHeartbeat: &recent}, now))
	assert.Equal(t, "draining", computeWorkerState(WorkerStatus{Active: true, Draining: true, LastHeartbeat: &recent}, now))
	assert.Equal(t, "online", computeWorkerState(WorkerStatus{Active: true, Draining: false, LastHeartbeat: &recent}, now))
	assert.Equal(t, "offline", computeWorkerState(WorkerStatus{Active: true, Draining: false, LastHeartbeat: &stale}, now))
	assert.Equal(t, "offline", computeWorkerState(WorkerStatus{Active: true, Draining: false}, now))
}

func TestComputePoolHealth(t *testing.T) {
	assert.Equal(t, "healthy", computePoolHealth(PoolHealth{OnlineWorkers: 1}))
	assert.Equal(t, "degraded", computePoolHealth(PoolHealth{DrainingWorkers: 1}))
	assert.Equal(t, "degraded", computePoolHealth(PoolHealth{ActiveJobs: 1}))
	assert.Equal(t, "offline", computePoolHealth(PoolHealth{EnrolledWorkers: 2, RevokedWorkers: 2}))
}

func TestTrimMeta(t *testing.T) {
	assert.Equal(t, "worker-01", trimMeta("  worker-01\n\t "))
	assert.Equal(t, "ab", trimMeta("a\x00\x07b"))
	assert.Len(t, trimMeta(strings.Repeat("x", 200)), 128)
}

func TestAdminDisabledWhenTokenUnset(t *testing.T) {
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		Concurrency: 4,
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestAdminAuthAndValidation(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		AdminToken:  adminToken,
		Concurrency: 4,
	})
	require.NoError(t, err)

	t.Run("rejects missing or wrong bearer token", func(t *testing.T) {
		for _, auth := range []string{"", "Bearer wrong", "Bearer " + strings.Repeat("p", 40)} {
			req := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusForbidden, rec.Code)
		}
	})

	t.Run("rejects wrong methods and invalid worker paths", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, AdminPathPrefix+"fleet", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)

		req = httptest.NewRequest(http.MethodPost, AdminPathPrefix+"workers/bad-id/drain", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)

		req = httptest.NewRequest(http.MethodGet, AdminPathPrefix+"logs", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})
}
