package broker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// identityRecord is one authoritative workflow/task record the test issuer
// holds. The issuer answers from these values only, never from the client's
// identity claims, so a test that spoofs an identity cannot talk it into
// signing the spoof.
type identityRecord struct {
	Namespace      string
	Name           string
	Pool           string
	Node           string
	Operation      string
	ServiceAccount string
	Template       string
	Creator        string
	Retry          int
	// Digest is the approved SHA-256 of the exact broker submission body.
	// The issuer compares it before signing, so a changed image, command,
	// argument, credential name or input is refused even under a real
	// workflow UID and node.
	Digest string
}

// testIdentityIssuer is an independent HTTPS issuer for tests. It validates
// the requested workflow and node against records it holds, derives the
// authoritative identity from those records, and signs the claim set with its
// own Ed25519 key. Tests may mutate claims, change the key or nonce, or make
// it fail, to exercise every rejection path.
type testIdentityIssuer struct {
	t        *testing.T
	key      ed25519.PrivateKey
	kid      string
	records  map[string]identityRecord
	audience string
	duration time.Duration

	// mutate changes claims after they are derived from the records and
	// before they are signed.
	mutate func(*identityClaims)
	// forgeAssertion changes the compact JWS after signing.
	forgeAssertion func(string) string
	// jsonSerialize emits the JSON serialization instead of compact JWS.
	jsonSerialize bool
	nonce         func() string
	now           func() time.Time
	status        int
	delay         time.Duration

	mu       sync.Mutex
	issuer   string
	requests []identityRequest
	bodies   [][]byte
	issued   int
	auth     string
}

func newTestIdentityIssuer(t *testing.T, kid string, key ed25519.PrivateKey, records map[string]identityRecord) *testIdentityIssuer {
	t.Helper()
	return &testIdentityIssuer{
		t:        t,
		key:      key,
		kid:      kid,
		records:  records,
		audience: "runner-broker",
		duration: time.Minute,
		nonce:    func() string { return api.RandomHex(16) },
		now:      time.Now,
	}
}

func (i *testIdentityIssuer) start() *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(i.handle))
	i.mu.Lock()
	i.issuer = srv.URL
	i.mu.Unlock()
	return srv
}

func (i *testIdentityIssuer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxRequest+1))
	if err != nil || len(raw) > maxRequest {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	var req identityRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	i.mu.Lock()
	i.requests = append(i.requests, req)
	i.bodies = append(i.bodies, append([]byte(nil), raw...))
	i.auth = r.Header.Get("Authorization")
	i.mu.Unlock()
	if i.delay > 0 {
		time.Sleep(i.delay)
	}
	if i.status != 0 && i.status != http.StatusOK {
		http.Error(w, "issuer failure", i.status)
		return
	}
	record, ok := i.records[req.Workflow.UID]
	if !ok || req.Namespace != record.Namespace || req.Workflow.Namespace != record.Namespace ||
		req.Workflow.Name != record.Name || req.Pool != record.Pool || req.Node != record.Node ||
		req.Retry != record.Retry || req.Operation != record.Operation || req.Digest != record.Digest {
		// The issuer denies the workflow, task or submission body it did not
		// approve. It signs nothing, so a client cannot obtain an assertion
		// for a forged request or a modified task.
		http.Error(w, "not authorized", http.StatusForbidden)
		return
	}
	at := i.now()
	claims := identityClaims{
		Issuer:         i.issuer,
		Audience:       i.audience,
		IssuedAt:       at.Unix(),
		ExpiresAt:      at.Add(i.duration).Unix(),
		Nonce:          i.nonce(),
		Challenge:      req.Challenge,
		Namespace:      record.Namespace,
		Pool:           record.Pool,
		Workflow:       api.WorkflowRef{UID: req.Workflow.UID, Name: record.Name, Namespace: record.Namespace},
		Node:           record.Node,
		Retry:          record.Retry,
		Operation:      record.Operation,
		Digest:         record.Digest,
		ServiceAccount: record.ServiceAccount,
		Template:       record.Template,
		Creator:        record.Creator,
	}
	if i.mutate != nil {
		i.mutate(&claims)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		http.Error(w, "issuer failure", http.StatusInternalServerError)
		return
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: i.key}, (&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), i.kid))
	if err != nil {
		http.Error(w, "issuer failure", http.StatusInternalServerError)
		return
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		http.Error(w, "issuer failure", http.StatusInternalServerError)
		return
	}
	assertion, err := signed.CompactSerialize()
	if err != nil {
		http.Error(w, "issuer failure", http.StatusInternalServerError)
		return
	}
	if i.jsonSerialize {
		assertion = signed.FullSerialize()
	}
	if i.forgeAssertion != nil {
		assertion = i.forgeAssertion(assertion)
	}
	i.mu.Lock()
	i.issued++
	i.mu.Unlock()
	reply(w, http.StatusOK, map[string]string{"assertion": assertion})
}

