package builtin

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSecret = "test-secret-test-secret-test-secret"

// mkToken signs an HS256 token with the given claims.
func mkToken(t testing.TB, secret string, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	h := enc(map[string]string{"alg": "HS256", "typ": "JWT"})
	p := enc(claims)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(h + "." + p))
	return h + "." + p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func anonToken(t testing.TB) string {
	return mkToken(t, testSecret, map[string]any{"role": "anon", "exp": time.Now().Add(time.Hour).Unix()})
}

// testServer starts a Server with one tenant (no database) behind httptest.
func testServer(t testing.TB, lim Limits) (*Server, *httptest.Server) {
	t.Helper()
	s := NewServer(nil)
	s.ErrorBackoff = 20 * time.Millisecond
	s.IdleStop = 0
	s.noDB = true
	s.Register(TenantConfig{Ref: "t1", JWTSecret: testSecret, DSN: "postgres://invalid:1/none", DBName: "none", SlotName: "x", Limits: lim})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/broadcast") || strings.Contains(r.URL.Path, "/broadcast/") {
			s.ServeBroadcast(w, r, "t1", strings.TrimPrefix(r.URL.Path, "/api/broadcast"))
			return
		}
		s.ServeWS(w, r, "t1")
	}))
	t.Cleanup(func() { hs.Close(); s.Close() })
	return s, hs
}

// tclient is a minimal WebSocket client for tests.
type tclient struct {
	t    testing.TB
	conn net.Conn
	br   *bufio.Reader
	vsn  int
	ref  int
}

func dialWS(t testing.TB, hs *httptest.Server, vsn string, apikey string) *tclient {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(hs.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	fmt.Fprintf(conn, "GET /socket/websocket?apikey=%s&vsn=%s HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", apikey, vsn, key)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		t.Fatalf("upgrade status %d", resp.StatusCode)
	}
	v := vsn1
	if vsn == "2.0.0" {
		v = vsn2
	}
	c := &tclient{t: t, conn: conn, br: br, vsn: v}
	t.Cleanup(func() { conn.Close() })
	return c
}

func (c *tclient) writeFrame(op int, payload []byte) {
	c.t.Helper()
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr := []byte{0x80 | byte(op)}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n < 1<<16:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	hdr = append(hdr, mask[:]...)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i&3]
	}
	if _, err := c.conn.Write(append(hdr, masked...)); err != nil {
		c.t.Fatal(err)
	}
}

