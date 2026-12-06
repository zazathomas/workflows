package broker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func testCredentialKey(b byte) []byte { return bytes.Repeat([]byte{b}, credentialKeyBytes) }

// testKeyring builds a keyring whose current key is current and which also
// holds every other named byte key, e.g. testKeyring(t, "k2", 2, 1) holds k2
// and k1 with k2 current.
func testKeyring(t *testing.T, current string, ids ...byte) *Keyring {
	t.Helper()
	keys := map[string][]byte{}
	for _, id := range ids {
		keys[fmt.Sprintf("k%d", id)] = testCredentialKey(id)
	}
	ring, err := NewKeyring(current, keys)
	require.NoError(t, err)
	return ring
}

// testDefaultKeyring is the legacy single-key configuration, which seals
// under DefaultKeyID.
func testDefaultKeyring(t *testing.T, b byte) *Keyring {
	t.Helper()
	ring, err := NewKeyring(DefaultKeyID, map[string][]byte{DefaultKeyID: testCredentialKey(b)})
	require.NoError(t, err)
	return ring
}

// serverCipher is the cipher a running broker currently holds.
func serverCipher(t *testing.T, s *Server) *credentialCipher {
	t.Helper()
	c, err := s.credentialCipher()
	require.NoError(t, err)
	return c
}

func testCipher(t *testing.T, ring *Keyring, kms KeyWrapper) *credentialCipher {
	t.Helper()
	c, err := newCredentialCipher("builds/build", ring, kms)
	require.NoError(t, err)
	return c
}

func namedEntries(n int) []api.EnvVar {
	entries := make([]api.EnvVar, n)
	for i := range entries {
		entries[i] = api.EnvVar{Name: fmt.Sprintf("V%03d", i)}
	}
	return entries
}

// fakeWrapper is a KeyWrapper that "wraps" by XOR-ing the data key with a
// fixed pad and recording the calls, so tests can check the envelope logic
// without a key management service.
type fakeWrapper struct {
	id     string
	aad    []byte
	wraps  int
	unwrap func(dek []byte) []byte
	// refuse makes Unwrap fail, as a KMS asked for a key it does not hold.
	refuse error
}

func (f *fakeWrapper) KeyID() string { return f.id }

func (f *fakeWrapper) Wrap(_ context.Context, dek, aad []byte) ([]byte, string, error) {
	f.wraps++
	f.aad = append([]byte(nil), aad...)
	wrapped := make([]byte, len(dek))
	for i, b := range dek {
		wrapped[i] = b ^ 0x5a
	}
	return wrapped, f.id, nil
}

func (f *fakeWrapper) Unwrap(_ context.Context, wrapped []byte, _ string, aad []byte) ([]byte, error) {
	if f.refuse != nil {
		return nil, f.refuse
	}
	dek := make([]byte, len(wrapped))
	for i, b := range wrapped {
		dek[i] = b ^ 0x5a
	}
	if f.unwrap != nil {
		dek = f.unwrap(dek)
	}
	return dek, nil
}

func TestCredentialCipherRoundTrip(t *testing.T) {
	c := testCipher(t, testKeyring(t, "k7", 7), nil)
	cred := CredentialRecord{Name: "registry", Entries: []api.EnvVar{
		{Name: "DOCKER_USER", Value: "deploy"},
		{Name: "DOCKER_PASSWORD", Value: "s3cr3t", Secret: true, Credential: "registry"},
	}}
	row, err := c.seal(context.Background(), cred)
	require.NoError(t, err)
	require.Len(t, row.nonce, 12)
	require.Equal(t, "k7", row.keyID, "rows name the keyring key that sealed them")
	require.Nil(t, row.wrappedDEK, "without a KMS the entries are sealed directly under the keyring key")
	require.NotContains(t, string(row.ciphertext), "s3cr3t")
	entries, err := c.open(context.Background(), "registry", row)
	require.NoError(t, err)
	// Only names and values are stored; the markers are assigned at claim time.
	require.Equal(t, []api.EnvVar{{Name: "DOCKER_USER", Value: "deploy"}, {Name: "DOCKER_PASSWORD", Value: "s3cr3t"}}, entries)
	// Every seal draws a fresh nonce.
	again, err := c.seal(context.Background(), cred)
	require.NoError(t, err)
	require.NotEqual(t, row.nonce, again.nonce)
	require.NotEqual(t, row.ciphertext, again.ciphertext)
	require.Equal(t, "k7", c.currentKeyID())
}

