package kilerstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SubscribeStatus is the state a channel reports to its status callback.
type SubscribeStatus string

// Channel statuses.
const (
	StatusSubscribed   SubscribeStatus = "SUBSCRIBED"
	StatusChannelError SubscribeStatus = "CHANNEL_ERROR"
	StatusTimedOut     SubscribeStatus = "TIMED_OUT"
	StatusClosed       SubscribeStatus = "CLOSED"
)

// ErrTimeout is returned when the Realtime server does not answer in time.
var ErrTimeout = errors.New("kilerstack realtime: timed out")

// ErrNotJoined is returned when a channel call needs a subscribed channel.
var ErrNotJoined = errors.New("kilerstack realtime: the channel is not subscribed")

// Realtime is the client of /realtime/v1: Phoenix channels over one WebSocket (protocol 1.0.0).
type Realtime struct {
	c         *Client
	heartbeat time.Duration
	timeout   time.Duration
	backoff   []time.Duration

	connMu sync.Mutex // serializes dialing

	mu        sync.Mutex
	tok       string
	conn      *wsConn
	channels  map[string]*Channel
	pending   map[string]chan reply
	refN      int64
	hbRef     string
	hbWaiting bool
	gen       int // bumped by Disconnect: stops reconnect loops
	reconn    bool
}

type reply struct {
	Status string
	Reason string
	Raw    json.RawMessage
	Err    error
}

func newRealtime(c *Client, cfg *config) *Realtime {
	return &Realtime{c: c, heartbeat: cfg.heartbeat, timeout: cfg.rtTimeout, backoff: cfg.rtBackoff,
		channels: map[string]*Channel{}, pending: map[string]chan reply{}}
}

// SetAuth sets the token Realtime uses for new joins, and sends it to channels that are joined now.
// The client calls it for you when the user signs in, refreshes or signs out.
func (r *Realtime) SetAuth(token string) {
	r.mu.Lock()
	r.tok = token
	var joined []*Channel
	for _, ch := range r.channels {
		if ch.isJoined() {
			joined = append(joined, ch)
		}
	}
	r.mu.Unlock()
	for _, ch := range joined {
		ref := r.nextRef()
		_ = r.send(ch.topic, "access_token", map[string]any{"access_token": token}, ref, ch.joinRefValue())
	}
}

func (r *Realtime) token() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tok != "" {
		return r.tok
	}
	return r.c.key
}

func (r *Realtime) nextRef() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refN++
	return strconv.FormatInt(r.refN, 10)
}

func (r *Realtime) wsURL() string {
	u, _ := url.Parse(r.c.baseURL)
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/realtime/v1/websocket"
	u.RawQuery = url.Values{"apikey": {r.c.key}, "vsn": {"1.0.0"}}.Encode()
	return u.String()
}

// Connect opens the socket. Channel.Subscribe does it for you.
func (r *Realtime) Connect(ctx context.Context) error { return r.ensureConn(ctx) }

