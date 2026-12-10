package kilerstack

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// A small RFC 6455 client: text and binary messages, ping/pong, close. No extensions, no proxy.
// It exists so the library has no dependency. Realtime uses text frames only.

const (
	opCont   = 0x0
	opText   = 0x1
	opBinary = 0x2
	opClose  = 0x8
	opPing   = 0x9
	opPong   = 0xA

	wsGUID       = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxMessage = 32 << 20
)

type wsConn struct {
	c    net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
	done chan struct{}
	once sync.Once
}

// dialWS opens a WebSocket. rawURL may use http, https, ws or wss.
func dialWS(ctx context.Context, rawURL string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	secure := false
	switch u.Scheme {
	case "https", "wss":
		secure = true
	case "http", "ws":
	default:
		return nil, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		if secure {
			host = net.JoinHostPort(u.Hostname(), "443")
		} else {
			host = net.JoinHostPort(u.Hostname(), "80")
		}
	}
	safe := u.Scheme + "://" + u.Host + u.Path // for error messages: never the query string
	d := net.Dialer{Timeout: 15 * time.Second}
	var nc net.Conn
	if secure {
		td := tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}}
		nc, err = td.DialContext(ctx, "tcp", host)
	} else {
		nc, err = d.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		inner := errors.Unwrap(err)
		if inner == nil {
			inner = err
		}
		return nil, fmt.Errorf("websocket: dial %s: %w", safe, inner)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = nc.SetDeadline(dl)
	} else {
		_ = nc.SetDeadline(time.Now().Add(15 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
	defer stop()

	var kb [16]byte
	_, _ = rand.Read(kb[:])
	key := base64.StdEncoding.EncodeToString(kb[:])
	path := u.RequestURI()
	req := "GET " + path + " HTTP/1.1\r\nHost: " + u.Host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\nUser-Agent: kilerstack-go/" + Version + "\r\n\r\n"
	if _, err := io.WriteString(nc, req); err != nil {
		nc.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("websocket: write handshake to %s: %w", safe, err)
	}
	br := bufio.NewReader(nc)
	hreq, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	res, err := http.ReadResponse(br, hreq)
	if err != nil {
		nc.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("websocket: read handshake from %s: %w", safe, err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		res.Body.Close()
		nc.Close()
		ae := parseAPIError(ServiceRealtime, res.StatusCode, b)
		return nil, ae
	}
	h := sha1.Sum([]byte(key + wsGUID))
	if res.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(h[:]) ||
		!strings.EqualFold(res.Header.Get("Upgrade"), "websocket") {
		nc.Close()
		return nil, errors.New("websocket: bad handshake answer")
	}
	if !stop() { // the context ended while we dialed: AfterFunc may already close the socket
		_ = nc.Close()
		return nil, ctx.Err()
	}
	_ = nc.SetDeadline(time.Time{})
	return &wsConn{c: nc, br: br, done: make(chan struct{})}, nil
}

// readMessage returns the next text or binary message. It answers pings and returns an error on close.
func (w *wsConn) readMessage() (int, []byte, error) {
	var msg []byte
	var msgOp int
	for {
		b0, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		b1, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		fin, op := b0&0x80 != 0, int(b0&0x0f)
		masked := b1&0x80 != 0
		n := uint64(b1 & 0x7f)
		switch n {
		case 126:
			var e [2]byte
			if _, err := io.ReadFull(w.br, e[:]); err != nil {
				return 0, nil, err
			}
			n = uint64(binary.BigEndian.Uint16(e[:]))
		case 127:
			var e [8]byte
			if _, err := io.ReadFull(w.br, e[:]); err != nil {
				return 0, nil, err
			}
			n = binary.BigEndian.Uint64(e[:])
		}
		if n > wsMaxMessage || uint64(len(msg))+n > wsMaxMessage {
			return 0, nil, errors.New("websocket: message too large")
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(w.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch op {
		case opPing:
			_ = w.write(opPong, payload)
			continue
		case opPong:
			continue
		case opClose:
			code := 1005
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload[:2]))
			}
			_ = w.write(opClose, payload)
			return 0, nil, &closeError{Code: code}
		case opText, opBinary:
			msgOp = op
			msg = payload
		case opCont:
			msg = append(msg, payload...)
		default:
			return 0, nil, fmt.Errorf("websocket: unknown opcode %d", op)
		}
		if fin {
			return msgOp, msg, nil
		}
	}
}

type closeError struct{ Code int }

func (e *closeError) Error() string { return fmt.Sprintf("websocket closed (code %d)", e.Code) }

// write sends one frame. Client frames are masked.
func (w *wsConn) write(op int, payload []byte) error {
	hdr := make([]byte, 0, 14)
	hdr = append(hdr, 0x80|byte(op))
	switch n := len(payload); {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xffff:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		var e [8]byte
		binary.BigEndian.PutUint64(e[:], uint64(n))
		hdr = append(hdr, e[:]...)
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	hdr = append(hdr, mask[:]...)
	body := make([]byte, len(payload))
	for i, b := range payload {
		body[i] = b ^ mask[i%4]
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if _, err := w.c.Write(append(hdr, body...)); err != nil {
		return err
	}
	return nil
}

func (w *wsConn) writeText(b []byte) error { return w.write(opText, b) }

// close sends a close frame and shuts the socket. It is safe to call more than once.
func (w *wsConn) close() {
	w.once.Do(func() {
		close(w.done)
		_ = w.write(opClose, []byte{0x03, 0xe8})
		_ = w.c.Close()
	})
}
