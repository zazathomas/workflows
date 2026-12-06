package broker

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

const (
	testDEK = "0123456789abcdef0123456789abcdef"
	testAAD = "builds/build/registry"
)

// aadSum is the value the wrapper puts in the AWS encryption context.
func aadSum(aad []byte) string { return awsEncryptionContext(aad)["argo-aad"] }

func dek(t *testing.T) []byte {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(testDEK)
	require.NoError(t, err)
	return key
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestParseKMS(t *testing.T) {
	t.Setenv("VAULT_TOKEN", "")
	t.Setenv("VAULT_TOKEN_FILE", "")
	t.Setenv("VAULT_NAMESPACE", "")
	t.Setenv("VAULT_CACERT", "")
	for name, tc := range map[string]struct {
		spec   string
		kind   string
		key    string
		region string
		err    string
	}{
		"empty is local":      {spec: "", kind: ""},
		"local":               {spec: " local ", kind: ""},
		"unknown scheme":      {spec: "kmip://host/key", err: "unknown scheme \"kmip\""},
		"no scheme":           {spec: "awskms", err: "must be local, vault://, awskms:// or gcpkms://"},
		"vault without token": {spec: "vault://vault.example.com/v1/transit/keys/broker", err: "Vault Transit needs a VAULT_TOKEN"},
		"vault bad path":      {spec: "vault://vault.example.com/v1/transit/keys", err: "Vault Transit is vault://HOST/v1/MOUNT/keys/NAME"},
		"vault extra path":    {spec: "vault://vault.example.com/v1/transit/keys/broker/extra", err: "Vault Transit is vault://HOST/v1/MOUNT/keys/NAME"},
		"vault not v1":        {spec: "vault://vault.example.com/v2/transit/keys/broker", err: "Vault Transit is vault://HOST/v1/MOUNT/keys/NAME"},
		"vault with query":    {spec: "vault://vault.example.com/v1/transit/keys/broker?x=1", err: "Vault Transit is vault://HOST/v1/MOUNT/keys/NAME"},
		"aws bare key id":     {spec: "awskms://01234567-89ab-cdef-fedc-ba9876543210", kind: "awskms", key: "01234567-89ab-cdef-fedc-ba9876543210"},
		"aws without scheme":  {spec: "awskms:alias/broker", err: "must be local, vault://, awskms:// or gcpkms://"},
		"aws arn region":      {spec: "awskms://arn:aws:kms:eu-west-1:123456789012:key/abcd", kind: "awskms", key: "arn:aws:kms:eu-west-1:123456789012:key/abcd", region: "eu-west-1"},
		"aws query region":    {spec: "awskms://abcd?region=us-west-2", kind: "awskms", key: "abcd", region: "us-west-2"},
		"aws bad query":       {spec: "awskms://abcd?zone=us-west-2", err: "AWS KMS accepts only ?region=REGION"},
		"aws two query keys":  {spec: "awskms://abcd?region=a&region=b", err: "AWS KMS accepts only ?region=REGION"},
		"aws empty key":       {spec: "awskms://?region=a", err: "AWS KMS is awskms://KEY-ID-OR-ARN[?region=REGION]"},
		"gcp":                 {spec: "gcpkms://projects/p/locations/global/keyRings/r/cryptoKeys/k", kind: "gcpkms", key: "projects/p/locations/global/keyRings/r/cryptoKeys/k"},
		"gcp short":           {spec: "gcpkms://projects/p/locations/global/keyRings/r", err: "Google Cloud KMS is gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K"},
		"gcp wrong resource":  {spec: "gcpkms://projects/p/locations/global/keyRings/r/cryptoKeyVersions/v", err: "Google Cloud KMS is gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K"},
		"gcp empty segment":   {spec: "gcpkms://projects/p/locations//keyRings/r/cryptoKeys/k", err: "Google Cloud KMS is gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K"},
		"gcp with query":      {spec: "gcpkms://projects/p/locations/l/keyRings/r/cryptoKeys/k?x=1", err: "Google Cloud KMS is gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := parseKMS(tc.spec)
			if tc.err != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.kind, cfg.kind)
			assert.Equal(t, tc.key, cfg.key)
			assert.Equal(t, tc.region, cfg.region)
		})
	}
	t.Setenv("VAULT_TOKEN", " s3cr3t-token-value-that-is-long-enough \n")
	cfg, err := parseKMS("vault://127.0.0.1:8200/v1/transit/keys/broker")
	require.NoError(t, err)
	assert.Equal(t, "https://127.0.0.1:8200", cfg.endpoint)
	assert.Equal(t, "transit/keys/broker", cfg.key)
	assert.Equal(t, "s3cr3t-token-value-that-is-long-enough", cfg.token)
	// Vault's own token shapes do not fit the 32 to 128 character rule for
	// broker tokens: a legacy service token is 26 characters and a batch
	// token is well over 128. Both are accepted; whitespace inside is not.
	for _, token := range []string{"s.abc123def456ghi789jkl012", "hvb." + strings.Repeat("x", 180), "eyJhbGciOiJIUzI1NiJ9." + strings.Repeat("y", 40) + ".sig"} {
		t.Setenv("VAULT_TOKEN", token)
		cfg, err := parseKMS("vault://vault.example.com/v1/transit/keys/broker")
		require.NoError(t, err, token[:3])
		assert.Equal(t, token, cfg.token)
	}
	t.Setenv("VAULT_TOKEN", "s.abc def")
	_, err = parseKMS("vault://vault.example.com/v1/transit/keys/broker")
	require.ErrorContains(t, err, "without whitespace or control characters")
	// Control characters cannot travel through the environment; the rule
	// itself still rejects them.
	for _, token := range []string{"", " ", "s.abc\x00def", "s.abc\u0001", "s.abc\n"} {
		assert.False(t, validVaultToken(token), "%q", token)
	}
	assert.True(t, validVaultToken("s.abc123def456ghi789jkl012"))
	// A token file wins nothing over the variable but is read when the variable is unset;
	// an unreadable one is an error that does not echo the path's content.
	t.Setenv("VAULT_TOKEN", "")
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("file-token-value-that-is-long-enough\n"), 0o600))
	t.Setenv("VAULT_TOKEN_FILE", path)
	cfg, err = parseKMS("vault://vault.example.com/v1/transit/keys/broker")
	require.NoError(t, err)
	assert.Equal(t, "file-token-value-that-is-long-enough", cfg.token)
	t.Setenv("VAULT_TOKEN_FILE", filepath.Join(t.TempDir(), "absent"))
	_, err = parseKMS("vault://vault.example.com/v1/transit/keys/broker")
	require.ErrorContains(t, err, "could not read VAULT_TOKEN_FILE")
	_, err = NewKeyWrapper(context.Background(), "local")
	require.NoError(t, err)
	require.Nil(t, wrapper(t, "local"))
}

