package mcp

import (
	"encoding/base64"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const maskText = "[masked]"

// Masker hides secrets in every text the server returns or logs.
//
// Two layers:
//   - literal secrets the process knows (the admin token, service_role keys it
//     fetched, passwords inside URLs it was given) are replaced everywhere;
//   - patterns catch what the process does not know: JWTs, admin tokens
//     (gbt_...), passwords inside postgres URLs and the value of JSON fields
//     whose name says "secret".
type Masker struct {
	mu       sync.RWMutex
	literals []string
}

// NewMasker returns a masker that already knows the given secrets.
func NewMasker(secrets ...string) *Masker {
	m := &Masker{}
	for _, s := range secrets {
		m.Add(s)
	}
	return m
}

// Add registers a literal secret. Short values (under 8 bytes) are ignored:
// they would damage ordinary text.
func (m *Masker) Add(s string) {
	s = strings.TrimSpace(s)
	if len(s) < 8 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.literals {
		if x == s {
			return
		}
	}
	m.literals = append(m.literals, s)
	// Longest first, so a secret that contains another one is replaced whole.
	sort.Slice(m.literals, func(i, j int) bool { return len(m.literals[i]) > len(m.literals[j]) })
}

var (
	jwtRe      = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)
	adminTokRe = regexp.MustCompile(`\b(?:gbt|kst)_[A-Za-z0-9_-]{10,}`)
	dbURLRe    = regexp.MustCompile(`(?i)\b(postgres(?:ql)?://[^:/@\s"']+:)([^@\s"']+)(@)`)
	// "key": "value" where the key names a secret.
	jsonSecretRe = regexp.MustCompile(`(?i)("(?:[a-z0-9_]*_)?(?:password|passwd|secret|token|private_key|api_key|service_role_key|smtp_pass)")(\s*:\s*)"(?:[^"\\]|\\.)*"`)
)

// Literal replaces the registered literal secrets only.
func (m *Masker) Literal(s string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, lit := range m.literals {
		if strings.Contains(s, lit) {
			s = strings.ReplaceAll(s, lit, maskText)
		}
	}
	return s
}

// Mask applies the literal secrets and the patterns.
func (m *Masker) Mask(s string) string {
	s = m.Literal(s)
	s = jwtRe.ReplaceAllStringFunc(s, func(tok string) string {
		if isAnonJWT(tok) {
			return tok // the anon key is public: an app needs it, and it carries no power
		}
		return maskText
	})
	s = adminTokRe.ReplaceAllString(s, maskText)
	s = dbURLRe.ReplaceAllString(s, "${1}"+maskText+"${3}")
	s = jsonSecretRe.ReplaceAllString(s, `${1}${2}"`+maskText+`"`)
	return s
}

// isAnonJWT reports whether a JWT has the claim role=anon. Every other role
// (service_role, authenticated, a user's access token) stays masked.
func isAnonJWT(tok string) bool {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return false
	}
	var c struct {
		Role string `json:"role"`
	}
	return json.Unmarshal(raw, &c) == nil && c.Role == "anon"
}

// urlPassword returns the password inside a URL such as postgres://u:pw@host/db.
func urlPassword(u string) string {
	m := dbURLRe.FindStringSubmatch(u)
	if m == nil {
		return ""
	}
	return m[2]
}