func TestCredentialCipherTamperDetection(t *testing.T) {
	c := testCipher(t, testKeyring(t, "k7", 7, 8), nil)
	row, err := c.seal(context.Background(), CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "v"}}})
	require.NoError(t, err)
	ctx := context.Background()

	// The associated data binds the ciphertext to its name and its scope.
	_, err = c.open(ctx, "other", row)
	require.Error(t, err)
	otherScope, err := newCredentialCipher("builds/other", testKeyring(t, "k7", 7), nil)
	require.NoError(t, err)
	_, err = otherScope.open(ctx, "registry", row)
	require.Error(t, err)
	// A different key cannot open it.
	wrongKey := testCipher(t, testKeyring(t, "k8", 8), nil)
	_, err = wrongKey.open(ctx, "registry", row)
	require.ErrorContains(t, err, `key "k7" is not in the credential keyring`)
	// Nor can a modified ciphertext or nonce.
	tampered := row
	tampered.ciphertext = append([]byte(nil), row.ciphertext...)
	tampered.ciphertext[len(tampered.ciphertext)-1] ^= 1
	_, err = c.open(ctx, "registry", tampered)
	require.Error(t, err)
	tampered = row
	tampered.nonce = row.nonce[:11]
	_, err = c.open(ctx, "registry", tampered)
	require.ErrorContains(t, err, "malformed nonce")

	for _, size := range []int{0, 16, 24, 31, 33} {
		_, err := NewKeyring("k", map[string][]byte{"k": make([]byte, size)})
		require.ErrorIs(t, err, errCredentialKeySize)
	}
	_, err = newCredentialCipher("builds/build", nil, nil)
	require.Error(t, err, "a cipher needs a keyring or a KMS")
}

// TestKeyringOnlineRotation covers S3's local mode: rows name the keyring
// key that sealed them, a broker that reloads its keyring with a new current
// key keeps opening old rows while writing new ones under the new key, and
// only a key dropped from the ring locks its rows out.
func TestKeyringOnlineRotation(t *testing.T) {
	ctx := context.Background()
	old := testCipher(t, testKeyring(t, "k1", 1), nil)
	sealed, err := old.seal(ctx, CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "v1"}}})
	require.NoError(t, err)

	// The broker picks up k2 as current without a restart, keeping k1.
	rotated := testCipher(t, testKeyring(t, "k2", 2, 1), nil)
	entries, err := rotated.open(ctx, "registry", sealed)
	require.NoError(t, err, "a row sealed by the previous key still opens")
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "v1"}}, entries)
	fresh, err := rotated.seal(ctx, CredentialRecord{Name: "fresh", Entries: []api.EnvVar{{Name: "TOKEN", Value: "v2"}}})
	require.NoError(t, err)
	require.Equal(t, "k2", fresh.keyID, "new writes go under the current key")

	// A rekey moves the row under the current key; the stale predicate tells
	// the two apart, and only rows under another key are selected.
	require.Equal(t, `(wrapped_dek IS NOT NULL OR key_id<>$2)`, rotated.staleRows())
	rekeyed := rekeyRow(t, ctx, rotated, "registry", sealed)
	require.Equal(t, "k2", rekeyed.keyID)
	_, err = testCipher(t, testKeyring(t, "k2", 2), nil).open(ctx, "registry", rekeyed)
	require.NoError(t, err)
	_, err = old.open(ctx, "registry", rekeyed)
	require.Error(t, err, "the retired key cannot read the re-encrypted row")

	// Once k1 leaves the ring its rows can no longer be opened.
	_, err = testCipher(t, testKeyring(t, "k2", 2), nil).open(ctx, "registry", sealed)
	require.ErrorContains(t, err, `key "k1" is not in the credential keyring`)

	// ReloadCredentialKeys swaps the running broker's cipher in place.
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4, CredentialKeys: testKeyring(t, "k1", 1)})
	require.NoError(t, err)
	require.Equal(t, "k1", serverCipher(t, s).currentKeyID())
	require.NoError(t, s.ReloadCredentialKeys(testKeyring(t, "k2", 2, 1)))
	require.Equal(t, "k2", serverCipher(t, s).currentKeyID())
	require.ErrorIs(t, s.ReloadCredentialKeys(nil), ErrCredentialKey)
	require.Equal(t, "k2", serverCipher(t, s).currentKeyID(), "a failed reload keeps the current keys")

	// A legacy row: key_id default and no wrapped key, as every row written
	// before keyrings exists.
	legacy := testCipher(t, testDefaultKeyring(t, 7), nil)
	legacyRow, err := legacy.seal(ctx, CredentialRecord{Name: "legacy", Entries: []api.EnvVar{{Name: "TOKEN", Value: "v"}}})
	require.NoError(t, err)
	legacyRow.keyID = ""
	_, err = legacy.open(ctx, "legacy", legacyRow)
	require.NoError(t, err, "a row without a key_id reads as sealed under the default key")
	_, err = testCipher(t, testDefaultKeyring(t, 7), nil).open(ctx, "legacy", legacyRow)
	require.NoError(t, err)
}

