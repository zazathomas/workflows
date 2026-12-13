package broker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testTokens(t *testing.T, entries ...AdminTokenEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tokens.json")
	require.NoError(t, os.WriteFile(path, mustJSON(t, entries), 0o600))
	return path
}

func testAdmin(t *testing.T) (*AdminAuthorizer, *AdminAuthorizer) {
	t.Helper()
	legacy, err := NewAdminAuthorizer(AdminConfig{Token: strings.Repeat("a", 40)})
	require.NoError(t, err)
	scoped, err := NewAdminAuthorizer(AdminConfig{TokensFile: testTokens(t,
		AdminTokenEntry{Token: strings.Repeat("v", 40), Scopes: []Scope{ScopeFleetRead, ScopeLogsRead, ScopeCredentialsRead}},
		AdminTokenEntry{Token: strings.Repeat("w", 40), Scopes: []Scope{ScopeFleetWrite, ScopeCredentialsWrite}},
		AdminTokenEntry{Token: strings.Repeat("n", 40), Scopes: []Scope{ScopeLogsRead}},
	)})
	require.NoError(t, err)
	return legacy, scoped
}

func request(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func TestAdminScopesAreKnown(t *testing.T) {
	assert.Equal(t, []Scope{"fleet:read", "fleet:write", "credentials:read", "credentials:write", "logs:read", "tokens:write", "audit:read", "retry:write"}, AdminScopes)
	for _, scope := range AdminScopes {
		set, err := scopesOf([]Scope{scope})
		require.NoError(t, err)
		assert.True(t, set.has(scope), scope)
		assert.False(t, set.has(Scope("admin")), "an unknown scope is never held")
	}
	assert.Equal(t, scopeSet(255), allScopes())
	_, err := scopesOf(nil)
	require.ErrorContains(t, err, "lists no scope")
	_, err = scopesOf([]Scope{ScopeFleetRead, "fleet:admin"})
	require.ErrorContains(t, err, "unknown scope")
	_, err = scopesOf([]Scope{ScopeFleetRead, ScopeFleetRead})
	require.ErrorContains(t, err, "lists scope fleet:read twice")
}

func TestNewAdminAuthorizer(t *testing.T) {
	none, err := NewAdminAuthorizer(AdminConfig{})
	require.NoError(t, err)
	assert.Nil(t, none, "without a token or a file the admin API is disabled")

	legacy, err := NewAdminAuthorizer(AdminConfig{Token: strings.Repeat("a", 40)})
	require.NoError(t, err)
	require.NotNil(t, legacy)
	assert.Nil(t, legacy.Reload(), "a fixed token has nothing to reload")
	for _, scope := range AdminScopes {
		assert.NoError(t, legacy.Authorize(request(strings.Repeat("a", 40)), scope), scope)
	}
	// A tokens file takes precedence over the single token, and both the file
	// and the token are validated at startup rather than at the first request.
	_, err = NewAdminAuthorizer(AdminConfig{Token: strings.Repeat("a", 40), TokensFile: testTokens(t, AdminTokenEntry{Token: strings.Repeat("b", 40), Scopes: []Scope{ScopeFleetRead}})})
	require.NoError(t, err)
	_, err = NewAdminAuthorizer(AdminConfig{TokensFile: filepath.Join(t.TempDir(), "absent")})
	require.ErrorContains(t, err, "could not read BROKER_ADMIN_TOKENS_FILE")
	_, err = NewAdminAuthorizer(AdminConfig{TokensFile: testTokens(t, AdminTokenEntry{Token: "short", Scopes: []Scope{ScopeFleetRead}})})
	require.ErrorIs(t, err, errAdminTokens)
	_, err = NewAdminAuthorizer(AdminConfig{Token: "short"})
	require.ErrorContains(t, err, "32 to 128")
	_, err = NewAdminAuthorizer(AdminConfig{Token: strings.Repeat("a", 40) + "\n"})
	require.Error(t, err)
}

// TestAdminAuthorize covers S5's authentication: every token is checked in
// constant time, a missing or unknown token is a 401 and a known token
// without the scope is a 403 that names the scope.
func TestAdminAuthorize(t *testing.T) {
	legacy, scoped := testAdmin(t)
	read, write, narrow := strings.Repeat("v", 40), strings.Repeat("w", 40), strings.Repeat("n", 40)
	for _, tc := range []struct {
		name  string
		token string
		scope Scope
		want  error
	}{
		{"reader reads the fleet", read, ScopeFleetRead, nil},
		{"reader reads logs", read, ScopeLogsRead, nil},
		{"reader reads credentials", read, ScopeCredentialsRead, nil},
		{"reader cannot write credentials", read, ScopeCredentialsWrite, errForbidden},
		{"reader cannot drain", read, ScopeFleetWrite, errForbidden},
		{"writer drains", write, ScopeFleetWrite, nil},
		{"writer writes credentials", write, ScopeCredentialsWrite, nil},
		{"writer cannot read the fleet", write, ScopeFleetRead, errForbidden},
		{"narrow token reads logs", narrow, ScopeLogsRead, nil},
		{"narrow token cannot read the fleet", narrow, ScopeFleetRead, errForbidden},
		{"unknown token", strings.Repeat("x", 40), ScopeFleetRead, errUnauthorized},
		{"plugin token", strings.Repeat("p", 40), ScopeFleetRead, errUnauthorized},
		{"legacy token is not in the file", strings.Repeat("a", 40), ScopeCredentialsWrite, errUnauthorized},
		{"empty token", "", ScopeFleetRead, errUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := scoped.Authorize(request(tc.token), tc.scope)
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.want)
			if tc.token != "" {
				assert.NotContains(t, err.Error(), tc.token, "the message never echoes the token")
			}
		})
	}
	for _, scope := range AdminScopes {
		assert.NoError(t, legacy.Authorize(request(strings.Repeat("a", 40)), scope))
		assert.ErrorIs(t, legacy.Authorize(request(strings.Repeat("a", 41)), scope), errUnauthorized)
	}
	err := scoped.Authorize(request(read), ScopeCredentialsWrite)
	assert.Equal(t, "forbidden: this token lacks the scope credentials:write", err.Error())
	assert.Equal(t, http.StatusForbidden, adminAuthStatus(err))
	assert.Equal(t, http.StatusUnauthorized, adminAuthStatus(errUnauthorized))

	// The header must be a bearer token: other schemes, a missing token and
	// extra words are 401s. Extra whitespace and the scheme's case are tolerated.
	for _, header := range []string{"", "Basic abc", "Bearer", "Bearer " + read + " extra", "Bearer token " + read} {
		r := request("")
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		assert.ErrorIs(t, scoped.Authorize(r, ScopeFleetRead), errUnauthorized, header)
	}
	for _, header := range []string{"bearer " + read, "BEARER " + read, "Bearer   " + read + "  "} {
		r := request("")
		r.Header.Set("Authorization", header)
		assert.NoError(t, scoped.Authorize(r, ScopeFleetRead), header)
	}
}

