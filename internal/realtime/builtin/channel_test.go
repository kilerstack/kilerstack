package builtin

import (
	"errors"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHeartbeatAndJoinReply(t *testing.T) {
	for _, vsn := range []string{"1.0.0", "2.0.0"} {
		_, hs := testServer(t, Limits{})
		c := dialWS(t, hs, vsn, anonToken(t))
		ref := c.send("", "phoenix", evHeart, map[string]any{})
		m := c.expect(2 * time.Second)
		if m.Event != evReply || m.Ref != ref || m.Topic != "phoenix" || m.Payload["status"] != "ok" {
			t.Fatalf("vsn %s heartbeat: %+v", vsn, m)
		}
		m = c.join("realtime:room", baseCfg(nil), "")
		resp, _ := m.Payload["response"].(map[string]any)
		if m.Event != evReply || m.Payload["status"] != "ok" || resp == nil || resp["postgres_changes"] == nil {
			t.Fatalf("vsn %s join: %+v", vsn, m)
		}
		if vsn == "2.0.0" && m.JoinRef != "1" {
			t.Fatalf("v2 reply carries the join ref, got %q", m.JoinRef)
		}
	}
}

var expiredRe = regexp.MustCompile(`^InvalidJWTToken: Token has expired [5-9] seconds ago$`)

func TestJoinErrorsUseElixirTexts(t *testing.T) {
	_, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	cases := map[string]string{
		"garbage": "MalformedJWT: The token provided is not a valid JWT",
		mkToken(t, "nope", map[string]any{"role": "anon", "exp": time.Now().Add(time.Hour).Unix()}):            "JwtSignatureError: Failed to validate JWT signature",
		mkToken(t, testSecret, map[string]any{"role": "anon", "exp": time.Now().Add(-5 * time.Second).Unix()}): "InvalidJWTToken: Token has expired 5 seconds ago",
	}
	for tok, want := range cases {
		m := c.join("realtime:bad", baseCfg(nil), tok)
		resp, _ := m.Payload["response"].(map[string]any)
		reason, _ := resp["reason"].(string)
		if strings.HasPrefix(want, "InvalidJWTToken: Token has expired") {
			// The seconds depend on how long the join takes on a slow machine.
			if m.Payload["status"] != "error" || !expiredRe.MatchString(reason) {
				t.Errorf("token %.12q: %+v want %q", tok, m.Payload, want)
			}
			continue
		}
		if m.Payload["status"] != "error" || reason != want {
			t.Errorf("token %.12q: %+v want %q", tok, m.Payload, want)
		}
	}
}

func TestJoinFallsBackToApikey(t *testing.T) {
	_, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", "not-a-token")
	m := c.join("realtime:x", baseCfg(nil), "")
	if m.Payload["status"] != "error" {
		t.Fatalf("a bad apikey must fail the join: %+v", m.Payload)
	}
}

func TestBroadcastSelfAckAndPrivacy(t *testing.T) {
	_, hs := testServer(t, Limits{})
	a := dialWS(t, hs, "1.0.0", anonToken(t))
	b := dialWS(t, hs, "2.0.0", anonToken(t))
	cfgA := baseCfg(map[string]any{"broadcast": map[string]any{"ack": true, "self": true}})
	if m := a.join("realtime:room", cfgA, ""); m.Payload["status"] != "ok" {
		t.Fatal(m.Payload)
	}
	if m := b.join("realtime:room", baseCfg(nil), ""); m.Payload["status"] != "ok" {
		t.Fatal(m.Payload)
	}
	// A different topic must not receive it.
	other := dialWS(t, hs, "1.0.0", anonToken(t))
	other.join("realtime:other", baseCfg(nil), "")

	ref := a.send("1", "realtime:room", evBcast, map[string]any{"type": "broadcast", "event": "ping", "payload": map[string]any{"n": 1}})
	// self: A gets the broadcast, then the ack.
	m := a.expect(2 * time.Second)
	pl, _ := m.Payload["payload"].(map[string]any)
	if m.Event != evBcast || m.Payload["event"] != "ping" || m.Payload["type"] != "broadcast" || pl["n"] != float64(1) {
		t.Fatalf("self message: %+v", m)
	}
	ack := a.expect(2 * time.Second)
	if ack.Event != evReply || ack.Ref != ref || ack.Payload["status"] != "ok" {
		t.Fatalf("ack: %+v", ack)
	}
	// B (vsn 2) gets the binary user broadcast frame.
	bm := b.expect(2 * time.Second)
	if !bm.Binary || bm.Topic != "realtime:room" || bm.BinEvent != "ping" || bm.BinPayload != `{"n":1}` {
		t.Fatalf("vsn2 receiver: %+v", bm)
	}
	other.expectNone(300 * time.Millisecond)

	// B (self false) does not get its own message; A gets it as JSON text.
	b.sendBinaryBroadcast("1", "realtime:room", "pong", map[string]any{"k": "v"}, "")
	m = a.expect(2 * time.Second)
	if m.Event != evBcast || m.Payload["event"] != "pong" {
		t.Fatalf("from vsn2 sender: %+v", m)
	}
	b.expectNone(300 * time.Millisecond)
}

func TestBroadcastFromRESTAPI(t *testing.T) {
	_, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	c.join("realtime:room", baseCfg(nil), "")
	body := `{"messages":[{"topic":"room","event":"hi","payload":{"x":1}}]}`
	req, _ := newReq(hs.URL+"/api/broadcast", body, anonToken(t))
	resp, err := hs.Client().Do(req)
	if err != nil || resp.StatusCode != 202 {
		t.Fatalf("batch: %v %v", resp, err)
	}
	m := c.expect(2 * time.Second)
	if m.Event != evBcast || m.Payload["event"] != "hi" {
		t.Fatalf("%+v", m)
	}
	// Single message form.
	req, _ = newReq(hs.URL+"/api/broadcast/room/events/one", `{"y":2}`, anonToken(t))
	resp, err = hs.Client().Do(req)
	if err != nil || resp.StatusCode != 202 {
		t.Fatalf("single: %v %v", resp, err)
	}
	m = c.expect(2 * time.Second)
	if m.Payload["event"] != "one" {
		t.Fatalf("%+v", m)
	}
	// No token: 401. Wrong secret: 401.
	req, _ = newReq(hs.URL+"/api/broadcast", body, "")
	if resp, _ := hs.Client().Do(req); resp.StatusCode != 401 {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	req, _ = newReq(hs.URL+"/api/broadcast", `{"messages":[]}`, anonToken(t))
	if resp, _ := hs.Client().Do(req); resp.StatusCode != 422 {
		t.Fatalf("empty list: %d", resp.StatusCode)
	}
}

func TestPresenceTrackStateDiffAndLeave(t *testing.T) {
	_, hs := testServer(t, Limits{})
	cfg := func(key string) map[string]any {
		return baseCfg(map[string]any{"presence": map[string]any{"key": key, "enabled": true}})
	}
	a := dialWS(t, hs, "1.0.0", anonToken(t))
	m := a.join("realtime:p", cfg("ua"), "")
	if m.Payload["status"] != "ok" {
		t.Fatal(m.Payload)
	}
	if st := a.expect(2 * time.Second); st.Event != evPresSt || len(st.Payload) != 0 {
		t.Fatalf("empty presence_state: %+v", st)
	}
	ref := a.send("1", "realtime:p", evPres, map[string]any{"type": "presence", "event": "track", "payload": map[string]any{"name": "Ann"}})
	if r := a.expect(2 * time.Second); r.Event != evReply || r.Ref != ref || r.Payload["status"] != "ok" {
		t.Fatalf("track reply: %+v", r)
	}
	d := a.expect(2 * time.Second)
	joins, _ := d.Payload["joins"].(map[string]any)
	metas := joins["ua"].(map[string]any)["metas"].([]any)
	meta := metas[0].(map[string]any)
	if d.Event != evPresDif || meta["name"] != "Ann" || meta["phx_ref"] == "" {
		t.Fatalf("diff: %+v", d.Payload)
	}

	// B joins later and sees A in the state.
	b := dialWS(t, hs, "2.0.0", anonToken(t))
	b.join("realtime:p", cfg("ub"), "")
	st := b.expect(2 * time.Second)
	if st.Event != evPresSt || st.Payload["ua"] == nil {
		t.Fatalf("state for late joiner: %+v", st)
	}
	b.send("1", "realtime:p", evPres, map[string]any{"type": "presence", "event": "track", "payload": map[string]any{"name": "Bob"}})
	b.expect(2 * time.Second) // reply
	b.expect(2 * time.Second) // own diff
	d = a.expect(2 * time.Second)
	if d.Event != evPresDif || d.Payload["joins"].(map[string]any)["ub"] == nil {
		t.Fatalf("A sees B join: %+v", d.Payload)
	}

	// Re-tracking replaces the meta: one diff with a join (phx_ref_prev) and a leave.
	b.send("1", "realtime:p", evPres, map[string]any{"type": "presence", "event": "track", "payload": map[string]any{"name": "Bobby"}})
	b.expect(2 * time.Second)
	b.expect(2 * time.Second)
	d = a.expect(2 * time.Second)
	j := d.Payload["joins"].(map[string]any)["ub"].(map[string]any)["metas"].([]any)[0].(map[string]any)
	l := d.Payload["leaves"].(map[string]any)["ub"].(map[string]any)["metas"].([]any)[0].(map[string]any)
	if j["name"] != "Bobby" || j["phx_ref_prev"] != l["phx_ref"] || l["name"] != "Bob" {
		t.Fatalf("re-track diff: %+v", d.Payload)
	}

	// Leaving the channel removes B's presence.
	b.send("1", "realtime:p", evLeave, map[string]any{})
	d = a.expect(2 * time.Second)
	if d.Event != evPresDif || d.Payload["leaves"].(map[string]any)["ub"] == nil {
		t.Fatalf("leave diff: %+v", d.Payload)
	}
	// Closing the socket removes A's presence: a new client sees an empty state (the server needs a moment).
	a.conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c := dialWS(t, hs, "1.0.0", anonToken(t))
		c.join("realtime:p", cfg("uc"), "")
		st := c.expect(2 * time.Second)
		c.conn.Close()
		if st.Event == evPresSt && len(st.Payload) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("A's presence stays after its socket closed: %+v", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestLeaveAndUnmatchedTopic(t *testing.T) {
	_, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	c.join("realtime:room", baseCfg(nil), "")
	ref := c.send("1", "realtime:nope", evBcast, map[string]any{"type": "broadcast", "event": "x", "payload": map[string]any{}})
	m := c.expect(2 * time.Second)
	resp, _ := m.Payload["response"].(map[string]any)
	if m.Ref != ref || m.Payload["status"] != "error" || resp["reason"] != "unmatched topic" {
		t.Fatalf("unmatched: %+v", m)
	}
	lref := c.send("1", "realtime:room", evLeave, map[string]any{})
	r := c.expect(2 * time.Second)
	cl := c.expect(2 * time.Second)
	if r.Ref != lref || r.Payload["status"] != "ok" || cl.Event != evClose || cl.Ref != "1" {
		t.Fatalf("leave: %+v %+v", r, cl)
	}
	// After the leave the topic is unknown again.
	c.send("1", "realtime:room", evBcast, map[string]any{"type": "broadcast", "event": "x", "payload": map[string]any{}})
	if m := c.expect(2 * time.Second); m.Payload["status"] != "error" {
		t.Fatalf("after leave: %+v", m)
	}
}

func TestAccessTokenRefreshAndRejection(t *testing.T) {
	_, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	c.join("realtime:room", baseCfg(nil), "")
	// A good token: no reply, the channel stays.
	c.send("1", "realtime:room", evAccess, map[string]any{"access_token": anonToken(t)})
	c.expectNone(300 * time.Millisecond)
	c.send("1", "realtime:room", evBcast, map[string]any{"type": "broadcast", "event": "x", "payload": map[string]any{}})
	c.expectNone(300 * time.Millisecond) // no ack asked, self off
	// A bad token: system error, then phx_close for the join ref.
	c.send("1", "realtime:room", evAccess, map[string]any{"access_token": "garbage"})
	sys := c.expect(2 * time.Second)
	if sys.Event != evSystem || sys.Payload["status"] != "error" || sys.Payload["message"] != "The token provided is not a valid JWT" || sys.Payload["extension"] != "system" || sys.Payload["channel"] != "room" {
		t.Fatalf("system: %+v", sys)
	}
	cl := c.expect(2 * time.Second)
	if cl.Event != evClose || cl.Ref != "1" {
		t.Fatalf("close: %+v", cl)
	}
	c.send("1", "realtime:room", evBcast, map[string]any{"type": "broadcast", "event": "x", "payload": map[string]any{}})
	if m := c.expect(2 * time.Second); m.Payload["status"] != "error" {
		t.Fatalf("channel must be gone: %+v", m)
	}
}

func TestRejoinReplacesChannel(t *testing.T) {
	s, hs := testServer(t, Limits{})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	c.join("realtime:room", baseCfg(nil), "")
	c.join("realtime:room", baseCfg(nil), "")
	st := s.Tenant("t1").stats()
	if st.Sockets != 1 || st.Channels != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestLimits(t *testing.T) {
	// Channels per client.
	_, hs := testServer(t, Limits{MaxChannelsPerClient: 2, MaxJoinsPerSecond: 1000, MaxEventsPerSecond: 1000, MaxConcurrentUsers: 1})
	c := dialWS(t, hs, "1.0.0", anonToken(t))
	c.join("realtime:a", baseCfg(nil), "")
	c.join("realtime:b", baseCfg(nil), "")
	m := c.join("realtime:c", baseCfg(nil), "")
	resp, _ := m.Payload["response"].(map[string]any)
	if m.Payload["status"] != "error" || !strings.HasPrefix(resp["reason"].(string), "TooManyChannels") {
		t.Fatalf("channels: %+v", m.Payload)
	}
	// Concurrent users: the second socket is refused before the upgrade.
	req, _ := newReq(hs.URL+"/socket/websocket?vsn=1.0.0", "", "")
	req.Method = "GET"
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	if resp, err := hs.Client().Do(req); err != nil || resp.StatusCode != 429 {
		t.Fatalf("concurrent users: %v %v", resp, err)
	}

	// Private only.
	_, hs2 := testServer(t, Limits{PrivateOnly: true})
	c2 := dialWS(t, hs2, "1.0.0", anonToken(t))
	m = c2.join("realtime:a", baseCfg(nil), "")
	resp, _ = m.Payload["response"].(map[string]any)
	if m.Payload["status"] != "error" || !strings.HasPrefix(resp["reason"].(string), "PrivateOnly") {
		t.Fatalf("private only: %+v", m.Payload)
	}

	// Events per second (a fixed one-second window): of ten quick broadcasts some are refused with a system message.
	_, hs3 := testServer(t, Limits{MaxEventsPerSecond: 2})
	c3 := dialWS(t, hs3, "1.0.0", anonToken(t))
	c3.join("realtime:a", baseCfg(map[string]any{"broadcast": map[string]any{"self": true}}), "")
	for i := 0; i < 10; i++ {
		c3.send("1", "realtime:a", evBcast, map[string]any{"type": "broadcast", "event": "e", "payload": map[string]any{"i": i}})
	}
	delivered, refused := 0, 0
	for delivered+refused < 10 {
		m := c3.expect(3 * time.Second)
		switch {
		case m.Event == evBcast:
			delivered++
		case m.Event == evSystem && m.Payload["message"] == "Too many messages per second":
			refused++
		default:
			t.Fatalf("unexpected %+v", m)
		}
	}
	if refused == 0 || delivered == 0 || delivered > 4 {
		t.Fatalf("rate limit: %d delivered, %d refused", delivered, refused)
	}
}

func TestSlowClientIsClosed(t *testing.T) {
	_, hs := testServer(t, Limits{MaxEventsPerSecond: 1000000})
	slow := dialWS(t, hs, "1.0.0", anonToken(t))
	slow.join("realtime:room", baseCfg(nil), "")
	sender := dialWS(t, hs, "1.0.0", anonToken(t))
	sender.join("realtime:room", baseCfg(nil), "")
	// slow never reads. Its socket buffers fill, then the write queue (4096 frames) overflows.
	big := strings.Repeat("x", 8000)
	for i := 0; i < 7000; i++ {
		sender.send("1", "realtime:room", evBcast, map[string]any{"type": "broadcast", "event": "e", "payload": map[string]any{"d": big}})
	}
	// The server drops the slow socket: reading ends with EOF or a reset, not with a timeout.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := slow.next(5 * time.Second); err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return
		}
	}
	t.Fatal("slow client was not closed")
}
