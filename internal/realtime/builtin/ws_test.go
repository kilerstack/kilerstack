package builtin

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// echoServer upgrades and echoes every message.
func echoServer(t *testing.T) *httptest.Server {
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := wsUpgrade(w, r, 1<<16)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			op, data, err := c.readMessage(5 * time.Second)
			if err != nil {
				return
			}
			if op == opText {
				_ = c.writeText(data)
			} else {
				_ = c.writeBinary(data)
			}
		}
	}))
	t.Cleanup(hs.Close)
	return hs
}

func rawDial(t *testing.T, hs *httptest.Server, extra string) (net.Conn, *bufio.Reader) {
	conn, err := net.Dial("tcp", strings.TrimPrefix(hs.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n%s\r\n", key, extra)
	return conn, bufio.NewReader(conn)
}

func TestWSHandshakeAcceptKey(t *testing.T) {
	hs := echoServer(t)
	_, br := rawDial(t, hs, "")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	// accept = base64(sha1(key + GUID)), computed independently for this key.
	if resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != "BACScCJPNqyz+UBoqMH89VmURoA=" {
		t.Fatalf("%d accept=%q", resp.StatusCode, resp.Header.Get("Sec-WebSocket-Accept"))
	}
}

func TestWSRejectsPlainHTTP(t *testing.T) {
	hs := echoServer(t)
	r, err := http.Get(hs.URL)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("status %d", r.StatusCode)
	}
}

func TestWSEchoPingFragmentsAndLargeFrames(t *testing.T) {
	hs := echoServer(t)
	c := dialWS(t, hs, "1.0.0", "k")
	c.writeFrame(opText, []byte("hello"))
	op, p, err := c.readFrame(2 * time.Second)
	if err != nil || op != opText || string(p) != "hello" {
		t.Fatalf("echo: %d %q %v", op, p, err)
	}
	c.writeFrame(opPing, []byte("pp"))
	op, p, err = c.readFrame(2 * time.Second)
	if err != nil || op != opPong || string(p) != "pp" {
		t.Fatalf("pong: %d %q %v", op, p, err)
	}
	// 200 bytes use the 1-byte length, 20 kB the 2-byte form.
	for _, n := range []int{200, 20000} {
		big := strings.Repeat("x", n)
		c.writeFrame(opText, []byte(big))
		op, p, err = c.readFrame(2 * time.Second)
		if err != nil || op != opText || len(p) != n {
			t.Fatalf("big %d: %d %d %v", n, op, len(p), err)
		}
	}
	c.writeFrame(opBinary, []byte{0, 1, 2, 255})
	op, p, err = c.readFrame(2 * time.Second)
	if err != nil || op != opBinary || len(p) != 4 || p[3] != 255 {
		t.Fatalf("binary: %d %v %v", op, p, err)
	}
}

func TestWSFragmentedMessage(t *testing.T) {
	hs := echoServer(t)
	c := dialWS(t, hs, "1.0.0", "k")
	// A text message in two frames: first without FIN, then a continuation.
	write := func(b0 byte, payload string) {
		mask := [4]byte{1, 2, 3, 4}
		out := []byte{b0, 0x80 | byte(len(payload))}
		out = append(out, mask[:]...)
		for i := 0; i < len(payload); i++ {
			out = append(out, payload[i]^mask[i&3])
		}
		if _, err := c.conn.Write(out); err != nil {
			t.Fatal(err)
		}
	}
	write(0x01, "hel")
	write(0x80|opCont, "lo")
	op, p, err := c.readFrame(2 * time.Second)
	if err != nil || op != opText || string(p) != "hello" {
		t.Fatalf("fragments: %d %q %v", op, p, err)
	}
}

func TestWSClosesOnProtocolErrors(t *testing.T) {
	hs := echoServer(t)
	// Invalid UTF-8 in a text frame: close 1007.
	c := dialWS(t, hs, "1.0.0", "k")
	c.writeFrame(opText, []byte{0xff, 0xfe})
	op, p, err := c.readFrame(2 * time.Second)
	if err != nil || op != opClose || len(p) < 2 || int(p[0])<<8|int(p[1]) != closeBadData {
		t.Fatalf("utf-8: %d % x %v", op, p, err)
	}
	// An unmasked client frame: close 1002.
	conn, br := rawDial(t, hs, "")
	if _, err := http.ReadResponse(br, nil); err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte{0x81, 0x02, 'h', 'i'})
	cc := &tclient{t: t, conn: conn, br: br}
	op, p, err = cc.readFrame(2 * time.Second)
	if err != nil || op != opClose || int(p[0])<<8|int(p[1]) != closeProtocol {
		t.Fatalf("unmasked: %d % x %v", op, p, err)
	}
	// A frame over the limit: close 1009.
	c = dialWS(t, hs, "1.0.0", "k")
	c.writeFrame(opBinary, make([]byte, 1<<16+1))
	op, p, err = c.readFrame(2 * time.Second)
	if err != nil || op != opClose || int(p[0])<<8|int(p[1]) != closeTooBig {
		t.Fatalf("too big: %d % x %v", op, p, err)
	}
}

func TestWSClientCloseIsAnswered(t *testing.T) {
	hs := echoServer(t)
	c := dialWS(t, hs, "1.0.0", "k")
	c.writeFrame(opClose, []byte{0x03, 0xe8})
	op, p, err := c.readFrame(2 * time.Second)
	if err != nil || op != opClose || int(p[0])<<8|int(p[1]) != 1000 {
		t.Fatalf("close echo: %d % x %v", op, p, err)
	}
}
