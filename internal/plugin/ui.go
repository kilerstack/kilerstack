package plugin

// Server-driven pages (docs/plugins.md, "Server-driven pages"). A manifest
// page with function: <slug> is drawn by calling that ui function of the
// plugin on the functions runtime, the way the gateway would (signed headers,
// isolated env, network list). The function answers a tree of blocks; the
// server validates it (uischema.go) and the panel draws it with its own
// components. The function's state comes back signed, so a browser cannot
// forge it.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/project"
)

const (
	// UITimeout is how long a ui function may take for one call.
	UITimeout = 10 * time.Second
	// MaxUIAnswer caps the answer of a ui function (a download may be larger, see MaxUIDownload).
	MaxUIAnswer = 256 << 10
	// MaxUIRequest caps the body of the ui route.
	MaxUIRequest = 64 << 10
	// UIRate is how many calls per second one plugin of one project may get.
	UIRate = 8
	// uiStateTTL is how long a signed state stays valid (one panel session).
	uiStateTTL = 12 * time.Hour
)

func init() {
	route("POST /api/admin/projects/{ref}/plugins/{id}/ui/{page}", (*Service).apiUI)
}

// UIUser names who calls, for the audit trail of the plugin.
type UIUser struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// UIRequest is the body of the ui route.
type UIRequest struct {
	Action string          `json:"action,omitempty"`
	Values json.RawMessage `json:"values,omitempty"`
	State  string          `json:"state,omitempty"` // the signed state of the last answer
	Target string          `json:"target,omitempty"`
}

// UIPage is the answer of the ui route: the validated answer of the function
// with its state signed.
type UIPage struct {
	UI     int    `json:"ui"`
	Plugin string `json:"plugin"`
	Page   string `json:"page"`
	Title  string `json:"title"`
	*UIAnswer
	State string `json:"state,omitempty"`
}

// call is what the ui function gets.
type uiCall struct {
	UI     int             `json:"ui"`
	Page   string          `json:"page"`
	Action *string         `json:"action"`
	Values json.RawMessage `json:"values"`
	State  json.RawMessage `json:"state"`
	Target *string         `json:"target"`
	User   UIUser          `json:"user"`
}

// uiLimiter is a token bucket per project and plugin.
type uiLimiter struct {
	mu sync.Mutex
	b  map[string]*uiBucket
}

type uiBucket struct {
	tokens float64
	last   time.Time
}

