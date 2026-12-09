package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

const quotaError = "Docker cannot enforce workspaceMB; use a quota-capable driver or explicitly set allowUnenforcedWorkspaceQuota"

func (p Policy) strictQuota() bool { return !p.AllowUnenforcedWorkspaceQuota }

func (m *mobyDocker) Preflight(ctx context.Context, p Policy, log logging.Logger) error {
	if p.strictQuota() {
		name := "argo-runner-quota-probe-" + api.RandomHex(16)
		ok, err := m.CreateVolume(ctx, name, p.workspaceMB())
		if err != nil {
			return fmt.Errorf("probing workspace quota: %w", err)
		}
		if err = m.RemoveVolume(ctx, name); err != nil {
			return fmt.Errorf("removing quota probe: %w", err)
		}
		if !ok {
			return fmt.Errorf("workspaceMB=%d: %s", p.workspaceMB(), quotaError)
		}
	}
	m.helpers = p.RegistryCredentialHelpers
	for _, host := range p.AllowedRegistries {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		a, err := m.registryAuth(probe, host)
		if err == nil {
			_, err = m.cli.RegistryLogin(probe, client.RegistryLoginOptions{ServerAddress: a.ServerAddress, Username: a.Username, Password: a.Password, IdentityToken: a.IdentityToken})
		}
		cancel()
		if err != nil {
			log.WithField("registry", host).Warn(ctx, "could not verify registry access; check reachability, trust and the configured credential helper")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// Read fresh credentials for this registry only. Helper output and stderr must
// never reach the job result or logs, even when the helper fails.
func (m *mobyDocker) registryAuth(ctx context.Context, host string) (registry.AuthConfig, error) {
	a := registry.AuthConfig{ServerAddress: host}
	helper := m.helpers[host]
	if host == "docker.io" {
		a.ServerAddress = "https://index.docker.io/v1/"
		if helper == "" {
			helper = m.helpers["index.docker.io"]
		}
	}
	if helper == "" {
		return a, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// The suffix comes only from the operator-owned policy, never a job.
	if !credentialNamePattern.MatchString(helper) {
		return a, errors.New("invalid Docker credential helper suffix")
	}
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, "docker-credential-"+helper, "get")
	cmd.Stdin = strings.NewReader(a.ServerAddress + "\n")
	raw, err := cmd.Output()
	var out struct{ Username, Secret string }
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Username == "" || out.Secret == "" {
		return a, fmt.Errorf("credential helper for %s returned no usable credential", host)
	}
	if out.Username == "<token>" {
		a.IdentityToken = out.Secret
	} else {
		a.Username, a.Password = out.Username, out.Secret
	}
	return a, nil
}
