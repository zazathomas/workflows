package cookie

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizePath(t *testing.T) {
	for _, testCase := range []struct {
		name string
		path string
		want string
	}{
		{name: "empty", path: "", want: "/"},
		{name: "root", path: "/", want: "/"},
		{name: "without slashes", path: "argo", want: "/argo/"},
		{name: "without trailing slash", path: "/argo", want: "/argo/"},
		{name: "with trailing slash", path: "/argo/", want: "/argo/"},
		{name: "nested path", path: "//argo/workflows//", want: "/argo/workflows/"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			assert.Equal(t, testCase.want, NormalizePath(testCase.path))
		})
	}
}

func TestAuthCookiesUseExpectedAttributes(t *testing.T) {
	const path = "/argo/"
	const value = "Bearer v2:token"
	expires := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)

	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("secure=%t", secure), func(t *testing.T) {
			setRecorder := httptest.NewRecorder()
			SetAuthCookie(setRecorder, value, path, expires, secure)
			setCookies := setRecorder.Result().Cookies()
			require.Len(t, setCookies, 1)
			setCookie := setCookies[0]

			clearRecorder := httptest.NewRecorder()
			ClearAuthCookie(clearRecorder, path, secure)
			clearCookies := clearRecorder.Result().Cookies()
			require.Len(t, clearCookies, 2, "the authorization cookie and its session companion are both cleared")

			assert.Equal(t, AuthorizationCookieName, setCookie.Name)
			assert.Equal(t, value, setCookie.Value)
			assert.Equal(t, path, setCookie.Path)
			assert.Empty(t, setCookie.Domain)
			assert.True(t, expires.Equal(setCookie.Expires))
			assert.Equal(t, 0, setCookie.MaxAge, "SSO cookies keep their upstream Expires-only behaviour")
			assert.Equal(t, http.SameSiteStrictMode, setCookie.SameSite)
			assert.Equal(t, secure, setCookie.Secure)
			assert.True(t, setCookie.HttpOnly)

			for _, clearCookie := range clearCookies {
				assert.Contains(t, []string{AuthorizationCookieName, SessionExpiryCookieName}, clearCookie.Name)
				assert.Empty(t, clearCookie.Value)
				assert.Equal(t, path, clearCookie.Path)
				assert.Empty(t, clearCookie.Domain)
				assert.True(t, time.Unix(1, 0).Equal(clearCookie.Expires))
				assert.Equal(t, -1, clearCookie.MaxAge)
				assert.Equal(t, http.SameSiteStrictMode, clearCookie.SameSite)
				assert.Equal(t, secure, clearCookie.Secure)
				assert.True(t, clearCookie.HttpOnly)
			}
		})
	}
}

var (
	sessionStart = time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	sessionToken = "Bearer client-token"
)

// clock returns a clock the test can move, and a function that moves it.
func clock() (func() time.Time, func(time.Duration)) {
	now := sessionStart
	return func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) }
}

func cookieByName(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestNewSessionValidatesTimeouts(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		maxAge, idleTimeout  time.Duration
		wantMaxAge, wantIdle time.Duration
		wantErr              string
	}{
		{name: "defaults", maxAge: 12 * time.Hour, idleTimeout: 2 * time.Hour, wantMaxAge: 12 * time.Hour, wantIdle: 2 * time.Hour},
		{name: "idle disabled", maxAge: 12 * time.Hour, idleTimeout: 0, wantMaxAge: 12 * time.Hour, wantIdle: 0},
		{name: "idle capped to max age", maxAge: time.Hour, idleTimeout: 2 * time.Hour, wantMaxAge: time.Hour, wantIdle: time.Hour},
		{name: "zero max age", maxAge: 0, idleTimeout: 0, wantErr: "session max age must be positive"},
		{name: "negative idle", maxAge: time.Hour, idleTimeout: -time.Second, wantErr: "session idle timeout must not be negative"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, err := NewSession(tt.maxAge, tt.idleTimeout, time.Now)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantMaxAge, s.maxAge)
			assert.Equal(t, tt.wantIdle, s.idleTimeout)
			assert.Len(t, s.key, sessionKeySize)
		})
	}
}