// rekeyRow re-seals one row exactly as RekeyCredentials does.
func rekeyRow(t *testing.T, ctx context.Context, c *credentialCipher, name string, row sealedCredential) sealedCredential {
	t.Helper()
	entries, err := c.open(ctx, name, row)
	require.NoError(t, err)
	sealed, err := c.seal(ctx, CredentialRecord{Name: name, Entries: entries})
	require.NoError(t, err)
	return sealed
}

// TestEnvelopeRoundTrip covers S3's envelope mode: entries are sealed under a
// random per-credential data key that the KeyWrapper wraps, the associated
// data binds both layers, and rows sealed before the switch (under a keyring
// key) still open so a rekey can move them.
func TestEnvelopeRoundTrip(t *testing.T) {
	ctx := context.Background()
	wrapper := &fakeWrapper{id: "vault:transit/keys/broker"}
	c := testCipher(t, testKeyring(t, "k1", 1), wrapper)
	require.True(t, c.envelope())
	require.Equal(t, "vault:transit/keys/broker", c.currentKeyID())

	row, err := c.seal(ctx, CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "s3cr3t"}}})
	require.NoError(t, err)
	require.Equal(t, "vault:transit/keys/broker", row.keyID)
	require.NotEmpty(t, row.wrappedDEK)
	require.NotContains(t, string(row.wrappedDEK)+string(row.ciphertext), "s3cr3t")
	require.Equal(t, []byte("builds/build/registry"), wrapper.aad, "the data key is bound to the credential like the entries")
	entries, err := c.open(ctx, "registry", row)
	require.NoError(t, err)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "s3cr3t"}}, entries)
	// Every credential gets its own data key.
	other, err := c.seal(ctx, CredentialRecord{Name: "other", Entries: namedEntries(1)})
	require.NoError(t, err)
	require.NotEqual(t, row.wrappedDEK, other.wrappedDEK)

	// Tampering with the wrapped data key, or presenting it under another
	// name, fails closed.
	tampered := row
	tampered.wrappedDEK = append([]byte(nil), row.wrappedDEK...)
	tampered.wrappedDEK[0] ^= 1
	_, err = c.open(ctx, "registry", tampered)
	require.Error(t, err)
	_, err = c.open(ctx, "renamed", row)
	require.Error(t, err, "the entries are bound to the row's name")

	// A row sealed under a keyring key before the switch still opens, and the
	// rekey predicate selects it along with rows under another KMS key.
	direct := testCipher(t, testKeyring(t, "k1", 1), nil)
	sealed, err := direct.seal(ctx, CredentialRecord{Name: "old", Entries: namedEntries(1)})
	require.NoError(t, err)
	_, err = c.open(ctx, "old", sealed)
	require.NoError(t, err)
	require.Equal(t, `(wrapped_dek IS NULL OR key_id<>$2)`, c.staleRows())
	moved := rekeyRow(t, ctx, c, "old", sealed)
	require.Equal(t, "vault:transit/keys/broker", moved.keyID)
	require.NotEmpty(t, moved.wrappedDEK)

	// Without the KMS, an envelope row is reported, not misread as a direct one.
	_, err = direct.open(ctx, "registry", row)
	require.ErrorContains(t, err, `sealed by KMS key "vault:transit/keys/broker" but no BROKER_CREDENTIAL_KMS is configured`)
	// A wrapper that returns a malformed data key fails at open.
	broken := &fakeWrapper{id: "k9", unwrap: func([]byte) []byte { return []byte("short") }}
	brokenCipher := testCipher(t, nil, broken)
	_, err = brokenCipher.open(ctx, "registry", row)
	require.ErrorContains(t, err, "malformed data key")
}

