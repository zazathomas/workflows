package broker

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// credentialKeyBytes is the only key length the credential store accepts (AES-256).
const credentialKeyBytes = 32

// DefaultKeyID is the key a legacy single-key configuration seals under, and
// so the key_id of every credential row written before keyrings existed.
const DefaultKeyID = "default"

// actorHeader names the operator behind a credential write. It is recorded as
// the credential's last writer.
const actorHeader = "X-Argo-Actor"

// credentialColumns lists the metadata of a credential. Values are stored
// separately and are never selected by a metadata query.
const credentialColumns = `name, keys, version, created_by, updated_by, created, updated, allowed_service_accounts, allowed_templates, key_id`

const (
	// maxAllowlistEntries bounds each allowlist of a credential.
	maxAllowlistEntries = 32
	// maxIdentityBytes bounds the service account, template and creator a
	// submission forwards: longer than any Kubernetes name.
	maxIdentityBytes = 253
	// rekeyBatch is how many credentials one rekey transaction re-seals, so
	// the scope lock is held briefly even when a KMS is called for each row.
	rekeyBatch = 16
	// maxRekeyBatches stops a rekey that cannot make progress, which a
	// KeyWrapper reporting an unstable key ID would otherwise loop on.
	maxRekeyBatches = 1024
)

var (
	// ErrCredentialKey rejects a key that is neither the base64 of 32 bytes nor 32 raw bytes.
	ErrCredentialKey = errors.New("credential key must be 32 bytes, base64 or raw")
	// errCredentialKeySize rejects a keyring key of the wrong length.
	errCredentialKeySize = errors.New("broker credential key must be 32 bytes")
	// errCredentialsUnavailable is returned by every credential operation on a broker started without a key.
	errCredentialsUnavailable = errors.New("runner credentials are not configured on this broker")
	// errCredentialLimit is returned when a scope already stores api.MaxCredentialsPerScope credentials.
	errCredentialLimit = errors.New("credential limit reached")
	// ErrInvalidCredential wraps every validation failure of a credential name, its entries or its allowlists.
	ErrInvalidCredential = errors.New("invalid credential")
	// keyIDPattern bounds a keyring key identifier.
	keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// DecodeCredentialKey accepts the standard base64 encoding of 32 bytes, or 32
// raw bytes, ignoring surrounding whitespace. Anything else is rejected,
// including an empty value: an empty key is a misconfiguration that must not
// silently disable the credential store.
func DecodeCredentialKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil && len(decoded) == credentialKeyBytes {
		return decoded, nil
	}
	if len(raw) == credentialKeyBytes {
		return []byte(raw), nil
	}
	return nil, ErrCredentialKey
}

// Keyring is the broker's local key-encryption keys, by identifier. New
// credentials are sealed under the current key and every key opens the rows
// that name it, so a rotation makes the new key current, keeps the old one
// until a rekey has moved its rows, and needs no restart.
type Keyring struct {
	current string
	keys    map[string][]byte
}

// NewKeyring builds a keyring from keys by identifier. Every key must be 32
// bytes and current must name one of them. Errors name keys, never values.
func NewKeyring(current string, keys map[string][]byte) (*Keyring, error) {
	if !keyIDPattern.MatchString(current) {
		return nil, fmt.Errorf("credential key ID %q must be 1 to 64 letters, digits, dots, dashes or underscores", current)
	}
	if len(keys) == 0 {
		return nil, errors.New("credential keyring is empty")
	}
	held := make(map[string][]byte, len(keys))
	for id, key := range keys {
		if !keyIDPattern.MatchString(id) {
			return nil, fmt.Errorf("credential key ID %q must be 1 to 64 letters, digits, dots, dashes or underscores", id)
		}
		if len(key) != credentialKeyBytes {
			return nil, fmt.Errorf("%w: key %q", errCredentialKeySize, id)
		}
		held[id] = key
	}
	if _, ok := held[current]; !ok {
		return nil, fmt.Errorf("credential keyring's current key %q is not defined", current)
	}
	return &Keyring{current: current, keys: held}, nil
}

// CurrentID names the key new credentials are sealed under.
func (k *Keyring) CurrentID() string { return k.current }

