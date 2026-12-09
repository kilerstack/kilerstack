package gateway

import (
	"net/http"
	"net/http/httptest"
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
