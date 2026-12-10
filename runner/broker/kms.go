package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// KeyWrapper wraps the data keys that encrypt credentials with an external
// key management system (envelope encryption): the database holds each
// credential sealed under a random data key plus the wrapped data key, and
// only the KMS can recover the data key. A database backup on its own
// therefore reveals nothing.
type KeyWrapper interface {
	// KeyID names the wrapping key. It is stored with every row the wrapper
	// seals, so a rekey can tell which rows still use a previous key.
	KeyID() string
	// Wrap encrypts a data key bound to aad and returns the wrapped bytes
	// together with the identifier recorded for them (KeyID unless the
	// service reports a more specific form).
	Wrap(ctx context.Context, plaintextDEK, aad []byte) (wrapped []byte, keyID string, err error)
	// Unwrap decrypts wrapped, which keyID (as returned by Wrap) names. A
	// wrapper may pick the key by keyID or ignore it when the wrapped bytes
	// identify their key themselves.
	Unwrap(ctx context.Context, wrapped []byte, keyID string, aad []byte) ([]byte, error)
}

// kmsConfig is one parsed BROKER_CREDENTIAL_KMS value.
type kmsConfig struct {
	// kind is "vault", "awskms" or "gcpkms"; empty selects the local keyring alone.
	kind string
	// key names the KMS key: a Transit "mount/keys/name", a KMS key ID or
	// ARN, or a Cloud KMS resource name.
	key string
	// endpoint is the Vault API origin; the cloud services use fixed hosts.
	endpoint string
	// region is the AWS KMS region.
	region string

	token, namespace, caCert string
}

const (
	// kmsRequestTimeout bounds every call to a key management service.
	kmsRequestTimeout = 15 * time.Second
	// maxKMSResponse bounds the body read from a key management service.
	maxKMSResponse = 64 << 10
	// maxKMSErrorBody bounds the error text copied from a KMS response.
	maxKMSErrorBody = 512

	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	googleKMSEndpoint  = "https://cloudkms.googleapis.com"
	awsKMSService      = "kms"
	// awsEncryptionContextKey binds a wrapped data key to its credential
	// through the KMS encryption context; the value is the hex SHA-256 of
	// the associated data, which keeps it inside the character set AWS KMS
	// accepts.
	awsEncryptionContextKey = "argo-aad"
)

var errKMSConfig = errors.New("invalid BROKER_CREDENTIAL_KMS")

// NewKeyWrapper builds the KeyWrapper named by BROKER_CREDENTIAL_KMS:
//
//	"" or local
//	    No KMS: credentials are sealed directly under the keyring keys.
//	vault://HOST/v1/MOUNT/keys/NAME
//	    HashiCorp Vault Transit. The token comes from VAULT_TOKEN or
//	    VAULT_TOKEN_FILE; VAULT_NAMESPACE and VAULT_CACERT (a PEM file) are
//	    optional.
//	awskms://KEY-ID-OR-ARN[?region=REGION]
//	    AWS KMS, called with SigV4 using the AWS SDK's default credential
//	    chain. The region also comes from an ARN or AWS_REGION.
//	gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K
//	    Google Cloud KMS, called with Application Default Credentials.
//
// It returns (nil, nil) for the local mode.
func NewKeyWrapper(ctx context.Context, spec string) (KeyWrapper, error) {
	cfg, err := parseKMS(spec)
	if err != nil {
		return nil, err
	}
	switch cfg.kind {
	case "":
		return nil, nil
	case "vault":
		client, err := kmsClient(cfg.caCert)
		if err != nil {
			return nil, err
		}
		mount, name, _ := strings.Cut(cfg.key, "/keys/")
		return &vaultTransit{endpoint: cfg.endpoint, mount: mount, name: name, token: cfg.token, namespace: cfg.namespace, client: client}, nil
	case "awskms":
		return newAWSKMS(ctx, cfg)
	default:
		tokens, err := google.DefaultTokenSource(ctx, cloudPlatformScope)
		if err != nil {
			return nil, fmt.Errorf("Google Cloud KMS needs Application Default Credentials: %w", err)
		}
		client, err := kmsClient("")
		if err != nil {
			return nil, err
		}
		return &gcpKMS{key: cfg.key, endpoint: googleKMSEndpoint, tokens: tokens, client: client}, nil
	}
}

