package runner

import (
	"strings"
	"testing"
)

func TestSignAndValidSig(t *testing.T) {
	key := []byte("k")
	sig := Sign(key, "abcd/hello", "1-2.ab", "e30=", "")
	if len(sig) != 64 {
		t.Fatalf("sig length %d", len(sig))
	}
	if !validSig(key, "abcd/hello", "1-2.ab", "e30=", "", sig) {
		t.Fatal("own signature must validate")
	}
	for name, ok := range map[string]bool{
		"other fn":      validSig(key, "efgh/hello", "1-2.ab", "e30=", "", sig),
		"other version": validSig(key, "abcd/hello", "9", "e30=", "", sig),
		"other env":     validSig(key, "abcd/hello", "1-2.ab", "", "", sig),
		"other key":     validSig([]byte("x"), "abcd/hello", "1-2.ab", "e30=", "", sig),
		"no key":        validSig(nil, "abcd/hello", "1-2.ab", "e30=", "", sig),
		"no sig":        validSig(key, "abcd/hello", "1-2.ab", "e30=", "", ""),
		"upper case":    validSig(key, "abcd/hello", "1-2.ab", "e30=", "", strings.ToUpper(sig)),
		"with a list":   validSig(key, "abcd/hello", "1-2.ab", "e30=", "-", sig),
	} {
		if ok {
			t.Errorf("%s: must not validate", name)
		}
	}
}

func TestSignCoversNetList(t *testing.T) {
	key := []byte("k")
	// Without a list the message is the three lines from before the list existed.
	if Sign(key, "a/b", "v", "e30=", "") != Sign(key, "a/b", "v", "e30=", "") {
		t.Fatal("not stable")
	}
	none := Sign(key, "a/b", "v", "e30=", NoNet)
	one := Sign(key, "a/b", "v", "e30=", "api.example.com")
	if none == one || none == Sign(key, "a/b", "v", "e30=", "") {
		t.Fatal("the list must change the signature")
	}
	if validSig(key, "a/b", "v", "e30=", "api.example.com,evil.example", one) {
		t.Fatal("a widened list must not validate")
	}
	if validSig(key, "a/b", "v", "e30=", "", none) {
		t.Fatal("dropping the list must not validate")
	}
	if !validSig(key, "a/b", "v", "e30=", "api.example.com", one) {
		t.Fatal("own signature must validate")
	}
}

func TestNewRefusesWithoutSigningKey(t *testing.T) {
	if _, err := New(Config{RunDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "GB_FN_SIGNING_KEY") {
		t.Fatalf("want a signing key error, got %v", err)
	}
}

func TestNormalizeHostAndParseNet(t *testing.T) {
	for in, want := range map[string]string{
		"api.example.com":      "api.example.com",
		" API.Example.com ":    "api.example.com",
		"api.example.com:443":  "api.example.com:443",
		"10.0.0.5":             "10.0.0.5",
		"10.0.0.5:8080":        "10.0.0.5:8080",
		"[::1]:9000":           "[::1]:9000",
		"[2001:db8::1]":        "[2001:db8::1]",
		"host.docker.internal": "host.docker.internal",
		"localhost":            "localhost",
	} {
		got, err := NormalizeHost(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "*.example.com", "https://a.com", "a.com/x", "a.com:0", "a.com:65536", "a.com:", "a.com:08",
		"user@a.com", "::1", "[::1", "[10.0.0.1]", "-a.com", "a..com", "a.com,b.com", "a com", "[::1]x"} {
		if got, err := NormalizeHost(bad); err == nil {
			t.Errorf("%q: want an error, got %q", bad, got)
		}
	}
	if l, err := ParseNet(""); l != nil || err != nil {
		t.Errorf("empty: %v %v", l, err)
	}
	if l, err := ParseNet(NoNet); l == nil || len(l) != 0 || err != nil {
		t.Errorf("none: %v %v", l, err)
	}
	if l, err := ParseNet("a.com,b.com:8080"); err != nil || len(l) != 2 {
		t.Errorf("list: %v %v", l, err)
	}
	for _, bad := range []string{"A.com", "a.com,", "*", "a.com,-"} {
		if _, err := ParseNet(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	if EncodeNet(nil) != "" || EncodeNet([]string{}) != NoNet || EncodeNet([]string{"a", "b"}) != "a,b" {
		t.Error("EncodeNet")
	}
}

func TestImportArgs(t *testing.T) {
	if importArgs(nil) != "--allow-import" {
		t.Error("no list: any import host")
	}
	got := importArgs([]string{"a.com"})
	if !strings.HasPrefix(got, "--allow-import=deno.land:443,") || !strings.HasSuffix(got, ",a.com") {
		t.Errorf("list: %s", got)
	}
	if !strings.Contains(importArgs([]string{}), "esm.sh:443") {
		t.Error("no network: default import hosts stay")
	}
}

func TestNetArgs(t *testing.T) {
	if netArgs(nil) != "--allow-net" || netArgs([]string{}) != "" || netArgs([]string{"a.com", "b:1"}) != "--allow-net=a.com,b:1" {
		t.Error("netArgs")
	}
}
