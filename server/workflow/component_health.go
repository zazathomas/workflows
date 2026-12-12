package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/sync/singleflight"

	"github.com/argoproj/argo-workflows/v4/persist/sqldb"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/server/workflow/store"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// ComponentState is the outcome of one optional component's health check. The
// four states are distinct on purpose: "disabled" means the deployment does
// not configure the component, "unknown" means no definitive answer was
// obtained, and "failed" means a configured component could not be reached.
// A disabled component is never reported as failed, and an unanswered check
// is never reported as a fault.
type ComponentState string

const (
	// ComponentOK means the component answered within the probe's bound.
	ComponentOK ComponentState = "ok"
	// ComponentDisabled means the deployment does not configure the component.
	ComponentDisabled ComponentState = "disabled"
	// ComponentUnknown means the probe could not decide, such as before the
	// first cache list or when a check was cancelled.
	ComponentUnknown ComponentState = "unknown"
	// ComponentFailed means a configured component did not answer or answered
	// with an unusable result.
	ComponentFailed ComponentState = "failed"
)

// ComponentHealthPath is the protected argo-server route that returns the
// component health report.
const ComponentHealthPath = "/api/v1/extensions/component-health"

// componentStates lists every state, so metrics can clear the states a
// component has left.
var componentStates = []ComponentState{ComponentOK, ComponentDisabled, ComponentUnknown, ComponentFailed}

// componentStateMetric exposes the last computed state as one series per
// component and state. Prometheus scrapes read the cached result and never
// start a probe, so optional diagnostics cannot slow the live API or a scrape.
var componentStateMetric = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "argo_fork_component_health",
	Help: "Last diagnostics state of one optional argo-server component: 1 for the current state, 0 for the others.",
}, []string{"component", "state"})

// ComponentHealth is one component's state and a bounded, non-sensitive
// explanation. Reason never carries workflow data, credentials, database
// connection strings or provider error text.
type ComponentHealth struct {
	Component string         `json:"component"`
	State     ComponentState `json:"state"`
	Reason    string         `json:"reason,omitempty"`
}

// ComponentHealthReport is the answer of the diagnostics endpoint. CheckedAt
// is when the probes last ran; a cached report keeps its original time.
type ComponentHealthReport struct {
	CheckedAt  time.Time         `json:"checkedAt"`
	Components []ComponentHealth `json:"components"`
}

// Health is what one probe reports. A probe returns a state and a short
// reason; the checker bounds the reason and isolates panics and timeouts.
type Health struct {
	State  ComponentState
	Reason string
}

// Healthy reports a configured component that answered.
func Healthy(reason string) Health { return Health{State: ComponentOK, Reason: reason} }

// Disabled reports a component this deployment does not configure.
func Disabled(reason string) Health { return Health{State: ComponentDisabled, Reason: reason} }

// Unknown reports a component whose state could not be decided.
func Unknown(reason string) Health { return Health{State: ComponentUnknown, Reason: reason} }

// Failed reports a configured component that could not be reached.
func Failed(reason string) Health { return Health{State: ComponentFailed, Reason: reason} }

// ComponentProbe checks one component. It must respect the context deadline
// it is given and must never return a reason derived from secret material.
type ComponentProbe func(context.Context) Health

type namedComponentProbe struct {
	component string
	probe     ComponentProbe
}

// ComponentHealthChecker runs the optional component probes with a per-probe
// timeout, caches the result and publishes it through HTTP and Prometheus.
// Probes run only from Check, which the diagnostics endpoint and the periodic
// refresh call: a live workflow list, watch or readiness check never waits on
// one.
type ComponentHealthChecker struct {
	timeout  time.Duration
	cacheTTL time.Duration
	now      func() time.Time

	mu     sync.Mutex
	probes []namedComponentProbe
	cached *ComponentHealthReport
	group  singleflight.Group
}

// NewComponentHealthChecker returns a checker whose probes each get timeout
// and whose combined report serves for cacheTTL. Non-positive values select
// defaults, so a caller cannot accidentally run unbounded probes.
func NewComponentHealthChecker(timeout, cacheTTL time.Duration) *ComponentHealthChecker {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if cacheTTL <= 0 {
		cacheTTL = 15 * time.Second
	}
	return &ComponentHealthChecker{timeout: timeout, cacheTTL: cacheTTL, now: time.Now}
}

