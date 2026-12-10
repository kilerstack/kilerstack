package kilerstack

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func fnClient(t *testing.T, status int, ct, body string) (*Client, *recorder) {
	rec := &recorder{h: func(w http.ResponseWriter, r *http.Request, _ recorded) {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Custom", "yes")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}}
	c, _ := newTestClient(t, rec)
	return c, rec
}

func TestInvokeBodyKinds(t *testing.T) {
	c, rec := fnClient(t, 200, "application/json", `{"ok":true}`)
	ctx := context.Background()
	res, err := c.Functions.Invoke(ctx, "my fn", &InvokeOptions{Body: map[string]any{"a": 1}, Headers: http.Header{"X-Req": {"1"}}})
	mustNoErr(t, err)
	r := rec.last()
	mustEq(t, "method", r.Method, "POST")
	mustEq(t, "path", r.Path, "/p/abc/functions/v1/my%20fn")
	mustEq(t, "json content type", r.Header.Get("Content-Type"), "application/json")
	mustEq(t, "json body", string(r.Body), `{"a":1}`)
	mustEq(t, "custom request header", r.Header.Get("X-Req"), "1")
	mustEq(t, "key", r.Header.Get("Authorization"), "Bearer anon-key")
	mustEq(t, "status", res.Status, 200)
	mustEq(t, "response header", res.Header.Get("X-Custom"), "yes")
	var out struct{ OK bool }
	mustNoErr(t, res.JSON(&out))
	mustEq(t, "decoded", out.OK, true)

	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Body: "hello"})
	mustNoErr(t, err)
	mustEq(t, "text type", rec.last().Header.Get("Content-Type"), "text/plain")
	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Body: []byte{1, 2, 3}})
	mustNoErr(t, err)
	mustEq(t, "bytes type", rec.last().Header.Get("Content-Type"), "application/octet-stream")
	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Body: strings.NewReader("stream")})
	mustNoErr(t, err)
	mustEq(t, "reader body", string(rec.last().Body), "stream")
	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Method: "GET"})
	mustNoErr(t, err)
	mustEq(t, "get", rec.last().Method, "GET")
	mustEq(t, "no content type without body", rec.last().Header.Get("Content-Type"), "")
	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Body: "x", Headers: http.Header{"Content-Type": {"text/csv"}}})
	mustNoErr(t, err)
	mustEq(t, "content type override", rec.last().Header.Get("Content-Type"), "text/csv")
	_, err = c.Functions.Invoke(ctx, "f", nil)
	mustNoErr(t, err)
	_, err = c.Functions.Invoke(ctx, "f", &InvokeOptions{Body: make(chan int)})
	if err == nil {
		t.Fatal("an unencodable body must fail")
	}
}

func TestInvokeErrors(t *testing.T) {
	c, _ := fnClient(t, 500, "application/json", `{"error":"boom"}`)
	_, err := c.Functions.Invoke(context.Background(), "f", nil)
	var fe *FunctionsError
	if !errors.As(err, &fe) || fe.Status != 500 || fe.Message != "boom" || string(fe.Body) != `{"error":"boom"}` {
		t.Fatalf("error: %#v", err)
	}
	c2, _ := fnClient(t, 502, "text/plain", "upstream down")
	_, err = c2.Functions.Invoke(context.Background(), "f", nil)
	if !errors.As(err, &fe) || fe.Message != "upstream down" {
		t.Fatalf("text error: %#v", err)
	}
	c3, _ := fnClient(t, 404, "application/json", `{"message":"Function not found"}`)
	_, err = c3.Functions.Invoke(context.Background(), "f", nil)
	if !errors.As(err, &fe) || fe.Status != 404 || !strings.Contains(err.Error(), "Function not found") {
		t.Fatalf("404: %v", err)
	}
}

func TestInvokeRespectsContext(t *testing.T) {
	c, _ := fnClient(t, 200, "text/plain", "x")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Functions.Invoke(ctx, "f", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error: %v", err)
	}
	r, _ := c.Functions.Invoke(context.Background(), "f", nil)
	mustEq(t, "text", r.Text(), "x")
}
