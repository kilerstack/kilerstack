package kilerstack

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func rtClient(t *testing.T, f *fakeWS, opts ...Option) *Client {
	t.Helper()
	opts = append([]Option{WithRealtimeTimeout(2 * time.Second), WithRealtimeReconnectBackoff(30 * time.Millisecond)}, opts...)
	c, err := NewClient(f.projectURL(), "anon-key", opts...)
	mustNoErr(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type sink[T any] struct {
	mu sync.Mutex
	v  []T
}

func (s *sink[T]) add(x T) { s.mu.Lock(); s.v = append(s.v, x); s.mu.Unlock() }
func (s *sink[T]) all() []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]T(nil), s.v...)
}
func (s *sink[T]) waitLen(t *testing.T, n int) []T {
	t.Helper()
	eventually(t, "events", func() bool { return len(s.all()) >= n })
	return s.all()
}

// subscribe runs Subscribe in the background and answers the join on the server side.
func subscribe(t *testing.T, ch *Channel, s *srvConn, pgIDs ...int) (join frameIn, payload map[string]any) {
	t.Helper()
	errc := make(chan error, 1)
	go func() { errc <- ch.Subscribe(context.Background()) }()
	join, payload = s.joinOK(t, pgIDs...)
	select {
	case err := <-errc:
		mustNoErr(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Subscribe did not return")
	}
	return join, payload
}

func TestRealtimeURLAndJoinPayload(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	ch := c.Realtime.Channel("room:1", WithBroadcastSelf(), WithBroadcastAck(), WithPresenceKey("k"), Private()).
		OnPostgresChanges(PostgresChangesFilter{Event: "insert", Table: "items", Filter: "id=eq.1"}, func(PostgresChange) {})
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	f.mu.Lock()
	u, _ := url.Parse(f.urls[0])
	f.mu.Unlock()
	mustEq(t, "path", u.Path, "/p/abc/realtime/v1/websocket")
	mustEq(t, "apikey", u.Query().Get("apikey"), "anon-key")
	mustEq(t, "vsn", u.Query().Get("vsn"), "1.0.0")

	join, payload := s.joinOK(t, 7)
	mustEq(t, "topic", join.Topic, "realtime:room:1")
	mustEq(t, "token", payload["access_token"], any("anon-key"))
	cfg := payload["config"].(map[string]any)
	mustEq(t, "private", cfg["private"], any(true))
	bc := cfg["broadcast"].(map[string]any)
	mustEq(t, "self", bc["self"], any(true))
	mustEq(t, "ack", bc["ack"], any(true))
	pr := cfg["presence"].(map[string]any)
	mustEq(t, "presence key", pr["key"], any("k"))
	mustEq(t, "presence enabled", pr["enabled"], any(true))
	pg := cfg["postgres_changes"].([]any)[0].(map[string]any)
	mustEq(t, "pg event upper-cased", pg["event"], any("INSERT"))
	mustEq(t, "pg schema default", pg["schema"], any("public"))
	mustEq(t, "pg table", pg["table"], any("items"))
	mustEq(t, "pg filter", pg["filter"], any("id=eq.1"))
	eventually(t, "joined", ch.isJoined)
}

func TestRealtimeBroadcastReceiveAndSend(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var msgs sink[BroadcastMessage]
	var other sink[BroadcastMessage]
	ch := c.Realtime.Channel("r", WithBroadcastAck()).OnBroadcast("ping", msgs.add).OnBroadcast("*", other.add)
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)

	s.send("realtime:r", "broadcast", map[string]any{"type": "broadcast", "event": "ping", "payload": map[string]any{"n": 5}}, "")
	s.send("realtime:r", "broadcast", map[string]any{"type": "broadcast", "event": "pong", "payload": "x"}, "")
	got := msgs.waitLen(t, 1)
	var p struct{ N int }
	mustNoErr(t, got[0].Decode(&p))
	mustEq(t, "payload", p.N, 5)
	mustEq(t, "event", got[0].Event, "ping")
	mustEq(t, "wildcard sees both", len(other.waitLen(t, 2)), 2)
	mustEq(t, "named binding sees one", len(msgs.all()), 1)

	// Send with ack waits for the reply.
	errc := make(chan error, 1)
	go func() { errc <- ch.Send(context.Background(), "hello", map[string]any{"a": []int{1}}) }()
	f1 := s.nextNonHeartbeat(t)
	mustEq(t, "event", f1.Event, "broadcast")
	var pl map[string]any
	_ = json.Unmarshal(f1.Payload, &pl)
	mustEq(t, "type", pl["type"], any("broadcast"))
	mustEq(t, "user event", pl["event"], any("hello"))
	select {
	case <-errc:
		t.Fatal("Send returned before the ack")
	case <-time.After(100 * time.Millisecond):
	}
	s.reply(f1, "ok", map[string]any{})
	mustNoErr(t, <-errc)

	// A refused push is an error.
	go func() { errc <- ch.Send(context.Background(), "hello", 1) }()
	f2 := s.nextNonHeartbeat(t)
	s.reply(f2, "error", map[string]any{"reason": "payload too big"})
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "payload too big") {
		t.Fatalf("refused send: %v", err)
	}
}

