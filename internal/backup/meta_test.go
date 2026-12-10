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
	if !strings.HasPrefix(string(sealed), encMagic2) || strings.Contains(string(sealed), "very-secret") {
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

func TestStreamEncryptionLargeAndTampered(t *testing.T) {
	dir := t.TempDir()
	key := "a-long-random-backup-key-0123456789"
	for _, size := range []int{0, 1, encChunk - 1, encChunk, encChunk + 1, 3*encChunk + 12345} {
		src, enc, out := filepath.Join(dir, "s"), filepath.Join(dir, "s.enc"), filepath.Join(dir, "s.out")
		plain := make([]byte, size)
		for i := range plain {
			plain[i] = byte(i * 7)
		}
		if err := os.WriteFile(src, plain, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := encryptFile(key, src, enc); err != nil {
			t.Fatal(size, err)
		}
		if err := DecryptFile(key, enc, out); err != nil {
			t.Fatal(size, err)
		}
		got, _ := os.ReadFile(out)
		if string(got) != string(plain) {
			t.Fatalf("size %d: round trip differs", size)
		}
		if size <= encChunk {
			continue
		}
		// Cut the last chunk off: the file must not decrypt (truncation is detected).
		sealed, _ := os.ReadFile(enc)
		last := len(sealed) - (12345 + 16 + 4)
		if size == 3*encChunk+12345 {
			_ = os.WriteFile(enc, sealed[:last], 0o600)
			if err := DecryptFile(key, enc, out+"2"); err == nil {
				t.Fatal("a file without its last chunk must not decrypt")
			}
			if _, err := os.Stat(out + "2"); err == nil {
				t.Fatal("a failed decryption must leave no output file")
			}
		}
	}
}

func TestDecryptReadsFirstFormat(t *testing.T) {
	dir := t.TempDir()
	key := "a-long-random-backup-key-0123456789"
	aead, _ := gcmFor(key)
	nonce := make([]byte, aead.NonceSize())
	data := append([]byte(encMagic), nonce...)
	data = aead.Seal(data, nonce, []byte("old meta dump"), []byte(encMagic))
	src, out := filepath.Join(dir, "old.enc"), filepath.Join(dir, "old")
	_ = os.WriteFile(src, data, 0o600)
	if err := DecryptFile(key, src, out); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "old meta dump" {
		t.Fatalf("%q", got)
	}
}
