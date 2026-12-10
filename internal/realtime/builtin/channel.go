package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// joinPayload is the phx_join payload realtime-js sends.
type joinPayload struct {
	Config struct {
		Broadcast struct {
			Ack              bool `json:"ack"`
			Self             bool `json:"self"`
			ReplicationReady bool `json:"replication_ready"`
			Replay           *struct {
				Since int64 `json:"since"`
				Limit int   `json:"limit"`
			} `json:"replay"`
		} `json:"broadcast"`
		Presence struct {
			Key     string `json:"key"`
			Enabled bool   `json:"enabled"`
		} `json:"presence"`
		PostgresChanges []struct {
			Event  string   `json:"event"`
			Schema string   `json:"schema"`
			Table  string   `json:"table"`
			Filter string   `json:"filter"`
			Select []string `json:"select"`
		} `json:"postgres_changes"`
		Private bool `json:"private"`
		Options struct {
			Wait    bool `json:"wait"`
			Timeout int  `json:"timeout"`
		} `json:"postgres_changes_options"`
	} `json:"config"`
	AccessToken string `json:"access_token"`
}

// policies are the read and write rights on a private channel.
type policies struct {
	bcastRead, bcastWrite, presRead, presWrite bool
}

var allowAll = policies{true, true, true, true}

// pgBinding is one postgres_changes entry of a channel.
type pgBinding struct {
	id       int64  // number clients see in the reply and in "ids"
	subID    string // uuid of the row(s) in realtime.subscription
	event    string
	schema   string
	table    string
	filter   string
	filters  []pgFilter
	selected []string
	ch       *Channel
}

// Channel is one topic joined by one socket.
type Channel struct {
	c       *Conn
	t       *Tenant
	topic   string // realtime:<name>
	name    string
	joinRef string
	ctx     context.Context
	cancel  context.CancelFunc

	private, self, ack bool
	presenceKey        string
	presenceEnabled    bool
	bindings           []*pgBinding
	cdc                *cdcWorker

	state    atomic.Int32 // 0 joining, 1 joined, 2 closed
	cl       atomic.Pointer[claims]
	pol      atomic.Pointer[policies]
	tpp      atomic.Pointer[topic]
	tracked  *presMeta
	expTimer *time.Timer
	mu       sync.Mutex // tracked, expTimer
}

const (
	stJoining = iota
	stJoined
	stClosed
)

func (ch *Channel) isJoined() bool { return ch.state.Load() == stJoined }

func (ch *Channel) policies() policies {
	if p := ch.pol.Load(); p != nil {
		return *p
	}
	return policies{}
}