func TestRealtimeSendWithoutAckDoesNotWait(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	ch := c.Realtime.Channel("r")
	if err := ch.Send(context.Background(), "x", 1); !errors.Is(err, ErrNotJoined) {
		t.Fatalf("before subscribe: %v", err)
	}
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	mustNoErr(t, ch.Send(context.Background(), "x", 1))
	fr := s.nextNonHeartbeat(t)
	mustEq(t, "sent", fr.Event, "broadcast")
}

func TestRealtimePostgresChangesRouting(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var a, b sink[PostgresChange]
	ch := c.Realtime.Channel("pg").
		OnPostgresChanges(PostgresChangesFilter{Event: "*", Table: "items"}, a.add).
		OnPostgresChanges(PostgresChangesFilter{Event: "INSERT", Table: "items", Filter: "id=eq.7"}, b.add)
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t, 101, 102)
	eventually(t, "joined", ch.isJoined)

	data := func(typ string) map[string]any {
		d := map[string]any{"schema": "public", "table": "items", "commit_timestamp": "2026-01-01T00:00:00Z", "type": typ,
			"columns": []any{map[string]any{"name": "id", "type": "int4"}}, "errors": nil}
		if typ != "DELETE" {
			d["record"] = map[string]any{"id": 7, "name": "seven"}
		}
		if typ != "INSERT" {
			d["old_record"] = map[string]any{"id": 7}
		}
		return d
	}
	s.send("realtime:pg", "postgres_changes", map[string]any{"ids": []int{101, 102}, "data": data("INSERT")}, "")
	s.send("realtime:pg", "postgres_changes", map[string]any{"ids": []int{101}, "data": data("UPDATE")}, "")
	s.send("realtime:pg", "postgres_changes", map[string]any{"ids": []int{101}, "data": data("DELETE")}, "")
	s.send("realtime:pg", "postgres_changes", map[string]any{"ids": []int{999}, "data": data("INSERT")}, "")
	got := a.waitLen(t, 3)
	time.Sleep(100 * time.Millisecond)
	mustEq(t, "first binding", len(a.all()), 3)
	mustEq(t, "id filter binding", len(b.all()), 1)
	mustEq(t, "order", got[0].EventType+got[1].EventType+got[2].EventType, "INSERTUPDATEDELETE")
	ins := got[0]
	mustEq(t, "table", ins.Table, "items")
	mustEq(t, "schema", ins.Schema, "public")
	mustEq(t, "new name", ins.New["name"], any("seven"))
	var typed struct {
		ID   int
		Name string
	}
	mustNoErr(t, json.Unmarshal(ins.NewRaw, &typed))
	mustEq(t, "typed", typed.Name, "seven")
	mustEq(t, "old on update", got[1].Old["id"], any(float64(7)))
	if got[2].New != nil || got[2].Old == nil {
		t.Fatalf("delete: %+v", got[2])
	}
	mustEq(t, "columns", ins.Columns[0].Type, "int4")
}

