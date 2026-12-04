package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func TestDecodeCredentialKey(t *testing.T) {
	// Bytes at and above 128 keep the raw key from also being valid base64.
	raw := make([]byte, credentialKeyBytes)
	for i := range raw {
		raw[i] = byte(100 + i)
	}
	encoded := base64.StdEncoding.EncodeToString(raw)
	for name, tc := range map[string]struct {
		in   string
		want []byte
		err  error
	}{
		"base64":                {in: encoded, want: raw},
		"raw":                   {in: string(raw), want: raw},
		"whitespace is trimmed": {in: "\n\t" + encoded + " \r\n", want: raw},
		"base64 wrong length":   {in: base64.StdEncoding.EncodeToString(make([]byte, 16)), err: errCredentialKey},
		"raw too short":         {in: strings.Repeat("k", credentialKeyBytes-1), err: errCredentialKey},
		"raw too long":          {in: strings.Repeat("k", credentialKeyBytes+1), err: errCredentialKey},
		"not base64":            {in: "not base64!", err: errCredentialKey},
		"empty":                 {in: "  \n", err: errCredentialKey},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeCredentialKey(tc.in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("key = %x, want %x", got, tc.want)
			}
		})
	}
}

func TestLoadCredentialKey(t *testing.T) {
	key := bytes.Repeat([]byte{7}, credentialKeyBytes)
	encoded := base64.StdEncoding.EncodeToString(key)
	writeKey := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, tc := range map[string]struct {
		file, env string
		want      []byte
		err       error
	}{
		"unset disables the feature": {want: nil},
		"environment variable":       {env: " " + encoded + "\n", want: key},
		"file":                       {file: encoded, want: key},
		"file wins over environment": {file: encoded, env: "other", want: key},
		"malformed environment":      {env: "too-short", err: errCredentialKey},
		"empty file":                 {file: "\n", err: errCredentialKey},
	} {
		t.Run(name, func(t *testing.T) {
			path := ""
			if tc.file != "" {
				path = writeKey(t, tc.file)
			}
			t.Setenv("BROKER_CREDENTIAL_KEY_FILE", path)
			t.Setenv("BROKER_CREDENTIAL_KEY", tc.env)
			got, err := loadCredentialKey()
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("key = %x, want %x", got, tc.want)
			}
		})
	}
	t.Run("missing file", func(t *testing.T) {
		t.Setenv("BROKER_CREDENTIAL_KEY_FILE", filepath.Join(t.TempDir(), "absent"))
		t.Setenv("BROKER_CREDENTIAL_KEY", encoded)
		if _, err := loadCredentialKey(); err == nil || errors.Is(err, errCredentialKey) {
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
	put, err := run(t, "set", "ansible", "--from-env", envFile, "--entry", "EXTRA=1")
	if err != nil {
		t.Fatal(err)
	}
	if put.name != name || len(put.entries) != 2 || put.entries[0] != (api.EnvVar{Name: "ANSIBLE_VAULT_PASSWORD", Value: "secret"}) {
		t.Fatalf("put = %+v", put)
	}

	// import derives the name from the file and otherwise behaves like set.
	put, err = run(t, "import", envFile)
	if err != nil {
		t.Fatal(err)
	}
	if put.name != "ansible" || len(put.entries) != 1 {
		t.Fatalf("put = %+v", put)
	}
	put, err = run(t, "import", envFile, "--name", "custom", "--entry", "EXTRA=1")
	if err != nil || put.name != "custom" || len(put.entries) != 2 {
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
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := run(t, tc.sub, tc.args...); err == nil {
				t.Fatal("accepted an invalid command")
			}
		})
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
	key, err := decodeCredentialKey(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("keygen printed %q: %v", out, err)
	}
	if len(key) != credentialKeyBytes {
		t.Fatalf("key has %d bytes", len(key))
	}
}
