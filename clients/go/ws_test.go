package kilerstack

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestWSMessagesPingAndLargeFrames(t *testing.T) {
	f := newFakeWS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialWS(ctx, strings.Replace(f.projectURL(), "http", "ws", 1)+"/x?k=v")
	mustNoErr(t, err)
	defer c.close()
	s := f.accept(t)
	f.mu.Lock()
	mustEq(t, "request uri", f.urls[0], "/p/abc/x?k=v")
	f.mu.Unlock()

	// ping gets a pong
	mustNoErr(t, s.writeFrame(opPing, true, []byte("hi")))
	type msg struct {
		op int
		b  []byte
		e  error
	}
	got := make(chan msg, 4)
	go func() {
		for {
			op, b, e := c.readMessage()
			got <- msg{op, b, e}
			if e != nil {
				return
			}
		}
	}()
	_ = s.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	op, p, err := s.readFrame()
	mustNoErr(t, err)
	mustEq(t, "pong op", op, opPong)
	mustEq(t, "pong payload", string(p), "hi")

	// small, 16-bit and 64-bit lengths, in both directions
	for _, n := range []int{5, 300, 70000} {
		payload := bytes.Repeat([]byte("x"), n)
		mustNoErr(t, s.writeFrame(opText, true, payload))
		m := <-got
		mustEq(t, "text op", m.op, opText)
		mustEq(t, "len", len(m.b), n)
		mustNoErr(t, c.writeText(payload))
		op, p, err = s.readFrame()
		mustNoErr(t, err)
		mustEq(t, "client frame op", op, opText)
		mustEq(t, "client frame len", len(p), n)
	}
	// a message in three fragments, with a ping in between
	mustNoErr(t, s.writeFrame(opText, false, []byte("one-")))
	mustNoErr(t, s.writeFrame(opPing, true, nil))
	mustNoErr(t, s.writeFrame(opCont, false, []byte("two-")))
	mustNoErr(t, s.writeFrame(opCont, true, []byte("three")))
	m := <-got
	mustEq(t, "fragments", string(m.b), "one-two-three")
	// binary
	mustNoErr(t, s.writeFrame(opBinary, true, []byte{1, 2}))
	m = <-got
	mustEq(t, "binary op", m.op, opBinary)
	// close frame ends the read with a closeError
	mustNoErr(t, s.writeFrame(opClose, true, []byte{0x03, 0xe9}))
	m = <-got
	ce, ok := m.e.(*closeError)
	if !ok || ce.Code != 1001 {
		t.Fatalf("close: %v", m.e)
	}
}

func TestWSHandshakeErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// A server that answers 401 with a JSON body instead of upgrading: the error is a typed APIError.
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 401, map[string]any{"message": "Invalid API key"})
	}))
	defer plain.Close()
	_, err := dialWS(ctx, plain.URL+"/realtime/v1/websocket?apikey=SECRET")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 401 || ae.Service != ServiceRealtime || ae.Message != "Invalid API key" {
		t.Fatalf("401: %v", err)
	}
	if _, err := dialWS(ctx, "ftp://x/y"); err == nil {
		t.Fatal("bad scheme must fail")
	}
	_, err = dialWS(ctx, "ws://127.0.0.1:1/x?apikey=SECRET")
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("dial error must not show the query: %v", err)
	}
	// A bad Sec-WebSocket-Accept is refused.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		_, _ = c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: nope\r\n\r\n"))
		_ = c.Close()
	}))
	defer bad.Close()
	if _, err := dialWS(ctx, bad.URL); err == nil || !strings.Contains(err.Error(), "bad handshake") {
		t.Fatalf("bad accept: %v", err)
	}
}