func (i *testIdentityIssuer) snapshot() ([]identityRequest, [][]byte) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]identityRequest(nil), i.requests...), append([][]byte(nil), i.bodies...)
}

func (i *testIdentityIssuer) issuedAssertions() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.issued
}

func (i *testIdentityIssuer) authorization() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.auth
}

// testIdentityKeys builds a pinned key set from one or more `kid:key` pairs.
func testIdentityKeys(t *testing.T, pairs ...any) *IdentityKeys {
	t.Helper()
	var lines []string
	for index := 0; index < len(pairs); index += 2 {
		kid, ok := pairs[index].(string)
		require.True(t, ok, "key IDs and keys must alternate")
		key, ok := pairs[index+1].(ed25519.PrivateKey)
		require.True(t, ok, "key IDs and keys must alternate")
		lines = append(lines, kid+":"+base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
	}
	keys, err := ParseIdentityKeys(strings.Join(lines, "\n"))
	require.NoError(t, err)
	return keys
}

func testIdentityCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

func testIdentityVerifier(t *testing.T, srv *httptest.Server, keys *IdentityKeys, timeout time.Duration) *IdentityVerifier {
	t.Helper()
	v, err := NewIdentityVerifier(IdentityConfig{
		Issuer:    srv.URL,
		Audience:  "runner-broker",
		Keys:      keys,
		Timeout:   timeout,
		TrustedCA: testIdentityCA(t, srv),
	})
	require.NoError(t, err)
	return v
}

func testIdentitySubmission() identitySubmission {
	return identitySubmission{
		Namespace:      "builds",
		Pool:           "build",
		Workflow:       api.WorkflowRef{UID: "wf-uid", Name: "workflow", Namespace: "builds"},
		Node:           "workflow.remote",
		Retry:          0,
		Operation:      "operation-1",
		Digest:         api.BodyHash([]byte("submission")),
		ServiceAccount: "build-bot",
		Template:       "deploy",
		Creator:        "alice",
	}
}

func testIdentityRecords(node string) map[string]identityRecord {
	return map[string]identityRecord{
		"wf-uid": {
			Namespace: "builds", Name: "workflow", Pool: "build", Node: node,
			Operation: "operation-1", ServiceAccount: "build-bot", Template: "deploy", Creator: "alice",
			Digest: api.BodyHash([]byte("submission")),
		},
	}
}

func TestParseIdentityKeys(t *testing.T) {
	_, first, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, second, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	k1 := base64.StdEncoding.EncodeToString(first.Public().(ed25519.PublicKey))
	k2 := base64.StdEncoding.EncodeToString(second.Public().(ed25519.PublicKey))

	keys, err := ParseIdentityKeys("# rotation\n  k2:" + k2 + "\n\nk1:" + k1 + "\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"k1", "k2"}, keys.IDs())
	got, ok := keys.PublicKey("k1")
	require.True(t, ok)
	assert.True(t, first.Public().(ed25519.PublicKey).Equal(got))
	_, ok = keys.PublicKey("missing")
	assert.False(t, ok)

	for name, text := range map[string]string{
		"empty":         "\n# nothing\n",
		"no separator":  k1,
		"bad key id":    "bad id:" + k1,
		"bad base64":    "k1:not-base64",
		"short key":     "k1:" + base64.StdEncoding.EncodeToString([]byte("short")),
		"duplicate":     "k1:" + k1 + "\nk1:" + k2,
		"too many keys": strings.Repeat("k:"+k1+"\n", maxIdentityKeys+1),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseIdentityKeys(text)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), k1)
		})
	}
}