func adminAuthStatus(err error) int {
	rec := httptest.NewRecorder()
	writeAdminAuthError(rec, err)
	return rec.Code
}

// TestAdminAuthorizerReload covers S5's rotation: the tokens file is re-read
// atomically, a valid new file takes effect at once, and an invalid one
// keeps the last good tokens and reports why without naming a token.
func TestAdminAuthorizerReload(t *testing.T) {
	path := testTokens(t, AdminTokenEntry{Token: strings.Repeat("a", 40), Scopes: []Scope{ScopeFleetRead}})
	a, err := NewAdminAuthorizer(AdminConfig{TokensFile: path})
	require.NoError(t, err)
	first := strings.Repeat("a", 40)
	second := strings.Repeat("b", 40)
	require.NoError(t, a.Authorize(request(first), ScopeFleetRead))
	require.ErrorIs(t, a.Authorize(request(second), ScopeFleetRead), errUnauthorized)

	write := func(content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	// A new token with wider scopes takes effect without a restart.
	write(string(mustJSON(t, []AdminTokenEntry{
		{Token: second, Scopes: []Scope{ScopeFleetRead, ScopeFleetWrite, ScopeCredentialsRead, ScopeCredentialsWrite, ScopeLogsRead}},
		{Token: first, Scopes: []Scope{ScopeLogsRead}},
	})))
	require.NoError(t, a.Reload())
	require.NoError(t, a.Authorize(request(second), ScopeCredentialsWrite))
	require.NoError(t, a.Authorize(request(first), ScopeLogsRead))
	require.ErrorIs(t, a.Authorize(request(first), ScopeFleetRead), errForbidden, "the old token's scopes shrank")

	// Every invalid file is refused whole; the previous tokens keep working.
	for name, content := range map[string]string{
		"not json":        `{"token":"` + second + `"}`,
		"empty":           ``,
		"no entries":      `[]`,
		"unknown field":   `[{"token":"` + second + `","scopes":["fleet:read"],"role":"admin"}]`,
		"unknown scope":   `[{"token":"` + second + `","scopes":["fleet:read","root"]}]`,
		"no scopes":       `[{"token":"` + second + `","scopes":[]}]`,
		"short token":     `[{"token":"too-short","scopes":["fleet:read"]}]`,
		"token in scopes": `[{"token":"` + second + `","scopes":["` + second + `"]}]`,
		"dup scopes":      `[{"token":"` + second + `","scopes":["fleet:read","fleet:read"]}]`,
		"repeat token":    `[{"token":"` + second + `","scopes":["fleet:read"]},{"token":"` + second + `","scopes":["logs:read"]}]`,
		"trailing data":   `[{"token":"` + second + `","scopes":["fleet:read"]}] []`,
	} {
		t.Run(name, func(t *testing.T) {
			write(content)
			err := a.Reload()
			require.ErrorIs(t, err, errAdminTokens)
			assert.NotContains(t, err.Error(), second, "errors never name a token")
			require.NoError(t, a.Authorize(request(second), ScopeCredentialsWrite), "the last good tokens stay in force")
		})
	}
	require.ErrorContains(t, a.Reload(), "invalid BROKER_ADMIN_TOKENS_FILE")
	// A removed file is an error too, and nothing changes.
	require.NoError(t, os.Remove(path))
	require.ErrorContains(t, a.Reload(), "could not read BROKER_ADMIN_TOKENS_FILE")
	require.NoError(t, a.Authorize(request(second), ScopeLogsRead))
}

// TestAuthorizeConcurrentReload runs authorization against a reload to
// surface a data race under -race.
func TestAuthorizeConcurrentReload(t *testing.T) {
	path := testTokens(t, AdminTokenEntry{Token: strings.Repeat("a", 40), Scopes: []Scope{ScopeFleetRead}})
	a, err := NewAdminAuthorizer(AdminConfig{TokensFile: path})
	require.NoError(t, err)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if i%2 == 0 {
					_ = a.Reload()
					continue
				}
				err := a.Authorize(request(strings.Repeat("a", 40)), ScopeFleetRead)
				assert.True(t, err == nil || errors.Is(err, errUnauthorized))
			}
		}(i)
	}
	wg.Wait()
}

