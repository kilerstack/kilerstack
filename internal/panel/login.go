package panel

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
)

func lcCookie(r *http.Request) string {
	if admin.IsSecure(r) {
		return "__Host-gb_lc"
	}
	return "gb_lc"
}

type loginData struct {
	Token  string
	Next   string
	Error  string
	Locked int // seconds left, 0 when not locked
	Theme  string
	Ver    string
}

// safeNext keeps only paths of this site. It refuses control characters (a
// browser drops TAB, CR and LF inside a URL, so "/\t/evil.example" would
// become "//evil.example"), backslashes and anything that parses with a scheme
// or a host. It returns the path and query re-encoded from the parsed URL.
func safeNext(n string) string {
	if n == "" || len(n) > 2048 || !strings.HasPrefix(n, "/") || strings.HasPrefix(n, "//") {
		return "/"
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return "/"
		}
	}
	u, err := url.Parse(n)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	if strings.HasPrefix(u.Path, "/login") || strings.HasPrefix(u.Path, "/static/") {
		return "/"
	}
	out := u.EscapedPath()
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}

func (p *Panel) renderLogin(w http.ResponseWriter, r *http.Request, status int, d loginData) {
	tok := randHex(24)
	http.SetCookie(w, &http.Cookie{Name: lcCookie(r), Value: tok, Path: "/", MaxAge: 3600, HttpOnly: true,
		Secure: admin.IsSecure(r), SameSite: http.SameSiteStrictMode})
	d.Token, d.Ver = tok, p.ver
	if ck, err := r.Cookie("gb_theme"); err == nil && (ck.Value == "light" || ck.Value == "dark") {
		d.Theme = ck.Value
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := p.pages["login"].ExecuteTemplate(w, "login-page", d); err != nil {
		p.log.Error("panel login render", "err", err)
	}
}

func (p *Panel) loginGet(w http.ResponseWriter, r *http.Request) {
	au := admin.SharedAuth()
	next := safeNext(r.URL.Query().Get("next"))
	if au != nil {
		if pr, _, _ := au.Authenticate(r); pr != nil && pr.Kind == "session" {
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
	}
	d := loginData{Next: next}
	if au != nil {
		d.Locked = int(au.LockedFor(admin.ClientIP(r)).Seconds()) + 1
		if au.LockedFor(admin.ClientIP(r)) == 0 {
			d.Locked = 0
		}
	}
	p.renderLogin(w, r, http.StatusOK, d)
}

func (p *Panel) loginPost(w http.ResponseWriter, r *http.Request) {
	au := admin.SharedAuth()
	if au == nil {
		http.Error(w, "admin API is not ready", http.StatusServiceUnavailable)
		return
	}
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || !strings.EqualFold(u.Host, r.Host) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	_ = r.ParseForm()
	next := safeNext(r.PostFormValue("next"))
	ck, err := r.Cookie(lcCookie(r))
	if err != nil || ck.Value == "" || subtle.ConstantTimeCompare([]byte(ck.Value), []byte(r.PostFormValue("_login"))) != 1 {
		p.renderLogin(w, r, http.StatusForbidden, loginData{Next: next, Error: "The form expired. Try again."})
		return
	}
	ip := admin.ClientIP(r)
	ok, retry := au.CheckPassword(ip, r.PostFormValue("password"))
	if !ok {
		if retry > 0 {
			sec := int(retry.Seconds()) + 1
			w.Header().Set("Retry-After", itoa(sec))
			p.renderLogin(w, r, http.StatusTooManyRequests, loginData{Next: next, Locked: sec})
			return
		}
		p.renderLogin(w, r, http.StatusUnauthorized, loginData{Next: next, Error: "Wrong password."})
		return
	}
	au.StartSession(w, r)
	http.SetCookie(w, &http.Cookie{Name: lcCookie(r), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: admin.IsSecure(r)})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (p *Panel) logout(c *Ctx) {
	if au := admin.SharedAuth(); au != nil {
		au.EndSession(c.W, c.R)
	}
	http.Redirect(c.W, c.R, "/login", http.StatusSeeOther)
}

func itoa(n int) string {
	return strconvItoa(n)
}