// join handles phx_join. It runs in its own goroutine because it may wait
// for the database.
func (c *Conn) join(m *inMsg) {
	t := c.t
	cfg := t.config()
	name := topicName(m.Topic)
	fail := func(ch *Channel, reason string) {
		// A failed join answers late. That slows down clients that rejoin in a loop.
		if d := t.srv.ErrorBackoff; d > 0 {
			select {
			case <-time.After(d):
			case <-c.done:
				return
			}
		}
		c.mu.Lock()
		if ch != nil && c.channels[m.Topic] == ch {
			delete(c.channels, m.Topic)
		}
		c.mu.Unlock()
		if ch != nil {
			ch.teardown()
		}
		c.send(reply(m.JoinRef, m.Ref, m.Topic, "error", map[string]string{"reason": reason}))
	}

	var jp joinPayload
	if len(m.Payload) > 0 {
		if err := json.Unmarshal(m.Payload, &jp); err != nil {
			fail(nil, "InvalidJoinPayload: "+err.Error())
			return
		}
	}
	if !t.joins.allow(cfg.Limits.MaxJoinsPerSecond) {
		fail(nil, "ClientJoinRateLimitReached: Too many joins per second")
		return
	}
	if cfg.Limits.PrivateOnly && !jp.Config.Private {
		fail(nil, "PrivateOnly: This project only allows private channels")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch := &Channel{
		c: c, t: t, topic: m.Topic, name: name, joinRef: m.JoinRef, ctx: ctx, cancel: cancel,
		private: jp.Config.Private, self: jp.Config.Broadcast.Self, ack: jp.Config.Broadcast.Ack,
		presenceKey: jp.Config.Presence.Key, presenceEnabled: jp.Config.Presence.Enabled || cfg.Limits.PresenceEnabled,
	}
	if ch.presenceKey == "" {
		ch.presenceKey = newUUID()
	}

	// Take the slot for the topic. A second join of the same topic replaces the first.
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		cancel()
		return
	}
	old := c.channels[m.Topic]
	if old == nil && cfg.Limits.MaxChannelsPerClient > 0 && len(c.channels) >= cfg.Limits.MaxChannelsPerClient {
		c.mu.Unlock()
		cancel()
		fail(nil, "TooManyChannels: Too many channels")
		return
	}
	c.channels[m.Topic] = ch
	c.mu.Unlock()
	if old != nil {
		old.teardown()
	}

	// Token: the join payload wins over the apikey of the connect request.
	tok := jp.AccessToken
	if tok == "" {
		tok = c.apikey
	}
	cl, aerr := verifyJWT(tok, cfg.JWTSecret, time.Now())
	if aerr != nil {
		fail(ch, aerr.Reason)
		return
	}
	ch.cl.Store(cl)

	if ch.private {
		pol, err := t.authorize(ctx, cl, name)
		if err != nil {
			t.log().Warn("realtime: authorize failed", "err", err)
			fail(ch, "UnableToConnectToProject: could not check the channel policies")
			return
		}
		if !pol.bcastRead && !pol.presRead {
			fail(ch, "Unauthorized: You do not have permissions to read from this Channel topic: "+name)
			return
		}
		ch.pol.Store(&pol)
	} else {
		p := allowAll
		ch.pol.Store(&p)
	}

	// postgres_changes: the subscription must exist before the reply, so no
	// row written after SUBSCRIBED is missed.
	var failMsg string
	var bindErr error
	if len(jp.Config.PostgresChanges) > 0 {
		for _, pc := range jp.Config.PostgresChanges {
			ev := pc.Event
			if ev == "" {
				ev = "*"
			}
			ch.bindings = append(ch.bindings, &pgBinding{
				id: t.nextBind.Add(1), subID: newUUID(), event: ev, schema: pc.Schema, table: pc.Table,
				filter: pc.Filter, selected: pc.Select, ch: ch,
			})
		}
		failMsg, bindErr = ch.subscribePG(ctx, jp.Config.Options.Wait)
		if c.isGone(ch) {
			// Left or replaced while the subscriptions were created: remove them.
			t.unsubscribePG(ch)
			return
		}
		if jp.Config.Options.Wait && bindErr != nil {
			fail(ch, "RealtimeDisabledForConfiguration: "+failMsg)
			return
		}
	}

	if err := ctx.Err(); err != nil {
		t.unsubscribePG(ch)
		return
	}

	// Replay: stored messages of a private channel since a time (ms), oldest first.
	var replayed []*bcast
	// It needs the right to read broadcasts: a join with presence rights only must not get them.
	if r := jp.Config.Broadcast.Replay; r != nil && ch.private && ch.pol.Load().bcastRead {
		var err error
		if replayed, err = t.replayMessages(ctx, name, r.Since, r.Limit); err != nil {
			t.log().Warn("realtime: replay failed", "err", err)
		}
	}

	// Membership, reply and first pushes go out under the topic lock, so no
	// broadcast or presence diff can overtake the reply.
	key := topicKey(m.Topic, ch.private)
	tp := t.topic(key, true)
	ch.tpp.Store(tp)
	t.ensureMsgs(ctx)
	pgReply := make([]map[string]any, 0, len(ch.bindings))
	for _, b := range ch.bindings {
		e := map[string]any{"id": b.id, "event": b.event, "schema": b.schema}
		if b.table != "" {
			e["table"] = b.table
		}
		if b.filter != "" {
			e["filter"] = b.filter
		}
		if len(b.selected) > 0 {
			e["select"] = b.selected
		}
		pgReply = append(pgReply, e)
	}
	tp.mu.Lock()
	if c.isGone(ch) {
		tp.mu.Unlock()
		ch.teardown()
		return
	}
	tp.mem[ch] = struct{}{}
	ch.state.Store(stJoined)
	c.send(reply(m.JoinRef, m.Ref, m.Topic, "ok", map[string]any{"postgres_changes": pgReply}))
	if len(ch.bindings) > 0 {
		if bindErr != nil {
			c.send(&outMsg{JoinRef: m.JoinRef, Topic: m.Topic, Event: evSystem, Payload: sysMessage(failMsg, "error", "postgres_changes", name)})
		} else {
			c.send(&outMsg{JoinRef: m.JoinRef, Topic: m.Topic, Event: evSystem, Payload: sysMessage("Subscribed to PostgreSQL", "ok", "postgres_changes", name)})
		}
	}
	if ch.presenceEnabled && ch.policies().presRead {
		c.send(&outMsg{JoinRef: m.JoinRef, Topic: m.Topic, Event: evPresSt, Payload: tp.presenceStateJSON()})
	}
	if jp.Config.Broadcast.ReplicationReady {
		c.send(&outMsg{JoinRef: m.JoinRef, Topic: m.Topic, Event: evSystem, Payload: sysMessage("Replication connection established", "ok", "system", name)})
	}
	for _, b := range replayed {
		ch.sendBroadcast(b)
	}
	tp.mu.Unlock()
	ch.scheduleExpiry()
}