func TestValidateCredential(t *testing.T) {
	valid := PutCredentialRequest{Entries: []api.EnvVar{{Name: "A", Value: "1"}}}
	large := make([]api.EnvVar, 3)
	for i := range large {
		large[i] = api.EnvVar{Name: fmt.Sprintf("BIG%d", i), Value: strings.Repeat("v", 100<<10)}
	}
	many := make([]string, maxAllowlistEntries+1)
	for _, tc := range []struct {
		name, want string
		req        PutCredentialRequest
	}{
		{"", "not a DNS label", valid},
		{"Registry", "not a DNS label", valid},
		{"-no", "not a DNS label", valid},
		{strings.Repeat("a", 33), "at most 32", valid},
		{"ok", "between 1 and", PutCredentialRequest{}},
		{"ok", "between 1 and", PutCredentialRequest{Entries: namedEntries(api.MaxEnvVars + 1)}},
		{"ok", "invalid environment variable name", PutCredentialRequest{Entries: []api.EnvVar{{Name: "1BAD"}}}},
		{"ok", "defines environment variable \"A\" twice", PutCredentialRequest{Entries: []api.EnvVar{{Name: "A"}, {Name: "A", Value: "x"}}}},
		{"ok", "not secretKeyRef", PutCredentialRequest{Entries: []api.EnvVar{{Name: "A", SecretKeyRef: &api.SecretKeySelector{Name: "s", Key: "k"}}}}},
		{"ok", "exceeds", PutCredentialRequest{Entries: []api.EnvVar{{Name: "A", Value: strings.Repeat("v", api.MaxEnvValueBytes+1)}}}},
		{"ok", "byte limit", PutCredentialRequest{Entries: large}},
		{"ok", "at most 32 allowed service accounts", PutCredentialRequest{Entries: valid.Entries, AllowedServiceAccounts: many}},
		{"ok", "at most 32 allowed templates", PutCredentialRequest{Entries: valid.Entries, AllowedTemplates: many}},
		{"ok", `invalid allowed service account "Bad_SA"`, PutCredentialRequest{Entries: valid.Entries, AllowedServiceAccounts: []string{"build-bot", "Bad_SA"}}},
		{"ok", `invalid allowed template ""`, PutCredentialRequest{Entries: valid.Entries, AllowedTemplates: []string{""}}},
		{"ok", `lists allowed service account "build-bot" twice`, PutCredentialRequest{Entries: valid.Entries, AllowedServiceAccounts: []string{"build-bot", "build-bot"}}},
		{"ok", `lists allowed template "deploy" twice`, func() PutCredentialRequest {
			r := valid
			r.AllowedTemplates = []string{"deploy", "release", "deploy"}
			return r
		}()},
	} {
		err := validateCredential(tc.name, tc.req)
		require.ErrorIs(t, err, ErrInvalidCredential, tc.name)
		require.Contains(t, err.Error(), tc.want)
		require.NotContains(t, err.Error(), "vvvvv", "validation errors never echo values")
	}
	scoped := valid
	scoped.AllowedServiceAccounts, scoped.AllowedTemplates = []string{"build-bot", "system-service-account-builds-deploy"}, []string{"deploy", "release"}
	require.NoError(t, validateCredential("scoped", scoped))
	require.NoError(t, validateCredential("registry", valid))
	require.NoError(t, validateCredential("a", PutCredentialRequest{Entries: namedEntries(api.MaxEnvVars)}))
	// Input markers are ignored rather than rejected: encoding keeps names and values only.
	plain, err := encodeEntries([]api.EnvVar{{Name: "A", Value: "1", Secret: true, Credential: "x"}})
	require.NoError(t, err)
	require.JSONEq(t, `[{"name":"A","value":"1"}]`, string(plain))
}

