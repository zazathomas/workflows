package broker

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

// credentialKeyBytes is the only key length the credential store accepts (AES-256).
const credentialKeyBytes = 32

// actorHeader names the operator behind a credential write. It is recorded as
// the credential's last writer.
const actorHeader = "X-Argo-Actor"

// credentialColumns lists the metadata of a credential. Values are stored
// separately and are never selected by a metadata query.
const credentialColumns = `name, keys, version, created_by, updated_by, created, updated`

var (
	// errCredentialKeySize rejects a Config.CredentialKey of the wrong length.
	errCredentialKeySize = errors.New("broker credential key must be 32 bytes")
	// errCredentialsUnavailable is returned by every credential operation on a broker started without a key.
	errCredentialsUnavailable = errors.New("runner credentials are not configured on this broker")
	// errCredentialLimit is returned when a scope already stores api.MaxCredentialsPerScope credentials.
	errCredentialLimit = errors.New("credential limit reached")
	// errInvalidCredential wraps every validation failure of a credential name or its entries.
	errInvalidCredential = errors.New("invalid credential")
)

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
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedBy string    `json:"updatedBy,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// CredentialList is returned by GET /v1/admin/credentials.
type CredentialList struct {
	Credentials []CredentialMetadata `json:"credentials"`
}

// PutCredentialRequest is the body of PUT /v1/admin/credentials/{name}.
type PutCredentialRequest struct {
	Entries []api.EnvVar `json:"entries"`
}

// rejectedJob is a permanent reason a job cannot receive the credentials it
// requested. The broker fails the job with the message instead of handing it
// out. The message never contains a value.
type rejectedJob struct {
	message string
}

func (e *rejectedJob) Error() string { return e.message }

// credentialCipher seals credential entries with AES-256-GCM. The associated
// data binds every ciphertext to its scope and name, so a stored row cannot
// be replayed under another credential or in another pool.
type credentialCipher struct {
	scope string
	aead  cipher.AEAD
}

func newCredentialCipher(scope string, key []byte) (*credentialCipher, error) {
	if len(key) != credentialKeyBytes {
		return nil, errCredentialKeySize
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &credentialCipher{scope: scope, aead: aead}, nil
}

// credentialCipher returns the broker's cipher, or errCredentialsUnavailable
// when the broker runs without a key.
func (s *Server) credentialCipher() (*credentialCipher, error) {
	if s.cipher == nil {
		return nil, errCredentialsUnavailable
	}
	return s.cipher, nil
}

// seal encrypts the record's entries under a fresh random nonce.
func (c *credentialCipher) seal(cred CredentialRecord) (nonce, ciphertext []byte, err error) {
	plain, err := encodeEntries(cred.Entries)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, c.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, c.aead.Seal(nil, nonce, plain, c.aad(cred.Name)), nil
}

// open decrypts and decodes the entries stored under name. It fails when the
// key, the scope or the name differs from the ones used to seal, or when the
// stored nonce or ciphertext is malformed.
func (c *credentialCipher) open(name string, nonce, ciphertext []byte) ([]api.EnvVar, error) {
	// GCM panics on a wrong nonce length; the nonce comes from the database.
	if len(nonce) != c.aead.NonceSize() {
		return nil, fmt.Errorf("decrypt credential %q: malformed nonce", name)
	}
	plain, err := c.aead.Open(nil, nonce, ciphertext, c.aad(name))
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
	return fmt.Errorf("%w: "+format, append([]any{errInvalidCredential}, args...)...)
}

// validateCredentialName checks a credential name: a DNS label of at most 32
// characters.
func validateCredentialName(name string) error {
	if len(name) > 32 || len(validation.IsDNS1123Label(name)) != 0 {
		return fmt.Errorf("credential name %q is not a DNS label of at most 32 characters", name)
	}
	return nil
}

// validateCredentialNames checks the credential names a job requests: DNS
// labels of at most 32 characters, unique, and at most api.MaxCredentialsPerJob.
func validateCredentialNames(names []string) error {
	if len(names) > api.MaxCredentialsPerJob {
		return fmt.Errorf("%d credentials exceeds the limit of %d", len(names), api.MaxCredentialsPerJob)
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if err := validateCredentialName(name); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("credential %q is listed twice", name)
		}
		seen[name] = true
	}
	return nil
}

// validateCredential checks a credential before it is stored. Failures wrap
// errInvalidCredential and never include a value.
func validateCredential(name string, entries []api.EnvVar) error {
	if err := validateCredentialName(name); err != nil {
		return invalidCredentialf("%v", err)
	}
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
	return nil
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanCredential(row scanner) (CredentialMetadata, error) {
	var (
		meta CredentialMetadata
		keys []string
	)
	if err := row.Scan(&meta.Name, pgArray(&keys), &meta.Version, &meta.CreatedBy, &meta.UpdatedBy, &meta.CreatedAt, &meta.UpdatedAt); err != nil {
		return CredentialMetadata{}, err
	}
	meta.Keys = keys
	if meta.Keys == nil {
		meta.Keys = []string{}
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
// replace increments the version and keeps the creation metadata; the next
// claim of a job requesting the credential receives the new values.
func (s *Server) PutCredential(ctx context.Context, name string, entries []api.EnvVar, actor string) (CredentialMetadata, error) {
	if err := validateCredential(name, entries); err != nil {
		return CredentialMetadata{}, err
	}
	c, err := s.credentialCipher()
	if err != nil {
		return CredentialMetadata{}, err
	}
	nonce, ciphertext, err := c.seal(CredentialRecord{Name: name, Entries: entries})
	if err != nil {
		return CredentialMetadata{}, err
	}
	keys := make([]string, len(entries))
	for i, e := range entries {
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
	// cannot interleave with another PutCredential.
	var count int
	var exists bool
	if err = tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(name=$2), false) FROM runner_broker_credentials WHERE scope=$1`, s.scope, name).Scan(&count, &exists); err != nil {
		return CredentialMetadata{}, err
	}
	if !exists && count >= api.MaxCredentialsPerScope {
		return CredentialMetadata{}, errCredentialLimit
	}
	meta, err := scanCredential(tx.QueryRowContext(ctx, `INSERT INTO runner_broker_credentials(scope,name,nonce,ciphertext,keys,created_by,updated_by) VALUES($1,$2,$3,$4,$5,$6,$6)
	ON CONFLICT(scope,name) DO UPDATE SET version=runner_broker_credentials.version+1, nonce=EXCLUDED.nonce, ciphertext=EXCLUDED.ciphertext,
	keys=EXCLUDED.keys, updated_by=EXCLUDED.updated_by, updated=clock_timestamp()
	RETURNING `+credentialColumns, s.scope, name, nonce, ciphertext, textArray(keys), trimMeta(actor)))
	if err != nil {
		return CredentialMetadata{}, err
	}
	return meta, tx.Commit()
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
	return tx.Commit()
}

