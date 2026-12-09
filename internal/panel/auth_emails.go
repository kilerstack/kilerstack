package panel

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
)

// Emails: template list, template editor (source and preview) and SMTP settings.

type tplRow struct {
	Slug, Name, Desc, Subject string
	Custom                    bool
}

type tplDef struct {
	Slug      string   `json:"slug"`
	Name      string   `json:"name"`
	Desc      string   `json:"desc"`
	Subject   string   `json:"default_subject"`
	Body      string   `json:"default_body"`
	Variables []string `json:"variables"`
}

type emailsView struct {
	Ref     string
	Tab     string // templates or smtp
	HasSMTP bool
	Shared  bool // no SMTP of its own, but the server provides a shared one
	Rows    []tplRow
	Notify  *cardView
	// editor
	Def     *tplDef
	Subject string
	Body    string
	Custom  bool
	Err     string
	Note    string
	NoteOK  bool
	// smtp
	SMTP *smtpForm
}

type smtpForm struct {
	Enabled          bool
	Host, Port, User string
	Email, Name      string
	HasPass          bool
	Errors           map[string]string
	Note             string
	NoteOK           bool
	Logs             string
}

func (p *Panel) emailsView(c *Ctx, tab string) (*View, *emailsView) {
	title := "Emails"
	v := c.newView(title, "auth")
	v.Crumb, v.Section = "Auth", "auth/users"
	return v, &emailsView{Ref: c.Proj.Ref, Tab: tab}
}

func (p *Panel) authTemplatesPage(c *Ctx) {
	if c.Q("tab") == "smtp" {
		p.authSMTPPage(c)
		return
	}
	v, d := p.emailsView(c, "templates")
	env, bn := c.authEnv()
	v.Banner = bn
	if env == nil {
		env = envMap{}
	}
	d.HasSMTP = env.has("GOTRUE_SMTP_HOST")
	if !d.HasSMTP && config.SMTPDefaults() != nil {
		d.HasSMTP, d.Shared = true, true
	}
	d.Notify = cNotify.view(c.Proj.Ref, env)
	var out struct {
		Templates []struct {
			Slug    string `json:"slug"`
			Name    string `json:"name"`
			Desc    string `json:"desc"`
			Subject string `json:"subject"`
			Custom  bool   `json:"custom"`
		} `json:"templates"`
	}
	if b := c.get(c.api("auth/templates"), &out); b != nil {
		b.Title = "Could not load the templates."
		v.Banner = b
	}
	for _, t := range out.Templates {
		d.Rows = append(d.Rows, tplRow{t.Slug, t.Name, t.Desc, t.Subject, t.Custom})
	}
	v.Data = d
	c.Render("auth_emails", v)
}