// readFrame returns the next frame (op, payload). It fails the test on timeout.
func (c *tclient) readFrame(d time.Duration) (int, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(d))
	var h [2]byte
	if _, err := io.ReadFull(c.br, h[:]); err != nil {
		return 0, nil, err
	}
	op := int(h[0] & 0x0f)
	n := int(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		_, _ = io.ReadFull(c.br, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		_, _ = io.ReadFull(c.br, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.br, p); err != nil {
		return 0, nil, err
	}
	return op, p, nil
}

// message is one decoded server message.
type message struct {
	JoinRef, Ref, Topic, Event string
	Payload                    map[string]any
	Binary                     bool
	BinEvent                   string
	BinMeta                    string
	BinPayload                 string
}

func (c *tclient) next(d time.Duration) (*message, error) {
	for {
		op, p, err := c.readFrame(d)
		if err != nil {
			return nil, err
		}
		switch op {
		case opText:
			m := &message{}
			if c.vsn == vsn1 {
				var o struct {
					Topic, Event string
					Payload      map[string]any
					Ref, JoinRef *string
				}
				// json tags are lowercase; decode via a map for case-insensitive match
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(p, &raw); err != nil {
					return nil, err
				}
				_ = json.Unmarshal(raw["topic"], &o.Topic)
				_ = json.Unmarshal(raw["event"], &o.Event)
				_ = json.Unmarshal(raw["payload"], &o.Payload)
				_ = json.Unmarshal(raw["ref"], &o.Ref)
				m.Topic, m.Event, m.Payload = o.Topic, o.Event, o.Payload
				if o.Ref != nil {
					m.Ref = *o.Ref
				}
				return m, nil
			}
			var a []json.RawMessage
			if err := json.Unmarshal(p, &a); err != nil || len(a) != 5 {
				return nil, fmt.Errorf("bad vsn2 frame %s", p)
			}
			var jr, r *string
			_ = json.Unmarshal(a[0], &jr)
			_ = json.Unmarshal(a[1], &r)
			_ = json.Unmarshal(a[2], &m.Topic)
			_ = json.Unmarshal(a[3], &m.Event)
			_ = json.Unmarshal(a[4], &m.Payload)
			if jr != nil {
				m.JoinRef = *jr
			}
			if r != nil {
				m.Ref = *r
			}
			return m, nil
		case opBinary:
			// kind 4: [4, topicLen, eventLen, metaLen, enc, topic, event, meta, payload]
			if len(p) < 5 || p[0] != kindUserBroadcast {
				return nil, fmt.Errorf("bad binary frame % x", p)
			}
			tl, el, ml := int(p[1]), int(p[2]), int(p[3])
			off := 5
			m := &message{Binary: true, Event: evBcast}
			m.Topic = string(p[off : off+tl])
			off += tl
			m.BinEvent = string(p[off : off+el])
			off += el
			m.BinMeta = string(p[off : off+ml])
			off += ml
			m.BinPayload = string(p[off:])
			return m, nil
		case opClose:
			return nil, io.EOF
		}
	}
}

// expect reads the next message and fails the test when there is none.
func (c *tclient) expect(d time.Duration) *message {
	c.t.Helper()
	m, err := c.next(d)
	if err != nil {
		c.t.Fatalf("expected a message: %v", err)
	}
	return m
}

// expectNone fails when a message arrives within d.
func (c *tclient) expectNone(d time.Duration) {
	c.t.Helper()
	if m, err := c.next(d); err == nil {
		c.t.Fatalf("unexpected message %+v", m)
	}
}

// send writes a client message.
func (c *tclient) send(joinRef, topic, event string, payload any) string {
	c.t.Helper()
	c.ref++
	ref := fmt.Sprint(c.ref)
	b, _ := json.Marshal(payload)
	if c.vsn == vsn1 {
		o, _ := json.Marshal(map[string]any{"topic": topic, "event": event, "payload": json.RawMessage(b), "ref": ref, "join_ref": nilIfEmpty(joinRef)})
		c.writeFrame(opText, o)
		return ref
	}
	o, _ := json.Marshal([]any{nilIfEmpty(joinRef), ref, topic, event, json.RawMessage(b)})
	c.writeFrame(opText, o)
	return ref
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// sendBinaryBroadcast writes a vsn 2 user broadcast push (kind 3, JSON payload).
func (c *tclient) sendBinaryBroadcast(joinRef, topic, event string, payload any, meta string) string {
	c.t.Helper()
	c.ref++
	ref := fmt.Sprint(c.ref)
	pb, _ := json.Marshal(payload)
	b := []byte{kindUserBroadcastPush, byte(len(joinRef)), byte(len(ref)), byte(len(topic)), byte(len(event)), byte(len(meta)), encJSON}
	b = append(b, joinRef...)
	b = append(b, ref...)
	b = append(b, topic...)
	b = append(b, event...)
	b = append(b, meta...)
	b = append(b, pb...)
	c.writeFrame(opBinary, b)
	return ref
}

// join sends phx_join and returns the reply.
func (c *tclient) join(topic string, cfg map[string]any, token string) *message {
	c.t.Helper()
	payload := map[string]any{"config": cfg}
	if token != "" {
		payload["access_token"] = token
	}
	c.send("1", topic, evJoin, payload)
	return c.expect(5 * time.Second)
}

func baseCfg(extra map[string]any) map[string]any {
	cfg := map[string]any{
		"broadcast": map[string]any{"ack": false, "self": false},
		"presence":  map[string]any{"key": "", "enabled": false},
		"private":   false,
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func newReq(url, body, token string) (*http.Request, error) {
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}
