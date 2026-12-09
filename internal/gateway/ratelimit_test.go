package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLimiterWindow(t *testing.T) {
	l := newLimiter()
	t0 := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("k", 3, time.Minute, t0); !ok {
			t.Fatalf("hit %d should pass", i+1)
		}
	}
	ok, retry := l.allow("k", 3, time.Minute, t0.Add(10*time.Second))
	if ok || retry != 50*time.Second {
		t.Fatalf("4th hit: ok=%v retry=%v, want blocked with 50s", ok, retry)
	}
	if ok, _ := l.allow("other", 3, time.Minute, t0); !ok {
		t.Fatal("another key must not share the count")
	}
	if ok, _ := l.allow("k", 3, time.Minute, t0.Add(61*time.Second)); !ok {
		t.Fatal("window must reset after a minute")
	}
}

func TestAuthBucket(t *testing.T) {
	cases := []struct {
		method, path, bucket string
	}{
		{"POST", "/auth/v1/token", "token"},
		{"POST", "/auth/v1/token/", "token"},
		{"POST", "/auth/v1/signup", "mail"},
		{"POST", "/auth/v1/recover", "mail"},
		{"GET", "/auth/v1/token", ""},
		{"GET", "/auth/v1/user", ""},
		{"POST", "/auth/v1/logout", ""},
		{"POST", "/rest/v1/token", ""},
	}
	for _, c := range cases {
		if b, _ := authBucket(c.method, c.path); b != c.bucket {
			t.Errorf("%s %s: bucket %q, want %q", c.method, c.path, b, c.bucket)
		}
	}
}

func TestClientIP(t *testing.T) {
	mk := func(remote, xff string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return r
	}
	if got := clientIP(mk("127.0.0.1:5000", "203.0.113.9")); got != "203.0.113.9" {
		t.Errorf("behind proxy: %s", got)
	}
	// A client that sets its own header gets the proxy-appended entry last.
	if got := clientIP(mk("127.0.0.1:5000", "1.2.3.4, 203.0.113.9")); got != "203.0.113.9" {
		t.Errorf("forged first entry must lose: %s", got)
	}
	// A direct (non-loopback) caller cannot forge its address.
	if got := clientIP(mk("198.51.100.7:4000", "1.2.3.4")); got != "198.51.100.7" {
		t.Errorf("direct caller: %s", got)
	}
	if got := clientIP(mk("127.0.0.1:5000", "not-an-ip")); got != "127.0.0.1" {
		t.Errorf("garbage header: %s", got)
	}
}

func TestAccountBucket(t *testing.T) {
	cases := []struct {
		method, path, query, want string
	}{
		{"POST", "/auth/v1/token", "grant_type=password", "acct-pass"},
		{"POST", "/auth/v1/token", "grant_type=refresh_token", ""},
		{"POST", "/auth/v1/verify", "", "acct-verify"},
		{"POST", "/auth/v1/recover", "", "acct-mail"},
		{"POST", "/auth/v1/otp", "", "acct-mail"},
		{"GET", "/auth/v1/token", "grant_type=password", ""},
		{"POST", "/auth/v1/user", "", ""},
	}
	for _, c := range cases {
		if got, _, _ := accountBucket(c.method, c.path, c.query); got != c.want {
			t.Errorf("%s %s?%s: %q, want %q", c.method, c.path, c.query, got, c.want)
		}
	}
}

func TestAccountIDKeepsBodyAndHidesAddress(t *testing.T) {
	body := `{"email":"  Alice@Example.COM ","password":"x"}`
	r := httptest.NewRequest("POST", "/auth/v1/token?grant_type=password", strings.NewReader(body))
	id := accountID(r)
	if id == "" || strings.Contains(id, "alice") {
		t.Fatalf("id %q must be a hash", id)
	}
	again := httptest.NewRequest("POST", "/", strings.NewReader(`{"email":"alice@example.com"}`))
	if accountID(again) != id {
		t.Fatal("the same address in another case must give the same id")
	}
	b, _ := io.ReadAll(r.Body)
	if string(b) != body {
		t.Fatalf("the body must stay readable for the upstream, got %q", b)
	}
	if accountID(httptest.NewRequest("POST", "/", strings.NewReader(`not json`))) != "" {
		t.Fatal("no id without JSON")
	}
	if accountID(httptest.NewRequest("POST", "/", strings.NewReader(`{"password":"x"}`))) != "" {
		t.Fatal("no id without an address")
	}
}

func TestLimiterFloodDoesNotUnlock(t *testing.T) {
	l := newLimiter()
	now := time.Now()
	for i := 0; i < 10; i++ {
		l.allow("victim", 10, time.Minute, now)
	}
	if ok, _ := l.allow("victim", 10, time.Minute, now); ok {
		t.Fatal("the victim must be locked")
	}
	for i := 0; i < 9000; i++ { // an attacker fills the table with random keys
		l.allow("k"+strconv.Itoa(i), 10, time.Minute, now)
	}
	if ok, _ := l.allow("victim", 10, time.Minute, now); ok {
		t.Fatal("flooding the table must not unlock a locked account")
	}
}