// ParseKeyring reads the content of BROKER_CREDENTIAL_KEY_FILE (or the legacy
// BROKER_CREDENTIAL_KEY), in either form:
//
//   - a JSON object: {"current":"k2","keys":{"k2":"<base64>","k1":"<base64>"}},
//     which lists every key the broker may read and names the one it writes with;
//   - one `id:base64` entry per line, the first being current (lines starting
//     with # are comments);
//   - a single base64 or raw 32-byte key, the legacy format, kept as DefaultKeyID.
//
// Keys never appear in an error.
func ParseKeyring(raw string) (*Keyring, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, ErrCredentialKey
	}
	if strings.HasPrefix(text, "{") {
		var doc struct {
			Current string            `json:"current"`
			Keys    map[string]string `json:"keys"`
		}
		if err := json.Unmarshal([]byte(text), &doc); err != nil {
			return nil, errors.New("credential keyring is not a valid JSON object")
		}
		keys := make(map[string][]byte, len(doc.Keys))
		for id, encoded := range doc.Keys {
			key, err := DecodeCredentialKey(encoded)
			if err != nil {
				return nil, fmt.Errorf("credential key %q: %w", id, err)
			}
			keys[id] = key
		}
		ring, err := NewKeyring(doc.Current, keys)
		if err != nil {
			return nil, err
		}
		return ring, nil
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil, ErrCredentialKey
	}
	if len(lines) == 1 && !strings.Contains(lines[0], ":") {
		key, err := DecodeCredentialKey(lines[0])
		if err != nil {
			return nil, err
		}
		return NewKeyring(DefaultKeyID, map[string][]byte{DefaultKeyID: key})
	}
	keys := make(map[string][]byte, len(lines))
	current := ""
	for _, line := range lines {
		id, encoded, ok := strings.Cut(line, ":")
		if !ok {
			return nil, errors.New("credential keyring lines must be id:base64")
		}
		key, err := DecodeCredentialKey(encoded)
		if err != nil {
			return nil, fmt.Errorf("credential key %q: %w", id, err)
		}
		if _, dup := keys[id]; dup {
			return nil, fmt.Errorf("credential keyring lists key %q twice", id)
		}
		keys[id] = key
		if current == "" {
			current = id
		}
	}
	return NewKeyring(current, keys)
}

// CredentialRecord is one credential with its plaintext entries. It exists
// only in memory: the database stores the entries encrypted.
type CredentialRecord struct {
	Name    string
	Entries []api.EnvVar
}

