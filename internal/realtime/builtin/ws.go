package builtin

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// A small RFC 6455 server. realtime-js only needs text and binary frames,
// ping/pong and close, so the standard library is enough (no extension
// negotiation, no compression).

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// WebSocket opcodes.
const (
	opCont   = 0x0
	opText   = 0x1
	opBinary = 0x2
	opClose  = 0x8
	opPing   = 0x9
	opPong   = 0xA
)

// Close codes used by the server.
const (
	closeNormal       = 1000
	closeGoingAway    = 1001
	closeProtocol     = 1002
	closeUnsupported  = 1003
	closeBadData      = 1007
	closePolicy       = 1008
	closeTooBig       = 1009
	closeInternal     = 1011
	closeServiceStart = 1012 // service restart: clients reconnect
	closeTryAgain     = 1013 // overload: clients retry
)

var errWSClosed = errors.New("websocket closed")

// wsConn is one server-side WebSocket. Reads come from one goroutine, writes
// are serialised by a mutex.
type wsConn struct {
	conn net.Conn
	br   *bufio.Reader

	maxMessage int64

	wmu    sync.Mutex
	closed bool // a close frame was sent
}

// wsUpgrade checks the handshake and takes over the connection. On a bad
// request it answers with an HTTP error and returns an error.
func wsUpgrade(w http.ResponseWriter, r *http.Request, maxMessage int64) (*wsConn, error) {
	if !headerHasToken(r.Header, "Connection", "upgrade") || !headerHasToken(r.Header, "Upgrade", "websocket") {
		http.Error(w, "websocket upgrade required", http.StatusUpgradeRequired)
		return nil, errors.New("not a websocket upgrade")
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, errors.New("bad method")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "unsupported websocket version", http.StatusBadRequest)
		return nil, errors.New("bad version")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if raw, err := base64.StdEncoding.DecodeString(key); err != nil || len(raw) != 16 {
		http.Error(w, "bad Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("bad key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket not supported", http.StatusInternalServerError)
		return nil, errors.New("response writer cannot hijack")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n"
	// Offer the first subprotocol the client lists, like Phoenix does not: the
	// Realtime server accepts any, so echoing nothing is fine.
	resp += "\r\n"
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, resp); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetWriteDeadline(time.Time{})
	return &wsConn{conn: conn, br: brw.Reader, maxMessage: maxMessage}, nil
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// readMessage returns the next text or binary message. Control frames are
// handled here: ping gets a pong, close ends the connection. idle is the read
// deadline for each frame.
func (c *wsConn) readMessage(idle time.Duration) (op int, data []byte, err error) {
	var msg []byte
	msgOp := 0
	for {
		if idle > 0 {
			_ = c.conn.SetReadDeadline(time.Now().Add(idle))
		}
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case opPing:
			if err := c.writeFrame(opPong, payload); err != nil {
				return 0, nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			code := closeNormal
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload))
			}
			_ = c.writeClose(code, "")
			return 0, nil, errWSClosed
		case opText, opBinary:
			if msgOp != 0 {
				_ = c.writeClose(closeProtocol, "unexpected data frame")
				return 0, nil, errors.New("data frame inside a fragmented message")
			}
			msgOp = opcode
			msg = payload
		case opCont:
			if msgOp == 0 {
				_ = c.writeClose(closeProtocol, "unexpected continuation")
				return 0, nil, errors.New("continuation without start")
			}
			if int64(len(msg))+int64(len(payload)) > c.maxMessage {
				_ = c.writeClose(closeTooBig, "message too big")
				return 0, nil, errors.New("message too big")
			}
			msg = append(msg, payload...)
		default:
			_ = c.writeClose(closeProtocol, "bad opcode")
			return 0, nil, fmt.Errorf("bad opcode %d", opcode)
		}
		if fin {
			if msgOp == opText && !utf8.Valid(msg) {
				_ = c.writeClose(closeBadData, "invalid utf-8")
				return 0, nil, errors.New("invalid utf-8")
			}
			return msgOp, msg, nil
		}
	}
}

// readFrame reads one frame. Client frames must be masked.
func (c *wsConn) readFrame() (fin bool, opcode int, payload []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin = h[0]&0x80 != 0
	if h[0]&0x70 != 0 {
		_ = c.writeClose(closeProtocol, "reserved bits")
		return false, 0, nil, errors.New("reserved bits set")
	}
	opcode = int(h[0] & 0x0f)
	if h[1]&0x80 == 0 {
		_ = c.writeClose(closeProtocol, "unmasked frame")
		return false, 0, nil, errors.New("unmasked client frame")
	}
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		u := binary.BigEndian.Uint64(b[:])
		if u > 1<<62 {
			_ = c.writeClose(closeTooBig, "frame too big")
			return false, 0, nil, errors.New("frame too big")
		}
		n = int64(u)
	}
	if opcode >= 0x8 && (n > 125 || !fin) {
		_ = c.writeClose(closeProtocol, "bad control frame")
		return false, 0, nil, errors.New("bad control frame")
	}
	if n > c.maxMessage {
		_ = c.writeClose(closeTooBig, "message too big")
		return false, 0, nil, errors.New("frame too big")
	}
	var mask [4]byte
	if _, err = io.ReadFull(c.br, mask[:]); err != nil {
		return
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	for i := range payload {
		payload[i] ^= mask[i&3]
	}
	return
}

// writeFrame sends one unfragmented frame.
func (c *wsConn) writeFrame(opcode int, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed && opcode != opClose {
		return errWSClosed
	}
	var hdr [10]byte
	hdr[0] = 0x80 | byte(opcode)
	n := len(payload)
	hl := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n < 1<<16:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:], uint16(n))
		hl = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:], uint64(n))
		hl = 10
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	bufs := net.Buffers{hdr[:hl], payload}
	_, err := bufs.WriteTo(c.conn)
	return err
}

func (c *wsConn) writeText(b []byte) error   { return c.writeFrame(opText, b) }
func (c *wsConn) writeBinary(b []byte) error { return c.writeFrame(opBinary, b) }

// writeClose sends a close frame once. The reason is cut to fit a control frame.
func (c *wsConn) writeClose(code int, reason string) error {
	c.wmu.Lock()
	if c.closed {
		c.wmu.Unlock()
		return nil
	}
	c.closed = true
	c.wmu.Unlock()
	if len(reason) > 120 {
		reason = reason[:120]
	}
	p := make([]byte, 2+len(reason))
	binary.BigEndian.PutUint16(p, uint16(code))
	copy(p[2:], reason)
	// writeFrame refuses frames after close, except close itself.
	return c.writeFrame(opClose, p)
}

// Close ends the TCP connection.
func (c *wsConn) Close() error { return c.conn.Close() }
