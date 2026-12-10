package kilerstack

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Functions calls Edge Functions at /functions/v1.
type Functions struct{ c *Client }

// InvokeOptions are the options of Invoke.
type InvokeOptions struct {
	Method  string // default POST
	Headers http.Header
	// Body is sent as follows: []byte and io.Reader as they are, a string as text/plain,
	// anything else as JSON. A Content-Type in Headers wins.
	Body any
}

// FunctionResponse is a successful answer of a function.
type FunctionResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Text returns the body as text.
func (r *FunctionResponse) Text() string { return string(r.Body) }

// JSON decodes the body into dest.
func (r *FunctionResponse) JSON(dest any) error { return json.Unmarshal(r.Body, dest) }

// Invoke calls a function. A status of 400 or more gives a *FunctionsError.
func (f *Functions) Invoke(ctx context.Context, name string, o *InvokeOptions) (*FunctionResponse, error) {
	if o == nil {
		o = &InvokeOptions{}
	}
	method := o.Method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	ct := ""
	switch b := o.Body.(type) {
	case nil:
	case []byte:
		body, ct = bytes.NewReader(b), "application/octet-stream"
	case io.Reader:
		body, ct = b, "application/octet-stream"
	case string:
		body, ct = strings.NewReader(b), "text/plain"
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return nil, fmt.Errorf("kilerstack functions: encode body: %w", err)
		}
		body, ct = bytes.NewReader(j), "application/json"
	}
	u := f.c.baseURL + "/functions/v1/" + url.PathEscape(name)
	req, err := f.c.newRequest(ctx, method, u, body, f.c.bearer(ctx))
	if err != nil {
		return nil, err
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range o.Headers {
		req.Header[k] = v
	}
	res, err := f.c.httpc.Do(req)
	if err != nil {
		return nil, cleanNetErr(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		fe := &FunctionsError{Status: res.StatusCode, Body: b, Header: res.Header}
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) == nil {
			for _, k := range []string{"message", "error", "msg"} {
				if v := jsonString(m[k]); v != "" {
					fe.Message = v
					break
				}
			}
		} else if len(b) < 300 {
			fe.Message = strings.TrimSpace(string(b))
		}
		return nil, fe
	}
	return &FunctionResponse{Status: res.StatusCode, Header: res.Header, Body: b}, nil
}
