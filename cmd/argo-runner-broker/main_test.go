package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

// testRing builds a one-key keyring, the legacy single-key configuration.
func testRing(t *testing.T, b byte) *broker.Keyring {
	t.Helper()
	ring, err := broker.ParseKeyring(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, credentialKeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	return ring
}

func TestMintRequiresTTLBeforeOpeningDatabase(t *testing.T) {
	old := os.Args
	defer func() { os.Args = old }()
	os.Args = []string{"argo-runner-broker", "mint"}
	if err := run(); err == nil || !strings.Contains(err.Error(), "mint TTL") {
		t.Fatalf("expected usage, got %v", err)
	}
}

func TestLoadKeyring(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, credentialKeyBytes))
	other := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, credentialKeyBytes))
	writeKey := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	current := func(t *testing.T, ring *broker.Keyring) string {
		t.Helper()
		if ring == nil {
			return ""
		}
		return ring.CurrentID()
	}
	for name, tc := range map[string]struct {
		file, env string
		current   string
		err       error
	}{
		"unset disables the feature": {current: ""},
		"environment variable":       {env: " " + encoded + "\n", current: "default"},
		"file":                       {file: encoded, current: "default"},
		"file wins over environment": {file: encoded, env: "other", current: "default"},
		"json keyring file":          {file: `{"current":"k8","keys":{"k8":"` + other + `","default":"` + encoded + `"}}`, current: "k8"},
		"lines keyring file":         {file: "# rotation\nk8:" + other + "\nk7:" + encoded + "\n", current: "k8"},
		"malformed environment":      {env: "too-short", err: broker.ErrCredentialKey},
		"empty file":                 {file: "\n", err: broker.ErrCredentialKey},
	} {
		t.Run(name, func(t *testing.T) {
			path := ""
			if tc.file != "" {
				path = writeKey(t, tc.file)
			}
			t.Setenv("BROKER_CREDENTIAL_KEY_FILE", path)
			t.Setenv("BROKER_CREDENTIAL_KEY", tc.env)
			got, err := loadKeyring()
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if tc.err != nil {
				return
			}
			if current(t, got) != tc.current {
				t.Fatalf("current key = %q, want %q", current(t, got), tc.current)
			}
		})
	}
	t.Run("missing file", func(t *testing.T) {
		t.Setenv("BROKER_CREDENTIAL_KEY_FILE", filepath.Join(t.TempDir(), "absent"))
		t.Setenv("BROKER_CREDENTIAL_KEY", encoded)
		if _, err := loadKeyring(); err == nil || errors.Is(err, broker.ErrCredentialKey) {
			t.Fatalf("error = %v, want an unreadable-file error", err)
		}
	})
}

func TestCredentialEntriesMergeFilesAndFlags(t *testing.T) {
	dir := t.TempDir()
	writeEnv := func(t *testing.T, name, content string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	base := writeEnv(t, "base.env", "# vault settings\nexport ANSIBLE_VAULT_PASSWORD=from-file\nSSH_KEY='ssh-rsa AAAA'\nEMPTY=\n")
	overlay := writeEnv(t, "overlay.env", "ANSIBLE_VAULT_PASSWORD=second-file\nNEW_KEY=1\n")

	entries, err := credentialEntries([]string{base, overlay}, []string{"SSH_KEY=from-flag", "EXTRA=with=equals"})
	if err != nil {
		t.Fatal(err)
	}
	want := []api.EnvVar{
		{Name: "ANSIBLE_VAULT_PASSWORD", Value: "second-file"},
		{Name: "SSH_KEY", Value: "from-flag"},
		{Name: "EMPTY", Value: ""},
		{Name: "NEW_KEY", Value: "1"},
		{Name: "EXTRA", Value: "with=equals"},
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %+v, want %+v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Fatalf("entries[%d] = %+v, want %+v", i, entries[i], want[i])
		}
	}

	if _, err := credentialEntries(nil, []string{"TOKEN"}); err == nil || !strings.Contains(err.Error(), "KEY=VALUE") {
		t.Fatalf("error = %v, want KEY=VALUE", err)
	} else if strings.Contains(err.Error(), "TOKEN") {
		t.Fatal("error echoes the malformed entry")
	}
	if _, err := credentialEntries(nil, []string{"1BAD=x"}); err == nil || !strings.Contains(err.Error(), "1BAD") {
		t.Fatalf("error = %v, want it to name the invalid variable", err)
	}
	if _, err := credentialEntries([]string{filepath.Join(dir, "missing.env")}, nil); err == nil {
		t.Fatal("missing env file accepted")
	}
	if _, err := credentialEntries([]string{writeEnv(t, "broken.env", "NO_EQUALS\n")}, nil); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("error = %v, want the parse error with its line", err)
	}
}

