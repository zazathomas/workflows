package broker

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
)

func TestComputeWorkerState(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-30 * time.Second)
	stale := now.Add(-2 * time.Minute)

	assert.Equal(t, "revoked", computeWorkerState(WorkerStatus{Active: false, Draining: false, LastHeartbeat: &recent}, now))
	assert.Equal(t, "draining", computeWorkerState(WorkerStatus{Active: true, Draining: true, LastHeartbeat: &recent}, now))
	assert.Equal(t, "online", computeWorkerState(WorkerStatus{Active: true, Draining: false, LastHeartbeat: &recent}, now))
	assert.Equal(t, "offline", computeWorkerState(WorkerStatus{Active: true, Draining: false, LastHeartbeat: &stale}, now))
	assert.Equal(t, "offline", computeWorkerState(WorkerStatus{Active: true, Draining: false}, now))
}

func TestComputePoolHealth(t *testing.T) {
	assert.Equal(t, "healthy", computePoolHealth(PoolHealth{OnlineWorkers: 1}))
	assert.Equal(t, "degraded", computePoolHealth(PoolHealth{DrainingWorkers: 1}))
	assert.Equal(t, "degraded", computePoolHealth(PoolHealth{ActiveJobs: 1}))
	assert.Equal(t, "offline", computePoolHealth(PoolHealth{EnrolledWorkers: 2, RevokedWorkers: 2}))
}

func TestTrimMeta(t *testing.T) {
	assert.Equal(t, "worker-01", trimMeta("  worker-01\n\t "))
	assert.Equal(t, "ab", trimMeta("a\x00\x07b"))
	assert.Len(t, trimMeta(strings.Repeat("x", 200)), 128)
}

// TestTrimIncompleteUTF8 covers the F4 fix: a chunk that ends inside a
// multi-byte rune is held back to the rune's lead byte, so the next poll
// delivers the whole rune instead of two U+FFFD halves.
func TestTrimIncompleteUTF8(t *testing.T) {
	const (
		cjk    = "\u4e2d"     // 中: E4 B8 AD
		emoji  = "\U0001F600" // 😀: F0 9F 98 80
		eAcute = "\u00e9"     // é: C3 A9
	)
	for _, tc := range []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"ascii only", "line one\nline two", "line one\nline two"},
		{"complete runes kept", "a" + cjk + emoji + eAcute + "!", "a" + cjk + emoji + eAcute + "!"},
		{"3-byte rune missing one byte", "ab" + cjk[:2], "ab"},
		{"3-byte rune missing two bytes", "ab" + cjk[:1], "ab"},
		{"4-byte rune missing one byte", "x" + emoji[:3], "x"},
		{"4-byte rune missing three bytes", "x" + emoji[:1], "x"},
		{"2-byte rune missing one byte", "x" + eAcute[:1], "x"},
		{"complete 4-byte rune at the end is not trimmed", emoji[:3] + emoji, emoji[:3] + emoji},
		{"stray continuation bytes are left alone", "ab\x80\x80", "ab\x80\x80"},
		{"invalid lead byte is left alone", "ab\xf8", "ab\xf8"},
		{"lone lead byte", cjk[:1], ""},
		{"complete then split", cjk + " " + emoji[:2], cjk + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, string(trimIncompleteUTF8([]byte(tc.in))))
		})
	}
	// Reading the stream through a two-byte window reassembles it exactly: a
	// window ending inside a rune yields nothing until more output arrives.
	stream := "log " + cjk + emoji + " end"
	var got []byte
	for at, window := 0, 2; at < len(stream); {
		piece := trimIncompleteUTF8([]byte(stream[at:min(at+window, len(stream))]))
		got = append(got, piece...)
		at += len(piece)
		if len(piece) == 0 {
			window++
		}
	}
	assert.Equal(t, stream, string(got))
}