func (r *Realtime) ensureConn(ctx context.Context) error {
	r.connMu.Lock()
	defer r.connMu.Unlock()
	r.mu.Lock()
	if r.conn != nil {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	conn, err := dialWS(ctx, r.wsURL())
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.conn = conn
	r.hbWaiting = false
	r.mu.Unlock()
	go r.readLoop(conn)
	go r.heartbeatLoop(conn)
	return nil
}

// Disconnect closes the socket and stops reconnecting. Channels stay registered but are not subscribed.
func (r *Realtime) Disconnect() error {
	r.mu.Lock()
	r.gen++
	conn := r.conn
	r.conn = nil
	chans := make([]*Channel, 0, len(r.channels))
	for _, ch := range r.channels {
		chans = append(chans, ch)
	}
	pend := r.pending
	r.pending = map[string]chan reply{}
	r.mu.Unlock()
	for _, p := range pend {
		p <- reply{Err: errors.New("kilerstack realtime: disconnected")}
	}
	if conn != nil {
		conn.close()
	}
	for _, ch := range chans {
		ch.markClosed()
	}
	return nil
}

type frameIn struct {
	Topic   string          `json:"topic"`
	Event   string          `json:"event"`
	Payload json.RawMessage `json:"payload"`
	Ref     *string         `json:"ref"`
}

type frameOut struct {
	Topic   string  `json:"topic"`
	Event   string  `json:"event"`
	Payload any     `json:"payload"`
	Ref     *string `json:"ref"`
	JoinRef *string `json:"join_ref,omitempty"`
}

func (r *Realtime) send(topic, event string, payload any, ref, joinRef string) error {
	r.mu.Lock()
	conn := r.conn
	r.mu.Unlock()
	if conn == nil {
		return errors.New("kilerstack realtime: not connected")
	}
	f := frameOut{Topic: topic, Event: event, Payload: payload}
	if ref != "" {
		f.Ref = &ref
	}
	if joinRef != "" {
		f.JoinRef = &joinRef
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return conn.writeText(b)
}

func (r *Realtime) register(ref string) chan reply {
	ch := make(chan reply, 1)
	r.mu.Lock()
	r.pending[ref] = ch
	r.mu.Unlock()
	return ch
}

func (r *Realtime) unregister(ref string) {
	r.mu.Lock()
	delete(r.pending, ref)
	r.mu.Unlock()
}

func (r *Realtime) await(ctx context.Context, w chan reply) (reply, error) {
	t := time.NewTimer(r.timeout)
	defer t.Stop()
	select {
	case rep := <-w:
		if rep.Err != nil {
			return rep, rep.Err
		}
		return rep, nil
	case <-ctx.Done():
		return reply{}, ctx.Err()
	case <-t.C:
		return reply{}, ErrTimeout
	}
}

func (r *Realtime) readLoop(conn *wsConn) {
	var err error
	for {
		var op int
		var b []byte
		op, b, err = conn.readMessage()
		if err != nil {
			break
		}
		if op != opText {
			continue
		}
		var f frameIn
		if json.Unmarshal(b, &f) != nil {
			continue
		}
		r.handle(&f)
	}
	r.onDrop(conn, err)
}

func (r *Realtime) handle(f *frameIn) {
	if f.Topic == "phoenix" {
		r.mu.Lock()
		if f.Ref != nil && *f.Ref == r.hbRef {
			r.hbWaiting = false
		}
		r.mu.Unlock()
		return
	}
	r.mu.Lock()
	ch := r.channels[f.Topic]
	r.mu.Unlock()
	if f.Event == "phx_reply" && f.Ref != nil {
		var p struct {
			Status   string          `json:"status"`
			Response json.RawMessage `json:"response"`
		}
		_ = json.Unmarshal(f.Payload, &p)
		rep := reply{Status: p.Status, Raw: p.Response}
		if p.Status != "ok" {
			rep.Reason = replyReason(p.Response)
		}
		if ch != nil && ch.isJoinRef(*f.Ref) {
			rep.Err = ch.onJoinReply(rep)
		}
		r.mu.Lock()
		w := r.pending[*f.Ref]
		r.mu.Unlock()
		if w != nil {
			select {
			case w <- rep:
			default:
			}
		}
		return
	}
	if ch != nil {
		ch.onEvent(f)
	}
}

func replyReason(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return strings.TrimSpace(string(raw))
	}
	for _, k := range []string{"reason", "message"} {
		if v := jsonString(m[k]); v != "" {
			return v
		}
	}
	return string(raw)
}

func (r *Realtime) heartbeatLoop(conn *wsConn) {
	t := time.NewTicker(r.heartbeat)
	defer t.Stop()
	for {
		select {
		case <-conn.done:
			return
		case <-t.C:
		}
		r.mu.Lock()
		if r.conn != conn {
			r.mu.Unlock()
			return
		}
		if r.hbWaiting { // the last heartbeat got no answer: the link is dead
			r.mu.Unlock()
			conn.close()
			return
		}
		r.refN++
		ref := strconv.FormatInt(r.refN, 10)
		r.hbRef, r.hbWaiting = ref, true
		r.mu.Unlock()
		_ = r.send("phoenix", "heartbeat", map[string]any{}, ref, "")
	}
}

func (r *Realtime) onDrop(conn *wsConn, err error) {
	conn.close()
	r.mu.Lock()
	if r.conn != conn { // Disconnect already took it
		r.mu.Unlock()
		return
	}
	r.conn = nil
	pend := r.pending
	r.pending = map[string]chan reply{}
	var want []*Channel
	for _, ch := range r.channels {
		if ch.dropped() {
			want = append(want, ch)
		}
	}
	gen := r.gen
	start := len(want) > 0 && !r.reconn
	if start {
		r.reconn = true
	}
	r.mu.Unlock()
	for _, p := range pend {
		p <- reply{Err: errors.New("kilerstack realtime: connection lost")}
	}
	for _, ch := range want {
		ch.emitStatus(StatusChannelError, errors.New("kilerstack realtime: connection lost"))
	}
	if start {
		go r.reconnectLoop(gen)
	}
}

func (r *Realtime) reconnectLoop(gen int) {
	defer func() {
		r.mu.Lock()
		r.reconn = false
		r.mu.Unlock()
	}()
	for attempt := 0; ; attempt++ {
		wait := time.Second
		if len(r.backoff) > 0 {
			wait = r.backoff[min(attempt, len(r.backoff)-1)]
		}
		time.Sleep(wait)
		r.mu.Lock()
		if r.gen != gen {
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := r.ensureConn(ctx)
		cancel()
		if err != nil {
			continue
		}
		r.mu.Lock()
		var rejoin []*Channel
		for _, ch := range r.channels {
			if ch.wantsJoin() {
				rejoin = append(rejoin, ch)
			}
		}
		r.mu.Unlock()
		for _, ch := range rejoin {
			go ch.rejoin(gen)
		}
		return
	}
}

// Channel returns the channel with this name, and creates it when it does not exist.
// Add the event handlers, then call Subscribe.
func (r *Realtime) Channel(name string, opts ...ChannelOption) *Channel {
	topic := "realtime:" + name
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.channels[topic]; ok {
		return ch
	}
	ch := &Channel{r: r, name: name, topic: topic}
	for _, o := range opts {
		o(&ch.cfg)
	}
	r.channels[topic] = ch
	return ch
}

// RemoveChannel leaves the channel and forgets it. The socket closes when no channel is left.
func (r *Realtime) RemoveChannel(ctx context.Context, ch *Channel) error {
	err := ch.Unsubscribe(ctx)
	r.mu.Lock()
	delete(r.channels, ch.topic)
	empty := len(r.channels) == 0
	r.mu.Unlock()
	ch.disp.close()
	if empty {
		_ = r.Disconnect()
	}
	return err
}

// RemoveAllChannels removes every channel and closes the socket.
func (r *Realtime) RemoveAllChannels(ctx context.Context) error {
	r.mu.Lock()
	chans := make([]*Channel, 0, len(r.channels))
	for _, ch := range r.channels {
		chans = append(chans, ch)
	}
	r.mu.Unlock()
	var first error
	for _, ch := range chans {
		if err := r.RemoveChannel(ctx, ch); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// ---- channel ----

type chState int

const (
	stIdle chState = iota
	stJoining
	stJoined
	stErrored
	stClosed
)

type channelConfig struct {
	self, ack   bool
	presenceKey string
	presence    bool
	private     bool
}

// ChannelOption changes how a channel joins.
type ChannelOption func(*channelConfig)

// WithBroadcastSelf makes the server send your own broadcasts back to you.
func WithBroadcastSelf() ChannelOption { return func(c *channelConfig) { c.self = true } }

// WithBroadcastAck makes Send wait until the server confirms.
func WithBroadcastAck() ChannelOption { return func(c *channelConfig) { c.ack = true } }

// WithPresenceKey sets the key that identifies you in presence state. The default is a random id.
func WithPresenceKey(key string) ChannelOption {
	return func(c *channelConfig) { c.presenceKey, c.presence = key, true }
}

// WithPresence turns presence on. It is also on when you add a presence handler or a key.
func WithPresence() ChannelOption { return func(c *channelConfig) { c.presence = true } }

// Private makes the channel check the Realtime policies on realtime.messages.
func Private() ChannelOption { return func(c *channelConfig) { c.private = true } }

// BroadcastMessage is a message from another client.
type BroadcastMessage struct {
	Event   string
	Type    string
	Payload json.RawMessage
	Meta    json.RawMessage
}

// Decode reads the payload into dest.
func (m BroadcastMessage) Decode(dest any) error { return json.Unmarshal(m.Payload, dest) }

// PresenceChange tells who joined or left. Key is the presence key. Current is everything tracked under the key now.
type PresenceChange struct {
	Key     string
	Current []map[string]any
	Changed []map[string]any // the metas that joined or left
}

// PostgresChangesFilter selects database changes. Event is "*", "INSERT", "UPDATE" or "DELETE".
// Schema defaults to "public". Table empty means every table of the schema. Filter is PostgREST style: "id=eq.5".
type PostgresChangesFilter struct {
	Event  string
	Schema string
	Table  string
	Filter string
}

// Column is a column of a changed table.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// PostgresChange is one row change.
type PostgresChange struct {
	Schema          string
	Table           string
	CommitTimestamp string
	EventType       string // "INSERT", "UPDATE" or "DELETE"
	New             map[string]any
	Old             map[string]any
	NewRaw          json.RawMessage // exact JSON, to decode into your own struct
	OldRaw          json.RawMessage
	Columns         []Column
	Errors          json.RawMessage
}

type bcastBinding struct {
	event string
	fn    func(BroadcastMessage)
}

type pgBinding struct {
	f  PostgresChangesFilter
	fn func(PostgresChange)
	id int64
}

type presMeta struct {
	ref, prev string
	data      map[string]any
}

// Channel is one Realtime topic. Create it with Realtime.Channel.
type Channel struct {
	r     *Realtime
	name  string
	topic string
	cfg   channelConfig
	disp  dispatcher

	mu       sync.Mutex
	state    chState
	want     bool
	joinRef  string
	statusFn func(SubscribeStatus, error)
	bcast    []bcastBinding
	pg       []*pgBinding
	pSync    []func()
	pJoin    []func(PresenceChange)
	pLeave   []func(PresenceChange)
	pres     map[string][]presMeta
	lastErr  error
}

// OnStatus sets the function that gets the channel status (SUBSCRIBED, CHANNEL_ERROR, TIMED_OUT, CLOSED).
func (ch *Channel) OnStatus(fn func(SubscribeStatus, error)) *Channel {
	ch.mu.Lock()
	ch.statusFn = fn
	ch.mu.Unlock()
	return ch
}

// OnBroadcast calls fn for each broadcast with this event name. Use "*" for every event.
func (ch *Channel) OnBroadcast(event string, fn func(BroadcastMessage)) *Channel {
	ch.mu.Lock()
	ch.bcast = append(ch.bcast, bcastBinding{event, fn})
	ch.mu.Unlock()
	return ch
}

// OnPostgresChanges calls fn for each matching database change. Add it before Subscribe.
// The table must be in the supabase_realtime publication.
func (ch *Channel) OnPostgresChanges(f PostgresChangesFilter, fn func(PostgresChange)) *Channel {
	if f.Event == "" {
		f.Event = "*"
	}
	if f.Schema == "" {
		f.Schema = "public"
	}
	f.Event = strings.ToUpper(f.Event)
	ch.mu.Lock()
	ch.pg = append(ch.pg, &pgBinding{f: f, fn: fn})
	ch.mu.Unlock()
	return ch
}

// OnPresenceSync calls fn each time the presence state changes.
func (ch *Channel) OnPresenceSync(fn func()) *Channel {
	ch.mu.Lock()
	ch.pSync = append(ch.pSync, fn)
	ch.cfg.presence = true
	ch.mu.Unlock()
	return ch
}

// OnPresenceJoin calls fn when someone starts to track presence.
func (ch *Channel) OnPresenceJoin(fn func(PresenceChange)) *Channel {
	ch.mu.Lock()
	ch.pJoin = append(ch.pJoin, fn)
	ch.cfg.presence = true
	ch.mu.Unlock()
	return ch
}

// OnPresenceLeave calls fn when someone stops tracking or goes away.
func (ch *Channel) OnPresenceLeave(fn func(PresenceChange)) *Channel {
	ch.mu.Lock()
	ch.pLeave = append(ch.pLeave, fn)
	ch.cfg.presence = true
	ch.mu.Unlock()
	return ch
}

func (ch *Channel) isJoined() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.state == stJoined
}

func (ch *Channel) isJoinRef(ref string) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.joinRef == ref
}

func (ch *Channel) joinRefValue() string {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.joinRef
}

func (ch *Channel) wantsJoin() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.want
}

// dropped is called when the socket died: it reports whether the channel must rejoin.
func (ch *Channel) dropped() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.want && (ch.state == stJoined || ch.state == stJoining || ch.state == stErrored) {
		ch.state = stErrored
		return true
	}
	if ch.state != stClosed {
		ch.state = stIdle
	}
	return false
}

