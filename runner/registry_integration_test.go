package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/util/logging"
)

// Run on a disposable DinD daemon with the docker CLI, as for the other
// executor integration tests. All login state lives under the test directory.
func TestIntegrationExecutorPrivateRegistry(t *testing.T) {
	if os.Getenv("RUNNER_DOCKER_INTEGRATION") == "" {
		t.Skip("requires a disposable Docker daemon")
	}
	dir := t.TempDir()
	cli := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "docker", args...)
		cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+dir)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		require.NoError(t, err, "docker %s: %s", args[0], out)
		return strings.TrimSpace(string(out))
	}
	password := api.RandomHex(24)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	path := filepath.Join(dir, "htpasswd")
	require.NoError(t, os.WriteFile(path, []byte("reader:"+string(hash)+"\n"), 0600))
	id := cli("", "create", "-p", "127.0.0.1::5000", "-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=test", "-e", "REGISTRY_AUTH_HTPASSWD_PATH=/htpasswd", "registry:2")
	defer cli("", "rm", "-fv", id)
	cli("", "cp", path, id+":/htpasswd")
	cli("", "start", id)
	host := cli("", "port", id, "5000/tcp")
	cli(password, "login", host, "--username", "reader", "--password-stdin")
	const source = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	cli("", "pull", source)
	ref := host + "/test:latest"
	cli("", "tag", source, ref)
	cli("", "push", ref)
	m, err := NewMobyDocker(t.Context(), os.Getenv("DOCKER_HOST"))
	require.NoError(t, err)
	require.Error(t, m.PullImage(t.Context(), ref))
	helper := fmt.Sprintf("#!/bin/sh\nread -r host\n[ \"$1:$host\" = 'get:%s' ] || exit 1\nprintf '%%s' '{\"Username\":\"reader\",\"Secret\":\"%s\"}'\n", host, password)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docker-credential-fixture"), []byte(helper), 0700))
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	log := logging.NewTestLogger(logging.Info, logging.Text)
	p := Policy{AllowedRegistries: []string{host}, RegistryCredentialHelpers: map[string]string{host: "fixture"}}
	require.ErrorContains(t, m.Preflight(t.Context(), p, log), "workspaceMB=1024")
	p.AllowUnenforcedWorkspaceQuota = true
	require.NoError(t, m.Preflight(t.Context(), p, log))
	require.NoError(t, m.PullImage(t.Context(), ref))
	p.AllowUnenforcedWorkspaceQuota = false
	p.WorkspaceMB = 32
	require.ErrorContains(t, m.Preflight(t.Context(), p, log), "workspaceMB")
	p.AllowUnenforcedWorkspaceQuota = true
	require.NoError(t, m.Preflight(t.Context(), p, log))
}