// TestAdminRoute pins the scope each route needs and the status of an
// unknown route or a wrong method.
func TestAdminRoute(t *testing.T) {
	for _, tc := range []struct {
		method, rest string
		scope        Scope
		status       int
	}{
		{http.MethodGet, "fleet", ScopeFleetRead, 0},
		{http.MethodPost, "fleet", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "logs", ScopeLogsRead, 0},
		{http.MethodGet, "attempts", ScopeLogsRead, 0},
		{http.MethodPost, "attempts", "", http.StatusMethodNotAllowed},
		{http.MethodPost, "logs", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "credentials", ScopeCredentialsRead, 0},
		{http.MethodGet, "credentials/registry", ScopeCredentialsRead, 0},
		{http.MethodPut, "credentials/registry", ScopeCredentialsWrite, 0},
		{http.MethodDelete, "credentials/registry", ScopeCredentialsWrite, 0},
		{http.MethodPost, "credentials", "", http.StatusMethodNotAllowed},
		{http.MethodPatch, "credentials/registry", "", http.StatusMethodNotAllowed},
		{http.MethodPost, "retry", ScopeRetryWrite, 0},
		{http.MethodPost, "workers/r-0123456789abcdef0123456789abcdef/drain", ScopeFleetWrite, 0},
		{http.MethodPost, "workers/r-0123456789abcdef0123456789abcdef/revoke", ScopeFleetWrite, 0},
		{http.MethodGet, "workers/r-0123456789abcdef0123456789abcdef/drain", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "nothing", "", http.StatusNotFound},
		{http.MethodGet, "credentials/registry/extra", ScopeCredentialsRead, 0},
	} {
		scope, status := adminRoute(tc.rest, tc.method)
		assert.Equal(t, tc.scope, scope, tc.method+" "+tc.rest)
		assert.Equal(t, tc.status, status, tc.method+" "+tc.rest)
	}
}
