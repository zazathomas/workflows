package broker

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/pkg/runner/trust"
)

// Identity verification is opt-in. A broker with Identity configured asks an
// external issuer whether a submission may run before it changes any queue
// state; a broker without it keeps the legacy behaviour. The issuer is a
// separate HTTPS service that holds the authoritative workflow and task
// records, so an operator can require assertions without giving the broker or
// its workers Kubernetes credentials.
const (
	// IdentityModeOff is the explicit legacy mode: the broker queues validated
	// submissions without asking the issuer.
	IdentityModeOff = "off"
	// IdentityModeRequired refuses to start without a usable issuer, pinned
	// keys and audience, and then verifies every plugin submission.
	IdentityModeRequired = "required"

	// DefaultIdentityTimeout bounds one exchange with the issuer.
	DefaultIdentityTimeout = 2 * time.Second
	minIdentityTimeout     = 100 * time.Millisecond
	maxIdentityTimeout     = 5 * time.Second
	// maxIdentityLifetime bounds how long an assertion may be valid. The
	// broker also accepts at most identityClockSkew of clock difference.
	maxIdentityLifetime = 2 * time.Minute
	identityClockSkew   = 30 * time.Second
	// maxIdentityResponseBytes bounds the issuer's response.
	maxIdentityResponseBytes = 64 << 10
	maxIdentityKeys          = 16
	maxIdentityAudience      = 256
	maxIdentityTokenBytes    = 4096
)

var (
	// errIdentityRejected covers every assertion the broker refuses: a bad
	// signature, a missing pinned key, a claim that does not match the
	// request, an expired or replayed nonce, or an issuer that refused to
	// assert. Its message never contains the assertion or the identity values
	// that failed to match.
	errIdentityRejected = errors.New("identity assertion rejected")
	// errIdentityUnavailable covers an issuer that could not answer (network
	// failure, timeout, 429 or 5xx). The submission is not queued and the
	// broker does not fall back to unverified operation.
	errIdentityUnavailable = errors.New("identity provider unavailable")

	identityKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	identityNoncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
)

// IdentityKeys is the set of pinned Ed25519 public keys an issuer may sign
// assertions with. More than one key is present during a rotation, so an
// issuer switches keys without a rejected request.
type IdentityKeys struct {
	keys map[string]ed25519.PublicKey
}

// ParseIdentityKeys parses the key file: one `keyID:base64` pair per line,
// with blank lines and `#` comments allowed. Every key ID is a short label
// and every key is a 32-byte Ed25519 public key. Errors name the line or the
// key ID, never the key material.
func ParseIdentityKeys(text string) (*IdentityKeys, error) {
	keys := &IdentityKeys{keys: map[string]ed25519.PublicKey{}}
	for number, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, encoded, ok := strings.Cut(line, ":")
		id = strings.TrimSpace(id)
		if !ok || !identityKeyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("identity key line %d must be keyID:base64", number+1)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("identity key %q must be a base64 %d-byte Ed25519 public key", id, ed25519.PublicKeySize)
		}
		if _, duplicate := keys.keys[id]; duplicate {
			return nil, fmt.Errorf("identity key %q is listed twice", id)
		}
		if len(keys.keys) >= maxIdentityKeys {
			return nil, fmt.Errorf("identity key file holds at most %d keys", maxIdentityKeys)
		}
		keys.keys[id] = ed25519.PublicKey(raw)
	}
	if len(keys.keys) == 0 {
		return nil, errors.New("identity key file names no keys")
	}
	return keys, nil
}

// PublicKey returns the pinned key with the given ID.
func (k *IdentityKeys) PublicKey(id string) (ed25519.PublicKey, bool) {
	if k == nil {
		return nil, false
	}
	key, ok := k.keys[id]
	return key, ok
}

