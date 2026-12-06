package apiserver

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/argoproj/argo-workflows/v4/server/auth"
	authcookie "github.com/argoproj/argo-workflows/v4/server/auth/cookie"
	"github.com/argoproj/argo-workflows/v4/server/types"
)

// acceptingClients returns a client function whose kube client accepts every SelfSubjectReview,
// and a counter of the reviews attempted.
func acceptingClients() (auth.ClientForAuthorization, *int) {
	reviews := 0
	kube := fake.NewClientset()
	kube.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		reviews++
		return true, nil, nil
	})
	return func(string, *rest.Config) (*rest.Config, *types.Clients, error) {
		return &rest.Config{}, &types.Clients{Kubernetes: kube}, nil
	}, &reviews
}

// sessionClock returns a controllable clock for the session under test and a function that advances it.
func sessionClock() (func() time.Time, func(time.Duration)) {
	now := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	return func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
}

// newSessionServer returns a server whose client-token sessions last 12h with a 2h idle timeout,
// paired with the clock that drives them.
func newSessionServer(t *testing.T) (*argoServer, func(time.Duration)) {
	t.Helper()
	now, advance := sessionClock()
	client, _ := acceptingClients()
	gatekeeper, err := auth.NewGatekeeper(auth.Modes{auth.Client: true}, &types.Clients{}, &rest.Config{}, nil, client, "", "", true, nil, time.Minute)
	require.NoError(t, err)
	session, err := authcookie.NewSession(12*time.Hour, 2*time.Hour, now)
	require.NoError(t, err)
	return &argoServer{gatekeeper: gatekeeper, baseHRef: "/argo/", session: session}, advance
}

// loginIssuesCookies performs a valid token login and returns the session cookies it set.
func loginIssuesCookies(t *testing.T, server *argoServer) []*http.Cookie {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com/auth/token", strings.NewReader("valid"))
	r.Header.Set("Origin", "https://example.com")
	w := httptest.NewRecorder()
	server.tokenLoginHandler(w, r)
	require.Equal(t, http.StatusNoContent, w.Code)
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 2)
	return cookies
}

// requestWithCookies returns a request to path that carries the given cookies and is secure behind an ingress.
func requestWithCookies(t *testing.T, path string, cookies ...*http.Cookie) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com"+path, nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	for _, c := range cookies {
		r.AddCookie(c)
	}
	return r
}

// setCookieNames returns the names of the Set-Cookie headers in the response, in order.
func setCookieNames(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var names []string
	for _, c := range w.Result().Cookies() {
		names = append(names, c.Name)
	}
	return names
}

func TestTokenLoginValidatesTokenAndOrigin(t *testing.T) {
	allowed := true
	kube := fake.NewClientset()
	kube.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !allowed {
			return true, nil, errors.New("invalid token")
		}
		return true, nil, nil
	})
	client := func(string, *rest.Config) (*rest.Config, *types.Clients, error) {
		return &rest.Config{}, &types.Clients{Kubernetes: kube}, nil
	}
	gatekeeper, err := auth.NewGatekeeper(auth.Modes{auth.Client: true}, &types.Clients{}, &rest.Config{}, nil, client, "", "", true, nil, time.Minute)
	require.NoError(t, err)
	session, err := authcookie.NewSession(12*time.Hour, 2*time.Hour, time.Now)
	require.NoError(t, err)
	server := &argoServer{gatekeeper: gatekeeper, baseHRef: "/argo/", session: session}
	for _, tt := range []struct {
		name, method, origin, token string
		status                      int
	}{
		{"valid", http.MethodPost, "https://example.com", "valid", http.StatusNoContent},
		{"invalid", http.MethodPost, "https://example.com", "invalid", http.StatusUnauthorized},
		{"cross origin", http.MethodPost, "https://attacker.example.com", "valid", http.StatusForbidden},
		{"no origin", http.MethodPost, "", "valid", http.StatusForbidden},
		{"wrong method", http.MethodGet, "https://example.com", "valid", http.StatusMethodNotAllowed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			allowed = tt.token != "invalid"
			r := httptest.NewRequestWithContext(t.Context(), tt.method, "https://example.com/auth/token", strings.NewReader(tt.token))
			r.Header.Set("Origin", tt.origin)
			w := httptest.NewRecorder()
			server.tokenLoginHandler(w, r)
			assert.Equal(t, tt.status, w.Code)
			if tt.status == http.StatusNoContent {
				cookies := w.Result().Cookies()
				require.Len(t, cookies, 2)
				assert.Equal(t, authcookie.AuthorizationCookieName, cookies[0].Name)
				assert.Equal(t, "Bearer valid", cookies[0].Value)
				assert.Equal(t, "/argo/", cookies[0].Path)
				assert.True(t, cookies[0].HttpOnly)
				assert.True(t, cookies[0].Secure)
				assert.Equal(t, authcookie.SessionExpiryCookieName, cookies[1].Name)
			} else {
				assert.Empty(t, w.Result().Cookies(), "a refused login must not set cookies")
			}
		})
	}
}

