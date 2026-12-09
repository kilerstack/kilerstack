package builtin

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// claims is a verified token.
type claims struct {
	Raw  []byte // payload JSON, passed to Postgres as request.jwt.claims
	Role string
	Sub  string
	Exp  int64
	Iss  string
}

// authError is a join or token error. Reason is the text clients see in
// phx_reply (same strings as the Elixir server, so messages match).
type authError struct{ Reason string }

func (e *authError) Error() string { return e.Reason }

func errMalformed() *authError {
	return &authError{"MalformedJWT: The token provided is not a valid JWT"}
}

// verifyJWT checks an HS256 token against the project secret and returns its claims.
func verifyJWT(token, secret string, now time.Time) (*claims, *authError) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errMalformed()
	}
	hdrRaw, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	payRaw, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, errMalformed()
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hdrRaw, &hdr) != nil {
		return nil, errMalformed()
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payRaw, &body) != nil {
		return nil, errMalformed()
	}
	if hdr.Alg != "HS256" {
		return nil, &authError{"JwtSignatureError: Failed to validate JWT signature"}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), sig) {
		return nil, &authError{"JwtSignatureError: Failed to validate JWT signature"}
	}
	c := &claims{Raw: payRaw}
	var role, sub, iss string
	var exp float64
	rawRole, hasRole := body["role"]
	rawExp, hasExp := body["exp"]
	if !hasRole || !hasExp || json.Unmarshal(rawRole, &role) != nil || json.Unmarshal(rawExp, &exp) != nil || role == "" {
		return nil, &authError{"InvalidJWTToken: Fields `role` and `exp` are required in JWT"}
	}
	if v, ok := body["sub"]; ok {
		_ = json.Unmarshal(v, &sub)
	}
	if v, ok := body["iss"]; ok {
		_ = json.Unmarshal(v, &iss)
	}
	c.Role, c.Sub, c.Iss, c.Exp = role, sub, iss, int64(exp)
	if left := now.Unix() - c.Exp; left > 0 {
		return nil, &authError{fmt.Sprintf("InvalidJWTToken: Token has expired %d seconds ago", left)}
	}
	return c, nil
}