func (ch *Channel) markClosed() {
	ch.mu.Lock()
	was := ch.state
	ch.state = stIdle
	ch.want = false
	ch.mu.Unlock()
	if was == stJoined || was == stJoining {
		ch.emitStatus(StatusClosed, nil)
	}
}

func (ch *Channel) emitStatus(s SubscribeStatus, err error) {
	ch.mu.Lock()
	fn := ch.statusFn
	ch.mu.Unlock()
	if fn != nil {
		ch.disp.push(func() { fn(s, err) })
	}
}

func (ch *Channel) joinPayload(token string) map[string]any {
	var pg []map[string]any
	for _, b := range ch.pg {
		m := map[string]any{"event": b.f.Event, "schema": b.f.Schema}
		if b.f.Table != "" {
			m["table"] = b.f.Table
		}
		if b.f.Filter != "" {
			m["filter"] = b.f.Filter
		}
		pg = append(pg, m)
	}
	if pg == nil {
		pg = []map[string]any{}
	}
	return map[string]any{
		"config": map[string]any{
			"broadcast":        map[string]any{"ack": ch.cfg.ack, "self": ch.cfg.self},
			"presence":         map[string]any{"key": ch.cfg.presenceKey, "enabled": ch.cfg.presence},
			"postgres_changes": pg,
			"private":          ch.cfg.private,
		},
		"access_token": token,
	}
}

