package runner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// The runtime port is reachable from inside the runtime container, so a
// function can send a request to it directly. Without a check it could name a
// function of another project in X-Gb-Fn (skipping that project's verify_jwt)
// and choose its env in X-Gb-Env. The kilerstack gateway therefore signs the
// three internal headers with a key that only it and the supervisor know
// (GB_FN_SIGNING_KEY; workers get a clean env). A function never sees the
// signature of another project's request, so it cannot forge one.

// SigHeader carries the hex HMAC-SHA256 of the internal headers.
const SigHeader = "X-Gb-Sig"

// Sign returns the signature of one request: HMAC-SHA256 over the checked
// function ("<ref>/<slug>"), the version token and the X-Gb-Env value.
// edge/main/index.ts computes the same value.
func Sign(key []byte, fn, version, env string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(fn + "\n" + version + "\n" + env))
	return hex.EncodeToString(mac.Sum(nil))
}

// validSig reports whether sig is the signature of the headers under key.
// An empty key never validates: the runtime refuses to run unsigned requests.
func validSig(key []byte, fn, version, env, sig string) bool {
	if len(key) == 0 || sig == "" {
		return false
	}
	want := Sign(key, fn, version, env)
	return hmac.Equal([]byte(want), []byte(sig))
}
