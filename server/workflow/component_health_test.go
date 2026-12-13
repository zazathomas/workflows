package workflow

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	"github.com/argoproj/argo-workflows/v4/persist/sqldb/mocks"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

func statesByComponent(report ComponentHealthReport) map[string]ComponentHealth {
	states := make(map[string]ComponentHealth, len(report.Components))
	for _, component := range report.Components {
		states[component.Component] = component
	}
	return states
}

// TestComponentHealthKeepsStatesIndependent is the core acceptance case: one
// failed, one disabled, one unknown and one healthy component are reported
// side by side, each with its own state and reason.
func TestComponentHealthKeepsStatesIndependent(t *testing.T) {
	c := NewComponentHealthChecker(time.Second, time.Minute)
	c.Register("cache", func(context.Context) Health { return Healthy("cache is current") })
	c.Register("archive", func(context.Context) Health { return Failed("archive database is unavailable") })
	c.Register("optional", func(context.Context) Health { return Disabled("not configured") })
	c.Register("pending", func(context.Context) Health { return Unknown("no answer yet") })

	report := c.Check(logging.TestContext(t.Context()))
	require.Len(t, report.Components, 4)
	got := statesByComponent(report)
	assert.Equal(t, ComponentOK, got["cache"].State)
	assert.Equal(t, ComponentFailed, got["archive"].State)
	assert.Equal(t, ComponentDisabled, got["optional"].State, "a disabled component is not a failure")
	assert.Equal(t, ComponentUnknown, got["pending"].State, "an unanswered check is not a failure")
	assert.Equal(t, "archive database is unavailable", got["archive"].Reason)
}

// TestComponentHealthBoundsSlowAndPanickingProbes covers isolation: a probe
// that outlives its deadline, one that panics and one that returns no state
// cannot hold back the report or the other components.
func TestComponentHealthBoundsSlowAndPanickingProbes(t *testing.T) {
	c := NewComponentHealthChecker(50*time.Millisecond, time.Minute)
	c.Register("slow", func(ctx context.Context) Health {
		<-ctx.Done()
		// A probe that only finished because its deadline expired must not
		// claim health.
		return Healthy("finished after the deadline")
	})
	c.Register("panics", func(context.Context) Health { panic("boom") })
	c.Register("empty", func(context.Context) Health { return Health{} })
	c.Register("healthy", func(context.Context) Health { return Healthy("fine") })

	started := time.Now()
	report := c.Check(logging.TestContext(t.Context()))
	assert.Less(t, time.Since(started), time.Second, "the checker must bound every probe")

	got := statesByComponent(report)
	assert.Equal(t, ComponentFailed, got["slow"].State)
	assert.Equal(t, "health check timed out", got["slow"].Reason)
	assert.Equal(t, ComponentFailed, got["panics"].State)
	assert.Equal(t, "health check panicked", got["panics"].Reason)
	assert.Equal(t, ComponentUnknown, got["empty"].State)
	assert.Equal(t, ComponentOK, got["healthy"].State)
}

// TestComponentHealthSanitizesReasons keeps the endpoint output one-line and
// bounded, so a provider message cannot smuggle control characters or an
// unbounded payload into the report.
func TestComponentHealthSanitizesReasons(t *testing.T) {
	c := NewComponentHealthChecker(time.Second, time.Minute)
	c.Register("noisy", func(context.Context) Health {
		return Failed("first line\nsecond line\x00 " + strings.Repeat("x", 500))
	})
	report := c.Check(logging.TestContext(t.Context()))
	reason := report.Components[0].Reason
	assert.NotContains(t, reason, "\n")
	assert.NotContains(t, reason, "\x00")
	assert.LessOrEqual(t, len(reason), maxHealthReason)
	assert.True(t, strings.HasPrefix(reason, "first line second line"))
}

// TestComponentHealthCachesUntilExpiry bounds how often repeated status
// requests touch the database or a provider.
func TestComponentHealthCachesUntilExpiry(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	c := NewComponentHealthChecker(time.Second, 30*time.Second)
	c.now = func() time.Time { return now }
	c.Register("cache", func(context.Context) Health {
		calls.Add(1)
		return Healthy("fresh")
	})

	first := c.Check(logging.TestContext(t.Context()))
	c.Check(logging.TestContext(t.Context()))
	assert.Equal(t, int32(1), calls.Load(), "a report inside its cache window serves every viewer")
	assert.Equal(t, first.CheckedAt, c.Check(logging.TestContext(t.Context())).CheckedAt)

	now = now.Add(30 * time.Second)
	c.Check(logging.TestContext(t.Context()))
	assert.Equal(t, int32(2), calls.Load(), "an expired report is recomputed")
}

type fakeCacheSync struct{ synced bool }

func (f fakeCacheSync) CacheSyncStatus() store.CacheSyncStatus {
	return store.CacheSyncStatus{Synced: f.synced}
}

type fakeArchive struct {
	sqldb.WorkflowArchive
	enabled bool
	err     error
}

func (f fakeArchive) IsEnabled() bool { return f.enabled }

func (f fakeArchive) HasMoreWorkflows(context.Context, sutils.ListOptions) (bool, error) {
	return false, f.err
}