// CredentialMetadata is everything the admin API reveals about a credential.
// Values are never included.
type CredentialMetadata struct {
	Name      string    `json:"name"`
	Keys      []string  `json:"keys"`
	Version   int       `json:"version"`
	KeyID     string    `json:"keyId"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// AllowedServiceAccounts and AllowedTemplates restrict which workflows
	// may request the credential; empty means any workflow in the pool.
	AllowedServiceAccounts []string `json:"allowedServiceAccounts"`
	AllowedTemplates       []string `json:"allowedTemplates"`
}

// CredentialList is returned by GET /v1/admin/credentials.
type CredentialList struct {
	Credentials []CredentialMetadata `json:"credentials"`
}

// PutCredentialRequest is the body of PUT /v1/admin/credentials/{name} and
// what the CLI stores: the entries plus the allowlists that replace the
// stored ones (empty or omitted lists lift a restriction).
type PutCredentialRequest struct {
	Entries []api.EnvVar `json:"entries"`
	// AllowedServiceAccounts limits the credential to workflows whose
	// spec.serviceAccountName is one of them.
	AllowedServiceAccounts []string `json:"allowedServiceAccounts,omitempty"`
	// AllowedTemplates limits the credential to workflows started from a
	// WorkflowTemplate, ClusterWorkflowTemplate or CronWorkflow carrying one
	// of these names.
	AllowedTemplates []string `json:"allowedTemplates,omitempty"`
}

// rejectedJob is a permanent reason a job cannot receive the credentials it
// requested. The broker fails the job with the message instead of handing it
// out. The message never contains a value.
type rejectedJob struct {
	message string
}

func (e *rejectedJob) Error() string { return e.message }

// errCredentialNotCached reports a KMS-wrapped data key that is not in the
// in-memory cache. A claim, which must not reach the key management
// service under the pool lock, releases the lock and unwraps the key outside
// a transaction instead.
var errCredentialNotCached = errors.New("credential data key is not cached")

// sealedCredential is one credential row's encrypted columns.
type sealedCredential struct {
	// keyID names the keyring key or KMS key that sealed the row.
	keyID string
	// wrappedDEK holds the data key a KeyWrapper wrapped; nil when the
	// entries are sealed directly under a keyring key.
	wrappedDEK []byte
	nonce      []byte
	ciphertext []byte
}

const (
	// dekCacheTTL bounds how long an unwrapped KMS data key stays cached in
	// memory so hot claim paths avoid repeated KMS round-trips while keeping
	// revocation latency bounded.
	dekCacheTTL        = 2 * time.Minute
	dekCacheMaxEntries = 256
)

type dekCacheKey struct {
	name        string
	keyID       string
	wrappedHash [32]byte
}

type dekCacheEntry struct {
	aead    cipher.AEAD
	expires time.Time
}

// credentialCipher seals credential entries with AES-256-GCM. The associated
// data binds every ciphertext to its scope and name, so a stored row cannot
// be replayed under another credential or in another pool. Entries are sealed
// either directly under a keyring key (key_id names it) or, when a KeyWrapper
// is configured, under a random per-credential data key that the wrapper
// wraps; the keyring keys still open rows sealed before the switch.
type credentialCipher struct {
	scope   string
	keys    *Keyring
	aeads   map[string]cipher.AEAD
	wrapper KeyWrapper
	// scheduling receives remote wrap and unwrap latency for this pool. It is
	// nil for a cipher built outside a Server, such as in a unit test.
	scheduling *schedulingCounters

	dekMu    sync.RWMutex
	dekCache map[dekCacheKey]dekCacheEntry
}

// newCredentialCipher needs a keyring, a KeyWrapper or both.
func newCredentialCipher(scope string, keys *Keyring, wrapper KeyWrapper) (*credentialCipher, error) {
	c := &credentialCipher{scope: scope, wrapper: wrapper, dekCache: make(map[dekCacheKey]dekCacheEntry)}
	if keys != nil {
		c.keys = keys
		c.aeads = make(map[string]cipher.AEAD, len(keys.keys))
		for id, key := range keys.keys {
			aead, err := newAEAD(key)
			if err != nil {
				return nil, err
			}
			c.aeads[id] = aead
		}
	}
	if c.wrapper == nil && len(c.aeads) == 0 {
		return nil, errors.New("broker credential cipher needs a keyring or a KMS")
	}
	return c, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != credentialKeyBytes {
		return nil, errCredentialKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// currentKeyID is the key_id of a row sealed now: the KMS key in envelope
// mode, otherwise the keyring's current key.
func (c *credentialCipher) currentKeyID() string {
	if c.wrapper != nil {
		return c.wrapper.KeyID()
	}
	return c.keys.current
}

// envelope reports whether new rows are sealed under a wrapped data key.
func (c *credentialCipher) envelope() bool { return c.wrapper != nil }

// staleRows is the SQL predicate, over the credential columns, that selects
// rows not yet sealed under the current key: in envelope mode every row that
// is not wrapped by the KMS key, otherwise every envelope row and every row
// under another keyring key. $2 is the current key ID.
func (c *credentialCipher) staleRows() string {
	if c.envelope() {
		return `(wrapped_dek IS NULL OR key_id<>$2)`
	}
	return `(wrapped_dek IS NOT NULL OR key_id<>$2)`
}

// credentialCipher returns the broker's cipher, or errCredentialsUnavailable
// when the broker runs without a key.
func (s *Server) credentialCipher() (*credentialCipher, error) {
	if c := s.cipher.Load(); c != nil {
		return c, nil
	}
	return nil, errCredentialsUnavailable
}

// kms is the KeyWrapper the cipher was built with, which a keyring reload keeps.
func (s *Server) kms() KeyWrapper {
	if c := s.cipher.Load(); c != nil {
		return c.wrapper
	}
	return nil
}

// seal encrypts the record's entries under a fresh random nonce, under the
// current keyring key or, in envelope mode, under a new data key that the
// KeyWrapper wraps with the same associated data.
func (c *credentialCipher) seal(ctx context.Context, cred CredentialRecord) (sealedCredential, error) {
	plain, err := encodeEntries(cred.Entries)
	if err != nil {
		return sealedCredential{}, err
	}
	aad := c.aad(cred.Name)
	if !c.envelope() {
		nonce, ciphertext, err := gcmSeal(c.aeads[c.keys.current], plain, aad)
		if err != nil {
			return sealedCredential{}, err
		}
		return sealedCredential{keyID: c.keys.current, nonce: nonce, ciphertext: ciphertext}, nil
	}
	dek := make([]byte, credentialKeyBytes)
	if _, err = rand.Read(dek); err != nil {
		return sealedCredential{}, err
	}
	aead, err := newAEAD(dek)
	if err != nil {
		return sealedCredential{}, err
	}
	nonce, ciphertext, err := gcmSeal(aead, plain, aad)
	if err != nil {
		return sealedCredential{}, err
	}
	start := time.Now()
	wrapped, keyID, err := c.wrapper.Wrap(ctx, dek, aad)
	if c.scheduling != nil {
		c.scheduling.observeKMS(time.Since(start))
	}
	if err != nil {
		return sealedCredential{}, fmt.Errorf("wrap data key of credential %q: %w", cred.Name, err)
	}
	if len(wrapped) == 0 || keyID == "" {
		return sealedCredential{}, fmt.Errorf("wrap data key of credential %q: the KMS returned nothing", cred.Name)
	}
	return sealedCredential{keyID: keyID, wrappedDEK: wrapped, nonce: nonce, ciphertext: ciphertext}, nil
}

func gcmSeal(aead cipher.AEAD, plain, aad []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, aead.Seal(nil, nonce, plain, aad), nil
}

// cachedAEAD returns the AES-GCM cipher for a KMS-wrapped data key that an
// earlier unwrapAEAD cached and that has not expired, or
// errCredentialNotCached. It makes no remote call, so a claim may use it under
// the pool lock.
func (c *credentialCipher) cachedAEAD(_ context.Context, name, keyID string, wrappedDEK []byte) (cipher.AEAD, error) {
	c.dekMu.RLock()
	entry, ok := c.dekCache[dekCacheKey{name: name, keyID: keyID, wrappedHash: sha256.Sum256(wrappedDEK)}]
	c.dekMu.RUnlock()
	if !ok || !time.Now().Before(entry.expires) {
		return nil, errCredentialNotCached
	}
	return entry.aead, nil
}

// unwrapAEAD returns the AES-GCM cipher for a KMS-wrapped data key, caching
// successful unwraps for dekCacheTTL keyed by (name, keyID, sha256(wrappedDEK))
// so tampered ciphertexts or renamed rows never hit a cached entry.
func (c *credentialCipher) unwrapAEAD(ctx context.Context, name, keyID string, wrappedDEK []byte) (cipher.AEAD, error) {
	if c.wrapper == nil {
		return nil, fmt.Errorf("decrypt credential %q: sealed by KMS key %q but no BROKER_CREDENTIAL_KMS is configured", name, keyID)
	}
	cacheKey := dekCacheKey{name: name, keyID: keyID, wrappedHash: sha256.Sum256(wrappedDEK)}
	now := time.Now()
	c.dekMu.RLock()
	if entry, ok := c.dekCache[cacheKey]; ok && now.Before(entry.expires) {
		c.dekMu.RUnlock()
		return entry.aead, nil
	}
	c.dekMu.RUnlock()

	aad := c.aad(name)
	start := time.Now()
	dek, err := c.wrapper.Unwrap(ctx, wrappedDEK, keyID, aad)
	if c.scheduling != nil {
		c.scheduling.observeKMS(time.Since(start))
	}
	if err != nil {
		return nil, fmt.Errorf("unwrap data key of credential %q: %w", name, err)
	}
	aead, err := newAEAD(dek)
	if err != nil {
		return nil, fmt.Errorf("decrypt credential %q: malformed data key", name)
	}
	c.dekMu.Lock()
	if c.dekCache == nil {
		c.dekCache = make(map[dekCacheKey]dekCacheEntry)
	}
	if len(c.dekCache) >= dekCacheMaxEntries {
		for k, v := range c.dekCache {
			if !now.Before(v.expires) {
				delete(c.dekCache, k)
			}
		}
		if len(c.dekCache) >= dekCacheMaxEntries {
			clear(c.dekCache)
		}
	}
	c.dekCache[cacheKey] = dekCacheEntry{aead: aead, expires: now.Add(dekCacheTTL)}
	c.dekMu.Unlock()
	return aead, nil
}

func (c *credentialCipher) invalidateDEK(name string) {
	c.dekMu.Lock()
	for k := range c.dekCache {
		if k.name == name {
			delete(c.dekCache, k)
		}
	}
	c.dekMu.Unlock()
}

func (c *credentialCipher) clearDEKCache() {
	c.dekMu.Lock()
	clear(c.dekCache)
	c.dekMu.Unlock()
}

// keySource yields the AES-GCM cipher for a KMS-wrapped data key: it is
// unwrapAEAD, or cachedAEAD where a remote call is not allowed.
type keySource func(ctx context.Context, name, keyID string, wrappedDEK []byte) (cipher.AEAD, error)

// open decrypts and decodes the entries of one row. It fails when the key
// that sealed the row is no longer available, when the scope or the name
// differs from the ones used to seal, or when the stored nonce, wrapped data
// key or ciphertext is malformed. Errors name the credential and the key,
// never a value.
func (c *credentialCipher) open(ctx context.Context, name string, row sealedCredential) ([]api.EnvVar, error) {
	return c.openWith(ctx, name, row, c.unwrapAEAD)
}

// openCached is open for a claim, which holds the pool lock: a wrapped data
// key is used only if unwrapAEAD has already cached it, so decrypting never
// calls the key management service. A credential replaced or re-sealed since
// the claim unwrapped it is errCredentialNotCached.
func (c *credentialCipher) openCached(ctx context.Context, name string, row sealedCredential) ([]api.EnvVar, error) {
	return c.openWith(ctx, name, row, c.cachedAEAD)
}

func (c *credentialCipher) openWith(ctx context.Context, name string, row sealedCredential, key keySource) ([]api.EnvVar, error) {
	aad := c.aad(name)
	var aead cipher.AEAD
	if len(row.wrappedDEK) > 0 {
		var err error
		if aead, err = key(ctx, name, row.keyID, row.wrappedDEK); err != nil {
			return nil, err
		}
	} else {
		if row.keyID == "" {
			// A row written before key_id existed carries the column default,
			// which is DefaultKeyID; older binaries may have stored nothing.
			row.keyID = DefaultKeyID
		}
		if aead = c.aeads[row.keyID]; aead == nil {
			return nil, fmt.Errorf("decrypt credential %q: key %q is not in the credential keyring", name, row.keyID)
		}
	}
	// GCM panics on a wrong nonce length; the nonce comes from the database.
	if len(row.nonce) != aead.NonceSize() {
		return nil, fmt.Errorf("decrypt credential %q: malformed nonce", name)
	}
	plain, err := aead.Open(nil, row.nonce, row.ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt credential %q: %w", name, err)
	}
	var entries []api.EnvVar
	if err = json.Unmarshal(plain, &entries); err != nil {
		return nil, fmt.Errorf("decode credential %q: %w", name, err)
	}
	return entries, nil
}

func (c *credentialCipher) aad(name string) []byte { return []byte(c.scope + "/" + name) }

// encodeEntries serialises entries with only their names and values. The
// Secret and Credential markers are assigned by the broker when it injects
// the entries into a claim, so they are never persisted.
func encodeEntries(entries []api.EnvVar) ([]byte, error) {
	plain := make([]api.EnvVar, len(entries))
	for i, e := range entries {
		plain[i] = api.EnvVar{Name: e.Name, Value: e.Value}
	}
	return json.Marshal(plain)
}

func invalidCredentialf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidCredential}, args...)...)
}

// validateCredentialName checks a credential name: a DNS label of at most 32
// characters. The names a job requests are checked by api.RunnerTemplate.Validate.
func validateCredentialName(name string) error {
	if len(name) > 32 || len(validation.IsDNS1123Label(name)) != 0 {
		return fmt.Errorf("credential name %q is not a DNS label of at most 32 characters", name)
	}
	return nil
}

// validateAllowlist checks one allowlist of a credential: at most
// maxAllowlistEntries distinct DNS subdomains. Entries are identities an
// operator types, not secrets, so an error may name them.
func validateAllowlist(cred, noun string, list []string) error {
	if len(list) > maxAllowlistEntries {
		return invalidCredentialf("credential %q lists at most %d allowed %ss", cred, maxAllowlistEntries, noun)
	}
	seen := make(map[string]bool, len(list))
	for _, v := range list {
		switch {
		case seen[v]:
			return invalidCredentialf("credential %q lists allowed %s %q twice", cred, noun, v)
		case len(validation.IsDNS1123Subdomain(v)) != 0:
			return invalidCredentialf("credential %q has an invalid allowed %s %q", cred, noun, v)
		}
		seen[v] = true
	}
	return nil
}

// validateCredential checks a credential before it is stored. Failures wrap
// ErrInvalidCredential and never include a value.
func validateCredential(name string, req PutCredentialRequest) error {
	if err := validateCredentialName(name); err != nil {
		return invalidCredentialf("%v", err)
	}
	entries := req.Entries
	if len(entries) == 0 || len(entries) > api.MaxEnvVars {
		return invalidCredentialf("credential %q must define between 1 and %d entries", name, api.MaxEnvVars)
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !api.ValidEnvVarName(e.Name) {
			return invalidCredentialf("credential %q has an invalid environment variable name %q", name, e.Name)
		}
		if seen[e.Name] {
			return invalidCredentialf("credential %q defines environment variable %q twice", name, e.Name)
		}
		seen[e.Name] = true
		if e.SecretKeyRef != nil {
			return invalidCredentialf("credential %q entry %q must set a value, not secretKeyRef", name, e.Name)
		}
		if len(e.Value) > api.MaxEnvValueBytes {
			return invalidCredentialf("credential %q entry %q value exceeds %d bytes", name, e.Name, api.MaxEnvValueBytes)
		}
	}
	plain, err := encodeEntries(entries)
	if err != nil {
		return invalidCredentialf("%v", err)
	}
	if len(plain) > api.MaxCredentialBytes {
		return invalidCredentialf("credential %q exceeds the %d byte limit", name, api.MaxCredentialBytes)
	}
	if err = validateAllowlist(name, "service account", req.AllowedServiceAccounts); err != nil {
		return err
	}
	return validateAllowlist(name, "template", req.AllowedTemplates)
}

// credentialAllowed reports whether a submission may use a credential with
// the given allowlists. An empty list imposes no restriction. The error names
// the credential and the restriction that failed, never an identity: the
// service account or template of a workflow is not the broker's to disclose.
func credentialAllowed(meta CredentialMetadata, in *submission) error {
	if len(meta.AllowedServiceAccounts) > 0 && !containsString(meta.AllowedServiceAccounts, in.ServiceAccount) {
		return invalidf("credential %q may only be requested by workflows running as one of its allowed service accounts", meta.Name)
	}
	if len(meta.AllowedTemplates) > 0 && !containsString(meta.AllowedTemplates, in.Template) {
		return invalidf("credential %q may only be requested by workflows started from one of its allowed templates", meta.Name)
	}
	return nil
}

func containsString(list []string, v string) bool {
	for _, e := range list {
		if e == v {
			return true
		}
	}
	return false
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanCredential(row scanner) (CredentialMetadata, error) {
	var (
		meta                CredentialMetadata
		keys, accounts, tpl []string
	)
	if err := row.Scan(&meta.Name, pgArray(&keys), &meta.Version, &meta.CreatedBy, &meta.UpdatedBy, &meta.CreatedAt, &meta.UpdatedAt, pgArray(&accounts), pgArray(&tpl), &meta.KeyID); err != nil {
		return CredentialMetadata{}, err
	}
	meta.Keys, meta.AllowedServiceAccounts, meta.AllowedTemplates = keys, accounts, tpl
	for _, list := range []*[]string{&meta.Keys, &meta.AllowedServiceAccounts, &meta.AllowedTemplates} {
		if *list == nil {
			*list = []string{}
		}
	}
	meta.CreatedAt, meta.UpdatedAt = meta.CreatedAt.UTC(), meta.UpdatedAt.UTC()
	return meta, nil
}

// ListCredentials returns the metadata of every credential in this scope.
func (s *Server) ListCredentials(ctx context.Context) (CredentialList, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+credentialColumns+` FROM runner_broker_credentials WHERE scope=$1 ORDER BY name`, s.scope)
	if err != nil {
		return CredentialList{}, err
	}
	defer func() { _ = rows.Close() }()
	list := CredentialList{Credentials: []CredentialMetadata{}}
	for rows.Next() {
		meta, err := scanCredential(rows)
		if err != nil {
			return CredentialList{}, err
		}
		list.Credentials = append(list.Credentials, meta)
	}
	return list, rows.Err()
}

// GetCredential returns the metadata of one credential, or errNotFound.
func (s *Server) GetCredential(ctx context.Context, name string) (CredentialMetadata, error) {
	meta, err := scanCredential(s.db.QueryRowContext(ctx, `SELECT `+credentialColumns+` FROM runner_broker_credentials WHERE scope=$1 AND name=$2`, s.scope, name))
	if errors.Is(err, sql.ErrNoRows) {
		return CredentialMetadata{}, errNotFound
	}
	return meta, err
}

// PutCredential creates or replaces a credential and returns its metadata. A
// replace increments the version, keeps the creation metadata and replaces
// the allowlists; the next claim of a job requesting the credential receives
// the new values.
func (s *Server) PutCredential(ctx context.Context, name string, req PutCredentialRequest, actor string) (CredentialMetadata, error) {
	if err := validateCredential(name, req); err != nil {
		return CredentialMetadata{}, err
	}
	c, err := s.credentialCipher()
	if err != nil {
		return CredentialMetadata{}, err
	}
	row, err := c.seal(ctx, CredentialRecord{Name: name, Entries: req.Entries})
	if err != nil {
		return CredentialMetadata{}, err
	}
	keys := make([]string, len(req.Entries))
	for i, e := range req.Entries {
		keys[i] = e.Name
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CredentialMetadata{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.lock(ctx, tx); err != nil {
		return CredentialMetadata{}, err
	}
	// The scope lock serialises writers, so the limit check and the upsert
	// cannot interleave with another PutCredential or a rekey.
	var count int
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(name=$2), false) FROM runner_broker_credentials WHERE scope=$1`, s.scope, name).Scan(&count, &exists); err != nil {
		return CredentialMetadata{}, err
	}
	if !exists && count >= api.MaxCredentialsPerScope {
		return CredentialMetadata{}, errCredentialLimit
	}
	meta, err := scanCredential(tx.QueryRowContext(ctx, `INSERT INTO runner_broker_credentials(scope,name,nonce,ciphertext,keys,created_by,updated_by,allowed_service_accounts,allowed_templates,key_id,wrapped_dek)
	VALUES($1,$2,$3,$4,$5,$6,$6,$7,$8,$9,$10)
	ON CONFLICT(scope,name) DO UPDATE SET version=runner_broker_credentials.version+1, nonce=EXCLUDED.nonce, ciphertext=EXCLUDED.ciphertext,
	keys=EXCLUDED.keys, updated_by=EXCLUDED.updated_by, updated=clock_timestamp(), allowed_service_accounts=EXCLUDED.allowed_service_accounts,
	allowed_templates=EXCLUDED.allowed_templates, key_id=EXCLUDED.key_id, wrapped_dek=EXCLUDED.wrapped_dek
	RETURNING `+credentialColumns, s.scope, name, row.nonce, row.ciphertext, textArray(keys), trimMeta(actor), textArray(req.AllowedServiceAccounts), textArray(req.AllowedTemplates), row.keyID, row.wrappedDEK))
	if err != nil {
		return CredentialMetadata{}, err
	}
	// The write and the event recording it commit together; the detail names
	// the version and the key that sealed it, never an entry or a value.
	attr := auditAttributionFrom(ctx)
	if err = recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opCredentialPut, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: trimMeta(actor), correlation: attr.correlation, target: name,
		detail: fmt.Sprintf("version %d, key %s", meta.Version, meta.KeyID),
	}); err != nil {
		return CredentialMetadata{}, err
	}
	if err = tx.Commit(); err != nil {
		return CredentialMetadata{}, err
	}
	c.invalidateDEK(name)
	return meta, nil
}

