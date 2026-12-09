package gateway

import (
	"net/http/httptest"
	"testing"
)

func TestVerifyIsRateLimited(t *testing.T) {
	cases := map[string]string{
		"/auth/v1/verify":                "verify",
		"/auth/v1/factors/abc/verify":    "verify",
		"/auth/v1/factors/abc/challenge": "verify",
		"/auth/v1/token":                 "token",
		"/auth/v1/user":                  "",
	}
	for path, want := range cases {
		if got, _ := authBucket("POST", path); got != want {
			t.Errorf("%s: bucket %q, want %q", path, got, want)
		}
	}
}

func TestVerifyNeedsKeyUnlessRedirect(t *testing.T) {
	if !authNeedsNoAPIKey(httptest.NewRequest("GET", "/auth/v1/verify?token=x", nil)) {
		t.Error("GET verify (email link) must pass without apikey")
	}
	if authNeedsNoAPIKey(httptest.NewRequest("POST", "/auth/v1/verify", nil)) {
		t.Error("POST verify must need the apikey")
	}
}