// parseKMS validates BROKER_CREDENTIAL_KMS and reads the environment
// variables of the chosen backend. A token is never included in an error.
func parseKMS(spec string) (kmsConfig, error) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(spec), "://")
	switch {
	case strings.TrimSpace(spec) == "" || strings.EqualFold(strings.TrimSpace(spec), "local"):
		return kmsConfig{}, nil
	case !ok:
		return kmsConfig{}, fmt.Errorf("%w: must be local, vault://, awskms:// or gcpkms://", errKMSConfig)
	case strings.EqualFold(scheme, "vault"):
		return parseVaultKMS(rest)
	case strings.EqualFold(scheme, "awskms"):
		return parseAWSKMS(rest)
	case strings.EqualFold(scheme, "gcpkms"):
		return parseGCPKMS(rest)
	}
	return kmsConfig{}, fmt.Errorf("%w: unknown scheme %q", errKMSConfig, scheme)
}

func parseVaultKMS(rest string) (kmsConfig, error) {
	const example = "vault://HOST/v1/MOUNT/keys/NAME"
	u, err := url.Parse("https://" + rest)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return kmsConfig{}, fmt.Errorf("%w: Vault Transit is %s", errKMSConfig, example)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "v1" || parts[2] != "keys" || parts[1] == "" || parts[3] == "" {
		return kmsConfig{}, fmt.Errorf("%w: Vault Transit is %s", errKMSConfig, example)
	}
	cfg := kmsConfig{kind: "vault", endpoint: "https://" + u.Host, key: parts[1] + "/keys/" + parts[3], namespace: strings.TrimSpace(os.Getenv("VAULT_NAMESPACE")), caCert: strings.TrimSpace(os.Getenv("VAULT_CACERT"))}
	switch {
	case os.Getenv("VAULT_TOKEN") != "":
		cfg.token = strings.TrimSpace(os.Getenv("VAULT_TOKEN"))
	case os.Getenv("VAULT_TOKEN_FILE") != "":
		raw, err := os.ReadFile(os.Getenv("VAULT_TOKEN_FILE"))
		if err != nil {
			return kmsConfig{}, errors.New("could not read VAULT_TOKEN_FILE")
		}
		cfg.token = strings.TrimSpace(string(raw))
	}
	if !validVaultToken(cfg.token) {
		return kmsConfig{}, errors.New("Vault Transit needs a VAULT_TOKEN or VAULT_TOKEN_FILE without whitespace or control characters")
	}
	return cfg, nil
}

// validVaultToken accepts any non-empty Vault token without whitespace or
// control characters. Vault's tokens do not share one shape or length: a
// legacy service token is "s." followed by 24 characters and a batch token
// "hvb." followed by well over a hundred, so the 32 to 128 character rule
// that broker tokens follow would reject real ones.
func validVaultToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func parseAWSKMS(rest string) (kmsConfig, error) {
	key, query, _ := strings.Cut(rest, "?")
	if key == "" {
		return kmsConfig{}, fmt.Errorf("%w: AWS KMS is awskms://KEY-ID-OR-ARN[?region=REGION]", errKMSConfig)
	}
	cfg := kmsConfig{kind: "awskms", key: key}
	if query != "" {
		values, err := url.ParseQuery(query)
		if err != nil || len(values) != 1 || len(values["region"]) != 1 || values.Get("region") == "" {
			return kmsConfig{}, fmt.Errorf("%w: AWS KMS accepts only ?region=REGION", errKMSConfig)
		}
		cfg.region = values.Get("region")
	}
	if cfg.region == "" && strings.HasPrefix(key, "arn:") {
		// An ARN names its region; the SDK's own region resolution comes last.
		if fields := strings.Split(key, ":"); len(fields) > 4 {
			cfg.region = fields[3]
		}
	}
	return cfg, nil
}