func TestTokenLoginIssuesSessionWithIdleAndMaxAge(t *testing.T) {
	server, _ := newSessionServer(t)
	cookies := loginIssuesCookies(t, server)
	start := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)

	for _, c := range cookies {
		assert.Equal(t, "/argo/", c.Path)
		assert.True(t, c.HttpOnly)
		assert.True(t, c.Secure)
		assert.Equal(t, http.SameSiteStrictMode, c.SameSite)
		assert.Equal(t, 2*60*60, c.MaxAge, "the browser keeps the session for the idle timeout")
		assert.True(t, start.Add(2*time.Hour).Equal(c.Expires))
	}
	assert.Equal(t, "Bearer valid", cookies[0].Value)
	assert.NotContains(t, cookies[1].Value, "valid", "the companion never repeats the token")

	state := server.session.Inspect(requestWithCookies(t, "/api/v1/info", cookies...))
	assert.Equal(t, authcookie.ActiveSession, state.Status)
	assert.True(t, start.Add(12*time.Hour).Equal(state.Expires), "the companion carries the absolute deadline")
	assert.False(t, state.RenewDue)
}

func TestClientSessionRejectsExpiredSessionAndClearsCookies(t *testing.T) {
	server, advance := newSessionServer(t)
	cookies := loginIssuesCookies(t, server)
	advance(12 * time.Hour)
	called := false
	handler := server.clientSession(server.authenticatedHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, requestWithCookies(t, "/api/v1/extensions/parameter-options", cookies...))

	assert.Equal(t, http.StatusUnauthorized, w.Code, "the expired token never reaches the handler")
	assert.False(t, called)
	assert.ElementsMatch(t, []string{authcookie.AuthorizationCookieName, authcookie.SessionExpiryCookieName}, setCookieNames(t, w))
	for _, c := range w.Result().Cookies() {
		assert.Equal(t, "/argo/", c.Path)
		assert.True(t, c.Secure)
		assert.Equal(t, -1, c.MaxAge)
	}
}

func TestClientSessionKeepsUnrelatedCookiesWhenClearing(t *testing.T) {
	server, advance := newSessionServer(t)
	cookies := loginIssuesCookies(t, server)
	advance(12 * time.Hour)
	var seen []*http.Cookie
	handler := server.clientSession(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = r.Cookies()
	}))

	r := requestWithCookies(t, "/", cookies...)
	r.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})
	r.Header.Add("Cookie", "other=1")
	handler.ServeHTTP(httptest.NewRecorder(), r)

	names := make([]string, 0, len(seen))
	for _, c := range seen {
		names = append(names, c.Name)
	}
	assert.Equal(t, []string{"theme", "other"}, names, "only the session cookies are removed")
}