// allow takes one token of key; false when the bucket is empty.
func (l *uiLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b == nil || len(l.b) > 10000 {
		l.b = map[string]*uiBucket{}
	}
	b := l.b[key]
	if b == nil {
		b = &uiBucket{tokens: UIRate, last: now}
		l.b[key] = b
	}
	b.tokens = min(UIRate, b.tokens+now.Sub(b.last).Seconds()*UIRate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// ---- state ----

func stateKey(cfg *config.Config) []byte {
	mac := hmac.New(sha256.New, []byte(cfg.DBPassword))
	mac.Write([]byte("kilerstack/plugin-ui-state/v1"))
	return mac.Sum(nil)
}

func stateMAC(key []byte, ref, id, page, exp, payload string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1\x00" + ref + "\x00" + id + "\x00" + page + "\x00" + exp + "\x00" + payload))
	return mac.Sum(nil)
}

// signState makes the token the browser keeps: v1.<state>.<expiry>.<mac>.
// It is bound to the project, the plugin and the page.
func signState(key []byte, ref, id, page string, state []byte, now time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString(state)
	exp := strconv.FormatInt(now.Add(uiStateTTL).Unix(), 10)
	return "v1." + payload + "." + exp + "." + base64.RawURLEncoding.EncodeToString(stateMAC(key, ref, id, page, exp, payload))
}

var errBadState = errors.New("the page state is not valid (changed, expired or from another page): reload the page")

// openState checks a token and returns the state JSON.
func openState(key []byte, ref, id, page, tok string, now time.Time) (json.RawMessage, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		return nil, errBadState
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || !hmac.Equal(sig, stateMAC(key, ref, id, page, parts[2], parts[1])) {
		return nil, errBadState
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || now.Unix() > exp {
		return nil, errBadState
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !json.Valid(b) {
		return nil, errBadState
	}
	return b, nil
}

// ---- the call ----

// uiPage finds a function page of an installed plugin.
func (s *Service) uiPage(ctx context.Context, ref, id, pageID string) (*Record, *Page, error) {
	rec, err := s.installed(ctx, ref, id)
	if err != nil {
		return nil, nil, err
	}
	if rec.Manifest.UI != nil {
		for i := range rec.Manifest.UI.Pages {
			if pg := &rec.Manifest.UI.Pages[i]; pg.ID == pageID {
				if pg.Function == "" {
					return nil, nil, refuse(400, "page %s is declarative: read it from .../pages/%s", pageID, pageID)
				}
				return rec, pg, nil
			}
		}
	}
	return nil, nil, refuse(404, "plugin %s has no page %s", id, pageID)
}

// CallUI runs the ui function of a page and validates its answer.
func (s *Service) CallUI(ctx context.Context, p *project.Project, id, pageID string, req UIRequest, user UIUser) (*UIPage, error) {
	rec, page, err := s.uiPage(ctx, p.Ref, id, pageID)
	if err != nil {
		return nil, err
	}
	if req.Action != "" && !UINameRe.MatchString(req.Action) {
		return nil, refuse(400, "action must match [A-Za-z0-9_-]{1,64}")
	}
	if req.Target != "" && !UINameRe.MatchString(req.Target) {
		return nil, refuse(400, "target must match [A-Za-z0-9_-]{1,64}")
	}
	values, err := uiValues(req.Values)
	if err != nil {
		return nil, err
	}
	key := stateKey(s.m.Cfg)
	state := json.RawMessage("null")
	if req.State != "" {
		if state, err = openState(key, p.Ref, id, pageID, req.State, time.Now()); err != nil {
			return nil, refuse(400, "%v", err)
		}
	}
	if !s.ui.allow(p.Ref+"/"+id, time.Now()) {
		return nil, refuse(429, "too many calls to plugin %s (at most %d per second): wait a moment", id, UIRate)
	}
	call := uiCall{UI: UIVersion, Page: pageID, Values: values, State: state, User: user}
	if req.Action != "" {
		call.Action = &req.Action
		s.m.Log.Info("plugin ui action", "ref", p.Ref, "plugin", id, "page", pageID, "action", req.Action,
			"target", req.Target, "user", user.Name, "kind", user.Kind)
	}
	if req.Target != "" {
		call.Target = &req.Target
	}
	body, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, UITimeout)
	defer cancel()
	ans, err := functions.CallOwned(cctx, s.m, p, id, FunctionName(id, page.Function), body, MaxUIDownload+MaxUIAnswer)
	switch {
	case err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded):
		return nil, refuse(504, "the plugin did not answer in time (%d s)", int(UITimeout/time.Second))
	case errors.Is(err, functions.ErrOwnedDisabled):
		return nil, refuse(503, "plugin %s is disabled: enable it to use its pages", id)
	case errors.Is(err, functions.ErrNotOwned):
		return nil, refuse(503, "the ui function %s of plugin %s is not deployed", FunctionName(id, page.Function), id)
	case err != nil:
		return nil, refuse(503, "the plugin could not be called: %v", err)
	}
	if ans.TooLarge {
		return nil, refuse(502, "the answer of the plugin is larger than %d KB", MaxUIAnswer>>10)
	}
	if ans.Status != http.StatusOK {
		return nil, refuse(502, "the plugin answered HTTP %d: %s", ans.Status, snippet(ans.Body))
	}
	out, err := ValidateAnswer(ans.Body, rec.Manifest)
	if err != nil {
		return nil, refuse(502, "the plugin sent a broken answer: %v", err)
	}
	if extra := len(ans.Body) - MaxUIAnswer; extra > 0 && (out.Download == nil || len(ans.Body)-len(out.Download.Text) > MaxUIAnswer) {
		return nil, refuse(502, "the answer of the plugin is larger than %d KB", MaxUIAnswer>>10)
	}
	res := &UIPage{UI: UIVersion, Plugin: id, Page: pageID, Title: page.Title, UIAnswer: out}
	if out.State != nil {
		res.State = signState(key, p.Ref, id, pageID, out.State, time.Now())
	} else if req.State != "" && out.Redirect == "" {
		res.State = req.State // the function kept no new state: the old one stays
	}
	return res, nil
}

// uiValues checks the values of a call: an object of names.
func uiValues(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return json.RawMessage("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, refuse(400, "values must be a JSON object")
	}
	for k := range v {
		if !UINameRe.MatchString(k) {
			return nil, refuse(400, "values: %q is not a field name ([A-Za-z0-9_-]{1,64})", cut(k, 40))
		}
	}
	return json.Marshal(v)
}

// snippet is the start of a body for an error message.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if !utf8.ValidString(s) {
		return "(not text)"
	}
	if s == "" {
		return "(empty)"
	}
	return cut(s, 300)
}

// UserOf is the user a ui function sees for the caller.
func UserOf(pr *admin.Principal) UIUser {
	switch {
	case pr == nil, pr.Kind == "panel", pr.Kind == "session":
		return UIUser{Name: "admin", Kind: "panel"}
	default:
		return UIUser{Name: pr.Name, Kind: pr.Kind}
	}
}

// POST /api/admin/projects/{ref}/plugins/{id}/ui/{page}  {action?, values?, state?, target?}
// Viewing a page (no action) is a read: a read-only token may do it. Any
// call with an action is a write.
func (s *Service) apiUI(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	var req UIRequest
	if r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, MaxUIRequest)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			admin.WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the body is larger than %d KB", MaxUIRequest>>10))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				admin.WriteError(w, http.StatusBadRequest, "send {action?, values?, state?, target?}: "+err.Error())
				return
			}
		}
	}
	pr := admin.PrincipalFrom(r.Context())
	if req.Action != "" && pr != nil && pr.ReadOnly {
		admin.WriteError(w, http.StatusForbidden, "this token is read-only: it can view plugin pages but not run their actions")
		return
	}
	res, err := s.CallUI(r.Context(), p, id, r.PathValue("page"), req, UserOf(pr))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, res)
}
