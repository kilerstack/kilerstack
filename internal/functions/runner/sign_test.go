package runner

import (
	"strings"
	"testing"
)

func TestSignAndValidSig(t *testing.T) {
	key := []byte("k")
	sig := Sign(key, "abcd/hello", "1-2.ab", "e30=")
	if len(sig) != 64 {
		t.Fatalf("sig length %d", len(sig))
	}
	if !validSig(key, "abcd/hello", "1-2.ab", "e30=", sig) {
		t.Fatal("own signature must validate")
	}
	for name, ok := range map[string]bool{
		"other fn":      validSig(key, "efgh/hello", "1-2.ab", "e30=", sig),
		"other version": validSig(key, "abcd/hello", "9", "e30=", sig),
		"other env":     validSig(key, "abcd/hello", "1-2.ab", "", sig),
		"other key":     validSig([]byte("x"), "abcd/hello", "1-2.ab", "e30=", sig),
		"no key":        validSig(nil, "abcd/hello", "1-2.ab", "e30=", sig),
		"no sig":        validSig(key, "abcd/hello", "1-2.ab", "e30=", ""),
		"upper case":    validSig(key, "abcd/hello", "1-2.ab", "e30=", strings.ToUpper(sig)),
	} {
		if ok {
			t.Errorf("%s: must not validate", name)
		}
	}
}

func TestNewRefusesWithoutSigningKey(t *testing.T) {
	if _, err := New(Config{RunDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "GB_FN_SIGNING_KEY") {
		t.Fatalf("want a signing key error, got %v", err)
	}
}
