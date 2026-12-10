package backup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	src, enc, out := filepath.Join(dir, "a"), filepath.Join(dir, "a.enc"), filepath.Join(dir, "a.out")
	plain := []byte("projects: jwt_secret=very-secret\n")
	if err := os.WriteFile(src, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	key := "a-long-random-backup-key-0123456789"
	if err := encryptFile(key, src, enc); err != nil {
		t.Fatal(err)
	}
	sealed, _ := os.ReadFile(enc)
	if !strings.HasPrefix(string(sealed), encMagic) || strings.Contains(string(sealed), "very-secret") {
		t.Fatal("encrypted file must start with the magic and not contain the plaintext")
	}
	if err := DecryptFile(key, enc, out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != string(plain) {
		t.Fatalf("round trip: %q", got)
	}
	if err := DecryptFile("another-key-of-enough-length", enc, out); err == nil {
		t.Fatal("a wrong key must fail")
	}
	sealed[len(sealed)-1] ^= 1
	_ = os.WriteFile(enc, sealed, 0o600)
	if err := DecryptFile(key, enc, out); err == nil {
		t.Fatal("a damaged file must fail")
	}
	if err := encryptFile("short", src, enc); err == nil {
		t.Fatal("a short key must be refused")
	}
}

func TestMetaStampsAndPrune(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	var stamps []string
	for i := 0; i < 40; i++ { // one per day for 40 days
		ts := now.AddDate(0, 0, -i).Format("20060102T150405Z")
		stamps = append(stamps, ts)
		for _, n := range []string{ts + ".meta.dump", ts + ".globals.sql"} {
			if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "junk.meta.dump"), nil, 0o600) // not a timestamp: ignored
	got, err := metaStamps(dir)
	if err != nil || len(got) != 40 || got[0] != stamps[0] {
		t.Fatalf("stamps: %v %v", len(got), err)
	}
	s := &Service{}
	if err := s.pruneMeta(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	left, _ := metaStamps(dir)
	if len(left) < KeepDays || len(left) > KeepDays+KeepWeeks {
		t.Fatalf("after prune %d meta backups left", len(left))
	}
	if left[0] != stamps[0] {
		t.Fatal("the newest meta backup must stay")
	}
	for _, ts := range left {
		if !fileExists(filepath.Join(dir, ts+".globals.sql")) {
			t.Fatalf("%s: globals file must stay with its dump", ts)
		}
	}
}

func TestWebhookAlert(t *testing.T) {
	var body map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
	}))
	defer srv.Close()
	if err := postWebhook(context.Background(), srv.URL, "subject\nline"); err != nil {
		t.Fatal(err)
	}
	if body["text"] != "subject\nline" || body["content"] != "subject\nline" {
		t.Fatalf("webhook body %v", body)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	if err := postWebhook(context.Background(), bad.URL, "x"); err == nil {
		t.Fatal("a 500 answer must be an error")
	}
}