// TestCredentialAllowed covers S2's submit-time rule: a credential with an
// allowlist admits only a submission whose identity is on it, and the
// rejection names the credential and the restriction, never an identity.
func TestCredentialAllowed(t *testing.T) {
	in := &submission{ServiceAccount: "build-bot", Template: "deploy", Creator: "alice"}
	open := CredentialMetadata{Name: "registry"}
	require.NoError(t, credentialAllowed(open, in))
	require.NoError(t, credentialAllowed(open, &submission{}), "no allowlist means no restriction")

	accounts := CredentialMetadata{Name: "registry", AllowedServiceAccounts: []string{"deploy-bot", "build-bot"}}
	require.NoError(t, credentialAllowed(accounts, in))
	templates := CredentialMetadata{Name: "registry", AllowedTemplates: []string{"deploy"}}
	require.NoError(t, credentialAllowed(templates, in))

	err := credentialAllowed(accounts, &submission{ServiceAccount: "other-bot", Template: "deploy"})
	var invalid validationError
	require.ErrorAs(t, err, &invalid)
	require.Equal(t, `credential "registry" may only be requested by workflows running as one of its allowed service accounts`, err.Error())
	require.NotContains(t, err.Error(), "other-bot", "the workflow's identity is not echoed")
	err = credentialAllowed(accounts, &submission{Template: "deploy"})
	require.Error(t, err, "a submission without a service account matches no allowlist entry")
	err = credentialAllowed(templates, &submission{ServiceAccount: "build-bot", Template: "release"})
	require.Equal(t, `credential "registry" may only be requested by workflows started from one of its allowed templates`, err.Error())
	err = credentialAllowed(templates, &submission{})
	require.Error(t, err)
	// Both restrictions apply.
	both := CredentialMetadata{Name: "registry", AllowedServiceAccounts: []string{"deploy-bot"}, AllowedTemplates: []string{"deploy"}}
	require.Error(t, credentialAllowed(both, in), "the service account is not allowed even though the template is")
	require.Equal(t, http.StatusBadRequest, allowlistStatus(both, in))
}

// allowlistStatus is the status writeError gives an allowlist rejection.
func allowlistStatus(meta CredentialMetadata, in *submission) int {
	rec := httptest.NewRecorder()
	writeError(rec, credentialAllowed(meta, in))
	return rec.Code
}

