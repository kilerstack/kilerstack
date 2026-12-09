package gateway

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate limits for the public GoTrue endpoints. They apply to anon-key
// callers only: a service_role caller is a trusted server, and many of them
// share one IP.
//
// The window is fixed (not sliding). A client can burst up to 2x the limit
// across a window edge. That is acceptable for brute-force protection.
const (
	authTokenLimit  = 30 // password / refresh grants per IP and project per minute
	authMailLimit   = 10 // signup, recover, otp, magiclink, resend
	authVerifyLimit = 30 // OTP and MFA code checks
	authWindow      = time.Minute
)

type window struct {
	start time.Time
	n     int
}

type limiter struct {
	mu sync.Mutex
	m  map[string]*window
}

func newLimiter() *limiter { return &limiter{m: map[string]*window{}} }

// allow counts one hit. It returns false and the time left in the window
// when the key is over the limit.
func (l *limiter) allow(key string, limit int, per time.Duration, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 8192 { // drop expired windows; cheap and rare
		for k, w := range l.m {
			if now.Sub(w.start) >= per {
				delete(l.m, k)
			}
		}
		if len(l.m) > 8192 { // still too many live keys: start over rather than grow
			l.m = map[string]*window{}
		}
	}
	w := l.m[key]
	if w == nil || now.Sub(w.start) >= per {
		l.m[key] = &window{start: now, n: 1}
		return true, 0
	}
	if w.n >= limit {
		return false, per - now.Sub(w.start)
	}
	w.n++
	return true, 0
}

// authBucket names the limit bucket of a GoTrue request, or "" for none.
func authBucket(method, path string) (bucket string, limit int) {
	if method != http.MethodPost {
		return "", 0
	}
	switch strings.TrimSuffix(path, "/") {
	case "/auth/v1/token":
		return "token", authTokenLimit
	case "/auth/v1/signup", "/auth/v1/recover", "/auth/v1/otp", "/auth/v1/magiclink", "/auth/v1/resend":
		return "mail", authMailLimit
	case "/auth/v1/verify":
		return "verify", authVerifyLimit
	}
	// MFA: /auth/v1/factors/{id}/verify and /challenge
	if rest, ok := strings.CutPrefix(path, "/auth/v1/factors/"); ok {
		if strings.HasSuffix(rest, "/verify") || strings.HasSuffix(rest, "/challenge") {
			return "verify", authVerifyLimit
		}
	}
	return "", 0
}

// clientIP is the address of the caller. Behind a loopback proxy (Caddy) it
// is the last X-Forwarded-For entry, the one the proxy added itself. Anyone
// else cannot set it.
func clientIP(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if ip := net.ParseIP(peer); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(last) != nil {
				return last
			}
		}
	}
	return peer
}

func writeRateLimited(w http.ResponseWriter, retry time.Duration) {
	secs := int(retry.Seconds()) + 1
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"code":429,"error_code":"over_request_rate_limit","msg":"Request rate limit reached"}`))
}
