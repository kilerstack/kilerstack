package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
)

func testAuth() *Auth { return NewAuth(&app.App{Cfg: &config.Config{AdminPassword: "right-password"}}) }

func TestLockoutAfterFiveFailures(t *testing.T) {
	au := testAuth()
	for i := 0; i < 5; i++ {
		if ok, _ := au.CheckPassword("1.2.3.4", "wrong"); ok {
			t.Fatal("wrong password accepted")
		}
	}
	// Locked: even the right password fails, with a wait time.
	ok, retry := au.CheckPassword("1.2.3.4", "right-password")
	if ok || retry <= 0 {
		t.Fatalf("expected lock, got ok=%v retry=%v", ok, retry)
	}
	// Another client is not locked.
	if ok, _ := au.CheckPassword("5.6.7.8", "right-password"); !ok {
		t.Fatal("other IP must not be locked")
	}
}

func TestSuccessResetsFailures(t *testing.T) {
	au := testAuth()
	for i := 0; i < 4; i++ {
		au.CheckPassword("1.1.1.1", "wrong")
	}
	if ok, _ := au.CheckPassword("1.1.1.1", "right-password"); !ok {
		t.Fatal("right password refused")
	}
	for i := 0; i < 4; i++ {
		au.CheckPassword("1.1.1.1", "wrong")
	}
	if ok, _ := au.CheckPassword("1.1.1.1", "right-password"); !ok {
		t.Fatal("counter was not reset by the success")
	}
}

func TestSessionAndCSRF(t *testing.T) {
	au := testAuth()
	rec := httptest.NewRecorder()
	login := httptest.NewRequest("POST", "/api/admin/login", nil)
	csrf := au.StartSession(rec, login)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatalf("cookie: %+v", cookies)
	}
	if cookies[0].Name != "kilerstack_session" {
		t.Errorf("plain HTTP cookie name %q", cookies[0].Name)
	}

	mk := func(method, token, origin string) *http.Request {
		r := httptest.NewRequest(method, "http://panel.local/api/admin/projects", nil)
		r.AddCookie(cookies[0])
		if token != "" {
			r.Header.Set("X-CSRF-Token", token)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	if p, _, _ := au.Authenticate(mk("GET", "", "")); p == nil || p.Kind != "session" {
		t.Error("GET with a session must pass without CSRF token")
	}
	if p, st, _ := au.Authenticate(mk("POST", "", "")); p != nil || st != http.StatusForbidden {
		t.Error("POST without CSRF token must be refused")
	}
	if p, _, _ := au.Authenticate(mk("POST", "wrong", "")); p != nil {
		t.Error("POST with a wrong CSRF token must be refused")
	}
	if p, _, _ := au.Authenticate(mk("POST", csrf, "")); p == nil {
		t.Error("POST with the right CSRF token must pass")
	}
	if p, st, _ := au.Authenticate(mk("POST", csrf, "http://evil.example")); p != nil || st != http.StatusForbidden {
		t.Error("cross-origin POST must be refused")
	}
	if p, _, _ := au.Authenticate(mk("POST", csrf, "http://panel.local")); p == nil {
		t.Error("same-origin POST must pass")
	}

	end := httptest.NewRecorder()
	au.EndSession(end, mk("POST", csrf, ""))
	if p, st, _ := au.Authenticate(mk("GET", "", "")); p != nil || st != http.StatusUnauthorized {
		t.Error("a logged-out session must be refused")
	}
}

func TestBadBearer(t *testing.T) {
	au := testAuth()
	r := httptest.NewRequest("GET", "/api/admin/projects", nil)
	r.Header.Set("Authorization", "Bearer eyJhbGciOi.not-an-admin-token")
	if p, st, _ := au.Authenticate(r); p != nil || st != http.StatusUnauthorized {
		t.Error("a Bearer value without the gbt_ prefix must be refused before any DB lookup")
	}
}

func TestClientIPTrustsOnlyLoopbackProxy(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "203.0.113.9:5000"
	r.Header.Set("X-Forwarded-For", "9.9.9.9")
	if ip := ClientIP(r); ip != "203.0.113.9" {
		t.Errorf("remote client forged XFF: %s", ip)
	}
	r.RemoteAddr = "127.0.0.1:5000"
	if ip := ClientIP(r); ip != "9.9.9.9" {
		t.Errorf("loopback proxy XFF ignored: %s", ip)
	}
}
