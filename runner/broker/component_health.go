package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"
)

const (
	// brokerHealthProbeTimeout bounds the whole component check, so the admin
	// route answers promptly even when a backend hangs.
	brokerHealthProbeTimeout = 2 * time.Second
	// brokerHealthCacheTTL is how long one report serves repeated viewers, and
	// so how often a check may call the key management provider.
	brokerHealthCacheTTL = 30 * time.Second
)

// ComponentState is the outcome of one broker component's health check.
// "disabled" means the deployment does not configure the component, "unknown"
// means no definitive answer was obtained, and "failed" means a configured
// component did not answer. A disabled or unanswered component is not
// reported as failed.
type ComponentState string

const (
	// ComponentOK means the component answered within the probe's bound.
	ComponentOK ComponentState = "ok"
	// ComponentDisabled means the deployment does not configure the component.
	ComponentDisabled ComponentState = "disabled"
	// ComponentUnknown means the probe could not decide.
	ComponentUnknown ComponentState = "unknown"
	// ComponentFailed means a configured component did not answer.
	ComponentFailed ComponentState = "failed"
)

// ComponentHealth is one broker component's state and a bounded reason. The
// reason never carries credentials, key material, database connection strings
// or provider error text.
type ComponentHealth struct {
	Component string         `json:"component"`
	State     ComponentState `json:"state"`
	Reason    string         `json:"reason,omitempty"`
}

// ComponentHealthReport is returned by GET /v1/admin/health. Scope names the
// pool the report covers, so a pool's diagnostics never disclose another.
type ComponentHealthReport struct {
	Scope      string            `json:"scope"`
	CheckedAt  time.Time         `json:"checkedAt"`
	Components []ComponentHealth `json:"components"`
	Identity   IdentityStatus    `json:"identity"`
}

// ComponentHealth checks this pool's database and credential provider. The
// checks run only when the admin route asks for them (at most once per
// brokerHealthCacheTTL), never on the worker or plugin request path, so a
// failing diagnostic cannot stop claims, results or enrollment. The answer is
// always a successful HTTP response: this route reports health, it is not a
// readiness gate.
func (s *Server) ComponentHealth(ctx context.Context) ComponentHealthReport {
	report := s.probeReport(ctx)
	// Runtime state must reflect key reloads even during the probe cache TTL.
	report.Identity = s.identity.status()
	return report
}

func (s *Server) probeReport(ctx context.Context) ComponentHealthReport {
	if report, ok := s.cachedComponentHealth(); ok {
		return report
	}
	result, _, _ := s.healthGroup.Do("health", func() (any, error) {
		if report, ok := s.cachedComponentHealth(); ok {
			return report, nil
		}
		// Detach from one viewer's cancellation: concurrent viewers share the
		// check, and the bound below still caps it.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), brokerHealthProbeTimeout)
		defer cancel()
		report := s.componentHealthReport(probeCtx)
		s.healthMu.Lock()
		s.healthSnap = &report
		s.healthExpiry = time.Now().Add(brokerHealthCacheTTL)
		s.healthMu.Unlock()
		return report, nil
	})
	return result.(ComponentHealthReport)
}

func (s *Server) cachedComponentHealth() (ComponentHealthReport, bool) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.healthSnap == nil || !time.Now().Before(s.healthExpiry) {
		return ComponentHealthReport{}, false
	}
	return *s.healthSnap, true
}

func (s *Server) componentHealthReport(ctx context.Context) ComponentHealthReport {
	components := make([]ComponentHealth, 2)
	var wg sync.WaitGroup
	wg.Go(func() { components[0] = runBrokerProbe(ctx, "database", s.databaseHealth) })
	wg.Go(func() { components[1] = runBrokerProbe(ctx, "credential-provider", s.credentialProviderHealth) })
	wg.Wait()
	return ComponentHealthReport{Scope: s.scope, CheckedAt: time.Now().UTC(), Components: components}
}

// runBrokerProbe names the result and isolates a panicking probe, so one
// optional check can never take the health route down.
func runBrokerProbe(ctx context.Context, component string, probe func(context.Context) ComponentHealth) (result ComponentHealth) {
	defer func() {
		if r := recover(); r != nil {
			result = ComponentHealth{Component: component, State: ComponentFailed, Reason: "health check panicked"}
		}
		result.Component = component
		switch result.State {
		case ComponentOK, ComponentDisabled, ComponentUnknown, ComponentFailed:
		default:
			result.State = ComponentUnknown
			if result.Reason == "" {
				result.Reason = "health check returned no state"
			}
		}
	}()
	return probe(ctx)
}

// databaseHealth pings the broker database, which every worker and admin
// request also depends on. The reason is a classification, not the driver's
// error text, which can name the server and connection parameters.
func (s *Server) databaseHealth(ctx context.Context) ComponentHealth {
	err := s.db.PingContext(ctx)
	switch {
	case err == nil:
		return ComponentHealth{State: ComponentOK, Reason: "broker database responded"}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return ComponentHealth{State: ComponentFailed, Reason: "database check timed out"}
	default:
		return ComponentHealth{State: ComponentFailed, Reason: "broker database is unavailable"}
	}
}

// credentialProviderHealth reports the credential store without opening any
// stored credential. A broker without a key serves no credentials and reports
// disabled, not failed. A KMS-backed broker wraps and unwraps a fresh random
// data key, which proves reachability and permission without reading or
// returning a stored value.
func (s *Server) credentialProviderHealth(ctx context.Context) ComponentHealth {
	cipher := s.cipher.Load()
	if cipher == nil {
		return ComponentHealth{State: ComponentDisabled, Reason: "runner credentials are not configured on this broker"}
	}
	if cipher.wrapper == nil {
		return ComponentHealth{State: ComponentOK, Reason: "local credential keyring is loaded"}
	}
	dek := make([]byte, credentialKeyBytes)
	if _, err := rand.Read(dek); err != nil {
		return ComponentHealth{State: ComponentUnknown, Reason: "could not prepare a credential provider check"}
	}
	aad := []byte("broker-health:" + s.scope)
	wrapped, keyID, err := cipher.wrapper.Wrap(ctx, dek, aad)
	if err != nil {
		return credentialProbeFailure(ctx, err)
	}
	got, err := cipher.wrapper.Unwrap(ctx, wrapped, keyID, aad)
	if err != nil {
		return credentialProbeFailure(ctx, err)
	}
	if !bytes.Equal(got, dek) {
		return ComponentHealth{State: ComponentFailed, Reason: "credential provider returned a different data key"}
	}
	return ComponentHealth{State: ComponentOK, Reason: "key management provider wrapped and unwrapped a probe key"}
}

// credentialProbeFailure maps a wrapping failure onto a state without copying
// the provider's error, which may name a key, endpoint or credential.
func credentialProbeFailure(ctx context.Context, err error) ComponentHealth {
	if errors.Is(err, context.DeadlineExceeded) {
		return ComponentHealth{State: ComponentFailed, Reason: "credential provider check timed out"}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ComponentHealth{State: ComponentFailed, Reason: "credential provider check timed out"}
	}
	return ComponentHealth{State: ComponentFailed, Reason: "credential provider is unavailable"}
}
