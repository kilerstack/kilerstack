// Package authadmin is the admin API for the Auth screen of the panel: users
// (listed from auth.users, changed through the GoTrue admin API) and the test
// e-mail of the SMTP form. SMTP and provider settings are project_env values
// (scope auth); the panel writes them with PUT /projects/{ref}/env/auth.
//
//	GET    /api/admin/projects/{ref}/auth/users            ?q=&page=&per_page=
//	GET    /api/admin/projects/{ref}/auth/users/{id}
//	POST   /api/admin/projects/{ref}/auth/users            {email, password}   create, e-mail confirmed
//	POST   /api/admin/projects/{ref}/auth/invite           {email}
//	DELETE /api/admin/projects/{ref}/auth/users/{id}
//	POST   /api/admin/projects/{ref}/auth/users/{id}/signout
//	POST   /api/admin/projects/{ref}/auth/smtp/test        {to}
package authadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kilerstack/kilerstack/internal/config"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

var (
	idRe    = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

type api struct{ a *app.App }

func init() {
	r := func(pattern string, f func(*api, http.ResponseWriter, *http.Request, *project.Project)) {
		admin.Register(pattern, func(a *app.App) http.Handler {
			x := &api{a: a}
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				p, err := a.Manager.Get(req.Context(), req.PathValue("ref"))
				if err != nil {
					if errors.Is(err, project.ErrNotFound) {
						admin.WriteError(w, http.StatusNotFound, "project not found")
					} else {
						admin.WriteError(w, http.StatusInternalServerError, err.Error())
					}
					return
				}
				if p.Status == project.StatusCreating {
					admin.WriteError(w, http.StatusConflict, "project is still being created")
					return
				}
				f(x, w, req, p)
			})
		})
	}
	const b = "/api/admin/projects/{ref}/auth"
	r("GET "+b+"/users", (*api).list)
	r("GET "+b+"/users/{id}", (*api).get)
	registerMore(r, b)
	r("POST "+b+"/users", (*api).create)
	r("POST "+b+"/invite", (*api).invite)
	r("DELETE "+b+"/users/{id}", (*api).remove)
	r("POST "+b+"/users/{id}/signout", (*api).signout)
	r("POST "+b+"/smtp/test", (*api).smtpTest)
}

// gotrue calls the GoTrue admin API of a project with its service_role key.
func (x *api) gotrue(ctx context.Context, p *project.Project, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, p.AuthURL()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.ServiceKey)
	req.Header.Set("apikey", p.ServiceKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.DefaultClient
	if p.AuthMode == project.AuthBuiltin {
		// GoTrue runs in this process: call its handler directly.
		rt := x.a.Manager.AuthRuntime()
		if rt == nil {
			return 0, nil, errors.New("builtin auth is not available in this build")
		}
		h, err := rt.Handler(ctx, p)
		if err != nil {
			return 0, nil, fmt.Errorf("builtin auth is not running: %w", err)
		}
		client = &http.Client{Transport: project.HandlerTransport{H: h}}
		req.URL.Scheme, req.URL.Host = "http", "auth.local"
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("auth is not reachable: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, nil
}

// relay writes a GoTrue error as {"message": ...} with the same status.
func relay(w http.ResponseWriter, status int, data []byte) {
	var e struct {
		Msg     string `json:"msg"`
		Message string `json:"message"`
		Error   string `json:"error_description"`
	}
	_ = json.Unmarshal(data, &e)
	msg := e.Msg
	if msg == "" {
		msg = e.Message
	}
	if msg == "" {
		msg = e.Error
	}
	if msg == "" {
		msg = strings.TrimSpace(string(data))
	}
	if msg == "" {
		msg = "auth returned status " + strconv.Itoa(status)
	}
	admin.WriteError(w, status, msg)
}

func (x *api) create(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		AutoConfirm *bool  `json:"auto_confirm"` // default true
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	confirm := b.AutoConfirm == nil || *b.AutoConfirm
	if !emailRe.MatchString(b.Email) {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Enter a valid e-mail address.")
		return
	}
	if len(b.Password) < 6 {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Password needs at least 6 characters.")
		return
	}
	st, data, err := x.gotrue(r.Context(), p, http.MethodPost, "/admin/users",
		map[string]any{"email": b.Email, "password": b.Password, "email_confirm": confirm})
	if err != nil {
		admin.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if st >= 300 {
		relay(w, st, data)
		return
	}
	var u struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(data, &u)
	admin.WriteJSON(w, http.StatusCreated, map[string]any{"id": u.ID, "email": b.Email})
}

func (x *api) invite(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Email string `json:"email"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if !emailRe.MatchString(b.Email) {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Enter a valid e-mail address.")
		return
	}
	env, err := x.a.Manager.ProjectEnv(r.Context(), p.Ref, project.ScopeAuth)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	env = config.WithSMTPDefault(env) // the shared mail server counts as SMTP
	if env["GOTRUE_SMTP_HOST"] == "" {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "SMTP is not configured", "code": "smtp_missing"})
		return
	}
	st, data, err := x.gotrue(r.Context(), p, http.MethodPost, "/invite", map[string]any{"email": b.Email})
	if err != nil {
		admin.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if st >= 300 {
		relay(w, st, data)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"email": b.Email})
}

func (x *api) remove(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		admin.WriteError(w, http.StatusBadRequest, "bad user id")
		return
	}
	st, data, err := x.gotrue(r.Context(), p, http.MethodDelete, "/admin/users/"+url.PathEscape(id), nil)
	if err != nil {
		admin.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if st >= 300 {
		relay(w, st, data)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// signout ends every session of a user. GoTrue deletes refresh tokens with
// the session row, so the user must sign in again once the access token ends.
func (x *api) signout(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		admin.WriteError(w, http.StatusBadRequest, "bad user id")
		return
	}
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tag, err := conn.Exec(r.Context(), `delete from auth.sessions where user_id = $1::uuid`, id)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"sessions_ended": tag.RowsAffected()})
}