// DeleteCredential removes a credential, or returns errNotFound.
func (s *Server) DeleteCredential(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.lock(ctx, tx); err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, `DELETE FROM runner_broker_credentials WHERE scope=$1 AND name=$2`, s.scope, name)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errNotFound
	}
	attr := auditAttributionFrom(ctx)
	if err := recordAuditEvent(ctx, tx, s.scope, auditEvent{
		operation: opCredentialDelete, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, target: name,
	}); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if c := s.cipher.Load(); c != nil {
		c.invalidateDEK(name)
	}
	return nil
}

// RekeyCredentials re-seals every credential in this scope that is not yet
// sealed under the current key: the keyring's current key, or the KMS in
// envelope mode (which also moves rows sealed under keyring keys). It works
// in batches under the scope lock while the broker keeps serving, and returns
// how many credentials moved. A row whose key the broker no longer holds
// stops it with an error that names the credential.
func (s *Server) RekeyCredentials(ctx context.Context) (int, error) {
	moved, err := s.rekeyCredentials(ctx)
	attr := auditAttributionFrom(ctx)
	e := auditEvent{
		operation: opCredentialRekey, outcome: outcomeSuccess, identity: identityBrokerAdmin,
		actor: attr.actor, correlation: attr.correlation, detail: fmt.Sprintf("moved %d", moved),
	}
	if err != nil {
		// A partial rekey is a failure, never a success; the event says how
		// many rows moved before it stopped, with a fixed reason.
		e.outcome = outcomeFailed
		e.reason = "credential re-encryption stopped; some rows may still use an earlier key"
		_ = s.recordEvent(ctx, e)
		return moved, err
	}
	if err := s.recordEvent(ctx, e); err != nil {
		return moved, fmt.Errorf("credentials were re-encrypted but the audit event could not be recorded: %w", err)
	}
	return moved, nil
}