// TestValidateNamesIdentityBounds checks the bounds validate puts on the
// identity a plugin forwards.
func TestValidateNamesIdentityBounds(t *testing.T) {
	s := testServer(t)
	in := validSubmission()
	in.ServiceAccount, in.Template, in.Creator = "build-bot", "deploy", "alice@example.com"
	require.NoError(t, s.validate(in))
	for _, tc := range []struct {
		field, value, want string
	}{
		{"serviceAccount", strings.Repeat("s", maxIdentityBytes+1), "serviceAccount must be at most 253 bytes without control characters"},
		{"serviceAccount", "bot\n", "serviceAccount must be at most 253 bytes without control characters"},
		{"template", strings.Repeat("t", maxIdentityBytes+1), "template must be at most 253 bytes without control characters"},
		{"creator", "alice\x00", "creator must be at most 253 bytes without control characters"},
	} {
		in := validSubmission()
		switch tc.field {
		case "serviceAccount":
			in.ServiceAccount = tc.value
		case "template":
			in.Template = tc.value
		default:
			in.Creator = tc.value
		}
		err := s.validate(in)
		var ve validationError
		require.ErrorAs(t, err, &ve, tc.field)
		require.Equal(t, tc.want, err.Error())
	}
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

func TestNewServerCredentialKeys(t *testing.T) {
	cfg := Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4}
	for _, tc := range []struct {
		name string
		keys *Keyring
		kms  KeyWrapper
	}{
		{"no keys", nil, nil},
		{"keyring", testKeyring(t, "k7", 7), nil},
		{"kms only", nil, &fakeWrapper{id: "kms"}},
	} {
		s, err := NewServer(&sql.DB{}, Config{Namespace: cfg.Namespace, Pool: cfg.Pool, PluginToken: cfg.PluginToken, Concurrency: cfg.Concurrency, CredentialKeys: tc.keys, CredentialKMS: tc.kms})
		require.NoError(t, err, tc.name)
		c, err := s.credentialCipher()
		if tc.keys == nil && tc.kms == nil {
			require.ErrorIs(t, err, errCredentialsUnavailable, "a broker without keys has no cipher")
		} else {
			require.NoError(t, err, tc.name)
			require.Equal(t, tc.kms != nil, c.envelope())
		}
	}
	_, err := NewServer(&sql.DB{}, Config{Namespace: cfg.Namespace, Pool: cfg.Pool, PluginToken: cfg.PluginToken, Concurrency: cfg.Concurrency, CredentialKeys: &Keyring{current: "k7", keys: map[string][]byte{"k7": testCredentialKey(7)[:31]}}})
	require.ErrorIs(t, err, errCredentialKeySize)
	_, err = NewServer(&sql.DB{}, Config{Namespace: cfg.Namespace, Pool: cfg.Pool, PluginToken: strings.Repeat("p", 31), Concurrency: cfg.Concurrency})
	require.Error(t, err)
}