func TestParseCredentialPut(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "ansible.env")
	if err := os.WriteFile(envFile, []byte("ANSIBLE_VAULT_PASSWORD=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, sub string, args ...string) (*credentialPut, error) {
		t.Helper()
		positional, flags, err := parseFlags(args, credentialFlags[sub])
		if err != nil {
			return nil, err
		}
		return parseCredentialPut(sub, positional, flags)
	}
	name := "ansible"
	put, err := run(t, "set", "ansible", "--from-env", envFile, "--entry", "EXTRA=1", "--allow-service-account", "build-bot", "--allow-service-account", "deploy-bot", "--allow-template", "deploy")
	if err != nil {
		t.Fatal(err)
	}
	if put.name != name || len(put.req.Entries) != 2 || put.req.Entries[0] != (api.EnvVar{Name: "ANSIBLE_VAULT_PASSWORD", Value: "secret"}) {
		t.Fatalf("put = %+v", put)
	}
	if len(put.req.AllowedServiceAccounts) != 2 || put.req.AllowedServiceAccounts[1] != "deploy-bot" || len(put.req.AllowedTemplates) != 1 || put.req.AllowedTemplates[0] != "deploy" {
		t.Fatalf("allowlists = %+v", put.req)
	}

	// import derives the name from the file and otherwise behaves like set,
	// allowlists included; omitted lists are empty, which lifts a restriction.
	put, err = run(t, "import", envFile)
	if err != nil {
		t.Fatal(err)
	}
	if put.name != "ansible" || len(put.req.Entries) != 1 || put.req.AllowedServiceAccounts != nil || put.req.AllowedTemplates != nil {
		t.Fatalf("put = %+v", put)
	}
	put, err = run(t, "import", envFile, "--name", "custom", "--entry", "EXTRA=1", "--allow-template=release")
	if err != nil || put.name != "custom" || len(put.req.Entries) != 2 || len(put.req.AllowedTemplates) != 1 || put.req.AllowedTemplates[0] != "release" {
		t.Fatalf("put = %+v, err = %v", put, err)
	}

	for name, tc := range map[string]struct {
		sub  string
		args []string
	}{
		"set without a name":     {sub: "set", args: []string{"--entry", "A=1"}},
		"set without entries":    {sub: "set", args: []string{"ansible"}},
		"import without a file":  {sub: "import", args: []string{"--name", "ansible"}},
		"bad name":               {sub: "set", args: []string{"Ansible", "--entry", "A=1"}},
		"name too long":          {sub: "set", args: []string{strings.Repeat("a", 33), "--entry", "A=1"}},
		"derived name invalid":   {sub: "import", args: []string{filepath.Join(dir, "ansible.vault.env")}},
		"import with two --name": {sub: "import", args: []string{envFile, "--name", "a", "--name", "b"}},
		"unknown allow flag":     {sub: "set", args: []string{"ansible", "--entry", "A=1", "--allow-sa", "x"}},
		"allow flag on delete":   {sub: "delete", args: []string{"ansible", "--allow-template", "x"}},
		"allow flag on rekey":    {sub: "rekey", args: []string{"--new-key-file", "k"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := run(t, tc.sub, tc.args...); err == nil {
				t.Fatal("accepted an invalid command")
			}
		})
	}
}

