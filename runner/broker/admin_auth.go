package broker

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

// Scope is one permission an admin token carries. A token with a subset of
// the scopes can do less harm if it leaks, and a viewer such as argo-server
// can be given only what the Runner Fleet pages need.
type Scope string

const (
	// ScopeFleetRead reads the fleet snapshot and optional component health:
	// GET /v1/admin/fleet and GET /v1/admin/health.
	ScopeFleetRead Scope = "fleet:read"
	// ScopeFleetWrite drains and resumes workers and revokes them:
	// POST /v1/admin/workers/{id}/{drain,revoke}.
	ScopeFleetWrite Scope = "fleet:write"
	// ScopeCredentialsRead lists credential metadata and reads one:
	// GET /v1/admin/credentials and GET /v1/admin/credentials/{name}.
	ScopeCredentialsRead Scope = "credentials:read"
	// ScopeCredentialsWrite stores, replaces and deletes credentials:
	// PUT and DELETE /v1/admin/credentials/{name}.
	ScopeCredentialsWrite Scope = "credentials:write"
	// ScopeLogsRead tails remote step logs: GET /v1/admin/logs.
	ScopeLogsRead Scope = "logs:read"
	// ScopeTokensWrite manages join tokens independently of worker lifecycle actions.
	ScopeTokensWrite Scope = "tokens:write"
	// ScopeAuditRead exports this pool's administrative events and attempt
	// history: GET /v1/admin/audit and GET /v1/admin/audit/attempts.
	ScopeAuditRead Scope = "audit:read"
	// ScopeRetryWrite authorizes one new attempt after an uncertain result.
	ScopeRetryWrite Scope = "retry:write"
)

// AdminScopes lists every scope, in the order the token file documents them.
var AdminScopes = []Scope{ScopeFleetRead, ScopeFleetWrite, ScopeCredentialsRead, ScopeCredentialsWrite, ScopeLogsRead, ScopeTokensWrite, ScopeAuditRead, ScopeRetryWrite}

// AdminTokenEntry is one entry of BROKER_ADMIN_TOKENS_FILE, a JSON array such
// as [{"token":"...","scopes":["fleet:read","logs:read"]}].
type AdminTokenEntry struct {
	Token  string  `json:"token"`
	Scopes []Scope `json:"scopes"`
}

// AdminConfig selects how the admin API authenticates. TokensFile is a
// SIGHUP-reloadable list of scoped tokens; Token is the legacy single token
// with every scope. With neither, the admin API is disabled.
type AdminConfig struct {
	TokensFile string
	Token      string
}

var (
	// errUnauthorized rejects a missing or unknown admin token.
	errUnauthorized = errors.New("unauthorized: a valid broker admin token is required")
	// errForbidden rejects a known admin token that lacks the scope a route needs.
	errForbidden = errors.New("forbidden")
	// errAdminTokens rejects a malformed admin tokens file. It never names a token.
	errAdminTokens = errors.New("invalid BROKER_ADMIN_TOKENS_FILE")
)

// scopeSet is the bitmask of scopes a token carries.
type scopeSet uint8

func (s scopeSet) has(scope Scope) bool {
	for i, known := range AdminScopes {
		if known == scope {
			return s&(1<<i) != 0
		}
	}
	return false
}

// scopesOf validates the scopes of one token entry: at least one, all known, none repeated.
func scopesOf(list []Scope) (scopeSet, error) {
	if len(list) == 0 {
		return 0, errors.New("lists no scope")
	}
	var set scopeSet
	for _, scope := range list {
		known := false
		for i, candidate := range AdminScopes {
			if candidate == scope {
				known = true
				if set&(1<<i) != 0 {
					return 0, fmt.Errorf("lists scope %s twice", scope)
				}
				set |= 1 << i
			}
		}
		if !known {
			return 0, errors.New("lists an unknown scope")
		}
	}
	return set, nil
}

// adminToken is one token the authorizer accepts, stored as a digest so that
// comparisons run on fixed-length values and the raw token is held only while
// the configuration is loaded.
type adminToken struct {
	digest [32]byte
	scopes scopeSet
}

// AdminAuthorizer authenticates the admin API's bearer tokens and maps each
// to its scopes. A tokens file is re-read by Reload (the broker does so on
// SIGHUP), atomically and only when the new content is valid, so a bad edit
// keeps the last good tokens and new tokens take effect without a restart.
type AdminAuthorizer struct {
	path   string
	mu     sync.RWMutex
	tokens []adminToken
}

