package broker

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func testCredentialKey(b byte) []byte { return bytes.Repeat([]byte{b}, credentialKeyBytes) }

func namedEntries(n int) []api.EnvVar {
	entries := make([]api.EnvVar, n)
	for i := range entries {
		entries[i] = api.EnvVar{Name: fmt.Sprintf("V%03d", i)}
	}
	return entries
}

func TestCredentialCipherRoundTrip(t *testing.T) {
	c, err := newCredentialCipher("builds/build", testCredentialKey(7))
	require.NoError(t, err)
	cred := CredentialRecord{Name: "registry", Entries: []api.EnvVar{
		{Name: "DOCKER_USER", Value: "deploy"},
		{Name: "DOCKER_PASSWORD", Value: "s3cr3t", Secret: true, Credential: "registry"},
	}}
	nonce, ciphertext, err := c.seal(cred)
	require.NoError(t, err)
	require.Len(t, nonce, 12)
	require.NotContains(t, string(ciphertext), "s3cr3t")
	entries, err := c.open("registry", nonce, ciphertext)
	require.NoError(t, err)
	// Only names and values are stored; the markers are assigned at claim time.
	require.Equal(t, []api.EnvVar{{Name: "DOCKER_USER", Value: "deploy"}, {Name: "DOCKER_PASSWORD", Value: "s3cr3t"}}, entries)
	// Every seal draws a fresh nonce.
	again, ciphertextAgain, err := c.seal(cred)
	require.NoError(t, err)
	require.NotEqual(t, nonce, again)
	require.NotEqual(t, ciphertext, ciphertextAgain)
}

func TestCredentialCipherTamperDetection(t *testing.T) {
	key := testCredentialKey(7)
	c, err := newCredentialCipher("builds/build", key)
	require.NoError(t, err)
	nonce, ciphertext, err := c.seal(CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "v"}}})
	require.NoError(t, err)

	// The associated data binds the ciphertext to its name and its scope.
	_, err = c.open("other", nonce, ciphertext)
	require.Error(t, err)
	otherScope, err := newCredentialCipher("builds/other", key)
	require.NoError(t, err)
	_, err = otherScope.open("registry", nonce, ciphertext)
	require.Error(t, err)
	// A different key cannot open it.
	wrongKey, err := newCredentialCipher("builds/build", testCredentialKey(8))
	require.NoError(t, err)
	_, err = wrongKey.open("registry", nonce, ciphertext)
	require.Error(t, err)
	// Nor can a modified ciphertext or nonce.
	tampered := append([]byte(nil), ciphertext...)
	tampered[len(tampered)-1] ^= 1
	_, err = c.open("registry", nonce, tampered)
	require.Error(t, err)
	_, err = c.open("registry", nonce[:11], ciphertext)
	require.Error(t, err)

	for _, size := range []int{0, 16, 24, 31, 33} {
		_, err = newCredentialCipher("builds/build", make([]byte, size))
		require.ErrorIs(t, err, errCredentialKeySize)
	}
}

func TestValidateCredential(t *testing.T) {
	valid := []api.EnvVar{{Name: "A", Value: "1"}}
	large := make([]api.EnvVar, 3)
	for i := range large {
		large[i] = api.EnvVar{Name: fmt.Sprintf("BIG%d", i), Value: strings.Repeat("v", 100<<10)}
	}
	for _, tc := range []struct {
		name, want string
		entries    []api.EnvVar
	}{
		{"", "not a DNS label", valid},
		{"Registry", "not a DNS label", valid},
		{"-no", "not a DNS label", valid},
		{strings.Repeat("a", 33), "at most 32", valid},
		{"ok", "between 1 and", nil},
		{"ok", "between 1 and", namedEntries(api.MaxEnvVars + 1)},
		{"ok", "invalid environment variable name", []api.EnvVar{{Name: "1BAD"}}},
		{"ok", "defines environment variable \"A\" twice", []api.EnvVar{{Name: "A"}, {Name: "A", Value: "x"}}},
		{"ok", "not secretKeyRef", []api.EnvVar{{Name: "A", SecretKeyRef: &api.SecretKeySelector{Name: "s", Key: "k"}}}},
		{"ok", "exceeds", []api.EnvVar{{Name: "A", Value: strings.Repeat("v", api.MaxEnvValueBytes+1)}}},
		{"ok", "byte limit", large},
	} {
		err := validateCredential(tc.name, tc.entries)
		require.ErrorIs(t, err, errInvalidCredential, tc.name)
		require.Contains(t, err.Error(), tc.want)
		require.NotContains(t, err.Error(), "vvvvv", "validation errors never echo values")
	}
	require.NoError(t, validateCredential("registry", valid))
	require.NoError(t, validateCredential("a", namedEntries(api.MaxEnvVars)))
	// Input markers are ignored rather than rejected: encoding keeps names and values only.
	plain, err := encodeEntries([]api.EnvVar{{Name: "A", Value: "1", Secret: true, Credential: "x"}})
	require.NoError(t, err)
	require.JSONEq(t, `[{"name":"A","value":"1"}]`, string(plain))
}