// TestReloaderReload covers the SIGHUP path: the admin tokens file and the
// keyring file are re-read, each keeps its last good content when the new
// one is invalid, and no error carries a token or a key.
func TestReloaderReload(t *testing.T) {
	t.Setenv("BROKER_ADMIN_TOKENS_FILE", "")
	b, err := broker.NewServer(&sql.DB{}, broker.Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4, CredentialKeys: testRing(t, 7)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keyring")
	tokenFile := filepath.Join(dir, "tokens.json")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k7 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, credentialKeyBytes))
	k8 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, credentialKeyBytes))
	write(keyFile, k7)
	write(tokenFile, `[{"token":"`+strings.Repeat("a", 40)+`","scopes":["fleet:read"]}]`)
	admin, err := broker.NewAdminAuthorizer(broker.AdminConfig{TokensFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	r := reloader{broker: b, admin: admin, keyFile: keyFile}
	if err := r.reload(); err != nil {
		t.Fatalf("reload with unchanged files: %v", err)
	}
	// A rotated keyring and a widened token set both take effect.
	write(keyFile, `{"current":"k8","keys":{"k8":"`+k8+`","default":"`+k7+`"}}`)
	write(tokenFile, `[{"token":"`+strings.Repeat("a", 40)+`","scopes":["fleet:read","logs:read"]}]`)
	if err := r.reload(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, broker.AdminPathPrefix+"fleet", nil)
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40))
	if err := admin.Authorize(req, broker.ScopeLogsRead); err != nil {
		t.Fatalf("the reloaded token should read logs: %v", err)
	}
	// An invalid keyring keeps the current keys; an invalid token file keeps
	// the current tokens; neither error echoes a secret.
	for name, tc := range map[string]struct{ path, content, want string }{
		"bad keyring": {keyFile, "k8:short", "credential keys unchanged"},
		"bad tokens":  {tokenFile, `[{"token":"` + strings.Repeat("b", 40) + `","scopes":["root"]}]`, "admin tokens unchanged"},
	} {
		t.Run(name, func(t *testing.T) {
			write(tc.path, tc.content)
			err := r.reload()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
			if strings.Contains(err.Error(), strings.Repeat("b", 40)) {
				t.Fatalf("error echoes a token: %v", err)
			}
			if name == "bad keyring" && strings.Contains(err.Error(), "short") {
				t.Fatalf("error echoes a key: %v", err)
			}
			if err := admin.Authorize(req, broker.ScopeLogsRead); err != nil {
				t.Fatalf("the last good tokens must stay in force: %v", err)
			}
		})
	}
	// Both files broken: one error names both, and both keep their last good state.
	write(keyFile, "")
	write(tokenFile, "not json")
	err = r.reload()
	if err == nil || !strings.Contains(err.Error(), "admin tokens unchanged") || !strings.Contains(err.Error(), "credential keys unchanged") {
		t.Fatalf("error = %v, want both failures", err)
	}
	// A missing keyring file is reported, and a reloader without a key file
	// or admin authorizer has nothing to do.
	write(keyFile, k7)
	if err := (reloader{broker: b}).reload(); err != nil {
		t.Fatalf("nothing to reload: %v", err)
	}
}