func TestIdentityVerifierAcceptsPinnedAssertion(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
	srv := issuer.start()
	defer srv.Close()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), 0)
	sub := testIdentitySubmission()

	grant, err := v.verify(t.Context(), sub)
	require.NoError(t, err)
	assert.NotEmpty(t, grant.nonce)
	assert.True(t, grant.expires.After(time.Now()))

	requests, bodies := issuer.snapshot()
	require.Len(t, requests, 1)
	request := requests[0]
	assert.Len(t, request.Challenge, 64)
	assert.Equal(t, sub.Workflow, request.Workflow)
	assert.Equal(t, sub.Digest, request.Digest)
	assert.Equal(t, sub.ServiceAccount, request.ServiceAccount)
	assert.Equal(t, sub.Template, request.Template)
	assert.Equal(t, sub.Creator, request.Creator)
	// The exchange carries metadata and a digest only: no submission body,
	// environment values or credentials.
	var forwarded map[string]any
	require.NoError(t, json.Unmarshal(bodies[0], &forwarded))
	assert.Len(t, forwarded, 11)
	assert.NotContains(t, string(bodies[0]), "inline-payload")

	// Fresh challenges differ, so two assertions never share a replayable
	// request binding.
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)
	requests, _ = issuer.snapshot()
	require.Len(t, requests, 2)
	assert.NotEqual(t, requests[0].Challenge, requests[1].Challenge)
}

func TestIdentityVerifierRejectsInvalidAssertions(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, otherKey, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	sub := testIdentitySubmission()
	for name, tc := range map[string]func(*testIdentityIssuer){
		"wrong issuer":       func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Issuer = "https://other.example" } },
		"wrong audience":     func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Audience = "someone-else" } },
		"wrong pool":         func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Pool = "gpu" } },
		"wrong namespace":    func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Namespace = "other" } },
		"wrong workflow uid": func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Workflow.UID = "other" } },
		"wrong workflow name": func(i *testIdentityIssuer) {
			i.mutate = func(c *identityClaims) { c.Workflow.Name = "other" }
		},
		"wrong node":      func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Node = "workflow.other" } },
		"wrong retry":     func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Retry = 1 } },
		"wrong operation": func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Operation = "other" } },
		"wrong digest":    func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Digest = strings.Repeat("0", 64) } },
		"wrong service account": func(i *testIdentityIssuer) {
			i.mutate = func(c *identityClaims) { c.ServiceAccount = "attacker" }
		},
		"wrong template": func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Template = "other" } },
		"wrong creator":  func(i *testIdentityIssuer) { i.mutate = func(c *identityClaims) { c.Creator = "mallory" } },
		"wrong challenge": func(i *testIdentityIssuer) {
			i.mutate = func(c *identityClaims) { c.Challenge = strings.Repeat("a", 64) }
		},
		"expired": func(i *testIdentityIssuer) {
			i.mutate = func(c *identityClaims) {
				c.IssuedAt = time.Now().Add(-time.Hour).Unix()
				c.ExpiresAt = time.Now().Add(-time.Minute).Unix()
			}
		},
		"lifetime too long": func(i *testIdentityIssuer) { i.duration = maxIdentityLifetime + time.Minute },
		"issued in the future": func(i *testIdentityIssuer) {
			i.mutate = func(c *identityClaims) {
				at := time.Now().Add(identityClockSkew + time.Minute)
				c.IssuedAt, c.ExpiresAt = at.Unix(), at.Add(time.Minute).Unix()
			}
		},
		"bad nonce":       func(i *testIdentityIssuer) { i.nonce = func() string { return "short" } },
		"unknown key id":  func(i *testIdentityIssuer) { i.kid = "removed" },
		"unpinned signer": func(i *testIdentityIssuer) { i.key = otherKey },
		"tampered assertion": func(i *testIdentityIssuer) {
			i.forgeAssertion = func(assertion string) string { return assertion + "x" }
		},
		"not a jws":          func(i *testIdentityIssuer) { i.forgeAssertion = func(string) string { return "not-a-jws" } },
		"json serialization": func(i *testIdentityIssuer) { i.jsonSerialize = true },
		"unapproved digest": func(i *testIdentityIssuer) {
			record := i.records["wf-uid"]
			record.Digest = strings.Repeat("0", 64)
			i.records["wf-uid"] = record
		},
		"issuer refusal":    func(i *testIdentityIssuer) { i.status = http.StatusForbidden },
		"missing workflow":  func(i *testIdentityIssuer) { i.records = map[string]identityRecord{} },
		"wrong record node": func(i *testIdentityIssuer) { i.records = testIdentityRecords("workflow.other") },
	} {
		t.Run(name, func(t *testing.T) {
			issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
			tc(issuer)
			srv := issuer.start()
			defer srv.Close()
			keys := testIdentityKeys(t, "k1", key)
			v := testIdentityVerifier(t, srv, keys, 0)
			_, err := v.verify(t.Context(), sub)
			assert.ErrorIs(t, err, errIdentityRejected)
		})
	}
}