func (s *Server) rekeyCredentials(ctx context.Context) (int, error) {
	c, err := s.credentialCipher()
	if err != nil {
		return 0, err
	}
	current, stale := c.currentKeyID(), c.staleRows()
	var moved int
	for range maxRekeyBatches {
		n, done, err := s.rekeyBatch(ctx, c, current, stale)
		if err != nil {
			return moved, err
		}
		moved += n
		if done {
			c.clearDEKCache()
			return moved, nil
		}
	}
	return moved, fmt.Errorf("rekey did not converge on key %q", current)
}

// rekeyBatch re-seals up to rekeyBatch stale rows in one transaction and
// reports whether none are left.
func (s *Server) rekeyBatch(ctx context.Context, c *credentialCipher, current, stale string) (int, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.lock(ctx, tx); err != nil {
		return 0, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, key_id, wrapped_dek, nonce, ciphertext FROM runner_broker_credentials
	WHERE scope=$1 AND `+stale+` ORDER BY name LIMIT $3 FOR UPDATE`, s.scope, current, rekeyBatch)
	if err != nil {
		return 0, false, err
	}
	type staleRow struct {
		name string
		sealedCredential
	}
	var found []staleRow
	for rows.Next() {
		var r staleRow
		if err = rows.Scan(&r.name, &r.keyID, &r.wrappedDEK, &r.nonce, &r.ciphertext); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		found = append(found, r)
	}
	if err = rows.Close(); err != nil {
		return 0, false, err
	}
	if len(found) == 0 {
		return 0, true, tx.Commit()
	}
	for _, r := range found {
		entries, err := c.open(ctx, r.name, r.sealedCredential)
		if err != nil {
			return 0, false, err
		}
		sealed, err := c.seal(ctx, CredentialRecord{Name: r.name, Entries: entries})
		if err != nil {
			return 0, false, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE runner_broker_credentials SET key_id=$3, wrapped_dek=$4, nonce=$5, ciphertext=$6 WHERE scope=$1 AND name=$2`, s.scope, r.name, sealed.keyID, sealed.wrappedDEK, sealed.nonce, sealed.ciphertext); err != nil {
			return 0, false, err
		}
	}
	return len(found), len(found) < rekeyBatch, tx.Commit()
}

