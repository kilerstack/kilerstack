package builtin

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseTextV1AndV2(t *testing.T) {
	m, err := parseText(vsn1, []byte(`{"topic":"realtime:a","event":"phx_join","payload":{"x":1},"ref":"3","join_ref":"1"}`))
	if err != nil || m.Topic != "realtime:a" || m.Event != "phx_join" || m.Ref != "3" || m.JoinRef != "1" || string(m.Payload) != `{"x":1}` {
		t.Fatalf("v1: %+v %v", m, err)
	}
	m, err = parseText(vsn1, []byte(`{"topic":"phoenix","event":"heartbeat","payload":{},"ref":"7","join_ref":null}`))
	if err != nil || m.JoinRef != "" || m.Ref != "7" {
		t.Fatalf("v1 null join_ref: %+v %v", m, err)
	}
	m, err = parseText(vsn2, []byte(`["1","2","realtime:b","broadcast",{"type":"broadcast"}]`))
	if err != nil || m.JoinRef != "1" || m.Ref != "2" || m.Topic != "realtime:b" || m.Event != "broadcast" {
		t.Fatalf("v2: %+v %v", m, err)
	}
	m, err = parseText(vsn2, []byte(`[null,"9","phoenix","heartbeat",{}]`))
	if err != nil || m.JoinRef != "" || m.Ref != "9" {
		t.Fatalf("v2 null join_ref: %+v %v", m, err)
	}
	for _, bad := range []string{``, `[]`, `[1,2,3]`, `{"topic":`, `"x"`} {
		if _, err := parseText(vsn2, []byte(bad)); err == nil {
			t.Errorf("v2 accepted %q", bad)
		}
	}
	if _, err := parseText(vsn1, []byte(`[1]`)); err == nil {
		t.Error("v1 accepted an array")
	}
}

func TestParseBinaryUserBroadcastPush(t *testing.T) {
	// Layout from realtime-js Serializer._encodeUserBroadcastPush.
	joinRef, ref, topic, event, meta := "1", "12", "realtime:room", "ping", `{"persist":true}`
	payload := `{"n":1}`
	b := []byte{3, byte(len(joinRef)), byte(len(ref)), byte(len(topic)), byte(len(event)), byte(len(meta)), 1}
	b = append(b, joinRef+ref+topic+event+meta+payload...)
	m, err := parseBinary(b)
	if err != nil {
		t.Fatal(err)
	}
	if m.JoinRef != joinRef || m.Ref != ref || m.Topic != topic || m.BinEvent != event || string(m.BinMeta) != meta || string(m.BinPayload) != payload || m.BinEnc != encJSON {
		t.Fatalf("%+v", m)
	}
	if _, err := parseBinary(b[:10]); err == nil {
		t.Error("short frame accepted")
	}
	if _, err := parseBinary([]byte{9, 0, 0, 0, 0, 0, 0}); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestEncodeTextBothSerializers(t *testing.T) {
	m := &outMsg{JoinRef: "1", Ref: "5", Topic: "realtime:a", Event: evReply, Payload: []byte(`{"status":"ok","response":{}}`)}
	var a []any
	if err := json.Unmarshal(encodeText(vsn2, m), &a); err != nil || !reflect.DeepEqual(a[:4], []any{"1", "5", "realtime:a", "phx_reply"}) {
		t.Fatalf("v2: %v %v", a, err)
	}
	var o map[string]any
	if err := json.Unmarshal(encodeText(vsn1, m), &o); err != nil || o["ref"] != "5" || o["topic"] != "realtime:a" || o["event"] != "phx_reply" {
		t.Fatalf("v1: %v %v", o, err)
	}
	if _, has := o["join_ref"]; has {
		t.Error("the V1 serializer has no join_ref")
	}
	// A push has null ref and null join_ref in v2.
	p := push("", "realtime:a", evPresSt, map[string]any{})
	if got := string(encodeText(vsn2, p)); got != `[null,null,"realtime:a","presence_state",{}]` {
		t.Fatalf("push: %s", got)
	}
}

func TestEncodeUserBroadcastMatchesClientDecoder(t *testing.T) {
	// The client reads: [4, topicLen, eventLen, metaLen, enc, topic, event, meta, payload].
	b := encodeUserBroadcast("realtime:room", "ping", []byte(`{"id":"x"}`), encJSON, []byte(`{"a":1}`))
	if b[0] != 4 || int(b[1]) != len("realtime:room") || int(b[2]) != 4 || int(b[3]) != len(`{"id":"x"}`) || b[4] != 1 {
		t.Fatalf("header % x", b[:5])
	}
	if got := string(b[5:]); got != `realtime:roomping{"id":"x"}{"a":1}` {
		t.Fatalf("body %q", got)
	}
	if encodeUserBroadcast(strings.Repeat("t", 256), "e", nil, encJSON, nil) != nil {
		t.Error("a topic over 255 bytes cannot use the binary frame")
	}
}

func TestInjectErrors(t *testing.T) {
	got := string(injectErrors(`{"type": "INSERT", "table": "t"}`, nil))
	if got != `{"type": "INSERT", "table": "t","errors":null}` {
		t.Fatal(got)
	}
	var v map[string]any
	if err := json.Unmarshal(injectErrors(`{"type":"INSERT","schema":"public","table":"t3"}`, []string{"Error 400: Bad Request, no primary key"}), &v); err != nil {
		t.Fatal(err)
	}
	if v["columns"] == nil || v["record"] == nil || v["commit_timestamp"] != nil || v["errors"] == nil {
		t.Fatalf("error row: %v", v)
	}
	if err := json.Unmarshal(injectErrors(`{"columns":[],"record":{"a":1}}`, []string{"Error 413: Payload Too Large"}), &v); err != nil || v["errors"] == nil {
		t.Fatalf("413: %v %v", v, err)
	}
}

func TestRateCounter(t *testing.T) {
	var r rateCounter
	for i := 0; i < 3; i++ {
		if !r.allow(3) {
			t.Fatalf("event %d refused", i)
		}
	}
	if r.allow(3) {
		t.Fatal("fourth event in the same second must be refused")
	}
	if !r.allow(0) {
		t.Fatal("limit 0 means unlimited")
	}
	time.Sleep(1100 * time.Millisecond)
	if !r.allow(3) {
		t.Fatal("a new second resets the counter")
	}
}

func TestPersistRequested(t *testing.T) {
	for in, want := range map[string]bool{``: false, `{"persist":true}`: true, `{"persist":{"ttl":60}}`: true, `{"persist":false}`: false, `{"other":1}`: false, `nope`: false} {
		if got := persistRequested([]byte(in)); got != want {
			t.Errorf("persistRequested(%q) = %v", in, got)
		}
	}
}

func TestNewUUIDShape(t *testing.T) {
	u := newUUID()
	if len(u) != 36 || u[8] != '-' || u[13] != '-' || u[14] != '4' || u[18] != '-' || u[23] != '-' {
		t.Fatalf("uuid %q", u)
	}
	if u == newUUID() {
		t.Fatal("uuids repeat")
	}
}