// IDs returns the pinned key IDs, sorted for stable configuration output.
func (k *IdentityKeys) IDs() []string {
	if k == nil {
		return nil
	}
	ids := make([]string, 0, len(k.keys))
	for id := range k.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// IdentityConfig configures the opt-in external verifier.
type IdentityConfig struct {
	// Issuer is the exact HTTPS endpoint the broker posts to and the exact
	// `iss` claim every assertion must carry. Redirects are never followed.
	Issuer string
	// Audience is the exact `aud` claim assertions must carry.
	Audience string
	// Keys are the pinned Ed25519 public keys, selected by the assertion's
	// `kid` header. Keep the previous key beside the new one while rotating.
	Keys *IdentityKeys
	// Token is an optional inline bearer credential the broker presents to the
	// issuer. It is never sent to workers or stored with a submission.
	Token string
	// TokenFile is an optional path to a bearer credential read again on every
	// exchange, so an external rotation takes effect without a restart. An
	// unreadable, empty or oversized replacement fails the exchange closed; the
	// last good value is never reused.
	TokenFile string
	// Timeout bounds one exchange; zero selects DefaultIdentityTimeout.
	Timeout time.Duration
	// TrustedCA optionally supplies a PEM bundle for a private issuer CA.
	// Empty uses BROKER_CA_FILE/BROKER_CA_PEM, then the system roots.
	TrustedCA string
}

// IdentityVerifier exchanges bounded submission metadata with an external
// issuer and verifies the returned, pinned assertion. It holds no submission
// payloads and no Kubernetes credentials.
type IdentityVerifier struct {
	endpoint  string
	issuer    string
	audience  string
	token     string
	tokenFile string
	timeout   time.Duration
	client    *http.Client
	keys      atomic.Pointer[IdentityKeys]
	slots     chan struct{}
	stats     identityStats

	// newChallenge and now are test seams; production uses fresh random
	// challenges and the wall clock.
	newChallenge func() string
	now          func() time.Time
}

// identityRequest is the only thing the broker sends the issuer: a fresh
// challenge and bounded metadata (including a body digest). It carries no
// input bytes, environment values, credentials or plugin token.
type identityRequest struct {
	Challenge      string          `json:"challenge"`
	Namespace      string          `json:"namespace"`
	Pool           string          `json:"pool"`
	Workflow       api.WorkflowRef `json:"workflow"`
	Node           string          `json:"node"`
	Retry          int             `json:"retry"`
	Operation      string          `json:"operation"`
	Digest         string          `json:"digest"`
	ServiceAccount string          `json:"serviceAccount"`
	Template       string          `json:"template"`
	Creator        string          `json:"creator"`
}

// identityClaims is the assertion payload. The issuer derives the identity
// fields from its authoritative records; the broker compares every field
// with the submission it actually holds.
type identityClaims struct {
	Issuer    string `json:"iss"`
	Audience  string `json:"aud"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
	Nonce     string `json:"nonce"`

	Challenge      string          `json:"challenge"`
	Namespace      string          `json:"namespace"`
	Pool           string          `json:"pool"`
	Workflow       api.WorkflowRef `json:"workflow"`
	Node           string          `json:"node"`
	Retry          int             `json:"retry"`
	Operation      string          `json:"operation"`
	Digest         string          `json:"digest"`
	ServiceAccount string          `json:"serviceAccount"`
	Template       string          `json:"template"`
	Creator        string          `json:"creator"`
}

// identitySubmission is the broker's side of one verification: the values
// the assertion must match.
type identitySubmission struct {
	Namespace      string
	Pool           string
	Workflow       api.WorkflowRef
	Node           string
	Retry          int
	Operation      string
	Digest         string
	ServiceAccount string
	Template       string
	Creator        string
}

// identityGrant is a verified, not-yet-consumed assertion nonce.
type identityGrant struct {
	nonce   string
	expires time.Time
}

// NewIdentityVerifier validates the configuration and builds the HTTPS client
// used for issuer exchanges. A missing key, a non-HTTPS issuer or an
// out-of-range timeout is an error, so a broker configured for required
// verification fails closed at startup.
func NewIdentityVerifier(cfg IdentityConfig) (*IdentityVerifier, error) {
	u, err := url.Parse(cfg.Issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("BROKER_IDENTITY_ISSUER must be an HTTPS URL without user, query or fragment")
	}
	if cfg.Audience == "" || len(cfg.Audience) > maxIdentityAudience || strings.ContainsFunc(cfg.Audience, isControl) {
		return nil, fmt.Errorf("BROKER_IDENTITY_AUDIENCE must be 1 to %d bytes without control characters", maxIdentityAudience)
	}
	if cfg.Keys == nil || len(cfg.Keys.IDs()) == 0 {
		return nil, errors.New("BROKER_IDENTITY_KEY_FILE must name at least one Ed25519 key")
	}
	if len(cfg.Token) > maxIdentityTokenBytes || strings.ContainsFunc(cfg.Token, isControl) {
		return nil, errors.New("BROKER_IDENTITY_TOKEN_FILE must hold at most 4096 bytes without control characters")
	}
	if len(cfg.TokenFile) > maxIdentityTokenBytes || strings.ContainsFunc(cfg.TokenFile, isControl) {
		return nil, errors.New("BROKER_IDENTITY_TOKEN_FILE path is invalid")
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultIdentityTimeout
	}
	if timeout < minIdentityTimeout || timeout > maxIdentityTimeout {
		return nil, fmt.Errorf("BROKER_IDENTITY_TIMEOUT must be between %s and %s", minIdentityTimeout, maxIdentityTimeout)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ForceAttemptHTTP2 = true
	transport.TLSHandshakeTimeout = timeout
	if cfg.TrustedCA != "" {
		transport.TLSClientConfig, err = trust.FromPEM(cfg.TrustedCA)
	} else {
		// Use the same documented CA settings as the plugin and runner
		// clients, so a private issuer CA works without a code-level option.
		transport.TLSClientConfig, err = trust.Config()
	}
	if err != nil {
		return nil, errors.New("invalid identity issuer CA certificate")
	}
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	v := &IdentityVerifier{
		slots:        make(chan struct{}, 32),
		endpoint:     cfg.Issuer,
		issuer:       cfg.Issuer,
		audience:     cfg.Audience,
		token:        cfg.Token,
		tokenFile:    cfg.TokenFile,
		timeout:      timeout,
		client:       &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		newChallenge: func() string { return api.RandomHex(32) },
		now:          time.Now,
	}
	v.keys.Store(cfg.Keys)
	return v, nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

// ReloadKeys replaces the pinned key set, which is how an operator adds a
// new key before the issuer switches to it and removes the old one after.
// A nil or empty set is refused and leaves the current keys in place.
func (v *IdentityVerifier) ReloadKeys(keys *IdentityKeys) error {
	if keys == nil || len(keys.IDs()) == 0 {
		return errors.New("identity key set is empty")
	}
	v.keys.Store(keys)
	v.stats.reload.Store(time.Now().Unix())
	return nil
}

// bearer returns the credential for one exchange. A configured token file is
// read again every time, so external rotation needs no broker restart. An
// unreadable, empty, oversized or control-character replacement fails closed
// instead of retrying with a stale value or without authentication.
func (v *IdentityVerifier) bearer() (string, error) {
	if v.tokenFile == "" {
		return v.token, nil
	}
	f, err := os.Open(v.tokenFile)
	if err != nil {
		return "", errIdentityUnavailable
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxIdentityTokenBytes+1))
	if err != nil || len(raw) > maxIdentityTokenBytes {
		return "", errIdentityUnavailable
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || len(token) > maxIdentityTokenBytes || strings.ContainsFunc(token, isControl) {
		return "", errIdentityUnavailable
	}
	return token, nil
}

// verify exchanges metadata with the issuer, verifies the assertion against
// the pinned keys and returns the single-use nonce for durable consumption.
// The returned error is always errIdentityRejected or errIdentityUnavailable.
func (v *IdentityVerifier) verify(ctx context.Context, sub identitySubmission) (identityGrant, error) {
	challenge := v.newChallenge()
	if challenge == "" {
		return identityGrant{}, errIdentityRejected
	}
	req := identityRequest{
		Challenge:      challenge,
		Namespace:      sub.Namespace,
		Pool:           sub.Pool,
		Workflow:       sub.Workflow,
		Node:           sub.Node,
		Retry:          sub.Retry,
		Operation:      sub.Operation,
		Digest:         sub.Digest,
		ServiceAccount: sub.ServiceAccount,
		Template:       sub.Template,
		Creator:        sub.Creator,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return identityGrant{}, errIdentityRejected
	}
	bearer, err := v.bearer()
	if err != nil {
		return identityGrant{}, err
	}
	exchange, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(exchange, http.MethodPost, v.endpoint, bytes.NewReader(body))
	if err != nil {
		return identityGrant{}, errIdentityUnavailable
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	if bearer != "" {
		httpReq.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := v.client.Do(httpReq)
	if err != nil {
		return identityGrant{}, errIdentityUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	// 400/401/403/404/422 is a refusal or a broker misconfiguration, not an
	// outage: retrying will not make it succeed. Everything else the contract
	// does not define fails closed as unavailable or rejected, never as a
	// successful submit.
	switch {
	case res.StatusCode == http.StatusOK:
	case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
		return identityGrant{}, errIdentityUnavailable
	default:
		return identityGrant{}, errIdentityRejected
	}
	var response struct {
		Assertion string `json:"assertion"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxIdentityResponseBytes+1))
	if err != nil || exchange.Err() != nil {
		// A connection reset or a timeout after headers is still a provider outage,
		// even if the peer closes a chunked response cleanly right as the deadline expires.
		return identityGrant{}, errIdentityUnavailable
	}
	if len(raw) > maxIdentityResponseBytes {
		return identityGrant{}, errIdentityRejected
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&response) != nil || dec.Decode(new(any)) != io.EOF || response.Assertion == "" || len(response.Assertion) > maxIdentityResponseBytes {
		return identityGrant{}, errIdentityRejected
	}

	parsed, err := jose.ParseSignedCompact(response.Assertion, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil || len(parsed.Signatures) != 1 {
		return identityGrant{}, errIdentityRejected
	}
	// Only the compact serialization is accepted, and both the key ID and the
	// algorithm must be in the signed protected header, never an unsigned one.
	protected := parsed.Signatures[0].Protected
	if protected.KeyID == "" || protected.Algorithm != string(jose.EdDSA) {
		return identityGrant{}, errIdentityRejected
	}
	key, ok := v.keys.Load().PublicKey(protected.KeyID)
	if !ok {
		return identityGrant{}, errIdentityRejected
	}
	payload, err := parsed.Verify(key)
	if err != nil {
		return identityGrant{}, errIdentityRejected
	}
	var claims identityClaims
	if !exactIdentityJSON(payload, &claims, true) {
		return identityGrant{}, errIdentityRejected
	}
	if err := v.checkClaims(claims, sub, challenge); err != nil {
		return identityGrant{}, err
	}
	return identityGrant{nonce: claims.Nonce, expires: time.Unix(claims.ExpiresAt, 0)}, nil
}

