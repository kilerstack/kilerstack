package authbuiltin

import "testing"

func TestHashEnv(t *testing.T) {
	a := hashEnv(map[string]string{"A": "1", "B": "2"})
	if a != hashEnv(map[string]string{"B": "2", "A": "1"}) {
		t.Error("the hash must not depend on map order")
	}
	if a == hashEnv(map[string]string{"A": "1", "B": "3"}) {
		t.Error("a changed value must change the hash")
	}
	// "A=1" + "B=2" must not collide with a single key "A" = "1\x00B=2"
	if hashEnv(map[string]string{"A": "1", "B": "2"}) == hashEnv(map[string]string{"A": "1B=2"}) {
		t.Error("key and value boundaries must count")
	}
}

func TestRing(t *testing.T) {
	g := &ring{max: 3}
	if g.tail(10) != "" {
		t.Error("empty ring")
	}
	for _, l := range []string{"a", "b\n", "c", "d"} {
		g.add(l)
	}
	if got := g.tail(10); got != "b\nc\nd\n" {
		t.Errorf("got %q", got)
	}
	if got := g.tail(2); got != "c\nd\n" {
		t.Errorf("got %q", got)
	}
}

func TestSecretKey(t *testing.T) {
	for _, k := range []string{"GOTRUE_SMTP_PASS", "GOTRUE_JWT_SECRET", "GOTRUE_EXTERNAL_GITHUB_SECRET", "GOTRUE_DB_DATABASE_URL",
		"GOTRUE_SECURITY_CAPTCHA_SECRET", "GOTRUE_HOOK_SEND_EMAIL_SECRETS", "GOTRUE_EXTERNAL_APPLE_KEY"} {
		if !secretKey(k) {
			t.Errorf("%s must be blanked", k)
		}
	}
	for _, k := range []string{"GOTRUE_SMTP_HOST", "GOTRUE_RATE_LIMIT_HEADER", "GOTRUE_EXTERNAL_GITHUB_CLIENT_ID", "API_EXTERNAL_URL"} {
		if secretKey(k) {
			t.Errorf("%s is not secret", k)
		}
	}
}
