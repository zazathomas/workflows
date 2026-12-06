package cookie

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// AuthorizationCookieName is the name of the cookie that carries an Argo authorization token.
	AuthorizationCookieName = "authorization"
	// AuthorizationMetadataKey is the lowercase gRPC metadata key for an Argo authorization token.
	AuthorizationMetadataKey = "authorization"
	// SessionExpiryCookieName is the companion cookie that carries the signed deadline of a client-token session.
	SessionExpiryCookieName = "authorization_exp"
	// renewInterval is how often the cookies of an active session are re-issued so the idle timeout slides with activity.
	renewInterval = time.Minute
	// sessionKeySize is the length of the per-process key that signs session deadlines.
	sessionKeySize = 32
)

// NormalizePath returns the canonical path used for Argo authorization cookies.
func NormalizePath(path string) string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return "/"
	}
	return "/" + trimmed + "/"
}

// SetAuthCookie writes the Argo authorization cookie without a Max-Age, so the browser keeps it until it closes.
// SSO uses this; client-token sessions use Session.Issue.
func SetAuthCookie(w http.ResponseWriter, value, path string, expires time.Time, secure bool) {
	setCookie(w, AuthorizationCookieName, value, path, expires, 0, secure)
}

// ClearAuthCookie expires the Argo authorization cookie and its session companion.
func ClearAuthCookie(w http.ResponseWriter, path string, secure bool) {
	for _, name := range []string{AuthorizationCookieName, SessionExpiryCookieName} {
		setCookie(w, name, "", path, time.Unix(1, 0), -1, secure)
	}
}

// setCookie writes a cookie with the attributes every Argo session cookie carries.
// maxAge follows net/http: zero omits Max-Age, a negative value deletes the cookie.
func setCookie(w http.ResponseWriter, name, value, path string, expires time.Time, maxAge int, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		Expires:  expires,
		MaxAge:   maxAge,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
		HttpOnly: true,
	})
}

// SessionStatus describes the session cookies a request carries.
type SessionStatus int

const (
	// NoSession means the request carries no authorization cookie.
	NoSession SessionStatus = iota
	// ForeignSession means the authorization cookie has no companion this process signed: an SSO cookie,
	// a client-token cookie issued before companions existed, or one signed by another replica.
	// The browser's own cookie expiry governs it, and it is never renewed.
	ForeignSession
	// ActiveSession means this process issued the cookies and their absolute deadline has not passed.
	ActiveSession
	// ExpiredSession means this process issued the cookies and their absolute deadline has passed.
	ExpiredSession
)

// SessionState is the result of inspecting the session cookies of a request.
type SessionState struct {
	Status SessionStatus
	// Token is the authorization cookie value, when the request carries one.
	Token string
	// Expires is the absolute deadline and Issued the time the cookies were written; both are set for active and expired sessions.
	Expires time.Time
	Issued  time.Time
	// RenewDue reports that an active session should be re-issued to slide its idle timeout.
	RenewDue bool
}

// Session issues and verifies browser sessions for client tokens.
// The authorization cookie carries the token with a Max-Age bounded by the idle timeout,
// and a companion cookie carries the absolute deadline, signed with a per-process key and bound
// to the token, so a client cannot extend the session past maxAge.
// Each process holds its own key: cookies signed elsewhere are left alone, never rejected.
type Session struct {
	key         []byte
	maxAge      time.Duration
	idleTimeout time.Duration
	now         func() time.Time
}

// NewSession creates a session issuer. maxAge bounds a session from the moment of login.
// idleTimeout is how long the browser keeps a session without activity, capped at maxAge;
// zero disables sliding so the session lives for maxAge. now is the clock, nil meaning time.Now.
func NewSession(maxAge, idleTimeout time.Duration, now func() time.Time) (*Session, error) {
	if maxAge <= 0 {
		return nil, errors.New("session max age must be positive")
	}
	if idleTimeout < 0 {
		return nil, errors.New("session idle timeout must not be negative")
	}
	if idleTimeout > maxAge {
		idleTimeout = maxAge
	}
	key := make([]byte, sessionKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("failed to generate session key: %w", err)
	}
	if now == nil {
		now = time.Now
	}
	return &Session{key: key, maxAge: maxAge, idleTimeout: idleTimeout, now: now}, nil
}

// Issue writes the cookies that start a session for token.
func (s *Session) Issue(w http.ResponseWriter, token, path string, secure bool) {
	now := s.now()
	s.write(w, token, path, now.Add(s.maxAge), now, secure)
}

// Renew re-issues the cookies of an active session: the absolute deadline stays and the idle timeout restarts.
func (s *Session) Renew(w http.ResponseWriter, state SessionState, path string, secure bool) {
	s.write(w, state.Token, path, state.Expires, s.now(), secure)
}

// Inspect reports the state of the session cookies carried by the request.
func (s *Session) Inspect(r *http.Request) SessionState {
	var token, companion string
	for _, c := range r.Cookies() {
		switch c.Name {
		case AuthorizationCookieName:
			if token == "" {
				token = c.Value
			}
		case SessionExpiryCookieName:
			if companion == "" {
				companion = c.Value
			}
		}
	}
	if token == "" {
		return SessionState{Status: NoSession}
	}
	if companion == "" {
		return SessionState{Status: ForeignSession, Token: token}
	}
	expires, issued, ok := s.verify(token, companion)
	if !ok {
		return SessionState{Status: ForeignSession, Token: token}
	}
	state := SessionState{Status: ActiveSession, Token: token, Expires: expires, Issued: issued}
	now := s.now()
	if !now.Before(expires) {
		state.Status = ExpiredSession
		return state
	}
	state.RenewDue = s.idleTimeout > 0 && now.Sub(issued) >= renewInterval
	return state
}

// write writes both cookies with the shorter of the idle timeout and the time left before expires.
func (s *Session) write(w http.ResponseWriter, token, path string, expires, issued time.Time, secure bool) {
	ttl := expires.Sub(issued)
	if s.idleTimeout > 0 && s.idleTimeout < ttl {
		ttl = s.idleTimeout
	}
	maxAge := int(math.Ceil(ttl.Seconds()))
	if maxAge <= 0 {
		maxAge = -1
	}
	setCookie(w, AuthorizationCookieName, token, path, issued.Add(ttl), maxAge, secure)
	setCookie(w, SessionExpiryCookieName, s.sign(token, expires, issued), path, issued.Add(ttl), maxAge, secure)
}

// sign returns the companion cookie value for a session: the absolute deadline, the issue time,
// and an HMAC over the token digest and both timestamps.
func (s *Session) sign(token string, expires, issued time.Time) string {
	digest := sha256.Sum256([]byte(token))
	mac := hmac.New(sha256.New, s.key)
	fmt.Fprintf(mac, "%s.%d.%d", hex.EncodeToString(digest[:]), expires.Unix(), issued.Unix())
	return fmt.Sprintf("%d.%d.%s", expires.Unix(), issued.Unix(), base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

// verify checks the companion cookie value against the token and returns the timestamps it carries.
func (s *Session) verify(token, value string) (expires, issued time.Time, ok bool) {
	fields := strings.Split(value, ".")
	if len(fields) != 3 {
		return time.Time{}, time.Time{}, false
	}
	expiryUnix, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	issuedUnix, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	expires, issued = time.Unix(expiryUnix, 0), time.Unix(issuedUnix, 0)
	expected := s.sign(token, expires, issued)
	if !hmac.Equal([]byte(expected), []byte(value)) {
		return time.Time{}, time.Time{}, false
	}
	return expires, issued, true
}
