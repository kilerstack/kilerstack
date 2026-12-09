package project

import "testing"

func TestKeys(t *testing.T) {
	secret, err := NewJWTSecret()
	if err != nil || len(secret) != 64 {
		t.Fatalf("secret: %v %d", err, len(secret))
	}
	for _, role := range []string{"anon", "service_role"} {
		k, err := SignKey(secret, "abcd", role)
		if err != nil {
			t.Fatal(err)
		}
		got, err := VerifyKey(secret, k)
		if err != nil || got != role {
			t.Fatalf("verify %s: %q %v", role, got, err)
		}
		if _, err := VerifyKey(secret+"x", k); err == nil {
			t.Fatal("wrong secret accepted")
		}
	}
}

func TestProtectedEnv(t *testing.T) {
	if !isProtected(ScopeAuth, "GOTRUE_DB_DATABASE_URL") || isProtected(ScopeAuth, "GOTRUE_SMTP_HOST") {
		t.Fatal("protected list wrong")
	}
}