func TestIdentityVerifierKeyRotation(t *testing.T) {
	_, first, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_, second, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", first, testIdentityRecords("workflow.remote"))
	srv := issuer.start()
	defer srv.Close()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", first), 0)
	sub := testIdentitySubmission()
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)

	// Add the new key beside the old one, then let the issuer switch.
	require.NoError(t, v.ReloadKeys(testIdentityKeys(t, "k1", first, "k2", second)))
	issuer.kid, issuer.key = "k2", second
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)

	// Removing the old key rejects anything still signed with it.
	require.NoError(t, v.ReloadKeys(testIdentityKeys(t, "k2", second)))
	issuer.kid, issuer.key = "k1", first
	_, err = v.verify(t.Context(), sub)
	assert.ErrorIs(t, err, errIdentityRejected)

	// A malformed reload keeps the current keys in force.
	require.Error(t, v.ReloadKeys(nil))
	issuer.kid, issuer.key = "k2", second
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)
}

func TestIdentityVerifierExpiryIsStrict(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	fixed := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		issuedAt, expiresAt time.Duration
		want                error
	}{
		"valid":           {issuedAt: 0, expiresAt: time.Minute},
		"exact expiry":    {issuedAt: -time.Minute, expiresAt: 0, want: errIdentityRejected},
		"one second past": {issuedAt: -time.Minute - time.Second, expiresAt: -time.Second, want: errIdentityRejected},
	} {
		t.Run(name, func(t *testing.T) {
			issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
			issuer.now = func() time.Time { return fixed.Add(tc.issuedAt) }
			issuer.duration = tc.expiresAt - tc.issuedAt
			srv := issuer.start()
			defer srv.Close()
			v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), 0)
			v.now = func() time.Time { return fixed }
			_, err := v.verify(t.Context(), testIdentitySubmission())
			if tc.want == nil {
				require.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tc.want)
		})
	}
}

func TestIdentityVerifierUsesBrokerCAEnvironment(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
	srv := issuer.start()
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "issuer-ca.pem")
	require.NoError(t, os.WriteFile(caFile, []byte(testIdentityCA(t, srv)), 0o600))
	t.Setenv("BROKER_CA_FILE", caFile)
	t.Setenv("BROKER_CA_PEM", "")
	// No TrustedCA field: the documented environment configuration must work
	// for the verifier exactly as it does for the plugin and runner clients.
	v, err := NewIdentityVerifier(IdentityConfig{Issuer: srv.URL, Audience: "runner-broker", Keys: testIdentityKeys(t, "k1", key)})
	require.NoError(t, err)
	_, err = v.verify(t.Context(), testIdentitySubmission())
	require.NoError(t, err)
}