// Subscribe joins the channel and waits for the server. It returns nil once the status is SUBSCRIBED.
// After a lost connection the client rejoins by itself and reports through OnStatus.
func (ch *Channel) Subscribe(ctx context.Context) error {
	ch.mu.Lock()
	if ch.state == stJoined {
		ch.mu.Unlock()
		return nil
	}
	ch.want = true
	ch.mu.Unlock()
	err := ch.join(ctx)
	if err != nil {
		ch.mu.Lock()
		ch.want = false
		ch.mu.Unlock()
	}
	return err
}

func (ch *Channel) join(ctx context.Context) error {
	r := ch.r
	if err := r.ensureConn(ctx); err != nil {
		return err
	}
	ref := r.nextRef()
	tok := r.token()
	ch.mu.Lock()
	ch.state, ch.joinRef, ch.lastErr = stJoining, ref, nil
	ch.pres = map[string][]presMeta{}
	payload := ch.joinPayload(tok)
	ch.mu.Unlock()
	w := r.register(ref)
	defer r.unregister(ref)
	if err := r.send(ch.topic, "phx_join", payload, ref, ref); err != nil {
		return err
	}
	rep, err := r.await(ctx, w)
	if err != nil {
		ch.mu.Lock()
		ch.state = stErrored
		ch.mu.Unlock()
		if errors.Is(err, ErrTimeout) {
			ch.emitStatus(StatusTimedOut, err)
		}
		return err
	}
	if rep.Status != "ok" {
		return fmt.Errorf("kilerstack realtime: join %s failed: %s", ch.name, rep.Reason)
	}
	return nil
}