func TestCacheSyncProbeStates(t *testing.T) {
	probe := CacheSyncProbe(fakeCacheSync{})
	assert.Equal(t, ComponentUnknown, probe(t.Context()).State, "before the first list the cache is unknown, not failed")
	probe = CacheSyncProbe(fakeCacheSync{synced: true})
	assert.Equal(t, ComponentOK, probe(t.Context()).State)
	assert.Equal(t, ComponentDisabled, CacheSyncProbe(nil)(t.Context()).State)
}

func TestArchiveProbeStates(t *testing.T) {
	assert.Equal(t, ComponentDisabled, ArchiveProbe(nil)(t.Context()).State)
	assert.Equal(t, ComponentDisabled, ArchiveProbe(sqldb.NullWorkflowArchive)(t.Context()).State, "an archive the deployment does not configure is disabled")
	assert.Equal(t, ComponentOK, ArchiveProbe(fakeArchive{enabled: true})(t.Context()).State)
	failed := ArchiveProbe(fakeArchive{enabled: true, err: errors.New("dial tcp 10.0.0.1:5432: connection refused")})
	health := failed(t.Context())
	assert.Equal(t, ComponentFailed, health.State)
	assert.NotContains(t, health.Reason, "10.0.0.1", "a probe reason must not carry connection details")
	assert.Equal(t, ComponentFailed, ArchiveProbe(fakeArchive{enabled: true, err: context.DeadlineExceeded})(t.Context()).State)
}

// TestComponentHealthDoesNotBlockLiveWorkflowAccess injects failing and slow
// diagnostics and shows that a live list still answers while they run.
func TestComponentHealthDoesNotBlockLiveWorkflowAccess(t *testing.T) {
	s, ctx, _ := syncedWorkflowServer(t)
	s.wfArchive.(*mocks.WorkflowArchive).On("ListWorkflows", mock.Anything, mock.Anything).Return(v1alpha1.Workflows{}, nil)

	c := NewComponentHealthChecker(time.Second, time.Minute)
	c.Register("archive", func(context.Context) Health { return Failed("archive database is unavailable") })
	c.Register("slow", func(ctx context.Context) Health {
		<-ctx.Done()
		return Healthy("finished after the deadline")
	})
	done := make(chan ComponentHealthReport, 1)
	go func() { done <- c.Check(ctx) }()

	started := time.Now()
	list, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "test"})
	require.NoError(t, err)
	assert.Empty(t, list.Items)
	assert.Less(t, time.Since(started), 500*time.Millisecond, "diagnostics must stay off the live request path")

	report := <-done
	assert.Equal(t, ComponentFailed, statesByComponent(report)["archive"].State)
}

func TestLiveSelectorBypassesUnavailableArchive(t *testing.T) {
	for _, failure := range []error{errors.New("connection refused"), context.DeadlineExceeded} {
		s, ctx, _ := syncedWorkflowServer(t)
		require.NoError(t, s.watchHub.Add(hubTestWorkflow("live", "17")))
		archive := &mocks.WorkflowArchive{}
		archive.On("ListWorkflows", mock.Anything, mock.Anything).Return(v1alpha1.Workflows{}, failure)
		archive.On("HasMoreWorkflows", mock.Anything, mock.Anything).Return(false, failure)
		archive.On("CountWorkflows", mock.Anything, mock.Anything).Return(int64(0), failure)
		s.wfArchive = archive
		for _, opts := range []metav1.ListOptions{{Limit: 20}, {Limit: 1}, {Limit: 20, FieldSelector: "ext.showRemainingItemCount=true"}, {}} {
			req := &workflowpkg.WorkflowListRequest{Namespace: "test", ListOptions: &opts}
			_, err := s.ListWorkflows(ctx, req)
			require.Error(t, err, "combined listing should not hide archive failures")
			opts.LabelSelector = "workflows.argoproj.io/workflow-archiving-status notin (Archived,Persisted)"
			page, err := s.ListWorkflows(ctx, req)
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			require.Equal(t, "live", page.Items[0].Name)
			require.Empty(t, page.Continue)
			if opts.FieldSelector != "" {
				require.NotNil(t, page.RemainingItemCount)
				require.Zero(t, *page.RemainingItemCount)
			}
		}
		s.wfArchive = sqldb.NullWorkflowArchive
		page, err := s.ListWorkflows(ctx, &workflowpkg.WorkflowListRequest{Namespace: "test"})
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
	}
}

// TestComponentHealthEndpointAlwaysReports keeps the diagnostics route a
// report rather than a gate: failed components still answer 200 with their
// states, and the body carries no component-secret detail.
func TestComponentHealthEndpointAlwaysReports(t *testing.T) {
	c := NewComponentHealthChecker(time.Second, time.Minute)
	c.Register("archive", func(context.Context) Health { return Failed("archive database is unavailable") })
	c.Register("cache", func(context.Context) Health { return Healthy("cache is current") })

	recorder := httptest.NewRecorder()
	c.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, ComponentHealthPath, nil))
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"component":"archive"`)
	assert.Contains(t, recorder.Body.String(), `"state":"failed"`)
	assert.Contains(t, recorder.Body.String(), `"state":"ok"`)
	assert.NotContains(t, recorder.Body.String(), "counter")

	recorder = httptest.NewRecorder()
	c.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodPost, ComponentHealthPath, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, recorder.Code)
}