func TestWriteErrorCredentialMapping(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		body string
	}{
		{ErrInvalidCredential, http.StatusBadRequest, ErrInvalidCredential.Error()},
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
// JSON carries metadata only, including the key the row is sealed under and
// the allowlists.
func TestCredentialMetadataOmitsValues(t *testing.T) {
	raw, err := json.Marshal(CredentialList{Credentials: []CredentialMetadata{{Name: "registry", Keys: []string{"TOKEN"}, Version: 2, KeyID: "k2", AllowedServiceAccounts: []string{"build-bot"}, AllowedTemplates: []string{}, CreatedBy: "alice", UpdatedBy: "bob"}}})
	require.NoError(t, err)
	require.JSONEq(t, `{"credentials":[{"name":"registry","keys":["TOKEN"],"version":2,"keyId":"k2","createdBy":"alice","updatedBy":"bob","createdAt":"0001-01-01T00:00:00Z","updatedAt":"0001-01-01T00:00:00Z","allowedServiceAccounts":["build-bot"],"allowedTemplates":[]}]}`, string(raw))
	raw, err = json.Marshal(api.EnvVar{Name: "TOKEN", Value: "v", Secret: true, Credential: "registry"})
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"TOKEN","value":"v","secret":true,"credential":"registry"}`, string(raw))
	// The PUT body carries the allowlists beside the entries; omitted lists are empty.
	var req PutCredentialRequest
	require.NoError(t, json.Unmarshal([]byte(`{"entries":[{"name":"TOKEN","value":"v"}],"allowedServiceAccounts":["build-bot"],"allowedTemplates":[]}`), &req))
	require.Equal(t, PutCredentialRequest{Entries: []api.EnvVar{{Name: "TOKEN", Value: "v"}}, AllowedServiceAccounts: []string{"build-bot"}, AllowedTemplates: []string{}}, req)
	req = PutCredentialRequest{}
	require.NoError(t, json.Unmarshal([]byte(`{"entries":[]}`), &req))
	require.Empty(t, req.AllowedServiceAccounts)
	require.Empty(t, req.AllowedTemplates)
}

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
		"base64 wrong length":   {in: base64.StdEncoding.EncodeToString(make([]byte, 16)), err: ErrCredentialKey},
		"raw too short":         {in: strings.Repeat("k", credentialKeyBytes-1), err: ErrCredentialKey},
		"raw too long":          {in: strings.Repeat("k", credentialKeyBytes+1), err: ErrCredentialKey},
		"not base64":            {in: "not base64!", err: ErrCredentialKey},
		"empty":                 {in: "  \n", err: ErrCredentialKey},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := DecodeCredentialKey(tc.in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("key = %x, want %x", got, tc.want)
			}
		})
	}
}

// TestParseKeyring covers the three keyring file formats and rejects a
// malformed one without ever naming a key.
func TestParseKeyring(t *testing.T) {
	k1, k2 := testCredentialKey(1), testCredentialKey(2)
	b64 := func(key []byte) string { return base64.StdEncoding.EncodeToString(key) }
	for name, tc := range map[string]struct {
		raw         string
		current     string
		keys        map[string][]byte
		errContains string
	}{
		"legacy single key":    {raw: "\n" + b64(k1) + "\n", current: DefaultKeyID, keys: map[string][]byte{DefaultKeyID: k1}},
		"legacy raw key":       {raw: string(k1), current: DefaultKeyID, keys: map[string][]byte{DefaultKeyID: k1}},
		"json keyring":         {raw: `{"current":"k2","keys":{"k2":"` + b64(k2) + `","k1":"` + b64(k1) + `"}}`, current: "k2", keys: map[string][]byte{"k1": k1, "k2": k2}},
		"lines, first current": {raw: "# keys\nk2:" + b64(k2) + "\n\nk1:" + b64(k1) + "\n", current: "k2", keys: map[string][]byte{"k1": k1, "k2": k2}},
		"json current missing": {raw: `{"current":"k3","keys":{"k1":"` + b64(k1) + `"}}`, errContains: `current key "k3" is not defined`},
		"json not an object":   {raw: `{"current":"k1","keys":[`, errContains: "not a valid JSON object"},
		"json bad key":         {raw: `{"current":"k1","keys":{"k1":"short"}}`, errContains: `credential key "k1": credential key must be 32 bytes`},
		"json bad id":          {raw: `{"current":"bad id","keys":{"bad id":"` + b64(k1) + `"}}`, errContains: "must be 1 to 64"},
		"line without id":      {raw: b64(k1) + "\nk2:" + b64(k2), errContains: "must be id:base64"},
		"line bad key":         {raw: "k2:nope", errContains: `credential key "k2"`},
		"duplicate key":        {raw: "k2:" + b64(k2) + "\nk2:" + b64(k2), errContains: `lists key "k2" twice`},
		"empty":                {raw: " # only a comment\n", errContains: ErrCredentialKey.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			ring, err := ParseKeyring(tc.raw)
			if tc.errContains != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.errContains)
				require.NotContains(t, err.Error(), b64(k1), "errors never echo a key")
				require.NotContains(t, err.Error(), string(k1))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.current, ring.CurrentID())
			require.Equal(t, tc.keys, ring.keys)
		})
	}
	_, err := NewKeyring("k2", nil)
	require.ErrorContains(t, err, "empty")
	_, err = NewKeyring("k2", map[string][]byte{"k1": k1})
	require.ErrorContains(t, err, "is not defined")
}

// TestKeyringAEADsArePerKey checks that the cipher's keys are independent:
// the same keyring ID in two rings with different bytes must not cross-open.
func TestKeyringAEADsArePerKey(t *testing.T) {
	a := testCipher(t, testKeyring(t, "k1", 1), nil)
	other, err := NewKeyring("k1", map[string][]byte{"k1": testCredentialKey(9)})
	require.NoError(t, err)
	b := testCipher(t, other, nil)
	row, err := a.seal(context.Background(), CredentialRecord{Name: "registry", Entries: namedEntries(1)})
	require.NoError(t, err)
	_, err = b.open(context.Background(), "registry", row)
	require.Error(t, err, "the same key ID with different bytes is a different key")
}