func wrapper(t *testing.T, spec string) KeyWrapper {
	t.Helper()
	w, err := NewKeyWrapper(context.Background(), spec)
	require.NoError(t, err)
	return w
}

// TestVaultTransit mocks Vault Transit over TLS: the token and namespace
// headers, the context that binds the wrapped key to the credential, and
// both directions of the round trip.
func TestVaultTransit(t *testing.T) {
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch {
		case r.Header.Get("X-Vault-Token") != "vault-token-value-that-is-long-enough":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
		case r.Header.Get("X-Vault-Namespace") != "admin":
			http.Error(w, `{"errors":["namespace header required"]}`, http.StatusBadRequest)
		case r.Method != http.MethodPost || body["context"] != b64([]byte(testAAD)):
			http.Error(w, `{"errors":["missing context"]}`, http.StatusBadRequest)
		case r.URL.Path == "/v1/transit/encrypt/broker":
			require.Equal(t, testDEK, body["plaintext"])
			_, _ = w.Write([]byte(`{"data":{"ciphertext":"vault:v1:` + strings.Repeat("c", 40) + `"}}`))
		case r.URL.Path == "/v1/transit/decrypt/broker":
			require.Equal(t, "vault:v1:"+strings.Repeat("c", 40), body["ciphertext"])
			_, _ = w.Write([]byte(`{"data":{"plaintext":"` + testDEK + `"}}`))
		case r.URL.Path == "/v1/transit/decrypt/previous":
			require.Equal(t, "vault:v1:old", body["ciphertext"])
			_, _ = w.Write([]byte(`{"data":{"plaintext":"` + testDEK + `"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw}), 0o600))
	t.Setenv("VAULT_TOKEN", "vault-token-value-that-is-long-enough")
	t.Setenv("VAULT_TOKEN_FILE", "")
	t.Setenv("VAULT_NAMESPACE", "admin")
	t.Setenv("VAULT_CACERT", ca)
	v := wrapper(t, "vault://"+strings.TrimPrefix(h.URL, "https://")+"/v1/transit/keys/broker").(*vaultTransit)
	require.Equal(t, "vault:transit/keys/broker", v.KeyID())

	ctx := context.Background()
	wrapped, keyID, err := v.Wrap(ctx, dek(t), []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, "vault:v1:"+strings.Repeat("c", 40), string(wrapped))
	require.Equal(t, "vault:transit/keys/broker", keyID)
	plain, err := v.Unwrap(ctx, wrapped, keyID, []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, dek(t), plain)

	// A row wrapped under a previous Transit key is decrypted with that key.
	plain, err = v.Unwrap(ctx, []byte("vault:v1:old"), "vault:transit/keys/previous", []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, dek(t), plain)

	// A wrong context is refused by Vault and reported with its reason.
	_, err = v.Unwrap(ctx, wrapped, keyID, []byte("other"))
	require.ErrorContains(t, err, "vault transit decrypt: HTTP 400: missing context")
	// Without the token the service says so; the error never contains the token.
	v.token = "wrong"
	_, _, err = v.Wrap(ctx, dek(t), []byte(testAAD))
	require.ErrorContains(t, err, "vault transit encrypt: HTTP 403: permission denied")
	require.NotContains(t, err.Error(), "wrong")
	// An unreadable or empty CA file is rejected up front.
	_, err = kmsClient(filepath.Join(t.TempDir(), "absent"))
	require.ErrorContains(t, err, "could not read VAULT_CACERT")
	empty := filepath.Join(t.TempDir(), "empty.pem")
	require.NoError(t, os.WriteFile(empty, nil, 0o600))
	_, err = kmsClient(empty)
	require.ErrorContains(t, err, "holds no PEM certificate")
}

// TestAWSKMS mocks the AWS KMS JSON-RPC API: every request is a SigV4-signed
// POST with the right target, encryption context and payload.
func TestAWSKMS(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") || !strings.Contains(auth, "/kms/") || r.Header.Get("X-Amz-Date") == "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"__type":"AccessDeniedException","message":"could not verify the signature"}`))
			return
		}
		if signed := auth[strings.Index(auth, "SignedHeaders=")+len("SignedHeaders="):]; !strings.HasPrefix(signed, "content-length;content-type;host;x-amz-date;x-amz-target,") {
			http.Error(w, `{"message":"unsigned headers: `+signed+`"}`, http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Content-Type") != "application/x-amz-json-1.1" {
			http.Error(w, `{"message":"bad body"}`, http.StatusBadRequest)
			return
		}
		switch r.Header.Get("X-Amz-Target") {
		case "TrentService.Encrypt":
			if body["KeyId"] != "alias/broker" || body["Plaintext"] != testDEK {
				http.Error(w, `{"message":"unexpected key or plaintext"}`, http.StatusBadRequest)
				return
			}
			context, _ := body["EncryptionContext"].(map[string]any)
			if sum, ok := context["argo-aad"].(string); !ok || len(context) != 1 || len(sum) != 64 || sum == aadSum([]byte("other/aad")) {
				http.Error(w, `{"message":"unexpected encryption context"}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"CiphertextBlob":"` + b64([]byte("wrapped-by-kms")) + `","KeyId":"arn:aws:kms:us-east-1:1:key/abc"}`))
		case "TrentService.Decrypt":
			if body["CiphertextBlob"] != b64([]byte("wrapped-by-kms")) {
				http.Error(w, `{"message":"unknown ciphertext"}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"Plaintext":"` + testDEK + `","KeyId":"arn:aws:kms:us-east-1:1:key/abc"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	k := &awsKMS{key: "alias/broker", region: "us-east-1", endpoint: h.URL + "/", credentials: credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", ""), signer: v4.NewSigner(), client: h.Client()}
	require.Equal(t, "awskms:alias/broker", k.KeyID())

	ctx := context.Background()
	wrapped, keyID, err := k.Wrap(ctx, dek(t), []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, []byte("wrapped-by-kms"), wrapped)
	require.Equal(t, "awskms:alias/broker", keyID)
	plain, err := k.Unwrap(ctx, wrapped, keyID, []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, dek(t), plain)
	_, _, err = k.Wrap(ctx, dek(t), []byte("other/aad"))
	require.ErrorContains(t, err, "aws kms encrypt: HTTP 400: unexpected encryption context", "the associated data travels in the encryption context")
	_, err = k.Unwrap(ctx, []byte("tampered"), keyID, []byte(testAAD))
	require.ErrorContains(t, err, "aws kms decrypt: HTTP 400: unknown ciphertext")
	// Credentials the chain cannot resolve stop the call before anything is sent.
	k.credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, errors.New("no IMDS") })
	_, _, err = k.Wrap(ctx, dek(t), []byte(testAAD))
	require.ErrorContains(t, err, "could not load AWS credentials")
	// Without a region the AWS SDK configuration is refused at construction.
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_PROFILE", "")
	_, err = newAWSKMS(context.Background(), kmsConfig{kind: "awskms", key: "alias/broker"})
	require.ErrorContains(t, err, "needs a region")
}

// TestGCPKMS mocks the Cloud KMS REST API with a static token source.
func TestGCPKMS(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"Request had invalid authentication credentials."}}`))
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		const key = "/v1/projects/p/locations/global/keyRings/r/cryptoKeys/k"
		switch r.URL.Path {
		case key + ":encrypt":
			if body["plaintext"] != testDEK || body["additionalAuthenticatedData"] != b64([]byte(testAAD)) {
				http.Error(w, `{"error":{"message":"unexpected payload"}}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"name":"projects/p/locations/global/keyRings/r/cryptoKeys/k/cryptoKeyVersions/3","ciphertext":"` + b64([]byte("wrapped-by-gcp")) + `"}`))
		case key + ":decrypt":
			if body["ciphertext"] != b64([]byte("wrapped-by-gcp")) {
				http.Error(w, `{"error":{"message":"decryption failed"}}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"plaintext":"` + testDEK + `"}`))
		case "/v1/projects/p/locations/global/keyRings/r/cryptoKeys/old:decrypt":
			_, _ = w.Write([]byte(`{"plaintext":"` + testDEK + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer h.Close()
	g := &gcpKMS{key: "projects/p/locations/global/keyRings/r/cryptoKeys/k", endpoint: h.URL, tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-access-token"}), client: h.Client()}
	require.Equal(t, "gcpkms:projects/p/locations/global/keyRings/r/cryptoKeys/k", g.KeyID())

	ctx := context.Background()
	wrapped, keyID, err := g.Wrap(ctx, dek(t), []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, []byte("wrapped-by-gcp"), wrapped)
	require.Equal(t, "gcpkms:projects/p/locations/global/keyRings/r/cryptoKeys/k", keyID, "the version in the response is not part of the recorded key")
	plain, err := g.Unwrap(ctx, wrapped, keyID, []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, dek(t), plain)
	// A row wrapped under a previous cryptoKey is decrypted with that key.
	plain, err = g.Unwrap(ctx, wrapped, "gcpkms:projects/p/locations/global/keyRings/r/cryptoKeys/old", []byte(testAAD))
	require.NoError(t, err)
	require.Equal(t, dek(t), plain)
	_, _, err = g.Wrap(ctx, dek(t), nil)
	require.ErrorContains(t, err, "google cloud kms encrypt: HTTP 400: unexpected payload")
	_, err = g.Unwrap(ctx, []byte("tampered"), keyID, []byte(testAAD))
	require.ErrorContains(t, err, "google cloud kms decrypt: HTTP 400: decryption failed")
	g.tokens = oauth2.StaticTokenSource(nil)
	var out struct{}
	err = g.call(ctx, g.key, "encrypt", nil, &out)
	require.ErrorContains(t, err, "could not get an access token")
	g.tokens = oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "expired"})
	_, _, err = g.Wrap(ctx, dek(t), []byte(testAAD))
	require.ErrorContains(t, err, "google cloud kms encrypt: HTTP 401: Request had invalid authentication credentials.")
}

func TestResponseMessage(t *testing.T) {
	for raw, want := range map[string]string{
		`{"message":"KMS key not found"}`:                          "KMS key not found",
		`{"__type":"NotFoundException","message":"arn not found"}`: "arn not found",
		`{"errors":["permission denied"]}`:                         "permission denied",
		`{"errors":[{"message":"permission denied"}]}`:             "permission denied",
		`{"errors":["one",{"message":"two"}]}`:                     "one",
		`{"error":{"code":403,"message":"denied"}}`:                "denied",
		`not json`: "not json",
		``:         "",
	} {
		assert.Equal(t, want, responseMessage([]byte(raw)), raw)
	}
}

// TestKMSEndToEnd runs the real constructors against the mocks: the Vault
// path through NewKeyWrapper with the CA file, and a full seal/open cycle of
// the credential cipher in envelope mode.
func TestKMSEndToEnd(t *testing.T) {
	h := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, "/encrypt/broker") {
			_, _ = w.Write([]byte(`{"data":{"ciphertext":"vault:v1:` + body["plaintext"] + `"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"plaintext":"` + strings.TrimPrefix(body["ciphertext"], "vault:v1:") + `"}}`))
	}))
	defer h.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw}), 0o600))
	t.Setenv("VAULT_TOKEN", "vault-token-value-that-is-long-enough")
	t.Setenv("VAULT_TOKEN_FILE", "")
	t.Setenv("VAULT_CACERT", ca)
	v := wrapper(t, "vault://"+strings.TrimPrefix(h.URL, "https://")+"/v1/transit/keys/broker")
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4, CredentialKMS: v})
	require.NoError(t, err)
	c, err := s.credentialCipher()
	require.NoError(t, err)
	row, err := c.seal(context.Background(), CredentialRecord{Name: "registry", Entries: []api.EnvVar{{Name: "TOKEN", Value: "s3cr3t"}}})
	require.NoError(t, err)
	require.Equal(t, "vault:transit/keys/broker", row.keyID)
	require.True(t, strings.HasPrefix(string(row.wrappedDEK), "vault:v1:"))
	entries, err := c.open(context.Background(), "registry", row)
	require.NoError(t, err)
	require.Equal(t, []api.EnvVar{{Name: "TOKEN", Value: "s3cr3t"}}, entries)
}

func TestKMSClientSettings(t *testing.T) {
	client, err := kmsClient("")
	require.NoError(t, err)
	assert.Equal(t, kmsRequestTimeout, client.Timeout)
	assert.Equal(t, uint16(tls.VersionTLS12), client.Transport.(*http.Transport).TLSClientConfig.MinVersion)
	require.Error(t, client.CheckRedirect(nil, nil), "a KMS call never follows a redirect")
}