// TestLogChunkResponseJSON pins the F4 wire shape: Data is UTF-8 text for
// readers that predate Raw, Raw the same bytes in base64, and an empty page
// omits Raw.
func TestLogChunkResponseJSON(t *testing.T) {
	raw, err := json.Marshal(LogChunkResponse{Data: "\u4e2d\n", Raw: []byte("\u4e2d\n"), Offset: 0, NextOffset: 4, Finished: false, WorkerID: "r-x"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"data":"\u4e2d\n","raw":"5LitCg==","offset":0,"nextOffset":4,"finished":false,"workerID":"r-x"}`, string(raw))

	raw, err = json.Marshal(LogChunkResponse{Offset: 5, NextOffset: 5, Finished: true, Phase: "Succeeded"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"data":"","offset":5,"nextOffset":5,"finished":true,"phase":"Succeeded"}`, string(raw))

	// Both generations of reader decode the same response.
	var back LogChunkResponse
	require.NoError(t, json.Unmarshal([]byte(`{"data":"\u4e2d\n","raw":"5LitCg=="}`), &back))
	assert.Equal(t, "\u4e2d\n", back.Data)
	assert.Equal(t, "\u4e2d\n", string(back.Raw))
	back = LogChunkResponse{}
	require.NoError(t, json.Unmarshal([]byte(`{"data":"legacy"}`), &back))
	assert.Equal(t, "legacy", back.Data)
	assert.Nil(t, back.Raw, "a broker without Raw still serves Data")
}

// TestLogPage covers the F4 boundary rule: a page ending inside a multi-byte
// character is held back whenever more of the log is still to come, which
// includes a page of a finished log that stopped at the page limit.
func TestLogPage(t *testing.T) {
	const page = int64(maxLogReadBytes)
	lead := "x\u4e2d" // a complete rune after one ASCII byte
	for _, tc := range []struct {
		name           string
		data           []byte
		total          int64
		finished       bool
		wantData       string
		wantNextOffset int64
	}{
		{"last page of a finished log is delivered as is", []byte("y\xe4"), 19, true, "y\xe4", 19},
		{"running log holds back a split rune", []byte("y\xe4"), 19, false, "y", 18},
		{"finished log with more pages holds back a split rune", []byte("y\xe4"), 25, true, "y", 18},
		{"a rune completing on the page is kept when more follows", []byte(lead), 25, true, lead, 21},
		{"empty page", nil, 19, false, "", 17},
		{"reader past a restarted attempt is rewound", nil, 0, false, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := logPage(17, tc.data, tc.total, tc.finished)
			assert.Equal(t, tc.wantData, got.Data)
			assert.Equal(t, tc.wantData, string(got.Raw))
			assert.Equal(t, int64(17), got.Offset)
			assert.Equal(t, tc.wantNextOffset, got.NextOffset)
			assert.Equal(t, tc.finished, got.Finished)
		})
	}
	// A full page of a finished log that ends inside a 3-byte rune is cut
	// back to the page's last complete character; the next page carries the rune whole.
	full := append(bytes.Repeat([]byte("a"), int(page)-1), "\u4e2d"...)
	first := logPage(0, full[:page], int64(len(full)), true)
	assert.Equal(t, page-1, int64(len(first.Raw)))
	assert.Equal(t, page-1, first.NextOffset)
	second := logPage(first.NextOffset, full[first.NextOffset:], int64(len(full)), true)
	assert.Equal(t, "\u4e2d", second.Data)
	assert.Equal(t, int64(len(full)), second.NextOffset)
	assert.Equal(t, full, append(append([]byte{}, first.Raw...), second.Raw...))
}

// TestAdminSlotsIsolatedFromWorkerSlots covers the P2 fix: admin traffic is
// admitted from its own pool, so neither kind of request can starve the other.
func TestAdminSlotsIsolatedFromWorkerSlots(t *testing.T) {
	// No admin token: the admin route answers 404 before it touches the
	// database, which lets the test observe slot acquisition alone.
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4})
	require.NoError(t, err)
	require.Equal(t, 64, cap(s.adminSlots))
	require.Equal(t, 128, cap(s.slots))

	fill := func(slots chan struct{}) {
		for len(slots) < cap(slots) {
			slots <- struct{}{}
		}
	}
	drain := func(slots chan struct{}) {
		for len(slots) > 0 {
			<-slots
		}
	}
	admin := func() int {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil))
		return rec.Code
	}
	// A POST to the artifact download endpoint is rejected on method before
	// authentication, so it too never reaches the database.
	worker := func() int {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, api.APIPathPrefix+api.ArtifactInputPath, nil))
		return rec.Code
	}

	t.Run("worker slots exhausted still admits admin requests", func(t *testing.T) {
		fill(s.slots)
		defer drain(s.slots)
		assert.Equal(t, http.StatusNotFound, admin(), "the admin route must not take a worker slot")
		assert.Equal(t, http.StatusTooManyRequests, worker())
	})
	t.Run("admin slots exhausted still admits worker requests", func(t *testing.T) {
		fill(s.adminSlots)
		defer drain(s.adminSlots)
		assert.Equal(t, http.StatusTooManyRequests, admin())
		assert.Equal(t, http.StatusMethodNotAllowed, worker(), "a worker route must not take an admin slot")
	})
}