func TestIdentityVerifierTokenFileRotation(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
	srv := issuer.start()
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "issuer-token")
	write := func(content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(tokenFile, []byte(content), 0o600))
	}
	write("first-token\n")
	v, err := NewIdentityVerifier(IdentityConfig{
		Issuer:    srv.URL,
		Audience:  "runner-broker",
		Keys:      testIdentityKeys(t, "k1", key),
		TokenFile: tokenFile,
		TrustedCA: testIdentityCA(t, srv),
	})
	require.NoError(t, err)
	sub := testIdentitySubmission()
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)
	assert.Equal(t, "Bearer first-token", issuer.authorization())

	// An external rotation takes effect on the next exchange.
	write("second-token\n")
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)
	assert.Equal(t, "Bearer second-token", issuer.authorization())

	// An unreadable or empty replacement fails closed without a stale token
	// and without an unauthenticated request.
	requests, _ := issuer.snapshot()
	require.NoError(t, os.Remove(tokenFile))
	_, err = v.verify(t.Context(), sub)
	assert.ErrorIs(t, err, errIdentityUnavailable)
	assert.Len(t, mustIssuerRequests(t, issuer), len(requests))

	write("\n")
	_, err = v.verify(t.Context(), sub)
	assert.ErrorIs(t, err, errIdentityUnavailable)
	assert.Len(t, mustIssuerRequests(t, issuer), len(requests))
	assert.Equal(t, "Bearer second-token", issuer.authorization())

	// Recovery uses the new credential, not the previous one.
	write("third-token\n")
	_, err = v.verify(t.Context(), sub)
	require.NoError(t, err)
	assert.Equal(t, "Bearer third-token", issuer.authorization())
}

func TestIdentityVerifierFailsClosed(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	records := testIdentityRecords("workflow.remote")
	sub := testIdentitySubmission()
	for name, tc := range map[string]struct {
		configure func(*testIdentityIssuer)
		timeout   time.Duration
		want      error
	}{
		"server error":    {configure: func(i *testIdentityIssuer) { i.status = http.StatusBadGateway }, want: errIdentityUnavailable},
		"rate limited":    {configure: func(i *testIdentityIssuer) { i.status = http.StatusTooManyRequests }, want: errIdentityUnavailable},
		"issuer timeout":  {configure: func(i *testIdentityIssuer) { i.delay = 400 * time.Millisecond }, timeout: 100 * time.Millisecond, want: errIdentityUnavailable},
		"empty assertion": {configure: func(i *testIdentityIssuer) { i.forgeAssertion = func(string) string { return "" } }, want: errIdentityRejected},
	} {
		t.Run(name, func(t *testing.T) {
			issuer := newTestIdentityIssuer(t, "k1", key, records)
			tc.configure(issuer)
			srv := issuer.start()
			defer srv.Close()
			keys := testIdentityKeys(t, "k1", key)
			v := testIdentityVerifier(t, srv, keys, tc.timeout)
			_, err := v.verify(t.Context(), sub)
			assert.ErrorIs(t, err, tc.want)
		})
	}

	// A closed issuer is an outage, not a fallback to unverified operation.
	issuer := newTestIdentityIssuer(t, "k1", key, records)
	srv := issuer.start()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), 0)
	srv.Close()
	_, err = v.verify(t.Context(), sub)
	assert.ErrorIs(t, err, errIdentityUnavailable)

	// A redirect is never followed, so the issuer endpoint cannot be moved.
	var reached int
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	defer target.Close()
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	v = testIdentityVerifier(t, redirect, testIdentityKeys(t, "k1", key), 0)
	_, err = v.verify(t.Context(), sub)
	assert.ErrorIs(t, err, errIdentityRejected)
	assert.Zero(t, reached)
}

func TestNewIdentityVerifierRejectsInvalidConfiguration(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	keys := testIdentityKeys(t, "k1", key)
	for name, cfg := range map[string]IdentityConfig{
		"plain http":       {Issuer: "http://issuer.example/assert", Audience: "runner-broker", Keys: keys},
		"issuer with user": {Issuer: "https://user@issuer.example/assert", Audience: "runner-broker", Keys: keys},
		"issuer with query": {
			Issuer: "https://issuer.example/assert?x=1", Audience: "runner-broker", Keys: keys,
		},
		"no audience":       {Issuer: "https://issuer.example/assert", Keys: keys},
		"no keys":           {Issuer: "https://issuer.example/assert", Audience: "runner-broker"},
		"short timeout":     {Issuer: "https://issuer.example/assert", Audience: "runner-broker", Keys: keys, Timeout: time.Millisecond},
		"long timeout":      {Issuer: "https://issuer.example/assert", Audience: "runner-broker", Keys: keys, Timeout: time.Minute},
		"control character": {Issuer: "https://issuer.example/assert", Audience: "runner\nbroker", Keys: keys},
		"bad trusted CA":    {Issuer: "https://issuer.example/assert", Audience: "runner-broker", Keys: keys, TrustedCA: "not a certificate"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewIdentityVerifier(cfg)
			require.Error(t, err)
		})
	}
}

