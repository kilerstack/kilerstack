package functions

// The Test panel: the panel server sends one request to its own gateway,
// to this project's function only, and reports status, time and body. The
// browser never sees an API key.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
)

const (
	maxInvokeBody     = 1 << 20
	maxInvokeResponse = 512 << 10
	maxInvokeHeaders  = 30
)

type invokeHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type invokeRequest struct {
	Method  string         `json:"method"`
	Path    string         `json:"path"`    // after /functions/v1/<slug>, may be empty
	Query   string         `json:"query"`   // raw query string without "?"
	Headers []invokeHeader `json:"headers"` // extra request headers
	Body    string         `json:"body"`
	Auth    string         `json:"auth"`    // anon, service, user or none
	UserID  string         `json:"user_id"` // uuid, for auth=user
}

// InvokeResult is the answer of the Test panel.
type InvokeResult struct {
	Status     int            `json:"status"`
	StatusText string         `json:"status_text"`
	DurationMS int64          `json:"duration_ms"`
	Headers    []invokeHeader `json:"headers"`
	Body       string         `json:"body"`
	Truncated  bool           `json:"truncated"`
	Binary     bool           `json:"binary"`
	Size       int            `json:"size"`
	URL        string         `json:"url"`
}

var (
	invokeMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "HEAD": true}
	headerNameRe  = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,100}$")
	uuidRe        = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// Headers the caller cannot set: transport headers and the ones kilerstack owns.
	blockedHeaders = map[string]bool{
		"host": true, "content-length": true, "connection": true, "transfer-encoding": true, "upgrade": true,
		"te": true, "trailer": true, "proxy-authorization": true, "proxy-connection": true, "keep-alive": true,
		"forwarded": true, "x-forwarded-for": true, "x-forwarded-host": true, "x-forwarded-proto": true, "x-real-ip": true,
	}
)

func hasCtl(s string) bool {
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return true
		}
	}
	return false
}

// gatewayBase is the loopback address of this kilerstack gateway.
func (s *Service) gatewayBase() string {
	listen := s.m.Cfg.Listen
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// POST /api/admin/projects/{ref}/functions/{slug}/invoke
func (s *Service) apiInvoke(w http.ResponseWriter, r *http.Request) {
	p := s.project(w, r)
	if p == nil {
		return
	}
	slug := r.PathValue("slug")
	f, err := s.lookup(r.Context(), p.Ref, slug)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if f == nil {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	var in invokeRequest
	if !admin.ReadJSON(w, r, &in) {
		return
	}
	in.Method = strings.ToUpper(strings.TrimSpace(in.Method))
	if in.Method == "" {
		in.Method = "POST"
	}
	if !invokeMethods[in.Method] {
		admin.WriteError(w, http.StatusBadRequest, "Method must be GET, POST, PUT, PATCH, DELETE, OPTIONS or HEAD")
		return
	}
	path := strings.TrimSpace(in.Path)
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.ContainsAny(path, "?#") || hasCtl(path) || badTail(path) {
		admin.WriteError(w, http.StatusBadRequest, "The path is not valid. Put query parameters in the query field")
		return
	}
	query := strings.TrimPrefix(strings.TrimSpace(in.Query), "?")
	if strings.Contains(query, "#") || hasCtl(query) {
		admin.WriteError(w, http.StatusBadRequest, "The query string is not valid")
		return
	}
	if len(in.Body) > maxInvokeBody {
		admin.WriteError(w, http.StatusRequestEntityTooLarge, "The request body is larger than 1 MB")
		return
	}
	if len(in.Headers) > maxInvokeHeaders {
		admin.WriteError(w, http.StatusBadRequest, "At most 30 headers")
		return
	}

	// Escape the path the way a client would: keep "/" and encode the rest.
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	target := s.gatewayBase() + "/p/" + url.PathEscape(p.Ref) + prefix + "/" + url.PathEscape(slug) + strings.Join(parts, "/")
	if query != "" {
		target += "?" + query
	}
	var bodyReader io.Reader
	if in.Body != "" && in.Method != "GET" && in.Method != "HEAD" {
		bodyReader = strings.NewReader(in.Body)
	}
	req, err := http.NewRequestWithContext(r.Context(), in.Method, target, bodyReader)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, "The request is not valid: "+err.Error())
		return
	}
	userAuth := in.Auth == "none"
	for _, h := range in.Headers {
		name := strings.TrimSpace(h.Name)
		if name == "" {
			continue
		}
		low := strings.ToLower(name)
		if !headerNameRe.MatchString(name) || hasCtl(h.Value) || len(h.Value) > 8192 {
			admin.WriteError(w, http.StatusBadRequest, "Header "+name+" is not valid")
			return
		}
		if blockedHeaders[low] || strings.HasPrefix(low, "x-gb-") {
			continue
		}
		if (low == "authorization" || low == "apikey") && !userAuth {
			continue // the Authorization choice decides
		}
		req.Header.Add(name, h.Value)
	}
	switch in.Auth {
	case "none":
	case "service":
		req.Header.Set("Authorization", "Bearer "+p.ServiceKey)
	case "user":
		if !uuidRe.MatchString(in.UserID) {
			admin.WriteError(w, http.StatusBadRequest, "Enter the user id (a UUID) to call as that user")
			return
		}
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"aud": "authenticated", "role": "authenticated", "sub": strings.ToLower(in.UserID),
			"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(),
		}).SignedString([]byte(p.JWTSecret))
		if err != nil {
			admin.WriteError(w, http.StatusInternalServerError, "cannot sign the test token")
			return
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	default: // anon
		req.Header.Set("Authorization", "Bearer "+p.AnonKey)
	}
	if in.Body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	client := &http.Client{
		Timeout:       time.Duration(s.limits.TimeoutMS)*time.Millisecond + 10*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	began := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"error": "The request failed: " + trimErr(err), "duration_ms": time.Since(began).Milliseconds()})
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxInvokeResponse+1))
	dur := time.Since(began).Milliseconds()
	res := InvokeResult{Status: resp.StatusCode, StatusText: http.StatusText(resp.StatusCode), DurationMS: dur, Size: len(raw),
		URL: s.m.ProjectURL(p.Ref) + prefix + "/" + slug + path}
	if query != "" {
		res.URL += "?" + query
	}
	if len(raw) > maxInvokeResponse {
		raw, res.Truncated = raw[:maxInvokeResponse], true
		for len(raw) > 0 && !utf8.Valid(raw) {
			raw = raw[:len(raw)-1]
		}
	}
	for k, vs := range resp.Header {
		for _, v := range vs {
			res.Headers = append(res.Headers, invokeHeader{Name: k, Value: v})
		}
	}
	sort.SliceStable(res.Headers, func(i, j int) bool { return res.Headers[i].Name < res.Headers[j].Name })
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		res.Binary = true
	} else if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		var pretty bytes.Buffer
		if json.Indent(&pretty, raw, "", "  ") == nil {
			raw = pretty.Bytes()
		}
		res.Body = string(raw)
	} else {
		res.Body = string(raw)
	}
	admin.WriteJSON(w, http.StatusOK, res)
}

func trimErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}