// rejoin runs after a reconnect.
func (ch *Channel) rejoin(gen int) {
	for attempt := 0; ; attempt++ {
		r := ch.r
		r.mu.Lock()
		stale := r.gen != gen
		r.mu.Unlock()
		if stale || !ch.wantsJoin() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.timeout+5*time.Second)
		err := ch.join(ctx)
		cancel()
		if err == nil {
			return
		}
		wait := time.Second
		if len(r.backoff) > 0 {
			wait = r.backoff[min(attempt, len(r.backoff)-1)]
		}
		time.Sleep(wait)
	}
}

func (ch *Channel) onJoinReply(rep reply) error {
	if rep.Status != "ok" {
		ch.mu.Lock()
		ch.state = stErrored
		ch.mu.Unlock()
		err := fmt.Errorf("kilerstack realtime: join %s failed: %s", ch.name, rep.Reason)
		ch.emitStatus(StatusChannelError, err)
		return err
	}
	var resp struct {
		PG []struct {
			ID     int64  `json:"id"`
			Event  string `json:"event"`
			Schema string `json:"schema"`
			Table  string `json:"table"`
			Filter string `json:"filter"`
		} `json:"postgres_changes"`
	}
	_ = json.Unmarshal(rep.Raw, &resp)
	ch.mu.Lock()
	if len(ch.pg) > 0 {
		if len(resp.PG) != len(ch.pg) {
			ch.state = stErrored
			ch.mu.Unlock()
			err := errors.New("kilerstack realtime: the server did not accept every postgres_changes binding")
			ch.emitStatus(StatusChannelError, err)
			return err
		}
		for i, b := range ch.pg {
			s := resp.PG[i]
			if !strings.EqualFold(s.Event, b.f.Event) || s.Schema != b.f.Schema || s.Table != b.f.Table || s.Filter != b.f.Filter {
				ch.state = stErrored
				ch.mu.Unlock()
				err := errors.New("kilerstack realtime: mismatch between server and client postgres_changes bindings")
				ch.emitStatus(StatusChannelError, err)
				return err
			}
			b.id = s.ID
		}
	}
	ch.state = stJoined
	ch.mu.Unlock()
	ch.emitStatus(StatusSubscribed, nil)
	return nil
}

