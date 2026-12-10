package kilerstack

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeWS is a WebSocket server for tests: it accepts connections and hands them to the test.
type fakeWS struct {
	srv   *httptest.Server
	conns chan *srvConn
	mu    sync.Mutex
	urls  []string
}

type srvConn struct {
	c  net.Conn
	br *bufio.Reader
	wm sync.Mutex
}

func newFakeWS(t *testing.T) *fakeWS {
	f := &fakeWS{conns: make(chan *srvConn, 8)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "no", 400)
			return
		}
		f.mu.Lock()
		f.urls = append(f.urls, r.URL.String())
		f.mu.Unlock()
		hj := w.(http.Hijacker)
		c, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + wsGUID))
		_, _ = c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			base64.StdEncoding.EncodeToString(h[:]) + "\r\n\r\n"))
		f.conns <- &srvConn{c: c, br: rw.Reader}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWS) projectURL() string { return f.srv.URL + "/p/abc" }

func (f *fakeWS) accept(t *testing.T) *srvConn {
	t.Helper()
	select {
	case c := <-f.conns:
		t.Cleanup(func() { _ = c.c.Close() })
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("the client never connected")
		return nil
	}
}

func (s *srvConn) readFrame() (int, []byte, error) {
	b0, err := s.br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, _ := s.br.ReadByte()
	n := uint64(b1 & 0x7f)
	if n == 126 {
		var e [2]byte
		_, _ = io.ReadFull(s.br, e[:])
		n = uint64(binary.BigEndian.Uint16(e[:]))
	} else if n == 127 {
		var e [8]byte
		_, _ = io.ReadFull(s.br, e[:])
		n = binary.BigEndian.Uint64(e[:])
	}
	var mask [4]byte
	if b1&0x80 != 0 {
		_, _ = io.ReadFull(s.br, mask[:])
	} else {
		return 0, nil, errors.New("client frame not masked")
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(s.br, p); err != nil {
		return 0, nil, err
	}
	for i := range p {
		p[i] ^= mask[i%4]
	}
	return int(b0 & 0x0f), p, nil
}

// next returns the next Phoenix frame the client sent. It skips nothing: heartbeats come through too.
func (s *srvConn) next(t *testing.T) frameIn {
	t.Helper()
	_ = s.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		op, p, err := s.readFrame()
		if err != nil {
			t.Fatalf("server read: %v", err)
		}
		if op == opClose {
			t.Fatal("the client closed the socket")
		}
		if op != opText {
			continue
		}
		var f frameIn
		if err := json.Unmarshal(p, &f); err != nil {
			t.Fatalf("bad frame %q", p)
		}
		return f
	}
}

// nextNonHeartbeat skips heartbeat frames (they are answered).
func (s *srvConn) nextNonHeartbeat(t *testing.T) frameIn {
	t.Helper()
	for {
		f := s.next(t)
		if f.Topic == "phoenix" {
			s.reply(f, "ok", map[string]any{})
			continue
		}
		return f
	}
}

func (s *srvConn) writeFrame(op int, fin bool, p []byte) error {
	hdr := []byte{byte(op)}
	if fin {
		hdr[0] |= 0x80
	}
	switch n := len(p); {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 0xffff:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		var e [8]byte
		binary.BigEndian.PutUint64(e[:], uint64(n))
		hdr = append(hdr, e[:]...)
	}
	s.wm.Lock()
	defer s.wm.Unlock()
	_, err := s.c.Write(append(hdr, p...))
	return err
}

func (s *srvConn) send(topic, event string, payload any, ref string) {
	m := map[string]any{"topic": topic, "event": event, "payload": payload, "ref": nil}
	if ref != "" {
		m["ref"] = ref
	}
	b, _ := json.Marshal(m)
	_ = s.writeFrame(opText, true, b)
}

// reply answers a client frame with phx_reply.
func (s *srvConn) reply(f frameIn, status string, response any) {
	ref := ""
	if f.Ref != nil {
		ref = *f.Ref
	}
	s.send(f.Topic, "phx_reply", map[string]any{"status": status, "response": response}, ref)
}

// joinOK expects a phx_join and answers it. pgIDs are the ids the server gives to the postgres_changes bindings.
func (s *srvConn) joinOK(t *testing.T, pgIDs ...int) (frameIn, map[string]any) {
	t.Helper()
	f := s.nextNonHeartbeat(t)
	if f.Event != "phx_join" {
		t.Fatalf("want phx_join, got %s", f.Event)
	}
	var payload map[string]any
	_ = json.Unmarshal(f.Payload, &payload)
	var pg []map[string]any
	if cfg, ok := payload["config"].(map[string]any); ok {
		if list, ok := cfg["postgres_changes"].([]any); ok {
			for i, b := range list {
				m := map[string]any{}
				for k, v := range b.(map[string]any) {
					m[k] = v
				}
				if i < len(pgIDs) {
					m["id"] = pgIDs[i]
				}
				pg = append(pg, m)
			}
		}
	}
	if pg == nil {
		pg = []map[string]any{}
	}
	s.reply(f, "ok", map[string]any{"postgres_changes": pg})
	return f, payload
}