// checkClaims compares every assertion field with the request the broker just
// made. Field names, not values, are all a rejection reveals.
func (v *IdentityVerifier) checkClaims(claims identityClaims, sub identitySubmission, challenge string) error {
	now := v.now()
	issued := time.Unix(claims.IssuedAt, 0)
	expires := time.Unix(claims.ExpiresAt, 0)
	switch {
	case claims.Issuer != v.issuer:
	case claims.Audience != v.audience:
	case claims.IssuedAt <= 0 || claims.ExpiresAt <= 0:
	case !expires.After(issued) || expires.Sub(issued) > maxIdentityLifetime:
	case issued.After(now.Add(identityClockSkew)):
	case !expires.After(now):
	case subtle.ConstantTimeCompare([]byte(claims.Challenge), []byte(challenge)) != 1:
	case !identityNoncePattern.MatchString(claims.Nonce):
	case claims.Namespace != sub.Namespace:
	case claims.Pool != sub.Pool:
	case claims.Workflow != sub.Workflow:
	case claims.Node != sub.Node:
	case claims.Retry != sub.Retry:
	case claims.Operation != sub.Operation:
	case claims.Digest != sub.Digest:
	case claims.ServiceAccount != sub.ServiceAccount:
	case claims.Template != sub.Template:
	case claims.Creator != sub.Creator:
	default:
		return nil
	}
	return errIdentityRejected
}