// isGone reports whether this channel was replaced or closed while joining.
func (c *Conn) isGone(ch *Channel) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closing || c.channels[ch.topic] != ch || ch.state.Load() == stClosed
}

// teardown removes the channel from every registry. It is safe to call twice.
func (ch *Channel) teardown() {
	if ch.state.Swap(stClosed) == stClosed {
		return
	}
	ch.cancel()
	ch.mu.Lock()
	if ch.expTimer != nil {
		ch.expTimer.Stop()
	}
	ch.mu.Unlock()
	if tp := ch.tpp.Load(); tp != nil {
		ch.untrackLocked()
		tp.mu.Lock()
		delete(tp.mem, ch)
		tp.mu.Unlock()
		ch.t.dropTopicIfEmpty(tp)
	}
	if len(ch.bindings) > 0 {
		ch.t.unsubscribePG(ch)
	}
}

// closeWithError pushes a system error and phx_close, then removes the channel.
func (ch *Channel) closeWithError(message string) {
	c := ch.c
	c.mu.Lock()
	if c.channels[ch.topic] == ch {
		delete(c.channels, ch.topic)
	}
	c.mu.Unlock()
	ch.teardown()
	c.send(&outMsg{JoinRef: ch.joinRef, Topic: ch.topic, Event: evSystem, Payload: sysMessage(message, "error", "system", ch.name)})
	c.send(&outMsg{JoinRef: ch.joinRef, Ref: ch.joinRef, Topic: ch.topic, Event: evClose, Payload: []byte("{}")})
}