func TestParseFlags(t *testing.T) {
	positional, flags, err := parseFlags([]string{"name", "--entry", "A=1", "--entry=B=2", "--from-env", "f.env"}, credentialFlags["set"])
	if err != nil {
		t.Fatal(err)
	}
	if len(positional) != 1 || positional[0] != "name" || len(flags["entry"]) != 2 || flags["entry"][1] != "B=2" || flags["from-env"][0] != "f.env" {
		t.Fatalf("positional = %v, flags = %v", positional, flags)
	}
	if _, flags, err := parseFlags([]string{"--json"}, credentialFlags["list"]); err != nil || flags["json"] == nil {
		t.Fatalf("flags = %v, err = %v", flags, err)
	}
	for _, args := range [][]string{{"--json=true"}, {"--other", "x"}, {"--entry"}, {"name", "--name", "x"}} {
		if _, _, err := parseFlags(args, credentialFlags["list"]); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestCredentialKeygenNeedsNoDatabaseOrKey(t *testing.T) {
	t.Setenv("BROKER_DATABASE_URL", "")
	t.Setenv("BROKER_PLUGIN_TOKEN_FILE", "")
	t.Setenv("BROKER_CREDENTIAL_KEY", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, args := os.Stdout, os.Args
	os.Stdout, os.Args = w, []string{"argo-runner-broker", "credential", "keygen"}
	runErr := run()
	os.Stdout, os.Args = stdout, args
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if runErr != nil {
		t.Fatal(runErr)
	}
	if _, err := broker.DecodeCredentialKey(strings.TrimSpace(string(out))); err != nil {
		t.Fatalf("keygen printed %q: %v", out, err)
	}
	// The printed key is a complete legacy keyring by itself.
	if ring, err := broker.ParseKeyring(strings.TrimSpace(string(out))); err != nil || ring.CurrentID() != "default" {
		t.Fatalf("keygen output is not a usable key: %v", err)
	}
}

// testKMS stands in for a configured BROKER_CREDENTIAL_KMS.
type testKMS struct{}

func (testKMS) KeyID() string { return "test:kms" }

func (testKMS) Wrap(_ context.Context, dek, _ []byte) ([]byte, string, error) {
	return dek, "test:kms", nil
}

func (testKMS) Unwrap(_ context.Context, wrapped []byte, _ string, _ []byte) ([]byte, error) {
	return wrapped, nil
}

// TestRunCredentialNeedsKeyringOrKMS pins the credential CLI's fail-closed
// gate: with neither a keyring nor a KMS every subcommand is refused with a
// hint naming all three settings, while a KMS alone (pure envelope mode) or
// a keyring alone lets the command proceed to its own validation.
func TestRunCredentialNeedsKeyringOrKMS(t *testing.T) {
	b, err := broker.NewServer(&sql.DB{}, broker.Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, args := range [][]string{{"list"}, {"set", "registry", "--entry", "A=1"}, {"delete", "registry"}, {"rekey"}} {
		err := runCredential(ctx, b, args, nil, nil, io.Discard)
		if !errors.Is(err, errNoCredentialKey) {
			t.Fatalf("%v: error = %v, want errNoCredentialKey", args, err)
		}
		for _, setting := range []string{"BROKER_CREDENTIAL_KEY_FILE", "BROKER_CREDENTIAL_KEY", "BROKER_CREDENTIAL_KMS"} {
			if !strings.Contains(err.Error(), setting) {
				t.Fatalf("%v: error %q does not mention %s", args, err, setting)
			}
		}
	}
	// A KMS alone opens the gate: the command goes on to its own validation,
	// which here runs before any database access.
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"set":    {[]string{"set", "registry"}, "set requires --from-env FILE or --entry KEY=VALUE"},
		"delete": {[]string{"delete"}, "delete requires a credential name"},
	} {
		err := runCredential(ctx, b, tc.args, nil, testKMS{}, io.Discard)
		if errors.Is(err, errNoCredentialKey) || !strings.Contains(fmt.Sprint(err), tc.want) {
			t.Fatalf("%s with a KMS only: error = %v, want %q", name, err, tc.want)
		}
		err = runCredential(ctx, b, tc.args, testRing(t, 7), nil, io.Discard)
		if errors.Is(err, errNoCredentialKey) || !strings.Contains(fmt.Sprint(err), tc.want) {
			t.Fatalf("%s with a keyring only: error = %v, want %q", name, err, tc.want)
		}
	}
}
