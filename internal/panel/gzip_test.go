package panel

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithGzip(t *testing.T) {
	body := strings.Repeat("<tr><td>row</td></tr>", 500)
	h := withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", "999")
		_, _ = w.Write([]byte(body))
	}))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Content-Length") != "" {
		t.Fatalf("headers: %v", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if string(got) != body {
		t.Error("body changed by gzip")
	}
	if rec.Body.Len() > len(body)/5 {
		t.Errorf("not compressed: %d of %d", rec.Body.Len(), len(body))
	}

	// no Accept-Encoding, a binary type, 304 and 204 stay as they are
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest("GET", "/x", nil))
	if plain.Header().Get("Content-Encoding") != "" || plain.Body.String() != body {
		t.Error("a client without gzip must get the plain body")
	}
	bin := withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG"))
	}))
	rb := httptest.NewRecorder()
	bin.ServeHTTP(rb, req)
	if rb.Header().Get("Content-Encoding") != "" {
		t.Error("an image must not be compressed")
	}
	nc := withGzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	rn := httptest.NewRecorder()
	nc.ServeHTTP(rn, req)
	if rn.Code != http.StatusNoContent || rn.Header().Get("Content-Encoding") != "" {
		t.Error("204 must stay empty")
	}
}

func TestInlineSafe(t *testing.T) {
	for ct, want := range map[string]bool{"image/png": true, "image/png; charset=x": true, "application/pdf": true, "video/mp4": true, "audio/mpeg": true,
		"application/javascript": false, "text/html": false, "image/svg+xml": false, "application/atom+xml": false, "": false} {
		if inlineSafe(ct) != want {
			t.Errorf("inlineSafe(%q) = %v", ct, !want)
		}
	}
}

func TestTeRowLabel(t *testing.T) {
	if got := (teRowView{Key: `{"id":"1"}`}).Label(); got != "id 1" {
		t.Errorf("label = %q", got)
	}
	if got := (teRowView{Key: `{"b":"2","a":"1"}`}).Label(); got != "a 1, b 2" {
		t.Errorf("label = %q", got)
	}
	if got := (teRowView{Key: "not json"}).Label(); got != "" {
		t.Errorf("label = %q", got)
	}
}