func TestRealtimeBindingMismatchFails(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var st sink[SubscribeStatus]
	ch := c.Realtime.Channel("pg").OnStatus(func(s SubscribeStatus, _ error) { st.add(s) }).
		OnPostgresChanges(PostgresChangesFilter{Table: "items"}, func(PostgresChange) {})
	errc := make(chan error, 1)
	go func() { errc <- ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	jf := s.nextNonHeartbeat(t)
	// The server answers with a binding for another table.
	s.reply(jf, "ok", map[string]any{"postgres_changes": []any{map[string]any{"id": 1, "event": "*", "schema": "public", "table": "other"}}})
	err := <-errc
	if err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("error: %v", err)
	}
	if got := st.waitLen(t, 1); got[0] != StatusChannelError {
		t.Fatalf("statuses: %v", got)
	}
	// An empty answer for a binding is a failure too.
	f2 := newFakeWS(t)
	c2 := rtClient(t, f2)
	ch2 := c2.Realtime.Channel("pg2").OnPostgresChanges(PostgresChangesFilter{Table: "items"}, func(PostgresChange) {})
	go func() { errc <- ch2.Subscribe(context.Background()) }()
	s2 := f2.accept(t)
	jf = s2.nextNonHeartbeat(t)
	s2.reply(jf, "ok", map[string]any{"postgres_changes": []any{}})
	if err := <-errc; err == nil {
		t.Fatal("a missing binding must fail")
	}
}

func TestRealtimeJoinRefused(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	ch := c.Realtime.Channel("priv", Private())
	errc := make(chan error, 1)
	go func() { errc <- ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	jf := s.nextNonHeartbeat(t)
	s.reply(jf, "error", map[string]any{"reason": "Unauthorized: You do not have permissions to read from this Channel topic: priv"})
	err := <-errc
	if err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("error: %v", err)
	}
	if ch.isJoined() {
		t.Fatal("must not be joined")
	}
}

func TestRealtimeJoinTimeout(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f, WithRealtimeTimeout(150*time.Millisecond))
	var st sink[SubscribeStatus]
	ch := c.Realtime.Channel("slow").OnStatus(func(s SubscribeStatus, _ error) { st.add(s) })
	errc := make(chan error, 1)
	go func() { errc <- ch.Subscribe(context.Background()) }()
	f.accept(t) // never answers
	if err := <-errc; !errors.Is(err, ErrTimeout) {
		t.Fatalf("error: %v", err)
	}
	if got := st.waitLen(t, 1); got[0] != StatusTimedOut {
		t.Fatalf("statuses: %v", got)
	}
}

func TestRealtimeContextCancelsSubscribe(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- c.Realtime.Channel("c").Subscribe(ctx) }()
	f.accept(t)
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("error: %v", err)
	}
}