// verifyIdentity asks the external issuer about one validated submission and
// consumes the single-use assertion nonce before the caller may queue it. A
// server without a verifier keeps the legacy behaviour.
func (s *Server) verifyIdentity(ctx context.Context, body []byte, in submission) (result error) {
	if s.identity == nil {
		return nil
	}
	start := time.Now()
	defer func() { s.identity.stats.record(time.Since(start), result) }()
	grant, err := s.identity.verify(ctx, identitySubmission{
		Namespace:      s.namespace,
		Pool:           s.pool,
		Workflow:       in.Workflow,
		Node:           in.Node,
		Retry:          in.Retry,
		Operation:      in.OperationKey,
		Digest:         api.BodyHash(body),
		ServiceAccount: in.ServiceAccount,
		Template:       in.Template,
		Creator:        in.Creator,
	})
	if err != nil {
		return err
	}
	return s.consumeIdentityNonce(ctx, grant)
}

// ReloadIdentityKeys swaps the pinned issuer keys on SIGHUP. It is an error
// when this broker does not verify identities, so a key file cannot silently
// enable or disable verification.
func (s *Server) ReloadIdentityKeys(keys *IdentityKeys) error {
	if s.identity == nil {
		return errors.New("identity verification is disabled on this broker")
	}
	return s.identity.ReloadKeys(keys)
}

// consumeIdentityNonce records the assertion nonce at most once for this
// pool. The PostgreSQL primary key is shared by every replica, so an assertion
// replayed through another broker is rejected. An expired record may be
// replaced by a fresh assertion that happens to reuse the nonce.
func (s *Server) consumeIdentityNonce(ctx context.Context, grant identityGrant) error {
	// Keep the record at least until the assertion can no longer be accepted
	// under the clock-skew window, so an already-expired assertion cannot be
	// replayed while the broker still honours it.
	expires := grant.expires
	if floor := time.Now().Add(identityClockSkew); expires.Before(floor) {
		expires = floor
	}
	r, err := s.db.ExecContext(ctx, `INSERT INTO runner_broker_identity_nonces(scope,nonce,expires) VALUES($1,$2,$3)
		ON CONFLICT (scope,nonce) DO UPDATE SET expires=EXCLUDED.expires
		WHERE runner_broker_identity_nonces.expires <= clock_timestamp()`, s.scope, grant.nonce, expires)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errIdentityRejected
	}
	return nil
}
