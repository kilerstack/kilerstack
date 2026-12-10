package kilerstack

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestNewClientValidation(t *testing.T) {
	for _, tc := range []struct{ url, key string }{
		{"", "k"}, {"localhost:8000", "k"}, {"ftp://x", "k"}, {"http://x/p/a", ""}, {"http://x/p/a", "  "},
	} {
		if _, err := NewClient(tc.url, tc.key); err == nil {
			t.Errorf("NewClient(%q, %q) must fail", tc.url, tc.key)
		}
	}
	c, err := NewClient("https://x.example.com/p/abc/", " key ")
	mustNoErr(t, err)
	mustEq(t, "url trims slash", c.URL(), "https://x.example.com/p/abc")
	mustEq(t, "key trims space", c.key, "key")
}

func TestRequestsCarryKeyAndHeaders(t *testing.T) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) { writeJSON(w, 200, []any{}) }}
	c, _ := newTestClient(t, rec, WithHeader("X-Custom", "yes"))
	_, err := c.From("t").Select("*").Execute(context.Background())
	mustNoErr(t, err)
	h := rec.last().Header
	mustEq(t, "apikey", h.Get("apikey"), "anon-key")
	mustEq(t, "authorization", h.Get("Authorization"), "Bearer anon-key")
	mustEq(t, "custom header", h.Get("X-Custom"), "yes")
	if !strings.HasPrefix(h.Get("User-Agent"), "kilerstack-go/") {
		t.Fatalf("user agent: %q", h.Get("User-Agent"))
	}
}

func TestParseAPIError(t *testing.T) {
	cases := []struct {
		name, service, body string
		status              int
		want                APIError
	}{
		{"postgrest", ServiceREST, `{"code":"23505","details":"Key (id)=(1) exists.","hint":null,"message":"duplicate key"}`, 409,
			APIError{Service: ServiceREST, Status: 409, Code: "23505", Message: "duplicate key", Details: "Key (id)=(1) exists."}},
		{"gotrue", ServiceAuth, `{"code":400,"error_code":"invalid_credentials","msg":"Invalid login credentials"}`, 400,
			APIError{Service: ServiceAuth, Status: 400, Code: "invalid_credentials", Message: "Invalid login credentials"}},
		{"gotrue oauth style", ServiceAuth, `{"error":"invalid_grant","error_description":"Invalid Refresh Token"}`, 400,
			APIError{Service: ServiceAuth, Status: 400, Code: "invalid_grant", Message: "Invalid Refresh Token"}},
		{"storage", ServiceStorage, `{"statusCode":"404","error":"not_found","message":"Object not found"}`, 404,
			APIError{Service: ServiceStorage, Status: 404, Code: "not_found", Message: "Object not found"}},
		{"plain text", ServiceStorage, `Bad gateway`, 502, APIError{Service: ServiceStorage, Status: 502, Message: "Bad gateway"}},
	}
	for _, tc := range cases {
		got := parseAPIError(tc.service, tc.status, []byte(tc.body))
		if *got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, *got, tc.want)
		}
	}
}

func TestAPIErrorIsTyped(t *testing.T) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		writeJSON(w, 401, map[string]any{"code": "PGRST301", "message": "JWT expired", "details": nil, "hint": nil})
	}}
	c, _ := newTestClient(t, rec)
	_, err := c.From("t").Select("*").Execute(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("want *APIError, got %T: %v", err, err)
	}
	mustEq(t, "status", ae.Status, 401)
	mustEq(t, "code", ae.Code, "PGRST301")
	if !strings.Contains(err.Error(), "JWT expired") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("message: %v", err)
	}
}

func TestNetworkErrorsHideQueryStrings(t *testing.T) {
	c, err := NewClient("http://127.0.0.1:1/p/abc", "k")
	mustNoErr(t, err)
	defer c.Close()
	_, err = c.Storage.From("b").UploadToSignedURL(context.Background(), "x", "SECRET-TOKEN", strings.NewReader("x"), nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "SECRET-TOKEN") {
		t.Fatalf("the error leaks the token: %v", err)
	}
}

func TestEscapePath(t *testing.T) {
	mustEq(t, "escape", escapePath("/a b/ü/c#1.png"), "a%20b/%C3%BC/c%231.png")
}
