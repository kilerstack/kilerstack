package kilerstack

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Service names that appear in APIError.Service.
const (
	ServiceAuth      = "auth"
	ServiceREST      = "rest"
	ServiceStorage   = "storage"
	ServiceFunctions = "functions"
	ServiceRealtime  = "realtime"
)

// ErrNoSession is returned when a call needs a signed-in user and there is none.
var ErrNoSession = errors.New("kilerstack: no active session")

// APIError is an error answer from a kilerstack project (any service).
//
// Message, Details, Hint and Code are the PostgREST fields. The auth and storage
// services fill Message and Code from their own error bodies.
type APIError struct {
	Service string
	Status  int
	Code    string
	Message string
	Details string
	Hint    string
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("kilerstack")
	if e.Service != "" {
		b.WriteString(" " + e.Service)
	}
	b.WriteString(": ")
	if e.Message != "" {
		b.WriteString(e.Message)
	} else {
		b.WriteString(http.StatusText(e.Status))
	}
	fmt.Fprintf(&b, " (status %d", e.Status)
	if e.Code != "" {
		b.WriteString(", code " + e.Code)
	}
	b.WriteString(")")
	return b.String()
}

// FunctionsError is a non-2xx answer from an Edge Function.
type FunctionsError struct {
	Status  int
	Message string
	Body    []byte
	Header  http.Header
}

func (e *FunctionsError) Error() string {
	m := e.Message
	if m == "" {
		m = http.StatusText(e.Status)
	}
	return fmt.Sprintf("kilerstack functions: %s (status %d)", m, e.Status)
}

// jsonString reads a JSON string or number as text.
func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&n) == nil {
		return n.String()
	}
	return ""
}

// parseAPIError turns an error body into an APIError.
func parseAPIError(service string, status int, body []byte) *APIError {
	e := &APIError{Service: service, Status: status}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil || m == nil {
		t := strings.TrimSpace(string(body))
		if len(t) > 500 {
			t = t[:500]
		}
		e.Message = t
		return e
	}
	for _, k := range []string{"message", "msg", "error_description"} {
		if v := jsonString(m[k]); v != "" {
			e.Message = v
			break
		}
	}
	errField := jsonString(m["error"])
	if e.Message == "" {
		e.Message = errField
		errField = ""
	}
	switch {
	case jsonString(m["error_code"]) != "":
		e.Code = jsonString(m["error_code"])
	case isJSONString(m["code"]) && jsonString(m["code"]) != "": // PostgREST: a string; GoTrue: the HTTP status as a number
		e.Code = jsonString(m["code"])
	case errField != "":
		e.Code = errField
	}
	e.Details = jsonString(m["details"])
	e.Hint = jsonString(m["hint"])
	return e
}

func isJSONString(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '"'
}

// cleanNetErr drops the query string from a *url.Error so tokens in URLs never reach logs.
func cleanNetErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		u := ue.URL
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		return fmt.Errorf("%s %s: %w", ue.Op, u, ue.Err)
	}
	return err
}
