package runner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// The runtime port is reachable from inside the runtime container, so a
// function can send a request to it directly. Without a check it could name a
// function of another project in X-Gb-Fn (skipping that project's verify_jwt),
// choose its env in X-Gb-Env or widen its network list in X-Gb-Net. The
// kilerstack gateway therefore signs the internal headers with a key that only
// it and the supervisor know (GB_FN_SIGNING_KEY; workers get a clean env). A
// function never sees the signature of another request, so it cannot forge one.

// SigHeader carries the hex HMAC-SHA256 of the internal headers.
const SigHeader = "X-Gb-Sig"

// NetHeader carries the network list of a function (see ParseNet). No header
// means any host.
const NetHeader = "X-Gb-Net"

// Sign returns the signature of one request: HMAC-SHA256 over the checked
// function ("<ref>/<slug>"), the version token, the X-Gb-Env value and, when
// the request has one, the X-Gb-Net value. None of the parts can hold a
// newline (fn and version are checked names, env is base64, net is a host
// list), so the message is unambiguous; a request without a network list
// signs the same three lines as before the list existed.
// edge/main/index.ts computes the same value.
func Sign(key []byte, fn, version, env, net string) string {
	msg := fn + "\n" + version + "\n" + env
	if net != "" {
		msg += "\n" + net
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// validSig reports whether sig is the signature of the headers under key.
// An empty key never validates: the runtime refuses to run unsigned requests.
func validSig(key []byte, fn, version, env, net, sig string) bool {
	if len(key) == 0 || sig == "" {
		return false
	}
	want := Sign(key, fn, version, env, net)
	return hmac.Equal([]byte(want), []byte(sig))
}