func TestClientSessionRenewsActiveSessionAtMostOnceAMinute(t *testing.T) {
	server, advance := newSessionServer(t)
	cookies := loginIssuesCookies(t, server)
	start := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	handler := server.clientSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, requestWithCookies(t, "/api/v1/info", cookies...))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, setCookieNames(t, w), "a session issued moments ago is not re-issued")

	advance(30 * time.Second)
	handler.ServeHTTP(httptest.NewRecorder(), requestWithCookies(t, "/api/v1/info", cookies...))
	advance(30 * time.Second)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, requestWithCookies(t, "/api/v1/info", cookies...))
	renewed := w.Result().Cookies()
	require.Len(t, renewed, 2, "the session is re-issued after a minute of activity")
	for _, c := range renewed {
		assert.Equal(t, 2*60*60, c.MaxAge, "the idle timeout restarts")
		assert.True(t, start.Add(time.Minute).Add(2*time.Hour).Equal(c.Expires))
	}
	state := server.session.Inspect(requestWithCookies(t, "/api/v1/info", renewed...))
	assert.Equal(t, authcookie.ActiveSession, state.Status)
	assert.True(t, start.Add(12*time.Hour).Equal(state.Expires), "renewal never moves the absolute deadline")
	assert.True(t, start.Add(time.Minute).Equal(state.Issued))

	advance(10*time.Hour + 59*time.Minute)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, requestWithCookies(t, "/api/v1/info", renewed...))
	require.Len(t, w.Result().Cookies(), 2)
	for _, c := range w.Result().Cookies() {
		assert.Equal(t, 60*60, c.MaxAge, "the idle timeout is capped by the time left before the max age")
		assert.True(t, start.Add(12*time.Hour).Equal(c.Expires))
	}
}

func TestClientSessionLeavesForeignCookiesAndLoginRequestsAlone(t *testing.T) {
	server, advance := newSessionServer(t)
	cookies := loginIssuesCookies(t, server)
	advance(2 * time.Minute)
	handler := server.clientSession(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for _, tt := range []struct {
		name    string
		path    string
		cookies []*http.Cookie
	}{
		{name: "raw cookie without companion", path: "/api/v1/info", cookies: []*http.Cookie{cookies[0]}},
		{name: "sso cookie with a stale companion", path: "/api/v1/info", cookies: []*http.Cookie{{Name: authcookie.AuthorizationCookieName, Value: "Bearer v2:sso"}, cookies[1]}},
		{name: "companion without token", path: "/api/v1/info", cookies: []*http.Cookie{cookies[1]}},
		{name: "login request", path: tokenLoginEndpoint, cookies: cookies},
		{name: "logout request", path: "/auth/logout", cookies: cookies},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, requestWithCookies(t, tt.path, tt.cookies...))
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Empty(t, setCookieNames(t, w))
		})
	}
}

func TestNewGatekeeperHonorsTokenReviewCacheTTL(t *testing.T) {
	for _, tt := range []struct {
		name    string
		ttl     *time.Duration
		wantErr string
		reviews int
	}{
		{name: "default", reviews: 1},
		{name: "configured", ttl: durationPtr(time.Minute), reviews: 1},
		{name: "disabled", ttl: durationPtr(0), reviews: 2},
		{name: "negative", ttl: durationPtr(-time.Second), wantErr: "token review cache TTL must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, reviews := acceptingClients()
			gatekeeper, err := newGatekeeper(t.Context(), ArgoServerOpts{AuthModes: auth.Modes{auth.Client: true}, TokenReviewCacheTTL: tt.ttl}, nil, nil, client)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(authcookie.AuthorizationMetadataKey, "Bearer one"))
			for range 2 {
				_, err = gatekeeper.Context(ctx)
				require.NoError(t, err)
			}
			assert.Equal(t, tt.reviews, *reviews)
		})
	}
}

func TestSessionTimeouts(t *testing.T) {
	maxAge, idleTimeout, err := sessionTimeouts()
	require.NoError(t, err)
	assert.Equal(t, 12*time.Hour, maxAge)
	assert.Equal(t, 2*time.Hour, idleTimeout)

	t.Setenv(sessionMaxAgeEnv, "30m")
	t.Setenv(sessionIdleTimeoutEnv, "0")
	maxAge, idleTimeout, err = sessionTimeouts()
	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, maxAge)
	assert.Equal(t, time.Duration(0), idleTimeout)

	t.Setenv(sessionMaxAgeEnv, "soon")
	_, _, err = sessionTimeouts()
	require.EqualError(t, err, "ARGO_SERVER_SESSION_MAX_AGE must be a duration such as 30m or 12h: time: invalid duration \"soon\"")

	t.Setenv(sessionMaxAgeEnv, "-1h")
	_, _, err = sessionTimeouts()
	require.EqualError(t, err, "ARGO_SERVER_SESSION_MAX_AGE must be positive")
}

func durationPtr(d time.Duration) *time.Duration {
	return &d
}
