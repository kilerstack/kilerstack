package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Request is one HTTP call to the kilerstack server.
type Request struct {
	Method string
	// Path starts with "/api/admin/" for the admin API (the API adds the
	// credentials) or with "/p/<ref>/..." for a project's gateway (it adds none).
	Path   string
	Header map[string]string
	Body   []byte
}

// Response is the answer. Status >= 400 is not an error of Do.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// API sends requests to the server. internal/cli implements it with the
// token, the CSRF handling and the timeouts of the CLI client.
type API interface {
	Do(ctx context.Context, r Request) (*Response, error)
}

// APIError is an answer with status >= 400.
type APIError struct {
	Status  int
	Message string
	Body    []byte
}

func (e *APIError) Error() string { return fmt.Sprintf("server answered %d: %s", e.Status, e.Message) }

// Env is what a tool handler works with.
type Env struct {
	API          API
	Mask         *Masker
	ReadOnly     bool
	AllowSecrets bool
}

const adminPrefix = "/api/admin"

func esc(s string) string { return url.PathEscape(s) }

func itoa(n int) string { return strconv.Itoa(n) }

// admin calls the admin API with a JSON body and decodes a JSON answer.
func (e *Env) admin(ctx context.Context, method, path string, body, out any) error {
	var rb []byte
	h := map[string]string{}
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rb = b
		h["Content-Type"] = "application/json"
	}
	return e.send(ctx, Request{Method: method, Path: adminPrefix + path, Header: h, Body: rb}, out)
}

func (e *Env) get(ctx context.Context, path string, q url.Values, out any) error {
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return e.admin(ctx, "GET", path, nil, out)
}

func (e *Env) send(ctx context.Context, r Request, out any) error {
	resp, err := e.API.Do(ctx, r)
	if err != nil {
		return err
	}
	if resp.Status >= 400 {
		return apiError(resp)
	}
	if out != nil && len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return fmt.Errorf("the server sent an answer that is not JSON: %w", err)
		}
	}
	return nil
}

func apiError(resp *Response) *APIError {
	var m struct {
		Message string `json:"message"`
		Msg     string `json:"msg"`
		Error   string `json:"error_description"`
	}
	_ = json.Unmarshal(resp.Body, &m)
	msg := m.Message
	if msg == "" {
		msg = m.Msg
	}
	if msg == "" {
		msg = m.Error
	}
	if msg == "" {
		msg = strings.TrimSpace(string(resp.Body))
	}
	if len(msg) > 2000 {
		msg = msg[:2000] + "..."
	}
	return &APIError{Status: resp.Status, Message: msg, Body: resp.Body}
}

// asAPIError reports whether err is an *APIError with the given status.
func asAPIError(err error, status int) (*APIError, bool) {
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == status {
		return ae, true
	}
	return nil, false
}

// userError is a message written for the agent. The server shows it as is.
type userError string

func (u userError) Error() string { return string(u) }

func errf(format string, a ...any) error { return userError(fmt.Sprintf(format, a...)) }

// confirm checks the two guard fields of a destructive call. ref is the value
// confirm_ref must carry.
func confirm(a Args, ref, what string) error {
	if !a.Bool("confirm") {
		return errf("%s is destructive. Ask the user to confirm, then call again with confirm=true and confirm_ref=%q.", what, ref)
	}
	if a.Str("confirm_ref") != ref {
		return errf("confirm_ref must be %q (the ref this call changes). Nothing was changed.", ref)
	}
	return nil
}

// confirmOnly checks confirm=true for a destructive call that has no ref to repeat.
func confirmOnly(a Args, what string) error {
	if !a.Bool("confirm") {
		return errf("%s is destructive. Ask the user to confirm, then call again with confirm=true.", what)
	}
	return nil
}

func jsonBytes(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

// pick copies the named keys of an object.
func pick(m map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

// query builds a query string from the fields of a that are present.
func query(a Args, keys ...string) url.Values {
	q := url.Values{}
	for _, k := range keys {
		if !a.Has(k) {
			continue
		}
		switch v := a[k].(type) {
		case string:
			if v != "" {
				q.Set(k, v)
			}
		case bool:
			q.Set(k, fmt.Sprint(v))
		case float64:
			q.Set(k, fmt.Sprint(int64(v)))
		}
	}
	return q
}