// NewAdminAuthorizer builds the authorizer from cfg, or returns (nil, nil)
// when the admin API is to be disabled. An invalid tokens file or token is
// an error at startup rather than a broker that silently rejects everything.
func NewAdminAuthorizer(cfg AdminConfig) (*AdminAuthorizer, error) {
	switch {
	case cfg.TokensFile != "":
		a := &AdminAuthorizer{path: cfg.TokensFile}
		if err := a.Reload(); err != nil {
			return nil, err
		}
		return a, nil
	case cfg.Token != "":
		if !validCredential(cfg.Token) {
			return nil, errors.New("broker admin token must be 32 to 128 characters without whitespace")
		}
		return &AdminAuthorizer{tokens: []adminToken{{digest: sha256.Sum256([]byte(cfg.Token)), scopes: allScopes()}}}, nil
	}
	return nil, nil
}

func allScopes() scopeSet {
	var set scopeSet
	for i := range AdminScopes {
		set |= 1 << i
	}
	return set
}

// Reload re-reads the tokens file. On any failure the current tokens stay
// and the error says why, without a token.
func (a *AdminAuthorizer) Reload() error {
	if a.path == "" {
		return nil
	}
	raw, err := os.ReadFile(a.path)
	if err != nil {
		return errors.New("could not read BROKER_ADMIN_TOKENS_FILE")
	}
	tokens, err := parseAdminTokens(raw)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.tokens = tokens
	a.mu.Unlock()
	return nil
}

// parseAdminTokens validates a tokens file: a JSON array of entries with a
// well-formed token and known scopes, no token listed twice.
func parseAdminTokens(raw []byte) ([]adminToken, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var entries []AdminTokenEntry
	if err := dec.Decode(&entries); err != nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("%w: expected a JSON array of {\"token\",\"scopes\"} entries", errAdminTokens)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: it lists no token", errAdminTokens)
	}
	tokens := make([]adminToken, 0, len(entries))
	for i, entry := range entries {
		if !validCredential(entry.Token) {
			return nil, fmt.Errorf("%w: entry %d has a token that is not 32 to 128 characters without whitespace", errAdminTokens, i)
		}
		scopes, err := scopesOf(entry.Scopes)
		if err != nil {
			return nil, fmt.Errorf("%w: entry %d %v", errAdminTokens, i, err)
		}
		digest := sha256.Sum256([]byte(entry.Token))
		for _, seen := range tokens {
			if seen.digest == digest {
				return nil, fmt.Errorf("%w: entry %d repeats a token", errAdminTokens, i)
			}
		}
		tokens = append(tokens, adminToken{digest: digest, scopes: scopes})
	}
	return tokens, nil
}

// Authenticate returns the scopes of the request's bearer token, or
// errUnauthorized when the token is missing or unknown.
func (a *AdminAuthorizer) Authenticate(r *http.Request) (ScopeSet, error) {
	presented, ok := bearerToken(r)
	if !ok {
		return 0, errUnauthorized
	}
	a.mu.RLock()
	tokens := a.tokens
	a.mu.RUnlock()
	return authenticate(tokens, presented)
}

// Authorize checks the request's bearer token for one scope. It returns
// errUnauthorized when the token is missing or unknown and errForbidden when
// the token lacks the scope; a message names the scope, never a token.
func (a *AdminAuthorizer) Authorize(r *http.Request, scope Scope) error {
	scopes, err := a.Authenticate(r)
	if err != nil {
		return err
	}
	return scopes.require(scope)
}

// ScopeSet is the set of scopes a token carries.
type ScopeSet = scopeSet

// require returns errForbidden naming the scope when it is not in the set.
func (s scopeSet) require(scope Scope) error {
	if !s.has(scope) {
		return fmt.Errorf("%w: this token lacks the scope %s", errForbidden, scope)
	}
	return nil
}

// authenticate matches the presented token against every entry before
// deciding, with constant-time comparisons on fixed-length digests, so
// neither a wrong token's bytes nor the matching entry's position show in the
// time taken.
func authenticate(tokens []adminToken, presented string) (scopeSet, error) {
	sum := sha256.Sum256([]byte(presented))
	match := -1
	for i, t := range tokens {
		mask := -subtle.ConstantTimeCompare(sum[:], t.digest[:])
		match = match&^mask | i&mask
	}
	if match < 0 {
		return 0, errUnauthorized
	}
	return tokens[match].scopes, nil
}

// bearerToken reads the Authorization header, which must be exactly
// "Bearer <token>" (the scheme is matched case-insensitively).
func bearerToken(r *http.Request) (string, bool) {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}
