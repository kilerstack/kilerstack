package functions

// CallOwned: the owner of a function (the plugin UI route) calls it on the
// runtime the way the gateway does: the same env (isolated, the owner's
// secrets and settings), the same network list and the same signed headers.
// A UI function of a plugin is reachable only this way; the gateway answers
// 404 for it (OwnerEnv.UIOnly).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/functions/runner"
	"github.com/kilerstack/kilerstack/internal/project"
)

var (
	// ErrNotOwned: the function is not deployed, or another owner has it.
	ErrNotOwned = errors.New("the function is not deployed")
	// ErrOwnedDisabled: the function of a disabled plugin.
	ErrOwnedDisabled = errors.New("the function is disabled (its plugin is disabled)")
)

// OwnedAnswer is the answer of CallOwned.
type OwnedAnswer struct {
	Status      int
	ContentType string
	Body        []byte // at most limit bytes
	TooLarge    bool   // the function sent more than limit bytes
}

var (
	ownedClientOnce sync.Once
	ownedClient     *http.Client
)

func callClient() *http.Client {
	ownedClientOnce.Do(func() {
		ownedClient = &http.Client{Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		}}
	})
	return ownedClient
}

// CallOwned posts body (JSON) to the function slug of owner and reads at most
// limit bytes of the answer. ctx bounds the call: when it ends, the request is
// cancelled.
func CallOwned(ctx context.Context, m *project.Manager, p *project.Project, owner, slug string, body []byte, limit int) (*OwnedAnswer, error) {
	s := shared(m)
	fn, err := s.lookup(ctx, p.Ref, slug)
	if err != nil {
		return nil, err
	}
	if fn == nil || owner == "" || fn.Owner != owner {
		return nil, ErrNotOwned
	}
	if fn.Disabled {
		return nil, ErrOwnedDisabled
	}
	up, gerr := s.upstreamFor(ctx, p, fn, "")
	if gerr != nil {
		return nil, gerr
	}
	began := time.Now()
	status := http.StatusGatewayTimeout
	defer func() { s.metrics.record(p.Ref, slug, http.MethodPost, "", status, time.Since(began)) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d%s", up.port, up.path), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	h := req.Header
	h.Set("Content-Type", "application/json")
	h.Set("X-Gb-Version", up.token)
	h.Set("X-Gb-Env", up.env)
	h.Set("X-Gb-Fn", up.fn)
	if up.net != "" {
		h.Set(runner.NetHeader, up.net)
	}
	h.Set(runner.SigHeader, runner.Sign(s.sigKey, up.fn, up.token, up.env, up.net))
	resp, err := callClient().Do(req)
	if err != nil {
		if ctx.Err() == nil {
			s.markDown()
		}
		return nil, err
	}
	defer resp.Body.Close()
	status = resp.StatusCode
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	out := &OwnedAnswer{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: b}
	if len(b) > limit {
		out.Body, out.TooLarge = b[:limit], true
	}
	return out, nil
}