func (ch *Channel) onEvent(f *frameIn) {
	switch f.Event {
	case "broadcast":
		var p struct {
			Type    string          `json:"type"`
			Event   string          `json:"event"`
			Payload json.RawMessage `json:"payload"`
			Meta    json.RawMessage `json:"meta"`
		}
		if json.Unmarshal(f.Payload, &p) != nil {
			return
		}
		msg := BroadcastMessage{Event: p.Event, Type: p.Type, Payload: p.Payload, Meta: p.Meta}
		ch.mu.Lock()
		var fns []func(BroadcastMessage)
		for _, b := range ch.bcast {
			if b.event == "*" || b.event == p.Event {
				fns = append(fns, b.fn)
			}
		}
		ch.mu.Unlock()
		for _, fn := range fns {
			fn := fn
			ch.disp.push(func() { fn(msg) })
		}
	case "postgres_changes":
		ch.onPostgres(f.Payload)
	case "presence_state":
		ch.onPresenceState(f.Payload)
	case "presence_diff":
		ch.onPresenceDiff(f.Payload)
	case "system":
		var p struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		if json.Unmarshal(f.Payload, &p) == nil && p.Status == "error" {
			err := fmt.Errorf("kilerstack realtime: %s", p.Message)
			ch.mu.Lock()
			ch.lastErr = err
			ch.mu.Unlock()
			ch.emitStatus(StatusChannelError, err)
		}
	case "phx_close":
		ch.mu.Lock()
		ch.state = stClosed
		ch.want = false
		ch.mu.Unlock()
		ch.emitStatus(StatusClosed, nil)
	case "phx_error":
		ch.mu.Lock()
		ch.state = stErrored
		want := ch.want
		ch.mu.Unlock()
		ch.emitStatus(StatusChannelError, errors.New("kilerstack realtime: channel error"))
		if want {
			ch.r.mu.Lock()
			gen := ch.r.gen
			ch.r.mu.Unlock()
			go ch.rejoin(gen)
		}
	}
}