func TestSessionIssueBindsCookieMaxAgeToIdleTimeout(t *testing.T) {
	for _, tt := range []struct {
		name                string
		maxAge, idleTimeout time.Duration
		wantMaxAge          int
	}{
		{name: "idle timeout shortens the cookie", maxAge: 12 * time.Hour, idleTimeout: 2 * time.Hour, wantMaxAge: 2 * 60 * 60},
		{name: "idle disabled keeps the cookie for the max age", maxAge: 12 * time.Hour, idleTimeout: 0, wantMaxAge: 12 * 60 * 60},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now, _ := clock()
			s, err := NewSession(tt.maxAge, tt.idleTimeout, now)
			require.NoError(t, err)

			recorder := httptest.NewRecorder()
			s.Issue(recorder, sessionToken, "/argo/", true)
			cookies := recorder.Result().Cookies()
			require.Len(t, cookies, 2)

			authorization := cookieByName(cookies, AuthorizationCookieName)
			require.NotNil(t, authorization)
			assert.Equal(t, sessionToken, authorization.Value)
			assert.Equal(t, tt.wantMaxAge, authorization.MaxAge)
			assert.True(t, sessionStart.Add(time.Duration(tt.wantMaxAge)*time.Second).Equal(authorization.Expires))
			assert.Equal(t, "/argo/", authorization.Path)
			assert.True(t, authorization.HttpOnly)
			assert.True(t, authorization.Secure)
			assert.Equal(t, http.SameSiteStrictMode, authorization.SameSite)

			companion := cookieByName(cookies, SessionExpiryCookieName)
			require.NotNil(t, companion)
			assert.Equal(t, tt.wantMaxAge, companion.MaxAge, "the companion lives as long as the token cookie")
			assert.Equal(t, authorization.Expires, companion.Expires)
			assert.Equal(t, "/argo/", companion.Path)
			assert.True(t, companion.HttpOnly)
			assert.True(t, companion.Secure)
			assert.Equal(t, http.SameSiteStrictMode, companion.SameSite)
			assert.NotContains(t, companion.Value, "client-token", "the companion never repeats the token")

			expires, issued, ok := s.verify(sessionToken, companion.Value)
			require.True(t, ok)
			assert.True(t, sessionStart.Add(tt.maxAge).Equal(expires), "the companion carries the absolute deadline")
			assert.True(t, sessionStart.Equal(issued))
		})
	}
}