func TestAdminDisabledWhenTokenUnset(t *testing.T) {
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		Concurrency: 4,
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestAdminAuthAndValidation(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		Admin:       mustAdmin(t, AdminConfig{Token: adminToken}),
		Concurrency: 4,
	})
	require.NoError(t, err)

	t.Run("rejects missing or wrong bearer token with 401", func(t *testing.T) {
		for _, auth := range []string{"", "Bearer wrong", "Bearer " + strings.Repeat("p", 40), "Basic " + adminToken} {
			req := httptest.NewRequest(http.MethodGet, AdminPathPrefix+"fleet", nil)
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code, auth)
			assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"), auth)
			assert.Contains(t, rec.Body.String(), "unauthorized")
		}
	})

	t.Run("rejects wrong methods and invalid worker paths", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, AdminPathPrefix+"fleet", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)

		req = httptest.NewRequest(http.MethodPost, AdminPathPrefix+"workers/bad-id/drain", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)

		req = httptest.NewRequest(http.MethodGet, AdminPathPrefix+"logs", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func adminRequest(adminToken, method, path, body string) *http.Request {
	req := httptest.NewRequest(method, AdminPathPrefix+path, strings.NewReader(body))
	if adminToken != "" {
		req.Header.Set("Authorization", "Bearer "+adminToken)
	}
	return req
}

func TestAdminCredentialsWithoutKey(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Admin: mustAdmin(t, AdminConfig{Token: adminToken}), Concurrency: 4})
	require.NoError(t, err)
	_, err = s.credentialCipher()
	require.ErrorIs(t, err, errCredentialsUnavailable)
	// Every supported method fails closed before it touches the database or
	// the body; a wrong method is answered before that.
	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{http.MethodGet, "credentials", "", http.StatusServiceUnavailable},
		{http.MethodPost, "credentials", "", http.StatusMethodNotAllowed},
		{http.MethodGet, "credentials/registry", "", http.StatusServiceUnavailable},
		{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"v"}]}`, http.StatusServiceUnavailable},
		{http.MethodDelete, "credentials/registry", "", http.StatusServiceUnavailable},
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, adminRequest(adminToken, tc.method, tc.path, tc.body))
		assert.Equal(t, tc.code, rec.Code, tc.method+" "+tc.path)
		if tc.code == http.StatusServiceUnavailable {
			assert.Contains(t, rec.Body.String(), "runner credentials are not configured on this broker")
		}
	}
}

func mustAdmin(t *testing.T, cfg AdminConfig) *AdminAuthorizer {
	t.Helper()
	a, err := NewAdminAuthorizer(cfg)
	require.NoError(t, err)
	require.NotNil(t, a)
	return a
}

func TestAdminCredentialAuthAndValidation(t *testing.T) {
	adminToken := strings.Repeat("a", 40)
	withKey := func(cfg AdminConfig) *Server {
		s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Admin: mustAdmin(t, cfg), Concurrency: 4, CredentialKeys: testKeyring(t, "k7", 7)})
		require.NoError(t, err)
		return s
	}
	valid := `{"entries":[{"name":"TOKEN","value":"v"}]}`

	t.Run("no admin token configured hides the endpoints", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s, err := NewServer(&sql.DB{}, Config{Namespace: "builds", Pool: "build", PluginToken: strings.Repeat("p", 40), Concurrency: 4, CredentialKeys: testKeyring(t, "k7", 7)})
		require.NoError(t, err)
		s.ServeHTTP(rec, adminRequest("", http.MethodGet, "credentials", ""))
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("rejects missing or wrong bearer token with 401", func(t *testing.T) {
		s := withKey(AdminConfig{Token: adminToken})
		for _, auth := range []string{"", "Bearer wrong", "Bearer " + strings.Repeat("p", 40)} {
			req := adminRequest("", http.MethodGet, "credentials/registry", "")
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
		}
	})

	t.Run("rejects malformed requests before touching the database", func(t *testing.T) {
		s := withKey(AdminConfig{Token: adminToken})
		for _, tc := range []struct {
			method, path, body string
			code               int
			message            string
		}{
			{http.MethodPost, "credentials", "", http.StatusMethodNotAllowed, ""},
			{http.MethodPut, "credentials", valid, http.StatusMethodNotAllowed, ""},
			{http.MethodPatch, "credentials/registry", "", http.StatusMethodNotAllowed, ""},
			{http.MethodGet, "credentials/registry/extra", "", http.StatusNotFound, ""},
			{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"v","extra":1}]}`, http.StatusBadRequest, ""},
			{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"v"}]} {}`, http.StatusBadRequest, ""},
			{http.MethodPut, "credentials/registry", `{"entries":[],"other":1}`, http.StatusBadRequest, ""},
			{http.MethodPut, "credentials/registry", `{"entries":[]}`, http.StatusBadRequest, "between 1 and"},
			{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","secretKeyRef":{"name":"s","key":"k"}}]}`, http.StatusBadRequest, "not secretKeyRef"},
			{http.MethodPut, "credentials/Bad_Name", valid, http.StatusBadRequest, "not a DNS label"},
			{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"v"}],"allowedServiceAccounts":["bad_sa"]}`, http.StatusBadRequest, `invalid allowed service account "bad_sa"`},
			{http.MethodPut, "credentials/registry", `{"entries":[{"name":"TOKEN","value":"v"}],"allowedTemplates":["a","a"]}`, http.StatusBadRequest, "twice"},
		} {
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, adminRequest(adminToken, tc.method, tc.path, tc.body))
			assert.Equal(t, tc.code, rec.Code, tc.method+" "+tc.path+" "+tc.body)
			if tc.message != "" {
				assert.Contains(t, rec.Body.String(), tc.message)
			}
		}
	})
}

// TestAdminScopedTokens covers S5 over HTTP: a token from the tokens file
// reaches only the routes its scopes allow, learning the scope it lacks,
// while an unknown token is a 401 with WWW-Authenticate: Bearer.
func TestAdminScopedTokens(t *testing.T) {
	reader, writer := strings.Repeat("r", 40), strings.Repeat("w", 40)
	s, err := NewServer(&sql.DB{}, Config{
		Namespace:   "builds",
		Pool:        "build",
		PluginToken: strings.Repeat("p", 40),
		Admin: mustAdmin(t, AdminConfig{TokensFile: testTokens(t,
			AdminTokenEntry{Token: reader, Scopes: []Scope{ScopeCredentialsRead, ScopeLogsRead}},
			AdminTokenEntry{Token: writer, Scopes: []Scope{ScopeFleetWrite}},
		)}),
		Concurrency: 4,
	})
	require.NoError(t, err)
	// Without a credential key every credential route answers 503 once it is
	// authorized, which is what tells an authorized request from a refused one.
	for _, tc := range []struct {
		token, method, path string
		code                int
		body                string
	}{
		{reader, http.MethodGet, "credentials", http.StatusServiceUnavailable, errCredentialsUnavailable.Error()},
		{reader, http.MethodGet, "credentials/registry", http.StatusServiceUnavailable, ""},
		{reader, http.MethodPut, "credentials/registry", http.StatusForbidden, "lacks the scope credentials:write"},
		{reader, http.MethodDelete, "credentials/registry", http.StatusForbidden, "lacks the scope credentials:write"},
		{reader, http.MethodGet, "logs", http.StatusBadRequest, "workflowUID and node are required"},
		{reader, http.MethodGet, "fleet", http.StatusForbidden, "scope fleet:read"},
		{reader, http.MethodPost, "workers/r-0123456789abcdef0123456789abcdef/drain", http.StatusForbidden, "scope fleet:write"},
		{reader, http.MethodGet, "workers/r-0123456789abcdef0123456789abcdef/drain", http.StatusMethodNotAllowed, ""},
		{reader, http.MethodGet, "nothing", http.StatusNotFound, ""},
		{writer, http.MethodPost, "workers/bad-id/drain", http.StatusNotFound, ""},
		{writer, http.MethodGet, "credentials", http.StatusForbidden, "scope credentials:read"},
		{writer, http.MethodGet, "logs", http.StatusForbidden, "scope logs:read"},
		{"", http.MethodGet, "fleet", http.StatusUnauthorized, ""},
		{strings.Repeat("x", 40), http.MethodGet, "fleet", http.StatusUnauthorized, ""},
	} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, adminRequest(tc.token, tc.method, tc.path, ""))
		assert.Equal(t, tc.code, rec.Code, tc.method+" "+tc.path)
		if tc.body != "" {
			assert.Contains(t, rec.Body.String(), tc.body)
		}
		if tc.code == http.StatusForbidden {
			assert.NotContains(t, rec.Body.String(), "reader", "a 403 names the scope, not the token")
		}
		if tc.code == http.StatusUnauthorized {
			assert.Equal(t, "Bearer", rec.Header().Get("WWW-Authenticate"))
		} else {
			assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
		}
	}
}