// Register adds a component probe. Register must run during startup, before
// the checker serves requests; an empty or duplicate component name is a
// programming error and panics. Until the first check, the component reads as
// unknown.
func (c *ComponentHealthChecker) Register(component string, probe ComponentProbe) {
	if component == "" || strings.TrimSpace(component) != component || len(component) > 64 {
		panic("component health name must be 1 to 64 bytes without surrounding whitespace")
	}
	if probe == nil {
		panic("component health probe must not be nil")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, existing := range c.probes {
		if existing.component == component {
			panic("component health probe registered twice: " + component)
		}
	}
	c.probes = append(c.probes, namedComponentProbe{component: component, probe: probe})
	for _, state := range componentStates {
		value := 0.0
		if state == ComponentUnknown {
			value = 1
		}
		componentStateMetric.WithLabelValues(component, string(state)).Set(value)
	}
}

// Check returns the report, recomputing it when the cache has expired. Probes
// run in parallel under a per-probe timeout and a shared singleflight, so
// concurrent viewers cost one check and a slow component delays only the
// report itself.
func (c *ComponentHealthChecker) Check(ctx context.Context) ComponentHealthReport {
	if report, ok := c.cachedReport(); ok {
		return report
	}
	result, _, _ := c.group.Do("report", func() (any, error) {
		if report, ok := c.cachedReport(); ok {
			return report, nil
		}
		report := c.probeAll(ctx)
		c.mu.Lock()
		c.cached = &report
		c.mu.Unlock()
		publishComponentHealth(report)
		return report, nil
	})
	return result.(ComponentHealthReport)
}

// ServeHTTP answers GET with the report. Every component state is part of a
// successful answer, including failed ones: the endpoint reports health, it
// is not a readiness gate. The route is mounted behind the server's caller
// authentication, and the response carries no workflow or credential data.
func (c *ComponentHealthChecker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	report := c.Check(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(report)
}

// Run refreshes the cached report until ctx ends, so the Prometheus series
// and the endpoint stay current even when no operator polls. It runs outside
// every request and only reads optional components.
func (c *ComponentHealthChecker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	c.Check(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.Check(ctx)
		}
	}
}

func (c *ComponentHealthChecker) cachedReport() (ComponentHealthReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached == nil || c.now().Sub(c.cached.CheckedAt) >= c.cacheTTL {
		return ComponentHealthReport{}, false
	}
	return *c.cached, true
}

func (c *ComponentHealthChecker) probeAll(ctx context.Context) ComponentHealthReport {
	// Detach from a viewer that disconnects: a cached report is useful to the
	// next viewer, and the probe bounds below still cap the work.
	base := context.WithoutCancel(ctx)
	c.mu.Lock()
	probes := append([]namedComponentProbe(nil), c.probes...)
	c.mu.Unlock()
	components := make([]ComponentHealth, len(probes))
	var wg sync.WaitGroup
	for i, p := range probes {
		wg.Go(func() { components[i] = c.runProbe(base, p) })
	}
	wg.Wait()
	return ComponentHealthReport{CheckedAt: c.now().UTC(), Components: components}
}

func (c *ComponentHealthChecker) runProbe(ctx context.Context, p namedComponentProbe) (result ComponentHealth) {
	probeCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			if log := logging.GetLoggerFromContextOrNil(ctx); log != nil {
				log.WithField("component", p.component).Error(ctx, "component health probe panicked")
			}
			result = ComponentHealth{Component: p.component, State: ComponentFailed, Reason: "health check panicked"}
		}
		result.Component = p.component
		result.Reason = boundedHealthReason(result.Reason)
		if !validComponentState(result.State) {
			result.State = ComponentUnknown
			if result.Reason == "" {
				result.Reason = "health check returned no state"
			}
		}
		// A probe that only finished because its deadline ended has not
		// established that the component is healthy.
		if probeCtx.Err() != nil && result.State == ComponentOK {
			result.State = ComponentFailed
			result.Reason = "health check timed out"
		}
	}()
	h := p.probe(probeCtx)
	return ComponentHealth{Component: p.component, State: h.State, Reason: h.Reason}
}

func validComponentState(state ComponentState) bool {
	for _, known := range componentStates {
		if state == known {
			return true
		}
	}
	return false
}

// maxHealthReason bounds the explanation without splitting a rune, and
// control characters are removed so a reason stays on one line.
const maxHealthReason = 200

func boundedHealthReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range reason {
		if unicode.IsControl(r) {
			b.WriteRune(' ')
			continue
		}
		if b.Len()+len(string(r)) > maxHealthReason {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func publishComponentHealth(report ComponentHealthReport) {
	for _, component := range report.Components {
		for _, state := range componentStates {
			value := 0.0
			if component.State == state {
				value = 1
			}
			componentStateMetric.WithLabelValues(component.Component, string(state)).Set(value)
		}
	}
}

// CacheSyncProbe reports the reflected workflow store. Before the reflector's
// first full list the state is unknown, not failed: the component is doing
// what it should at startup.
func CacheSyncProbe(reporter store.CacheSyncReporter) ComponentProbe {
	if reporter == nil {
		return func(context.Context) Health { return Disabled("the workflow store does not report cache sync") }
	}
	return func(context.Context) Health {
		if reporter.CacheSyncStatus().Synced {
			return Healthy("workflow cache reflects the Kubernetes list")
		}
		return Unknown("workflow cache has not completed its initial list")
	}
}

// ArchiveProbe checks the workflow archive database. A deployment without an
// archive reports disabled; an archive whose database does not answer reports
// failed. The probe reads one indexed row rather than counting the archive.
func ArchiveProbe(archive sqldb.WorkflowArchive) ComponentProbe {
	if archive == nil || !archive.IsEnabled() {
		return func(context.Context) Health { return Disabled("workflow archive is not configured") }
	}
	return func(ctx context.Context) Health {
		// HasMoreWorkflows reads at most one row past the requested limit.
		_, err := archive.HasMoreWorkflows(ctx, sutils.ListOptions{Limit: 1})
		switch {
		case err == nil:
			return Healthy("archive database responded")
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return Failed("archive database check timed out")
		default:
			return Failed("archive database is unavailable")
		}
	}
}