func TestSessionInspect(t *testing.T) {
	now, advance := clock()
	s, err := NewSession(12*time.Hour, 2*time.Hour, now)
	require.NoError(t, err)
	issue := func(t *testing.T) []*http.Cookie {
		t.Helper()
		recorder := httptest.NewRecorder()
		s.Issue(recorder, sessionToken, "/argo/", true)
		return recorder.Result().Cookies()
	}
	signed := issue(t)
	request := func(cookies ...*http.Cookie) *http.Request {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/info", nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}

	t.Run("no cookies", func(t *testing.T) {
		assert.Equal(t, SessionState{Status: NoSession}, s.Inspect(request()))
	})
	t.Run("raw token cookie", func(t *testing.T) {
		raw := &http.Cookie{Name: AuthorizationCookieName, Value: sessionToken}
		assert.Equal(t, SessionState{Status: ForeignSession, Token: sessionToken}, s.Inspect(request(raw)))
	})
	t.Run("companion without token", func(t *testing.T) {
		assert.Equal(t, SessionState{Status: NoSession}, s.Inspect(request(cookieByName(signed, SessionExpiryCookieName))))
	})
	t.Run("companion bound to another token", func(t *testing.T) {
		other := &http.Cookie{Name: AuthorizationCookieName, Value: "Bearer another-session"}
		assert.Equal(t, SessionState{Status: ForeignSession, Token: other.Value}, s.Inspect(request(other, cookieByName(signed, SessionExpiryCookieName))))
	})
	t.Run("tampered companion", func(t *testing.T) {
		companion := cookieByName(signed, SessionExpiryCookieName)
		require.NotNil(t, companion)
		for _, value := range []string{"garbage", "1.2.3", companion.Value[:len(companion.Value)-1] + "A"} {
			tampered := &http.Cookie{Name: SessionExpiryCookieName, Value: value}
			assert.Equal(t, SessionState{Status: ForeignSession, Token: sessionToken}, s.Inspect(request(cookieByName(signed, AuthorizationCookieName), tampered)), value)
		}
	})
	t.Run("active without renewal", func(t *testing.T) {
		advance(30 * time.Second)
		state := s.Inspect(request(signed...))
		assert.Equal(t, SessionStatus(ActiveSession), state.Status)
		assert.Equal(t, sessionToken, state.Token)
		assert.True(t, sessionStart.Add(12*time.Hour).Equal(state.Expires))
		assert.True(t, sessionStart.Equal(state.Issued))
		assert.False(t, state.RenewDue)
	})
	t.Run("active due for renewal after a minute", func(t *testing.T) {
		advance(30 * time.Second)
		state := s.Inspect(request(signed...))
		assert.Equal(t, SessionStatus(ActiveSession), state.Status)
		assert.True(t, state.RenewDue)
	})
	t.Run("expired at the absolute deadline", func(t *testing.T) {
		advance(12 * time.Hour)
		state := s.Inspect(request(signed...))
		assert.Equal(t, SessionStatus(ExpiredSession), state.Status)
		assert.Equal(t, sessionToken, state.Token)
		assert.False(t, state.RenewDue)
	})
}

func TestSessionRenewSlidesIdleTimeoutWithinMaxAge(t *testing.T) {
	now, advance := clock()
	s, err := NewSession(12*time.Hour, 2*time.Hour, now)
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	s.Issue(recorder, sessionToken, "/argo/", false)

	t.Run("renewal restarts the idle timeout", func(t *testing.T) {
		advance(2 * time.Minute)
		renewed := httptest.NewRecorder()
		s.Renew(renewed, SessionState{Status: ActiveSession, Token: sessionToken, Expires: sessionStart.Add(12 * time.Hour)}, "/argo/", false)
		cookies := renewed.Result().Cookies()
		require.Len(t, cookies, 2)
		for _, c := range cookies {
			assert.Equal(t, 2*60*60, c.MaxAge)
			assert.True(t, sessionStart.Add(2*time.Minute).Add(2*time.Hour).Equal(c.Expires))
		}
		expires, issued, ok := s.verify(sessionToken, cookieByName(cookies, SessionExpiryCookieName).Value)
		require.True(t, ok)
		assert.True(t, sessionStart.Add(12*time.Hour).Equal(expires), "the absolute deadline does not move")
		assert.True(t, sessionStart.Add(2*time.Minute).Equal(issued))
	})

	t.Run("renewal never passes the absolute deadline", func(t *testing.T) {
		advance(9*time.Hour + 58*time.Minute)
		renewed := httptest.NewRecorder()
		s.Renew(renewed, SessionState{Status: ActiveSession, Token: sessionToken, Expires: sessionStart.Add(12 * time.Hour)}, "/argo/", false)
		for _, c := range renewed.Result().Cookies() {
			assert.Equal(t, 2*60*60, c.MaxAge, c.Name)
			assert.True(t, sessionStart.Add(12*time.Hour).Equal(c.Expires), c.Name)
		}
		advance(2 * time.Hour)
		renewed = httptest.NewRecorder()
		s.Renew(renewed, SessionState{Status: ActiveSession, Token: sessionToken, Expires: sessionStart.Add(12 * time.Hour)}, "/argo/", false)
		for _, c := range renewed.Result().Cookies() {
			assert.Equal(t, -1, c.MaxAge, "a session past its deadline is deleted, not extended")
		}
	})

	t.Run("idle disabled never renews", func(t *testing.T) {
		now, advance := clock()
		s, err := NewSession(12*time.Hour, 0, now)
		require.NoError(t, err)
		recorder := httptest.NewRecorder()
		s.Issue(recorder, sessionToken, "/argo/", false)
		advance(3 * time.Hour)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		for _, c := range recorder.Result().Cookies() {
			r.AddCookie(c)
		}
		state := s.Inspect(r)
		assert.Equal(t, SessionStatus(ActiveSession), state.Status)
		assert.False(t, state.RenewDue)
	})
}