func TestRealtimePresence(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var joins, leaves sink[PresenceChange]
	var syncs sink[int]
	ch := c.Realtime.Channel("p", WithPresenceKey("me")).
		OnPresenceSync(func() { syncs.add(1) }).OnPresenceJoin(joins.add).OnPresenceLeave(leaves.add)
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	_, payload := s.joinOK(t)
	pr := payload["config"].(map[string]any)["presence"].(map[string]any)
	mustEq(t, "presence on", pr["enabled"], any(true))

	meta := func(ref, prev string, extra map[string]any) map[string]any {
		m := map[string]any{"phx_ref": ref}
		if prev != "" {
			m["phx_ref_prev"] = prev
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	// initial state with one user
	s.send("realtime:p", "presence_state", map[string]any{"ann": map[string]any{"metas": []any{meta("r1", "", map[string]any{"name": "Ann"})}}}, "")
	joins.waitLen(t, 1)
	syncs.waitLen(t, 1)
	st := ch.PresenceState()
	mustEq(t, "state keys", len(st), 1)
	mustEq(t, "name", st["ann"][0]["name"], any("Ann"))
	if _, leak := st["ann"][0]["phx_ref"]; leak {
		t.Fatal("phx_ref must be hidden")
	}

	// a diff: bob joins, ann updates her meta (r2 replaces r1)
	s.send("realtime:p", "presence_diff", map[string]any{
		"joins":  map[string]any{"bob": map[string]any{"metas": []any{meta("r3", "", map[string]any{"name": "Bob"})}}, "ann": map[string]any{"metas": []any{meta("r2", "r1", map[string]any{"name": "Ann2"})}}},
		"leaves": map[string]any{"ann": map[string]any{"metas": []any{meta("r1", "", map[string]any{"name": "Ann"})}}},
	}, "")
	leaves.waitLen(t, 1)
	eventually(t, "state after diff", func() bool {
		st := ch.PresenceState()
		return len(st) == 2 && len(st["ann"]) == 1 && st["ann"][0]["name"] == "Ann2"
	})
	mustEq(t, "bob", ch.PresenceState()["bob"][0]["name"], any("Bob"))

	// bob leaves for good
	s.send("realtime:p", "presence_diff", map[string]any{"joins": map[string]any{}, "leaves": map[string]any{"bob": map[string]any{"metas": []any{meta("r3", "", nil)}}}}, "")
	eventually(t, "bob gone", func() bool { return len(ch.PresenceState()) == 1 })
	lv := leaves.waitLen(t, 2)
	mustEq(t, "leave key", lv[1].Key, "bob")
	mustEq(t, "leave current is empty", len(lv[1].Current), 0)
	if len(syncs.all()) < 3 {
		t.Fatalf("sync calls: %d", len(syncs.all()))
	}

	// Track and Untrack push presence events and wait for the reply.
	errc := make(chan error, 1)
	go func() { errc <- ch.Track(context.Background(), map[string]any{"name": "me"}) }()
	tf := s.nextNonHeartbeat(t)
	mustEq(t, "track event", tf.Event, "presence")
	var tp map[string]any
	_ = json.Unmarshal(tf.Payload, &tp)
	mustEq(t, "track type", tp["event"], any("track"))
	mustEq(t, "track payload", tp["payload"].(map[string]any)["name"], any("me"))
	s.reply(tf, "ok", map[string]any{})
	mustNoErr(t, <-errc)
	go func() { errc <- ch.Untrack(context.Background()) }()
	uf := s.nextNonHeartbeat(t)
	_ = json.Unmarshal(uf.Payload, &tp)
	mustEq(t, "untrack", tp["event"], any("untrack"))
	s.reply(uf, "ok", map[string]any{})
	mustNoErr(t, <-errc)
}

func TestRealtimePresenceReplacesOnNewState(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var joins, leaves sink[string]
	ch := c.Realtime.Channel("p").OnPresenceJoin(func(p PresenceChange) { joins.add(p.Key) }).OnPresenceLeave(func(p PresenceChange) { leaves.add(p.Key) })
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	m := func(ref string) any { return map[string]any{"metas": []any{map[string]any{"phx_ref": ref}}} }
	s.send("realtime:p", "presence_state", map[string]any{"a": m("1"), "b": m("2")}, "")
	joins.waitLen(t, 2)
	s.send("realtime:p", "presence_state", map[string]any{"b": m("2"), "c": m("3")}, "")
	eventually(t, "c joined, a left", func() bool { return len(joins.all()) == 3 && len(leaves.all()) == 1 })
	mustEq(t, "left", leaves.all()[0], "a")
	mustEq(t, "keys", len(ch.PresenceState()), 2)
}

func TestRealtimeHeartbeat(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f, WithRealtimeHeartbeat(40*time.Millisecond))
	ch := c.Realtime.Channel("h")
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	hb := 0
	for hb < 3 {
		fr := s.next(t)
		if fr.Topic == "phoenix" {
			mustEq(t, "heartbeat event", fr.Event, "heartbeat")
			s.reply(fr, "ok", map[string]any{})
			hb++
		}
	}
	// Answered heartbeats keep the connection: still joined, same socket.
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
		if fr := s.next(t); fr.Topic == "phoenix" {
			s.reply(fr, "ok", map[string]any{})
		}
	}
	if !ch.isJoined() {
		t.Fatal("channel lost")
	}
}