// checkCredentialAccess fails a submission that requests a credential whose
// allowlists exclude it, so the step fails before it is queued. A credential
// that does not exist is left to claim time, which reports it for jobs that
// were queued before the credential was deleted.
func (s *Server) checkCredentialAccess(ctx context.Context, in *submission) error {
	rows, err := s.db.QueryContext(ctx, `SELECT `+credentialColumns+` FROM runner_broker_credentials WHERE scope=$1 AND name=ANY($2)`, s.scope, textArray(in.Credentials))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		meta, err := scanCredential(rows)
		if err != nil {
			return err
		}
		if err = credentialAllowed(meta, in); err != nil {
			return err
		}
	}
	return rows.Err()
}

// prewarmCredentials unwraps KMS-wrapped DEKs for the requested credentials
// outside any DB transaction or pool lock, so claim() hits the in-memory DEK
// cache in microseconds rather than holding the pool advisory lock across
// remote KMS round-trips. A database error is returned as it is; a data key
// the service does not return is a *credentialUnavailable naming the row
// that failed.
func (s *Server) prewarmCredentials(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	c := s.cipher.Load()
	if c == nil || c.wrapper == nil {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name, version, key_id, wrapped_dek FROM runner_broker_credentials WHERE scope=$1 AND name=ANY($2) AND wrapped_dek IS NOT NULL`, s.scope, textArray(names))
	if err != nil {
		return err
	}
	type wrappedRow struct {
		name, keyID string
		version     int
		wrappedDEK  []byte
	}
	var pending []wrappedRow
	for rows.Next() {
		var r wrappedRow
		if err := rows.Scan(&r.name, &r.version, &r.keyID, &r.wrappedDEK); err != nil {
			_ = rows.Close()
			return err
		}
		if len(r.wrappedDEK) > 0 {
			pending = append(pending, r)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range pending {
		if _, err := c.unwrapAEAD(ctx, r.name, r.keyID, r.wrappedDEK); err != nil {
			return &credentialUnavailable{reason: blockedReasonProvider, name: r.name, version: r.version, keyID: r.keyID, wrapped: r.wrappedDEK, cause: err}
		}
	}
	return nil
}

// resolveCredentials decrypts the requested credentials inside tx, in the
// order they were requested, and returns their entries tagged as secrets. Two
// requested credentials must not define the same environment variable, and
// each credential's allowlists must admit the submission. A claim passes
// cached=true, which reads a wrapped data key from the cache alone: a
// credential replaced since the claim prewarmed it then returns
// errCredentialNotCached, and a row that cannot be decrypted a
// *credentialUnavailable naming it.
func (s *Server) resolveCredentials(ctx context.Context, tx *sql.Tx, in *submission, cached bool) ([]api.EnvVar, error) {
	c, err := s.credentialCipher()
	if err != nil {
		return nil, &rejectedJob{err.Error()}
	}
	key := c.unwrapAEAD
	if cached {
		key = c.cachedAEAD
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, version, key_id, wrapped_dek, nonce, ciphertext, allowed_service_accounts, allowed_templates
	FROM runner_broker_credentials WHERE scope=$1 AND name=ANY($2)`, s.scope, textArray(in.Credentials))
	if err != nil {
		return nil, err
	}
	type storedCredential struct {
		name    string
		version int
		sealedCredential
		meta CredentialMetadata
	}
	stored := map[string]storedCredential{}
	for rows.Next() {
		var cred storedCredential
		if err = rows.Scan(&cred.name, &cred.version, &cred.keyID, &cred.wrappedDEK, &cred.nonce, &cred.ciphertext, pgArray(&cred.meta.AllowedServiceAccounts), pgArray(&cred.meta.AllowedTemplates)); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cred.meta.Name = cred.name
		stored[cred.name] = cred
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	entries := make([]api.EnvVar, 0, len(in.Credentials))
	seen := make(map[string]bool, len(in.Credentials))
	for _, name := range in.Credentials {
		cred, ok := stored[name]
		if !ok {
			return nil, &rejectedJob{fmt.Sprintf("credential %q is not registered for this pool", name)}
		}
		// A job queued before an allowlist was tightened is held to it too.
		if err = credentialAllowed(cred.meta, in); err != nil {
			return nil, &rejectedJob{err.Error()}
		}
		decoded, err := c.openWith(ctx, name, cred.sealedCredential, key)
		if err != nil {
			if errors.Is(err, errCredentialNotCached) {
				return nil, err
			}
			return nil, &credentialUnavailable{reason: blockedReasonKey, name: name, version: cred.version, keyID: cred.keyID, wrapped: cred.wrappedDEK, cause: err}
		}
		for _, e := range decoded {
			if seen[e.Name] {
				return nil, &rejectedJob{fmt.Sprintf("credentials define environment variable %q twice", e.Name)}
			}
			seen[e.Name] = true
			entries = append(entries, api.EnvVar{Name: e.Name, Value: e.Value, Secret: true, Credential: name})
		}
	}
	return entries, nil
}

// injectCredentials appends the entries of the credentials a job requested
// to the job's environment as secrets. A job-supplied variable with the same
// name as a credential entry is dropped: the credential value always wins.
// The returned error is a *rejectedJob when the request can never be
// satisfied; the job must then be failed rather than handed out. It is
// errCredentialNotCached when a data key must be unwrapped before the job can
// be claimed, and a *credentialUnavailable when a stored row cannot be read.
func (s *Server) injectCredentials(ctx context.Context, tx *sql.Tx, job *api.JobSpec, in *submission) error {
	entries, err := s.resolveCredentials(ctx, tx, in, true)
	if err != nil {
		return err
	}
	injected := make(map[string]bool, len(entries))
	for _, e := range entries {
		injected[e.Name] = true
	}
	env := make([]api.EnvVar, 0, len(job.Task.Env)+len(entries))
	for _, e := range job.Task.Env {
		if !injected[e.Name] {
			env = append(env, e)
		}
	}
	if len(env)+len(entries) > api.MaxEnvVars {
		return &rejectedJob{fmt.Sprintf("job exceeds the %d environment variable limit with credentials", api.MaxEnvVars)}
	}
	job.Task.Env = append(env, entries...)
	job.Credentials = in.Credentials
	return nil
}
