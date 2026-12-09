package builtin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// maxMessage is the largest client frame. Realtime allows 3 MB payloads.
	maxMessage = 4 << 20
	// idleTimeout closes a socket that sends nothing. realtime-js sends a
	// heartbeat every 25 s.
	idleTimeout = 75 * time.Second
	// maxQueued is how many frames may wait for a slow client.
	maxQueued = 4096
)

// outQueue holds frames for one client. It allocates nothing until a frame
// arrives, so an idle socket stays small (a buffered channel of 4096 frames
// would cost 128 kB per socket).
type outQueue struct {
	mu     sync.Mutex
	frames []frame
	wake   chan struct{}
}

func newOutQueue() *outQueue { return &outQueue{wake: make(chan struct{}, 1)} }

// push adds a frame. It reports false when the client is too far behind.
func (q *outQueue) push(f frame) bool {
	q.mu.Lock()
	if len(q.frames) >= maxQueued {
		q.mu.Unlock()
		return false
	}
	q.frames = append(q.frames, f)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

// take removes and returns everything queued.
func (q *outQueue) take() []frame {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.frames
	q.frames = nil
	return out
}

// Conn is one client WebSocket.
type Conn struct {
	t      *Tenant
	ws     *wsConn
	vsn    int
	apikey string // the apikey of the connect request: the default access token

	out  *outQueue
	done chan struct{}
	once sync.Once

	mu       sync.Mutex
	channels map[string]*Channel // by topic
	closing  bool
}

// ServeWS upgrades the request and serves the socket until it closes. The
// gateway has already checked the apikey.
func (s *Server) ServeWS(w http.ResponseWriter, r *http.Request, ref string) {
	t := s.Tenant(ref)
	if t == nil {
		http.Error(w, `{"message":"Realtime is not ready for this project"}`, http.StatusServiceUnavailable)
		return
	}
	t.serveWS(w, r)
}

func (t *Tenant) serveWS(w http.ResponseWriter, r *http.Request) {
	lim := t.config().Limits
	if lim.MaxConcurrentUsers > 0 && t.connCount() >= lim.MaxConcurrentUsers {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"message":"TooManyConnections: Too many connected users"}`))
		return
	}
	vsn := vsn1
	if r.URL.Query().Get("vsn") == "2.0.0" {
		vsn = vsn2
	}
	ws, err := wsUpgrade(w, r, maxMessage)
	if err != nil {
		return
	}
	c := &Conn{
		t: t, ws: ws, vsn: vsn, apikey: r.URL.Query().Get("apikey"),
		out: newOutQueue(), done: make(chan struct{}), channels: map[string]*Channel{},
	}
	if !t.addConn(c) {
		_ = ws.writeClose(closeServiceStart, "tenant stopped")
		ws.Close()
		return
	}
	go c.writeLoop()
	c.readLoop()
	c.cleanup()
}

func (c *Conn) readLoop() {
	for {
		op, data, err := c.ws.readMessage(idleTimeout)
		if err != nil {
			return
		}
		var m *inMsg
		switch {
		case op == opText:
			m, err = parseText(c.vsn, data)
		case c.vsn == vsn2:
			m, err = parseBinary(data)
		default:
			_ = c.ws.writeClose(closeUnsupported, "binary frames need vsn 2.0.0")
			return
		}
		if err != nil {
			c.t.log().Debug("realtime: bad frame", "err", err)
			continue
		}
		c.handle(m)
	}
}

// writeLoop sends queued frames. It ends when the connection closes.
func (c *Conn) writeLoop() {
	for {
		select {
		case <-c.out.wake:
		case <-c.done:
			return
		}
		for _, f := range c.out.take() {
			var err error
			if f.binary {
				err = c.ws.writeBinary(f.data)
			} else {
				err = c.ws.writeText(f.data)
			}
			if err != nil {
				c.closeWith(closeGoingAway, "")
				return
			}
		}
	}
}

// enqueue queues a frame without blocking. A client that cannot keep up is
// closed so it cannot stall the tenant: realtime-js reconnects and rejoins.
func (c *Conn) enqueue(f frame) {
	select {
	case <-c.done:
		return
	default:
	}
	if !c.out.push(f) {
		c.t.log().Warn("realtime: slow client closed")
		c.abort()
	}
}

// send encodes and queues one message.
func (c *Conn) send(m *outMsg) {
	c.enqueue(frame{data: encodeText(c.vsn, m)})
}

// closeWith sends a close frame and ends the connection.
func (c *Conn) closeWith(code int, reason string) {
	c.once.Do(func() {
		close(c.done)
		// Give queued frames a moment to go out before the TCP close.
		go func() {
			_ = c.ws.writeClose(code, reason)
			time.Sleep(50 * time.Millisecond)
			c.ws.Close()
		}()
	})
}

// abort ends the connection at once, without a close frame: the writer may be
// stuck in a write to a client that does not read, and holds the write lock.
func (c *Conn) abort() {
	c.once.Do(func() {
		close(c.done)
		c.ws.Close()
	})
}

// cleanup leaves every channel after the socket ended.
func (c *Conn) cleanup() {
	c.closeWith(closeNormal, "")
	c.mu.Lock()
	c.closing = true
	chs := make([]*Channel, 0, len(c.channels))
	for _, ch := range c.channels {
		chs = append(chs, ch)
	}
	c.channels = map[string]*Channel{}
	c.mu.Unlock()
	for _, ch := range chs {
		ch.teardown()
	}
	c.t.removeConn(c)
}

// handle dispatches one client message.
func (c *Conn) handle(m *inMsg) {
	switch {
	case m.Topic == "phoenix" && m.Event == evHeart:
		c.send(reply("", m.Ref, "phoenix", "ok", nil))
		return
	case m.Event == evJoin:
		go c.join(m)
		return
	case m.Event == evLeave:
		c.leave(m)
		return
	}
	c.mu.Lock()
	ch := c.channels[m.Topic]
	c.mu.Unlock()
	if ch == nil || !ch.isJoined() || (m.JoinRef != "" && ch.joinRef != m.JoinRef) {
		if m.Ref != "" {
			c.send(reply(m.JoinRef, m.Ref, m.Topic, "error", map[string]string{"reason": "unmatched topic"}))
		}
		return
	}
	switch m.Event {
	case evBcast:
		ch.onBroadcast(m)
	case evPres:
		ch.onPresence(m)
	case evAccess:
		ch.onAccessToken(m)
	default:
		// Unknown events are ignored, like the Elixir channel does.
	}
}

// leave handles phx_leave.
func (c *Conn) leave(m *inMsg) {
	c.mu.Lock()
	ch := c.channels[m.Topic]
	if ch != nil && (m.JoinRef == "" || ch.joinRef == m.JoinRef) {
		delete(c.channels, m.Topic)
	} else {
		ch = nil
	}
	c.mu.Unlock()
	if ch == nil {
		c.send(reply(m.JoinRef, m.Ref, m.Topic, "ok", nil))
		return
	}
	c.send(reply(ch.joinRef, m.Ref, m.Topic, "ok", nil))
	ch.teardown()
	c.send(&outMsg{JoinRef: ch.joinRef, Ref: ch.joinRef, Topic: m.Topic, Event: evClose, Payload: []byte("{}")})
}

// topicName strips the "realtime:" prefix.
func topicName(topic string) string {
	return strings.TrimPrefix(topic, "realtime:")
}

// sysMessage is the payload of a "system" push.
func sysMessage(message, status, extension, channel string) []byte {
	b, _ := json.Marshal(map[string]string{"message": message, "status": status, "extension": extension, "channel": channel})
	return b
}