func TestRealtimeUnansweredHeartbeatReconnects(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f, WithRealtimeHeartbeat(40*time.Millisecond))
	var st sink[SubscribeStatus]
	ch := c.Realtime.Channel("h").OnStatus(func(s SubscribeStatus, _ error) { st.add(s) })
	go func() { _ = ch.Subscribe(context.Background()) }()
	s1 := f.accept(t)
	s1.joinOK(t)
	// Never answer heartbeats: the client drops the socket and connects again.
	s2 := f.accept(t)
	jf := s2.nextNonHeartbeat(t)
	mustEq(t, "rejoin", jf.Event, "phx_join")
	// Do not answer this socket's heartbeats either, but answer the join.
	s2.reply(jf, "ok", map[string]any{"postgres_changes": []any{}})
	eventually(t, "status sequence", func() bool {
		v := st.all()
		return len(v) >= 3 && v[0] == StatusSubscribed && v[1] == StatusChannelError && v[2] == StatusSubscribed
	})
}

func TestRealtimeReconnectRejoinsAndUsesNewToken(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var st sink[SubscribeStatus]
	var msgs sink[BroadcastMessage]
	ch := c.Realtime.Channel("re").OnStatus(func(s SubscribeStatus, _ error) { st.add(s) }).OnBroadcast("*", msgs.add)
	go func() { _ = ch.Subscribe(context.Background()) }()
	s1 := f.accept(t)
	s1.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	c.Realtime.SetAuth("fresh-token")
	tf := s1.nextNonHeartbeat(t)
	mustEq(t, "access_token event", tf.Event, "access_token")
	var tp map[string]string
	_ = json.Unmarshal(tf.Payload, &tp)
	mustEq(t, "token sent", tp["access_token"], "fresh-token")

	_ = s1.c.Close() // the network drops
	s2 := f.accept(t)
	jf, payload := s2.joinOK(t)
	mustEq(t, "rejoin topic", jf.Topic, "realtime:re")
	mustEq(t, "rejoin uses the new token", payload["access_token"], any("fresh-token"))
	eventually(t, "statuses", func() bool {
		v := st.all()
		return len(v) >= 3 && v[0] == StatusSubscribed && v[1] == StatusChannelError && v[2] == StatusSubscribed
	})
	s2.send("realtime:re", "broadcast", map[string]any{"type": "broadcast", "event": "after", "payload": 1}, "")
	msgs.waitLen(t, 1)
}

