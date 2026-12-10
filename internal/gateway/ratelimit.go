package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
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
		// Still too many live keys, for example an attacker that sends random e-mail addresses.
		// Forget the keys with the fewest hits first. A key that is at its limit (a locked account)
		// stays, so flooding the table does not unlock anything.
		if len(l.m) > 8192 {
			for k, w := range l.m {
				if w.n <= 2 {
					delete(l.m, k)
				}
			}
		}
		if len(l.m) > 65536 { // hard stop for memory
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

// peek reports whether the key is under the limit, without counting a hit.
func (l *limiter) peek(key string, limit int, per time.Duration, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.m[key]
	if w == nil || now.Sub(w.start) >= per || w.n < limit {
		return true, 0
	}
	return false, per - now.Sub(w.start)
}

// hit counts one hit without a limit check (failures counted after the answer).
func (l *limiter) hit(key string, per time.Duration, now time.Time) {
	_, _ = l.allow(key, int(^uint(0)>>1), per, now)
}

// reset forgets a key (a successful sign-in clears its own failures).
func (l *limiter) reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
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

// Per-account limits. They stop a slow attack on one account from many addresses, which the
// per-IP limit above cannot see. The key is a hash of the e-mail address or phone number.
//
// A plain per-account counter lets anyone lock a user out: a few wrong passwords from any
// address block the real owner too. So each limit has two keys:
//
//   - account + source (an IPv4 address or an IPv6 /64): the limit below. An attacker
//     locks only their own pair; the owner, from another address, still signs in.
//   - account alone: a higher limit (acctGlobal*) against an attack spread over many
//     addresses. Only such an attack (a botnet) can still lock an account.
//
// For passwords and codes only failed answers count (status 400-499 but not 429), and a
// success clears the pair. Mails count every request: each one may send a mail.
const (
	acctGlobalPass   = 50 // per account from all sources, per acctPassWindow
	acctGlobalVerify = 30 // per account from all sources, per acctVerifyWin (codes expire in an hour)
	acctGlobalMail   = 15 // per account from all sources, per acctMailWindow
	acctPassLimit    = 10 // password sign-in attempts per account
	acctPassWindow   = 5 * time.Minute
	acctVerifyLimit  = 10 // OTP / magic link code checks per account (a 6-digit code has 10^6 values)
	acctVerifyWin    = 10 * time.Minute
	acctMailLimit    = 5 // recover, otp, magiclink, resend: mails sent to one address
	acctMailWindow   = 10 * time.Minute
	maxAccountBody   = 64 << 10
)

// accountBucket names the per-account bucket of a request, or "" for none. limit is per
// account and source, global per account from all sources.
func accountBucket(method, path, rawQuery string) (bucket string, limit, global int, window time.Duration) {
	if method != http.MethodPost {
		return "", 0, 0, 0
	}
	switch strings.TrimSuffix(path, "/") {
	case "/auth/v1/token":
		if q, _ := url.ParseQuery(rawQuery); q.Get("grant_type") == "password" {
			return "acct-pass", acctPassLimit, acctGlobalPass, acctPassWindow
		}
	case "/auth/v1/verify":
		return "acct-verify", acctVerifyLimit, acctGlobalVerify, acctVerifyWin
	case "/auth/v1/recover", "/auth/v1/otp", "/auth/v1/magiclink", "/auth/v1/resend":
		return "acct-mail", acctMailLimit, acctGlobalMail, acctMailWindow
	}
	return "", 0, 0, 0
}

// accountID reads the e-mail address or phone number of a request body and puts the body back.
// It returns "" when there is none (the per-IP limit still applies).
func accountID(r *http.Request) string {
	if r.Body == nil || r.Body == http.NoBody {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, maxAccountBody+1))
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(b))
	if err != nil || len(b) > maxAccountBody {
		if len(b) > maxAccountBody {
			// Keep the rest of the body for the upstream, but do not parse it.
			r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(b), http.NoBody))
		}
		return ""
	}
	var v struct {
		Email string `json:"email"`
		Phone string `json:"phone"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	id := strings.ToLower(strings.TrimSpace(v.Email))
	if id == "" {
		id = strings.TrimSpace(v.Phone)
	}
	if id == "" {
		return ""
	}
	h := sha256.Sum256([]byte(id))
	return hex.EncodeToString(h[:12])
}

// sourceKey is the part of the client address that one person controls:
// the address for IPv4, the /64 network for IPv6 (one host gets a whole /64).
func sourceKey(ip string) string {
	a := net.ParseIP(ip)
	if a == nil || a.To4() != nil {
		return ip
	}
	return a.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// accountFailure reports whether an auth answer is a failed attempt that counts.
func accountFailure(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests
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