func (ch *Channel) onPostgres(raw json.RawMessage) {
	var p struct {
		IDs  []int64 `json:"ids"`
		Data struct {
			Schema          string          `json:"schema"`
			Table           string          `json:"table"`
			CommitTimestamp string          `json:"commit_timestamp"`
			Type            string          `json:"type"`
			Record          json.RawMessage `json:"record"`
			OldRecord       json.RawMessage `json:"old_record"`
			Columns         []Column        `json:"columns"`
			Errors          json.RawMessage `json:"errors"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	d := p.Data
	chg := PostgresChange{Schema: d.Schema, Table: d.Table, CommitTimestamp: d.CommitTimestamp, EventType: d.Type,
		NewRaw: d.Record, OldRaw: d.OldRecord, Columns: d.Columns, Errors: d.Errors}
	if len(d.Record) > 0 {
		_ = json.Unmarshal(d.Record, &chg.New)
	}
	if len(d.OldRecord) > 0 {
		_ = json.Unmarshal(d.OldRecord, &chg.Old)
	}
	ch.mu.Lock()
	var fns []func(PostgresChange)
	for _, b := range ch.pg {
		for _, id := range p.IDs {
			if id == b.id {
				fns = append(fns, b.fn)
				break
			}
		}
	}
	ch.mu.Unlock()
	for _, fn := range fns {
		fn := fn
		ch.disp.push(func() { fn(chg) })
	}
}

// ---- presence ----

func parseMetas(raw json.RawMessage) map[string][]presMeta {
	var in map[string]struct {
		Metas []map[string]any `json:"metas"`
	}
	out := map[string][]presMeta{}
	if json.Unmarshal(raw, &in) != nil {
		return out
	}
	for k, v := range in {
		for _, m := range v.Metas {
			pm := presMeta{data: map[string]any{}}
			for mk, mv := range m {
				switch mk {
				case "phx_ref":
					pm.ref, _ = mv.(string)
				case "phx_ref_prev":
					pm.prev, _ = mv.(string)
				default:
					pm.data[mk] = mv
				}
			}
			out[k] = append(out[k], pm)
		}
	}
	return out
}

func datas(ms []presMeta) []map[string]any {
	out := make([]map[string]any, len(ms))
	for i, m := range ms {
		c := make(map[string]any, len(m.data))
		for k, v := range m.data {
			c[k] = v
		}
		out[i] = c
	}
	return out
}

func (ch *Channel) onPresenceState(raw json.RawMessage) {
	next := parseMetas(raw)
	ch.mu.Lock()
	old := ch.pres
	ch.pres = next
	var joins, leaves []PresenceChange
	for k, ms := range next {
		have := map[string]bool{}
		for _, o := range old[k] {
			have[o.ref] = true
		}
		var added []presMeta
		for _, m := range ms {
			if !have[m.ref] {
				added = append(added, m)
			}
		}
		if len(added) > 0 {
			joins = append(joins, PresenceChange{Key: k, Current: datas(ms), Changed: datas(added)})
		}
	}
	for k, ms := range old {
		now := map[string]bool{}
		for _, n := range next[k] {
			now[n.ref] = true
		}
		var gone []presMeta
		for _, m := range ms {
			if !now[m.ref] {
				gone = append(gone, m)
			}
		}
		if len(gone) > 0 {
			leaves = append(leaves, PresenceChange{Key: k, Current: datas(next[k]), Changed: datas(gone)})
		}
	}
	ch.firePresenceLocked(joins, leaves)
	ch.mu.Unlock()
}

func (ch *Channel) onPresenceDiff(raw json.RawMessage) {
	var d struct {
		Joins  json.RawMessage `json:"joins"`
		Leaves json.RawMessage `json:"leaves"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return
	}
	joins, leaves := parseMetas(d.Joins), parseMetas(d.Leaves)
	ch.mu.Lock()
	if ch.pres == nil {
		ch.pres = map[string][]presMeta{}
	}
	var jc, lc []PresenceChange
	for k, ms := range joins {
		cur := ch.pres[k]
		// A new meta replaces the one it came from (phx_ref_prev).
		replaced := map[string]bool{}
		for _, m := range ms {
			if m.prev != "" {
				replaced[m.prev] = true
			}
		}
		kept := cur[:0:0]
		for _, c := range cur {
			if !replaced[c.ref] {
				kept = append(kept, c)
			}
		}
		ch.pres[k] = append(kept, ms...)
		jc = append(jc, PresenceChange{Key: k, Current: datas(ch.pres[k]), Changed: datas(ms)})
	}
	for k, ms := range leaves {
		gone := map[string]bool{}
		for _, m := range ms {
			gone[m.ref] = true
		}
		var kept []presMeta
		for _, c := range ch.pres[k] {
			if !gone[c.ref] {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 {
			delete(ch.pres, k)
		} else {
			ch.pres[k] = kept
		}
		lc = append(lc, PresenceChange{Key: k, Current: datas(kept), Changed: datas(ms)})
	}
	ch.firePresenceLocked(jc, lc)
	ch.mu.Unlock()
}

// firePresenceLocked queues the presence callbacks. The caller holds ch.mu.
func (ch *Channel) firePresenceLocked(joins, leaves []PresenceChange) {
	for _, j := range joins {
		for _, fn := range ch.pJoin {
			fn, j := fn, j
			ch.disp.push(func() { fn(j) })
		}
	}
	for _, l := range leaves {
		for _, fn := range ch.pLeave {
			fn, l := fn, l
			ch.disp.push(func() { fn(l) })
		}
	}
	for _, fn := range ch.pSync {
		fn := fn
		ch.disp.push(func() { fn() })
	}
}

// PresenceState returns who is present: a list of tracked payloads per presence key.
func (ch *Channel) PresenceState() map[string][]map[string]any {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	out := make(map[string][]map[string]any, len(ch.pres))
	for k, ms := range ch.pres {
		out[k] = datas(ms)
	}
	return out
}

// ---- sending ----

func (ch *Channel) push(ctx context.Context, event string, payload any, wait bool) (reply, error) {
	if !ch.isJoined() {
		return reply{}, ErrNotJoined
	}
	r := ch.r
	ref := r.nextRef()
	var w chan reply
	if wait {
		w = r.register(ref)
		defer r.unregister(ref)
	}
	if err := r.send(ch.topic, event, payload, ref, ch.joinRefValue()); err != nil {
		return reply{}, err
	}
	if !wait {
		return reply{}, nil
	}
	rep, err := r.await(ctx, w)
	if err != nil {
		return rep, err
	}
	if rep.Status != "ok" {
		return rep, fmt.Errorf("kilerstack realtime: %s was refused: %s", event, rep.Reason)
	}
	return rep, nil
}

// Send broadcasts a message to the other clients of the channel. payload is encoded as JSON.
// It waits for the server only when the channel was created with WithBroadcastAck.
func (ch *Channel) Send(ctx context.Context, event string, payload any) error {
	_, err := ch.push(ctx, "broadcast", map[string]any{"type": "broadcast", "event": event, "payload": payload}, ch.cfg.ack)
	return err
}

// Track publishes your presence. payload is encoded as JSON (an object). Call it again to change the payload.
func (ch *Channel) Track(ctx context.Context, payload any) error {
	_, err := ch.push(ctx, "presence", map[string]any{"type": "presence", "event": "track", "payload": payload}, true)
	return err
}

// Untrack removes your presence.
func (ch *Channel) Untrack(ctx context.Context) error {
	_, err := ch.push(ctx, "presence", map[string]any{"type": "presence", "event": "untrack"}, true)
	return err
}

// Unsubscribe leaves the channel. The channel stays registered; use Realtime.RemoveChannel to forget it.
func (ch *Channel) Unsubscribe(ctx context.Context) error {
	ch.mu.Lock()
	ch.want = false
	st := ch.state
	ch.mu.Unlock()
	if st != stJoined && st != stJoining {
		return nil
	}
	r := ch.r
	ref := r.nextRef()
	w := r.register(ref)
	defer r.unregister(ref)
	err := r.send(ch.topic, "phx_leave", map[string]any{}, ref, ch.joinRefValue())
	if err == nil {
		_, err = r.await(ctx, w)
	}
	ch.mu.Lock()
	ch.state = stIdle
	ch.mu.Unlock()
	ch.emitStatus(StatusClosed, nil)
	return err
}

// ---- dispatcher: runs callbacks one after the other, off the socket goroutine ----

type dispatcher struct {
	mu      sync.Mutex
	q       []func()
	running bool
	closed  bool
}

func (d *dispatcher) push(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.q = append(d.q, f)
	if !d.running {
		d.running = true
		go d.run()
	}
}

func (d *dispatcher) run() {
	for {
		d.mu.Lock()
		if len(d.q) == 0 {
			d.running = false
			d.mu.Unlock()
			return
		}
		f := d.q[0]
		d.q = d.q[1:]
		d.mu.Unlock()
		f()
	}
}

// close lets queued callbacks finish and drops later ones.
func (d *dispatcher) close() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
}
