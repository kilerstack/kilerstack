package builtin

import (
	"strings"
	"testing"
	"time"
)

func TestVerifyJWT(t *testing.T) {
	now := time.Now()
	ok := mkToken(t, testSecret, map[string]any{"role": "authenticated", "sub": "u1", "exp": now.Add(time.Hour).Unix(), "iss": "supabase"})
	c, err := verifyJWT(ok, testSecret, now)
	if err != nil || c.Role != "authenticated" || c.Sub != "u1" || c.Iss != "supabase" || !strings.Contains(string(c.Raw), `"sub":"u1"`) {
		t.Fatalf("valid token: %+v %v", c, err)
	}
	// Same texts the Elixir server answers with.
	cases := map[string]string{
		"garbage":     "MalformedJWT: The token provided is not a valid JWT",
		"a.b":         "MalformedJWT: The token provided is not a valid JWT",
		"":            "MalformedJWT: The token provided is not a valid JWT",
		"@@@.@@@.@@@": "MalformedJWT: The token provided is not a valid JWT",
		mkToken(t, "other-secret", map[string]any{"role": "anon", "exp": now.Add(time.Hour).Unix()}):      "JwtSignatureError: Failed to validate JWT signature",
		mkToken(t, testSecret, map[string]any{"role": "anon"}):                                            "InvalidJWTToken: Fields `role` and `exp` are required in JWT",
		mkToken(t, testSecret, map[string]any{"exp": now.Add(time.Hour).Unix()}):                          "InvalidJWTToken: Fields `role` and `exp` are required in JWT",
		mkToken(t, testSecret, map[string]any{"role": "anon", "exp": now.Add(-100 * time.Second).Unix()}): "InvalidJWTToken: Token has expired 100 seconds ago",
	}
	for tok, want := range cases {
		_, err := verifyJWT(tok, testSecret, now)
		if err == nil || err.Reason != want {
			t.Errorf("token %.20q: got %v want %q", tok, err, want)
		}
	}
}