func parseGCPKMS(rest string) (kmsConfig, error) {
	const example = "gcpkms://projects/P/locations/L/keyRings/R/cryptoKeys/K"
	if strings.Contains(rest, "?") {
		return kmsConfig{}, fmt.Errorf("%w: Google Cloud KMS is %s", errKMSConfig, example)
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 8 {
		return kmsConfig{}, fmt.Errorf("%w: Google Cloud KMS is %s", errKMSConfig, example)
	}
	for i, want := range []string{"projects", "", "locations", "", "keyRings", "", "cryptoKeys", ""} {
		if parts[i] == "" || (want != "" && parts[i] != want) {
			return kmsConfig{}, fmt.Errorf("%w: Google Cloud KMS is %s", errKMSConfig, example)
		}
	}
	return kmsConfig{kind: "gcpkms", key: rest}, nil
}

// kmsClient is the HTTP client every KMS backend uses: the system roots plus
// an optional PEM file, TLS 1.2 or later, a bounded timeout and no redirects.
func kmsClient(caCert string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 64
	transport.MaxIdleConnsPerHost = 32
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if caCert != "" {
		pem, err := os.ReadFile(caCert)
		if err != nil {
			return nil, errors.New("could not read VAULT_CACERT")
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("VAULT_CACERT holds no PEM certificate")
		}
		transport.TLSClientConfig.RootCAs = roots
	}
	return &http.Client{Transport: transport, Timeout: kmsRequestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// kmsError reports a failed KMS call with the service's own reason, which
// never contains a key: the body is an error document.
func kmsError(service, op string, res *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxKMSErrorBody))
	if message := responseMessage(raw); message != "" {
		return fmt.Errorf("%s %s: HTTP %d: %s", service, op, res.StatusCode, message)
	}
	return fmt.Errorf("%s %s: HTTP %d", service, op, res.StatusCode)
}

// responseMessage pulls the human-readable reason out of a KMS error body.
// Vault reports {"errors":["..."]} (plain strings), AWS KMS a top-level
// "message" and Google Cloud KMS {"error":{"message":...}}; an object with a
// message inside "errors" is accepted as well.
func responseMessage(raw []byte) string {
	var doc struct {
		Message string            `json:"message"`
		Errors  []json.RawMessage `json:"errors"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return strings.TrimSpace(string(raw))
	}
	messages := []string{doc.Message, doc.Error.Message}
	for _, raw := range doc.Errors {
		var plain string
		var object struct {
			Message string `json:"message"`
		}
		switch {
		case json.Unmarshal(raw, &plain) == nil:
			messages = append(messages, plain)
		case json.Unmarshal(raw, &object) == nil:
			messages = append(messages, object.Message)
		}
	}
	for _, message := range messages {
		if message != "" {
			return message
		}
	}
	return ""
}

// postJSON sends one authenticated JSON request to a KMS and decodes the
// response document into out.
func postJSON(ctx context.Context, client *http.Client, service, op string, req *http.Request, out any) error {
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", service, op, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return kmsError(service, op, res)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxKMSResponse))
	if err != nil {
		return fmt.Errorf("%s %s: %w", service, op, err)
	}
	if err = json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: malformed response", service, op)
	}
	return nil
}

// jsonRequest builds a POST with a JSON body, which it also returns so a
// signer can hash it. headers override the default content type.
func jsonRequest(ctx context.Context, url string, body any, headers map[string]string) (*http.Request, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, raw, nil
}

// vaultTransit wraps data keys with HashiCorp Vault Transit.
type vaultTransit struct {
	endpoint, mount, name, token, namespace string
	client                                  *http.Client
}

func (v *vaultTransit) KeyID() string { return "vault:" + v.mount + "/keys/" + v.name }

func (v *vaultTransit) Wrap(ctx context.Context, dek, aad []byte) ([]byte, string, error) {
	wrapped, err := v.crypt(ctx, "encrypt", "plaintext", base64.StdEncoding.EncodeToString(dek), aad, v.mount, v.name)
	if err != nil {
		return nil, "", err
	}
	return []byte(wrapped), v.KeyID(), nil
}

// Unwrap decrypts with the Transit key the row names, so a broker configured
// with a new key can still open rows wrapped by the previous one during a rekey.
func (v *vaultTransit) Unwrap(ctx context.Context, wrapped []byte, keyID string, aad []byte) ([]byte, error) {
	mount, name := v.mount, v.name
	if path, ok := strings.CutPrefix(keyID, "vault:"); ok {
		if m, n, ok := strings.Cut(path, "/keys/"); ok && m != "" && n != "" {
			mount, name = m, n
		}
	}
	plain, err := v.crypt(ctx, "decrypt", "ciphertext", string(wrapped), aad, mount, name)
	if err != nil {
		return nil, err
	}
	dek, err := base64.StdEncoding.DecodeString(plain)
	if err != nil {
		return nil, fmt.Errorf("vault transit decrypt: malformed data key")
	}
	return dek, nil
}

// crypt calls one Transit endpoint. The associated data travels as the
// Transit context, which Vault binds into every ciphertext.
func (v *vaultTransit) crypt(ctx context.Context, op, field, value string, aad []byte, mount, name string) (string, error) {
	body := map[string]string{field: value}
	if len(aad) > 0 {
		body["context"] = base64.StdEncoding.EncodeToString(aad)
	}
	headers := map[string]string{"X-Vault-Token": v.token}
	if v.namespace != "" {
		headers["X-Vault-Namespace"] = v.namespace
	}
	req, _, err := jsonRequest(ctx, v.endpoint+"/v1/"+mount+"/"+op+"/"+name, body, headers)
	if err != nil {
		return "", err
	}
	var out struct {
		Data struct {
			Ciphertext string `json:"ciphertext"`
			Plaintext  string `json:"plaintext"`
		} `json:"data"`
	}
	if err = postJSON(ctx, v.client, "vault transit", op, req, &out); err != nil {
		return "", err
	}
	if op == "encrypt" {
		if out.Data.Ciphertext == "" {
			return "", errors.New("vault transit encrypt: empty ciphertext")
		}
		return out.Data.Ciphertext, nil
	}
	if out.Data.Plaintext == "" {
		return "", errors.New("vault transit decrypt: empty plaintext")
	}
	return out.Data.Plaintext, nil
}

// awsKMS wraps data keys with AWS KMS through its JSON-RPC API, with every
// request signed by SigV4.
type awsKMS struct {
	key, region, endpoint string
	credentials           aws.CredentialsProvider
	signer                *v4.Signer
	client                *http.Client
}

func newAWSKMS(ctx context.Context, cfg kmsConfig) (*awsKMS, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.region))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("could not load the AWS configuration: %w", err)
	}
	if awsCfg.Region == "" {
		return nil, errors.New("AWS KMS needs a region: set ?region= or AWS_REGION")
	}
	client, err := kmsClient("")
	if err != nil {
		return nil, err
	}
	return &awsKMS{key: cfg.key, region: awsCfg.Region, endpoint: fmt.Sprintf("https://kms.%s.amazonaws.com/", awsCfg.Region), credentials: awsCfg.Credentials, signer: v4.NewSigner(), client: client}, nil
}

func (k *awsKMS) KeyID() string { return "awskms:" + k.key }

func (k *awsKMS) Wrap(ctx context.Context, dek, aad []byte) ([]byte, string, error) {
	var out struct {
		CiphertextBlob string `json:"CiphertextBlob"`
	}
	body := map[string]any{"KeyId": k.key, "Plaintext": base64.StdEncoding.EncodeToString(dek), "EncryptionContext": awsEncryptionContext(aad)}
	if err := k.call(ctx, "TrentService.Encrypt", body, &out); err != nil {
		return nil, "", err
	}
	wrapped, err := base64.StdEncoding.DecodeString(out.CiphertextBlob)
	if err != nil {
		return nil, "", errors.New("aws kms encrypt: malformed ciphertext")
	}
	return wrapped, k.KeyID(), nil
}

// Unwrap lets AWS KMS pick the key: the ciphertext blob identifies the key
// it was made with, so a row keeps decrypting whichever key ID or alias the
// broker is configured with.
func (k *awsKMS) Unwrap(ctx context.Context, wrapped []byte, _ string, aad []byte) ([]byte, error) {
	var out struct {
		Plaintext string `json:"Plaintext"`
	}
	body := map[string]any{"CiphertextBlob": base64.StdEncoding.EncodeToString(wrapped), "EncryptionContext": awsEncryptionContext(aad)}
	if err := k.call(ctx, "TrentService.Decrypt", body, &out); err != nil {
		return nil, err
	}
	dek, err := base64.StdEncoding.DecodeString(out.Plaintext)
	if err != nil {
		return nil, errors.New("aws kms decrypt: malformed data key")
	}
	return dek, nil
}

func (k *awsKMS) call(ctx context.Context, target string, body any, out any) error {
	op := strings.TrimPrefix(target, "TrentService.")
	req, raw, err := jsonRequest(ctx, k.endpoint, body, map[string]string{
		"X-Amz-Target": target,
		"Content-Type": "application/x-amz-json-1.1",
	})
	if err != nil {
		return err
	}
	creds, err := k.credentials.Retrieve(ctx)
	if err != nil {
		return fmt.Errorf("aws kms %s: could not load AWS credentials: %w", strings.ToLower(op), err)
	}
	if err = k.signer.SignHTTP(ctx, creds, req, hex.EncodeToString(sha256Sum(raw)), awsKMSService, k.region, time.Now().UTC()); err != nil {
		return fmt.Errorf("aws kms %s: could not sign the request: %w", strings.ToLower(op), err)
	}
	return postJSON(ctx, k.client, "aws kms", strings.ToLower(op), req, out)
}

// awsEncryptionContext binds the associated data into the wrapped data key.
func awsEncryptionContext(aad []byte) map[string]string {
	if len(aad) == 0 {
		return nil
	}
	return map[string]string{awsEncryptionContextKey: hex.EncodeToString(sha256Sum(aad))}
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// gcpKMS wraps data keys with Google Cloud KMS through its REST API.
type gcpKMS struct {
	key, endpoint string
	tokens        oauth2.TokenSource
	client        *http.Client
}

func (g *gcpKMS) KeyID() string { return "gcpkms:" + g.key }

func (g *gcpKMS) Wrap(ctx context.Context, dek, aad []byte) ([]byte, string, error) {
	var out struct {
		Ciphertext string `json:"ciphertext"`
	}
	body := map[string]string{"plaintext": base64.StdEncoding.EncodeToString(dek), "additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad)}
	if err := g.call(ctx, g.key, "encrypt", body, &out); err != nil {
		return nil, "", err
	}
	wrapped, err := base64.StdEncoding.DecodeString(out.Ciphertext)
	if err != nil {
		return nil, "", errors.New("google cloud kms encrypt: malformed ciphertext")
	}
	return wrapped, g.KeyID(), nil
}

// Unwrap decrypts with the cryptoKey the row names, so a broker configured
// with a new key can still open rows wrapped by the previous one during a rekey.
func (g *gcpKMS) Unwrap(ctx context.Context, wrapped []byte, keyID string, aad []byte) ([]byte, error) {
	key := g.key
	if path, ok := strings.CutPrefix(keyID, "gcpkms:"); ok && strings.HasPrefix(path, "projects/") {
		key = path
	}
	var out struct {
		Plaintext string `json:"plaintext"`
	}
	body := map[string]string{"ciphertext": base64.StdEncoding.EncodeToString(wrapped), "additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad)}
	if err := g.call(ctx, key, "decrypt", body, &out); err != nil {
		return nil, err
	}
	dek, err := base64.StdEncoding.DecodeString(out.Plaintext)
	if err != nil {
		return nil, errors.New("google cloud kms decrypt: malformed data key")
	}
	return dek, nil
}

func (g *gcpKMS) call(ctx context.Context, key, op string, body any, out any) error {
	token, err := g.tokens.Token()
	if err != nil || token == nil {
		return fmt.Errorf("google cloud kms %s: could not get an access token: %w", op, err)
	}
	req, _, err := jsonRequest(ctx, g.endpoint+"/v1/"+key+":"+op, body, map[string]string{"Authorization": "Bearer " + token.AccessToken})
	if err != nil {
		return err
	}
	return postJSON(ctx, g.client, "google cloud kms", op, req, out)
}