func (p *Panel) authTemplateEdit(c *Ctx) {
	v, d := p.emailsView(c, "editor")
	var out struct {
		Def     tplDef `json:"def"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
		Custom  bool   `json:"custom"`
	}
	res := c.call(http.MethodGet, c.api("auth/templates/"+pathEsc(c.R.PathValue("slug"))), nil)
	if !res.OK() {
		v.Banner = &Banner{Kind: "error", Title: "Could not load this template.", Detail: res.Message(), Links: []Link{{Label: "Back to templates", Href: "/projects/" + pathEsc(c.Proj.Ref) + "/auth/templates"}}}
		c.RenderStatus(http.StatusNotFound, "auth_emails", v)
		return
	}
	_ = res.JSON(&out)
	d.Def, d.Subject, d.Body, d.Custom = &out.Def, out.Subject, out.Body, out.Custom
	v.Data = d
	c.Render("auth_emails", v)
}

func (p *Panel) authTemplateSave(c *Ctx) {
	slug := c.R.PathValue("slug")
	res := c.call(http.MethodPut, c.api("auth/templates/"+pathEsc(slug)), map[string]any{"subject": c.F("subject"), "body": c.Raw("body")})
	if !res.OK() {
		c.Frag("auth_emails", "tpl-status", map[string]any{"Msg": "Not saved: " + res.Message()})
		return
	}
	var out struct {
		RestartError string `json:"restart_error"`
	}
	_ = res.JSON(&out)
	if out.RestartError != "" {
		c.Frag("auth_emails", "tpl-status", map[string]any{"Msg": "Saved, but auth did not restart: " + out.RestartError, "Logs": "/projects/" + pathEsc(c.Proj.Ref) + "/logs?service=auth"})
		return
	}
	c.Toast("Template saved. Auth restarted.", false)
	c.Frag("auth_emails", "tpl-status", map[string]any{"OK": true, "Msg": "Saved. Auth restarted."})
}

func (p *Panel) authTemplateResetDialog(c *Ctx) {
	slug := c.R.PathValue("slug")
	c.Frag("auth_emails", "confirm-dialog", map[string]any{
		"ID": "tr", "Title": "Reset this template?", "Body": "Your text is deleted and auth goes back to its built-in message. Auth restarts.",
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/auth/templates/" + pathEsc(slug) + "/reset", "Button": "Reset template", "Danger": true,
	})
}

func (p *Panel) authTemplateReset(c *Ctx) {
	slug := c.R.PathValue("slug")
	res := c.call(http.MethodDelete, c.api("auth/templates/"+pathEsc(slug)), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#tr-form", "outerHTML", "auth_emails", "confirm-form", map[string]any{
			"ID": "tr", "Body": "The template was not reset.", "Action": c.R.URL.Path, "Button": "Reset template", "Danger": true, "Err": res.Message()})
		return
	}
	c.Flash("Template reset to the default.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/templates/" + pathEsc(slug))
}

// ---- preview ----
//
// The preview is a page of its own inside an iframe: it has to show inline
// styles and remote images, which the CSP of the panel forbids. The page gets
// its own CSP with sandbox, so nothing in a template can run or reach the panel.

type draftStore struct {
	mu sync.Mutex
	m  map[string]draft
}

type draft struct {
	ref, slug, subject, body string
	at                       time.Time
}

var drafts = &draftStore{m: map[string]draft{}}

func (s *draftStore) put(d draft) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.at = time.Now()
	for k, x := range s.m {
		if time.Since(x.at) > 15*time.Minute {
			delete(s.m, k)
		}
	}
	for len(s.m) >= 40 {
		oldest, ot := "", time.Now()
		for k, x := range s.m {
			if x.at.Before(ot) {
				oldest, ot = k, x.at
			}
		}
		delete(s.m, oldest)
	}
	id := randHex(8)
	s.m[id] = d
	return id
}

func (s *draftStore) get(id, ref, slug string) (draft, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.m[id]
	if !ok || d.ref != ref || d.slug != slug || time.Since(d.at) > 15*time.Minute {
		return draft{}, false
	}
	return d, true
}

// authTemplateDraft keeps the text of the editor and answers the iframe that shows it.
func (p *Panel) authTemplateDraft(c *Ctx) {
	slug := c.R.PathValue("slug")
	id := drafts.put(draft{ref: c.Proj.Ref, slug: slug, subject: c.F("subject"), body: c.Raw("body")})
	c.Frag("auth_emails", "tpl-frame", map[string]any{"Ref": c.Proj.Ref, "Slug": slug, "Draft": id})
}

const previewCSP = "default-src 'none'; img-src https: http: data:; style-src 'unsafe-inline'; font-src https: data:; sandbox; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

func (p *Panel) authTemplatePreview(c *Ctx) {
	slug := c.R.PathValue("slug")
	subject, body := "", ""
	if d, ok := drafts.get(c.Q("draft"), c.Proj.Ref, slug); ok {
		subject, body = d.subject, d.body
	} else {
		var out struct {
			Subject string `json:"subject"`
			Body    string `json:"body"`
		}
		res := c.call(http.MethodGet, c.api("auth/templates/"+pathEsc(slug)), nil)
		if !res.OK() {
			http.NotFound(c.W, c.R)
			return
		}
		_ = res.JSON(&out)
		subject, body = out.Subject, out.Body
	}
	var out struct {
		HTML    string `json:"html"`
		Subject string `json:"subject"`
		Error   string `json:"error"`
	}
	res := c.call(http.MethodPost, c.api("auth/templates/"+pathEsc(slug)+"/preview"), map[string]any{"subject": subject, "body": body})
	if res.OK() {
		_ = res.JSON(&out)
	} else {
		out.Error = res.Message()
	}
	h := c.W.Header()
	h.Set("Content-Security-Policy", previewCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Type", "text/html; charset=utf-8")
	c.W.WriteHeader(http.StatusOK)
	var b strings.Builder
	b.WriteString("<!doctype html><meta charset=utf-8><meta name=viewport content=\"width=device-width, initial-scale=1\"><body style=\"margin:0;padding:16px;font-family:system-ui,sans-serif;font-size:14px;color:#111;background:#fff\">")
	if out.Error != "" {
		b.WriteString("<p style=\"color:#b42318;font-weight:600\">" + htmlEsc(out.Error) + "</p>")
	}
	if out.Subject != "" {
		b.WriteString("<p style=\"margin:0 0 12px;padding-bottom:8px;border-bottom:1px solid #ddd;color:#555\">Subject: <b>" + htmlEsc(out.Subject) + "</b></p>")
	}
	b.WriteString(out.HTML)
	_, _ = c.W.Write([]byte(b.String()))
}

func htmlEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;").Replace(s)
}

// ---- SMTP ----

func (p *Panel) authSMTPPage(c *Ctx) {
	v, d := p.emailsView(c, "smtp")
	env, bn := c.authEnv()
	v.Banner = bn
	d.SMTP = &smtpForm{Port: "587", Errors: map[string]string{}}
	if env != nil {
		d.HasSMTP = env.has("GOTRUE_SMTP_HOST")
		if !d.HasSMTP && config.SMTPDefaults() != nil {
			d.Shared = true // mails go through the server's shared mail server
		}
		d.SMTP = &smtpForm{Enabled: d.HasSMTP, Host: env.val("GOTRUE_SMTP_HOST"), Port: env.val("GOTRUE_SMTP_PORT"), User: env.val("GOTRUE_SMTP_USER"),
			Email: env.val("GOTRUE_SMTP_ADMIN_EMAIL"), Name: env.val("GOTRUE_SMTP_SENDER_NAME"), HasPass: env.has("GOTRUE_SMTP_PASS"), Errors: map[string]string{}}
		if d.SMTP.Port == "" {
			d.SMTP.Port = "587"
		}
	}
	v.Data = d
	c.Render("auth_emails", v)
}

var smtpKeys = []string{"GOTRUE_SMTP_HOST", "GOTRUE_SMTP_PORT", "GOTRUE_SMTP_USER", "GOTRUE_SMTP_PASS", "GOTRUE_SMTP_ADMIN_EMAIL", "GOTRUE_SMTP_SENDER_NAME"}

func (p *Panel) smtpResult(c *Ctx, f *smtpForm, stored bool, msg string) {
	switch {
	case stored && msg == "":
		f.Note, f.NoteOK = "Saved. Auth restarted.", true
		c.Toast("Saved. Auth restarted.", false)
	case stored:
		f.Note, f.Logs = "Saved, but auth did not restart: "+msg, "/projects/"+pathEsc(c.Proj.Ref)+"/logs?service=auth"
	default:
		f.Note = "Not saved: " + msg
	}
	c.Frag("auth_emails", "smtp-card", map[string]any{"F": f, "Ref": c.Proj.Ref})
}

func (p *Panel) authSMTPSave(c *Ctx) {
	f := &smtpForm{Host: c.F("host"), Port: c.F("port"), User: c.F("user"), Email: c.F("sender_email"), Name: c.F("sender_name"), HasPass: c.F("has_pass") == "1", Errors: map[string]string{}}
	pass := c.Raw("password")
	_ = c.R.ParseForm()
	if vals, has := c.R.PostForm["enabled"]; has {
		f.Enabled = len(vals) > 0 && vals[len(vals)-1] == "1"
	} else {
		f.Enabled = f.Host != "" || f.User != "" || f.Email != "" || pass != ""
	}
	if !f.Enabled {
		// Custom SMTP off: remove the settings.
		env, _ := c.authEnv()
		var del []string
		for _, k := range smtpKeys {
			if env == nil || env.has(k) {
				del = append(del, k)
			}
		}
		stored, msg := true, ""
		if len(del) > 0 {
			stored, msg = c.putAuthEnv(nil, del)
		}
		if stored {
			f.HasPass, f.Host, f.User, f.Email, f.Name = false, "", "", "", ""
			f.Port = "587"
		}
		p.smtpResult(c, f, stored, msg)
		return
	}
	if f.Host == "" {
		f.Errors["host"] = "Enter the SMTP host."
	}
	if n, err := strconv.Atoi(f.Port); err != nil || n < 1 || n > 65535 {
		f.Errors["port"] = "Use a port from 1 to 65535."
	}
	if !emailRe.MatchString(f.Email) {
		f.Errors["sender_email"] = "Enter the sender e-mail address."
	}
	if f.User != "" && pass == "" && !f.HasPass {
		f.Errors["password"] = "Enter the password for this user."
	}
	if len(f.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "auth_emails", "smtp-card", map[string]any{"F": f, "Ref": c.Proj.Ref})
		return
	}
	set := map[string]string{"GOTRUE_SMTP_HOST": f.Host, "GOTRUE_SMTP_PORT": f.Port, "GOTRUE_SMTP_ADMIN_EMAIL": f.Email}
	var del []string
	if f.Name != "" {
		set["GOTRUE_SMTP_SENDER_NAME"] = f.Name
	} else {
		del = append(del, "GOTRUE_SMTP_SENDER_NAME")
	}
	if f.User != "" {
		set["GOTRUE_SMTP_USER"] = f.User
		if pass != "" {
			set["GOTRUE_SMTP_PASS"] = pass
		}
	} else {
		del = append(del, "GOTRUE_SMTP_USER", "GOTRUE_SMTP_PASS")
	}
	if env, _ := c.authEnv(); env != nil {
		var keep []string
		for _, k := range del {
			if env.has(k) {
				keep = append(keep, k)
			}
		}
		del = keep
	}
	stored, msg := c.putAuthEnv(set, del)
	if stored {
		f.HasPass = f.HasPass || pass != ""
		if f.User == "" {
			f.HasPass = false
		}
	}
	p.smtpResult(c, f, stored, msg)
}

func (p *Panel) authSMTPTest(c *Ctx) {
	to := c.F("to")
	if !emailRe.MatchString(to) {
		c.Frag("auth_emails", "smtp-test-result", map[string]any{"Err": "Enter a valid e-mail address."})
		return
	}
	res := c.call(http.MethodPost, c.api("auth/smtp/test"), map[string]any{"to": to})
	var out struct {
		OK       bool   `json:"ok"`
		MS       int64  `json:"ms"`
		Response string `json:"response"`
		Error    string `json:"error"`
		Step     string `json:"step"`
	}
	if !res.OK() {
		c.Frag("auth_emails", "smtp-test-result", map[string]any{"Err": res.Message()})
		return
	}
	_ = res.JSON(&out)
	c.Frag("auth_emails", "smtp-test-result", map[string]any{"R": out, "Sec": strconv.FormatFloat(float64(out.MS)/1000, 'f', 1, 64)})
}