// scheduleExpiry closes the channel when its token expires.
func (ch *Channel) scheduleExpiry() {
	cl := ch.cl.Load()
	if cl == nil {
		return
	}
	d := time.Until(time.Unix(cl.Exp, 0)) + time.Second
	if d < time.Second {
		d = time.Second
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.expTimer != nil {
		ch.expTimer.Stop()
	}
	ch.expTimer = time.AfterFunc(d, func() {
		cur := ch.cl.Load()
		if cur == nil || ch.state.Load() != stJoined {
			return
		}
		if left := time.Now().Unix() - cur.Exp; left >= 0 {
			ch.closeWithError(fmt.Sprintf("Token has expired %d seconds ago", left))
		} else {
			ch.scheduleExpiry()
		}
	})
}

// onAccessToken handles a refreshed token. There is no reply on success.
func (ch *Channel) onAccessToken(m *inMsg) {
	var p struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(m.Payload, &p)
	cl, aerr := verifyJWT(p.AccessToken, ch.t.config().JWTSecret, time.Now())
	if aerr != nil {
		_, msg, _ := strings.Cut(aerr.Reason, ": ")
		ch.closeWithError(msg)
		return
	}
	ch.cl.Store(cl)
	ch.scheduleExpiry()
	if ch.private {
		pol, err := ch.t.authorize(ch.ctx, cl, ch.name)
		if err == nil && !pol.bcastRead && !pol.presRead {
			ch.closeWithError("Unauthorized: You do not have permissions to read from this Channel topic: " + ch.name)
			return
		}
		if err == nil {
			ch.pol.Store(&pol)
		}
	}
	// Row level security of postgres_changes runs with the new claims from now on.
	if len(ch.bindings) > 0 {
		ch.t.updateClaimsPG(ch, cl)
	}
}

// onBroadcast handles a client broadcast and fans it out.
func (ch *Channel) onBroadcast(m *inMsg) {
	t := ch.t
	nack := func() {
		if ch.ack && m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", nil))
		}
	}
	if !t.events.allow(t.config().Limits.MaxEventsPerSecond) {
		ch.c.send(&outMsg{JoinRef: ch.joinRef, Topic: ch.topic, Event: evSystem, Payload: sysMessage("Too many messages per second", "error", "system", ch.name)})
		nack()
		return
	}
	if ch.private && !ch.policies().bcastWrite {
		nack()
		return
	}
	var ev string
	var payload []byte
	enc := encJSON
	var meta []byte
	if m.Binary {
		ev, payload, enc, meta = m.BinEvent, m.BinPayload, m.BinEnc, m.BinMeta
		if enc == encJSON && len(payload) == 0 {
			payload = []byte("{}")
		}
	} else {
		var p struct {
			Event   string          `json:"event"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(m.Payload, &p); err != nil {
			nack()
			return
		}
		ev, payload = p.Event, p.Payload
		if len(payload) == 0 {
			payload = []byte("{}")
		}
	}
	if ch.private && persistRequested(meta) {
		// A stored message goes through the database; its NOTIFY delivers it.
		if enc != encJSON {
			if m.Ref != "" {
				ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", map[string]string{"error": "binary payloads cannot be stored"}))
			}
			return
		}
		if err := t.sendViaDB(ch.ctx, ch.name, ev, payload); err != nil {
			t.log().Warn("realtime: cannot store broadcast", "err", err)
			if m.Ref != "" {
				ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", map[string]string{"error": "could not store the message"}))
			}
			return
		}
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "ok", nil))
		}
		return
	}
	b := &bcast{topic: ch.topic, event: ev, payload: payload, enc: enc}
	ch.tpp.Load().fanout(b, ch)
	if ch.ack && m.Ref != "" {
		ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "ok", nil))
	}
}

// authorize asks the database which rights the token has on a private topic.
func (t *Tenant) authorize(ctx context.Context, cl *claims, name string) (policies, error) {
	return t.db.authorize(ctx, cl, name)
}

// persistRequested reads the "persist" key of the binary frame metadata.
func persistRequested(meta []byte) bool {
	if len(meta) == 0 {
		return false
	}
	var m struct {
		Persist json.RawMessage `json:"persist"`
	}
	if json.Unmarshal(meta, &m) != nil {
		return false
	}
	p := strings.TrimSpace(string(m.Persist))
	return p != "" && p != "false" && p != "null"
}

// sendBroadcast sends one broadcast message to this channel only.
func (ch *Channel) sendBroadcast(b *bcast) {
	if ch.c.vsn == vsn1 {
		if b.enc == encJSON {
			ch.c.enqueue(frame{data: encodeText(vsn1, &outMsg{Topic: b.topic, Event: evBcast, Payload: b.textPayload()})})
		}
		return
	}
	if bin := encodeUserBroadcast(b.topic, b.event, b.meta, b.enc, b.payload); bin != nil {
		ch.c.enqueue(frame{binary: true, data: bin})
	} else if b.enc == encJSON {
		ch.c.enqueue(frame{data: encodeText(vsn2, &outMsg{Topic: b.topic, Event: evBcast, Payload: b.textPayload()})})
	}
}