// TestValidateChecksCredentials pins the broker's submission gate: the
// requested credential names follow the shared template rules, and only the
// broker may tag an env var as credential-derived.
func TestValidateChecksCredentials(t *testing.T) {
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4})
	require.NoError(t, err)
	base := submission{Workflow: api.WorkflowRef{UID: "wf", Name: "workflow", Namespace: "builds"}, Node: "workflow.remote", TimeoutSeconds: 60, Task: api.JobTemplate{Image: testImage}}
	require.NoError(t, s.validate(base))
	good := base
	good.Credentials = []string{"registry", "prod-api"}
	require.NoError(t, s.validate(good))
	for _, names := range [][]string{{"Bad_Name"}, {"a", "a"}, {strings.Repeat("a", 33)}, make([]string, api.MaxCredentialsPerJob+1)} {
		bad := base
		bad.Credentials = names
		err := s.validate(bad)
		require.Error(t, err, fmt.Sprintf("%q", names))
		require.Contains(t, err.Error(), "invalid credentials")
	}
	tagged := base
	tagged.Task.Env = []api.EnvVar{{Name: "TOKEN", Value: "v", Credential: "registry"}}
	require.ErrorContains(t, s.validate(tagged), "must not set credential")
	marked := base
	marked.Task.Env = []api.EnvVar{{Name: "TOKEN", Value: "v", Secret: true}}
	require.ErrorContains(t, s.validate(marked), "must not set secret")
}

func TestNewServerCredentialKey(t *testing.T) {
	cfg := Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4}
	for _, key := range [][]byte{nil, {}, testCredentialKey(7)} {
		s, err := NewServer(&sql.DB{}, Config{Namespace: cfg.Namespace, Pool: cfg.Pool, PluginToken: cfg.PluginToken, Concurrency: cfg.Concurrency, CredentialKey: key})
		require.NoError(t, err)
		if len(key) == 0 {
			require.Nil(t, s.cipher, "a broker without a key has no cipher")
			_, err = s.credentialCipher()
			require.ErrorIs(t, err, errCredentialsUnavailable)
		} else {
			require.NotNil(t, s.cipher)
		}
	}
	_, err := NewServer(&sql.DB{}, Config{Namespace: cfg.Namespace, Pool: cfg.Pool, PluginToken: cfg.PluginToken, Concurrency: cfg.Concurrency, CredentialKey: testCredentialKey(7)[:31]})
	require.ErrorIs(t, err, errCredentialKeySize)
}

func TestWriteErrorCredentialMapping(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		body string
	}{
		{errInvalidCredential, http.StatusBadRequest, errInvalidCredential.Error()},
		{errCredentialLimit, http.StatusConflict, errCredentialLimit.Error()},
		{errCredentialsUnavailable, http.StatusServiceUnavailable, errCredentialsUnavailable.Error()},
		{errNotFound, http.StatusServiceUnavailable, "broker temporarily unavailable"},
	} {
		rec := httptest.NewRecorder()
		writeError(rec, tc.err)
		require.Equal(t, tc.code, rec.Code, tc.err)
		require.Contains(t, rec.Body.String(), tc.body)
	}
}

// TestCredentialMetadataOmitsValues pins the wire shape of the admin API: the
// JSON carries metadata only.
func TestCredentialMetadataOmitsValues(t *testing.T) {
	raw, err := json.Marshal(CredentialList{Credentials: []CredentialMetadata{{Name: "registry", Keys: []string{"TOKEN"}, Version: 2, CreatedBy: "alice", UpdatedBy: "bob"}}})
	require.NoError(t, err)
	require.JSONEq(t, `{"credentials":[{"name":"registry","keys":["TOKEN"],"version":2,"createdBy":"alice","updatedBy":"bob","createdAt":"0001-01-01T00:00:00Z","updatedAt":"0001-01-01T00:00:00Z"}]}`, string(raw))
	raw, err = json.Marshal(api.EnvVar{Name: "TOKEN", Value: "v", Secret: true, Credential: "registry"})
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"TOKEN","value":"v","secret":true,"credential":"registry"}`, string(raw))
}