// TestIdentityVerifierNeverLeaksAssertions checks that rejected assertions
// never appear in an error, which the plugin copies into a node message.
func TestIdentityVerifierNeverLeaksAssertions(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
	var signed string
	issuer.forgeAssertion = func(assertion string) string {
		signed = assertion
		return assertion
	}
	issuer.mutate = func(c *identityClaims) { c.ServiceAccount = "attacker" }
	srv := issuer.start()
	defer srv.Close()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), 0)
	_, err = v.verify(t.Context(), testIdentitySubmission())
	require.Error(t, err)
	require.NotEmpty(t, signed)
	assert.NotContains(t, err.Error(), signed)
	assert.NotContains(t, err.Error(), "attacker")
}

// TestIdentityVerifierUsesContextTimeout checks that a cancelled caller
// context cannot leave a verification hanging while the broker shuts down.
func TestIdentityVerifierUsesContextTimeout(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	issuer := newTestIdentityIssuer(t, "k1", key, testIdentityRecords("workflow.remote"))
	issuer.delay = 500 * time.Millisecond
	srv := issuer.start()
	defer srv.Close()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = v.verify(ctx, testIdentitySubmission())
	assert.ErrorIs(t, err, errIdentityUnavailable)
}

// TestIdentityVerifierPostHeaderTimeoutIsUnavailable checks that a timeout
// after 200 OK headers is classified as unavailable even when the peer closes
// the chunked body cleanly as the request context expires.
func TestIdentityVerifierPostHeaderTimeoutIsUnavailable(t *testing.T) {
	_, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	v := testIdentityVerifier(t, srv, testIdentityKeys(t, "k1", key), 100*time.Millisecond)
	v.timeout = 30 * time.Millisecond
	for range 10 {
		_, err := v.verify(t.Context(), testIdentitySubmission())
		assert.ErrorIs(t, err, errIdentityUnavailable)
	}
}

func TestPostgresIdentityNonceIsSingleUse(t *testing.T) {
	db, ctx := postgresDB(t)
	s := postgresServer(t, db, "identity-")
	nonce := api.RandomHex(16)
	grant := identityGrant{nonce: nonce, expires: time.Now().Add(time.Minute)}
	require.NoError(t, s.consumeIdentityNonce(ctx, grant))
	assert.ErrorIs(t, s.consumeIdentityNonce(ctx, grant), errIdentityRejected)

	// An expired record does not block a newly issued assertion that reuses
	// the nonce.
	expired := identityGrant{nonce: nonce, expires: time.Now().Add(-time.Second)}
	_, err := db.ExecContext(ctx, `UPDATE runner_broker_identity_nonces SET expires=$3 WHERE scope=$1 AND nonce=$2`, s.scope, nonce, expired.expires)
	require.NoError(t, err)
	require.NoError(t, s.consumeIdentityNonce(ctx, grant))
}

func TestPostgresIdentityNonceIsSharedAcrossReplicas(t *testing.T) {
	db, ctx := postgresDB(t)
	first := postgresServer(t, db, "replica-")
	second, err := NewServer(db, Config{Namespace: first.namespace, Pool: first.pool, PluginToken: first.pluginToken, Concurrency: 2})
	require.NoError(t, err)
	grant := identityGrant{nonce: api.RandomHex(16), expires: time.Now().Add(time.Minute)}
	require.NoError(t, first.consumeIdentityNonce(ctx, grant))
	assert.ErrorIs(t, second.consumeIdentityNonce(ctx, grant), errIdentityRejected)
}
