package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/names"
)

const (
	sessionTTL   = 12 * time.Hour
	maxFailures  = 5
	lockDuration = 15 * time.Minute
	loginDelay   = 300 * time.Millisecond
	tokenPrefix  = "gbt_"
)

// Principal says who calls the admin API.
type Principal struct {
	Kind     string   // "token", "session" or "panel"
	Name     string   // token name; empty for sessions
	CSRF     string   // session only: the value X-CSRF-Token must carry
	ReadOnly bool     // token scope: reads only (scope.go)
	Projects []string // token scope: these refs only; empty means all
}

type session struct {
	csrf    string
	expires time.Time
}

type failure struct {
	count int
	last  time.Time
}

// Auth checks the admin password, keeps server-side sessions and verifies
// admin tokens. The panel uses the same Auth (see SharedAuth).
//
// Sessions live in memory: a restart logs everybody out.
type Auth struct {
	a      *app.App
	pwHash [sha256.Size]byte

	mu       sync.Mutex
	sessions map[string]*session // key: sha256(cookie value)
	fails    map[string]*failure // key: client IP
}

var sharedAuth atomic.Pointer[Auth]

// SharedAuth returns the Auth that admin.New built, or nil before that. The
// panel uses it, so password, sessions, lockout and tokens exist once.
func SharedAuth() *Auth { return sharedAuth.Load() }

// NewAuth builds an Auth from the admin password in the config.
func NewAuth(a *app.App) *Auth {
	return &Auth{
		a:        a,
		pwHash:   sha256.Sum256([]byte(a.Cfg.AdminPassword)),
		sessions: map[string]*session{},
		fails:    map[string]*failure{},
	}
}

// ClientIP returns the caller address. It trusts X-Forwarded-For only when
// the peer is a loopback proxy (Caddy on the same host).
func ClientIP(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if ip := net.ParseIP(peer); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	return peer
}

// IsSecure reports whether the browser connection uses TLS.
func IsSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(peer); ip != nil && ip.IsLoopback() {
		return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	}
	return false
}

// CookieName is "__Host-kilerstack_session" on TLS (no Domain, Path=/), else
// "kilerstack_session" (the __Host- prefix needs Secure, which needs TLS).
// With KILERSTACK_LEGACY_NAMES=growbase the name is "growbase_session".
func CookieName(r *http.Request) string {
	if IsSecure(r) {
		return "__Host-" + names.Current().SessionCookie
	}
	return names.Current().SessionCookie
}

// CheckPassword tests a password for a client. After 5 failures the client is
// locked for 15 minutes; retry is then the time left. The call takes at least
// 300 ms, so timing tells nothing.
func (au *Auth) CheckPassword(ip, password string) (ok bool, retry time.Duration) {
	start := time.Now()
	defer func() {
		if d := loginDelay - time.Since(start); d > 0 {
			time.Sleep(d)
		}
	}()
	au.mu.Lock()
	f := au.fails[ip]
	if f != nil && time.Since(f.last) > lockDuration {
		delete(au.fails, ip)
		f = nil
	}
	if f != nil && f.count >= maxFailures {
		left := lockDuration - time.Since(f.last)
		au.mu.Unlock()
		return false, left
	}
	au.mu.Unlock()

	h := sha256.Sum256([]byte(password))
	good := subtle.ConstantTimeCompare(h[:], au.pwHash[:]) == 1

	au.mu.Lock()
	defer au.mu.Unlock()
	if good {
		delete(au.fails, ip)
		return true, 0
	}
	if f = au.fails[ip]; f == nil {
		f = &failure{}
		au.fails[ip] = f
	}
	f.count++
	f.last = time.Now()
	if f.count >= maxFailures {
		return false, lockDuration
	}
	return false, 0
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func sessionKey(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

// StartSession creates a session, sets the cookie and returns the CSRF token.
func (au *Auth) StartSession(w http.ResponseWriter, r *http.Request) string {
	id := randomToken(32)
	s := &session{csrf: randomToken(24), expires: time.Now().Add(sessionTTL)}
	au.mu.Lock()
	now := time.Now()
	for k, v := range au.sessions {
		if now.After(v.expires) {
			delete(au.sessions, k)
		}
	}
	au.sessions[sessionKey(id)] = s
	au.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: CookieName(r), Value: id, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: IsSecure(r), SameSite: http.SameSiteLaxMode,
	})
	return s.csrf
}

// EndSession removes the session of the request and clears the cookie.
func (au *Auth) EndSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName(r)); err == nil {
		au.mu.Lock()
		delete(au.sessions, sessionKey(c.Value))
		au.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName(r), Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: IsSecure(r), SameSite: http.SameSiteLaxMode})
}

// Authenticate identifies the caller by admin token (Authorization: Bearer
// gbt_...) or by session cookie. For a cookie on POST, PUT, PATCH or DELETE it
// also checks the X-CSRF-Token header and the Origin header. On failure it
// returns nil and the HTTP status and message to send.
func (au *Auth) Authenticate(r *http.Request) (*Principal, int, string) {
	if h := r.Header.Get("Authorization"); h != "" {
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || !strings.HasPrefix(tok, tokenPrefix) {
			return nil, http.StatusUnauthorized, "invalid admin token"
		}
		pr, ok := au.checkToken(r, strings.TrimSpace(tok))
		if !ok {
			return nil, http.StatusUnauthorized, "invalid admin token"
		}
		return pr, 0, ""
	}
	c, err := r.Cookie(CookieName(r))
	if err != nil {
		return nil, http.StatusUnauthorized, "not logged in"
	}
	au.mu.Lock()
	s := au.sessions[sessionKey(c.Value)]
	if s != nil && time.Now().After(s.expires) {
		delete(au.sessions, sessionKey(c.Value))
		s = nil
	}
	au.mu.Unlock()
	if s == nil {
		return nil, http.StatusUnauthorized, "session expired"
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host) {
			return nil, http.StatusForbidden, "cross-origin request refused"
		}
		got := r.Header.Get("X-CSRF-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf)) != 1 {
			return nil, http.StatusForbidden, "missing or wrong X-CSRF-Token"
		}
	}
	return &Principal{Kind: "session", CSRF: s.csrf}, 0, ""
}

func sameHost(origin, host string) bool {
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(o, host)
}

func (au *Auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if !ReadJSON(w, r, &body) {
		return
	}
	ok, retry := au.CheckPassword(ClientIP(r), body.Password)
	if !ok {
		if retry > 0 {
			w.Header().Set("Retry-After", itoa(int(retry.Seconds())+1))
			WriteJSON(w, http.StatusTooManyRequests, map[string]any{
				"message": "too many attempts", "retry_after": int(retry.Seconds()) + 1})
			return
		}
		WriteError(w, http.StatusUnauthorized, "wrong password")
		return
	}
	csrf := au.StartSession(w, r)
	WriteJSON(w, http.StatusOK, map[string]any{"csrf_token": csrf})
}

// LockedFor returns how long a client stays locked out after too many wrong
// passwords, or 0 when it can try. It does not count as an attempt.
func (au *Auth) LockedFor(ip string) time.Duration {
	au.mu.Lock()
	defer au.mu.Unlock()
	f := au.fails[ip]
	if f == nil || f.count < maxFailures {
		return 0
	}
	if left := lockDuration - time.Since(f.last); left > 0 {
		return left
	}
	return 0
}