func TestRealtimeDisconnectStopsReconnecting(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	ch := c.Realtime.Channel("d")
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	mustNoErr(t, c.Realtime.Disconnect())
	select {
	case <-f.conns:
		t.Fatal("the client reconnected after Disconnect")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestRealtimeRemoveChannelLeavesAndClosesSocket(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var st sink[SubscribeStatus]
	ch := c.Realtime.Channel("x").OnStatus(func(s SubscribeStatus, _ error) { st.add(s) })
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	errc := make(chan error, 1)
	go func() { errc <- c.Realtime.RemoveChannel(context.Background(), ch) }()
	lf := s.nextNonHeartbeat(t)
	mustEq(t, "leave", lf.Event, "phx_leave")
	s.reply(lf, "ok", map[string]any{})
	mustNoErr(t, <-errc)
	// The socket closes when the last channel is gone.
	_ = s.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		op, _, err := s.readFrame()
		if err != nil || op == opClose {
			break
		}
	}
	eventually(t, "CLOSED status", func() bool { v := st.all(); return len(v) >= 2 && v[len(v)-1] == StatusClosed })
	mustEq(t, "no channels", len(c.Realtime.channels), 0)
}

func TestRealtimeServerEvents(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	var st sink[SubscribeStatus]
	var errs sink[string]
	ch := c.Realtime.Channel("e").OnStatus(func(s SubscribeStatus, err error) {
		st.add(s)
		if err != nil {
			errs.add(err.Error())
		}
	})
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	// a system error (bad token, bad binding)
	s.send("realtime:e", "system", map[string]any{"status": "error", "message": "The token provided is not a valid JWT", "extension": "system", "channel": "e"}, "")
	e := errs.waitLen(t, 1)
	if !strings.Contains(e[0], "not a valid JWT") {
		t.Fatalf("error: %v", e)
	}
	// An ok system message changes nothing.
	s.send("realtime:e", "system", map[string]any{"status": "ok", "message": "Subscribed to PostgreSQL"}, "")
	// The server closes the channel.
	s.send("realtime:e", "phx_close", map[string]any{}, "")
	eventually(t, "CLOSED", func() bool { v := st.all(); return v[len(v)-1] == StatusClosed })
	if ch.isJoined() {
		t.Fatal("must not be joined after phx_close")
	}
}

func TestRealtimeChannelIsShared(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	a := c.Realtime.Channel("same")
	b := c.Realtime.Channel("same", Private())
	if a != b {
		t.Fatal("the same name must give the same channel")
	}
}

func TestRealtimeCallbacksDoNotBlockTheSocket(t *testing.T) {
	f := newFakeWS(t)
	c := rtClient(t, f)
	block := make(chan struct{})
	var got sink[int]
	ch := c.Realtime.Channel("b", WithBroadcastAck()).OnBroadcast("slow", func(BroadcastMessage) { <-block }).OnBroadcast("fast", func(BroadcastMessage) { got.add(1) })
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	s.send("realtime:b", "broadcast", map[string]any{"type": "broadcast", "event": "slow", "payload": 1}, "")
	// The slow callback holds the dispatcher, but Send (which needs the reader goroutine) still works.
	errc := make(chan error, 1)
	go func() { errc <- ch.Send(context.Background(), "x", 1) }()
	fr := s.nextNonHeartbeat(t)
	s.reply(fr, "ok", map[string]any{})
	select {
	case err := <-errc:
		mustNoErr(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Send was blocked by a slow callback")
	}
	close(block)
	s.send("realtime:b", "broadcast", map[string]any{"type": "broadcast", "event": "fast", "payload": 1}, "")
	got.waitLen(t, 1)
}

func TestRealtimeAuthEventsMoveTheToken(t *testing.T) {
	f := newFakeWS(t)
	srv := &recorder{h: nil}
	_ = srv
	c := rtClient(t, f)
	ch := c.Realtime.Channel("t")
	go func() { _ = ch.Subscribe(context.Background()) }()
	s := f.accept(t)
	s.joinOK(t)
	eventually(t, "joined", ch.isJoined)
	// A new session sends its token to the joined channel.
	tok := tokenExpiringIn(time.Hour)
	c.Auth.setSession(&Session{AccessToken: tok, ExpiresAt: time.Now().Add(time.Hour).Unix()}, EventSignedIn)
	fr := s.nextNonHeartbeat(t)
	mustEq(t, "event", fr.Event, "access_token")
	var p map[string]string
	_ = json.Unmarshal(fr.Payload, &p)
	mustEq(t, "token", p["access_token"], tok)
	// Sign-out goes back to the key.
	c.Auth.clearSession(EventSignedOut)
	fr = s.nextNonHeartbeat(t)
	_ = json.Unmarshal(fr.Payload, &p)
	mustEq(t, "key after sign-out", p["access_token"], "anon-key")
}