// RotateCredentialKey re-encrypts every credential in this scope under
// newKey in one transaction. A running broker keeps the key it started with,
// so it must be restarted with the new key afterwards.
func (s *Server) RotateCredentialKey(ctx context.Context, newKey []byte) error {
	current, err := s.credentialCipher()
	if err != nil {
		return err
	}
	next, err := newCredentialCipher(s.scope, newKey)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = s.lock(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, nonce, ciphertext FROM runner_broker_credentials WHERE scope=$1 FOR UPDATE`, s.scope)
	if err != nil {
		return err
	}
	type sealed struct {
		name              string
		nonce, ciphertext []byte
	}
	var stored []sealed
	for rows.Next() {
		var cred sealed
		if err = rows.Scan(&cred.name, &cred.nonce, &cred.ciphertext); err != nil {
			_ = rows.Close()
			return err
		}
		stored = append(stored, cred)
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, cred := range stored {
		entries, err := current.open(cred.name, cred.nonce, cred.ciphertext)
		if err != nil {
			return err
		}
		nonce, ciphertext, err := next.seal(CredentialRecord{Name: cred.name, Entries: entries})
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE runner_broker_credentials SET nonce=$3, ciphertext=$4 WHERE scope=$1 AND name=$2`, s.scope, cred.name, nonce, ciphertext); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// resolveCredentials decrypts the requested credentials inside tx, in the
// order they were requested, and returns their entries tagged as secrets. Two
// requested credentials must not define the same environment variable.
func (s *Server) resolveCredentials(ctx context.Context, tx *sql.Tx, names []string) ([]api.EnvVar, error) {
	c, err := s.credentialCipher()
	if err != nil {
		return nil, &rejectedJob{err.Error()}
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, nonce, ciphertext FROM runner_broker_credentials WHERE scope=$1 AND name=ANY($2)`, s.scope, textArray(names))
	if err != nil {
		return nil, err
	}
	type sealed struct {
		nonce, ciphertext []byte
	}
	stored := map[string]sealed{}
	for rows.Next() {
		var name string
		var cred sealed
		if err = rows.Scan(&name, &cred.nonce, &cred.ciphertext); err != nil {
			_ = rows.Close()
			return nil, err
		}
		stored[name] = cred
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	entries := make([]api.EnvVar, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		cred, ok := stored[name]
		if !ok {
			return nil, &rejectedJob{fmt.Sprintf("credential %q is not registered for this pool", name)}
		}
		decoded, err := c.open(name, cred.nonce, cred.ciphertext)
		if err != nil {
			return nil, err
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
// satisfied; the job must then be failed rather than handed out.
func (s *Server) injectCredentials(ctx context.Context, tx *sql.Tx, job *api.JobSpec, in *submission) error {
	entries, err := s.resolveCredentials(ctx, tx, in.Credentials)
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
