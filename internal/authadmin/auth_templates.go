package authadmin

// Custom auth e-mail templates. GoTrue does not take a template text in an
// environment variable; it takes a URL (GOTRUE_MAILER_TEMPLATES_<KIND>) and
// fetches the text from it. kilerstack keeps the text in the meta DB and serves
// it from the gateway at /p/<ref>/_tpl/<slug>. GoTrue reaches that URL through
// KILERSTACK_INTERNAL_URL. Saving a template also sets the subject
// (GOTRUE_MAILER_SUBJECTS_<KIND>) and a version in the URL, because GoTrue
// caches a fetched template by URL.
//
//	GET    templates               list (kind, subject, custom or default)
//	GET    templates/{slug}        text and defaults
//	PUT    templates/{slug}        {subject, body}
//	DELETE templates/{slug}        back to the GoTrue default
//	POST   templates/{slug}/preview {subject, body}  rendered with sample data
//
// The public route GET /p/<ref>/_tpl/<slug> needs no apikey. The text is the
// same text every e-mail carries, so it is not a secret.

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/gateway"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0650_auth_templates.sql
var templatesSQL string

// TemplateDef describes one GoTrue e-mail kind.
type TemplateDef struct {
	Slug      string   `json:"slug"`
	Name      string   `json:"name"`
	Desc      string   `json:"desc"`
	Env       string   `json:"env"` // the KIND part of GOTRUE_MAILER_TEMPLATES_<KIND>
	Subject   string   `json:"default_subject"`
	Body      string   `json:"default_body"`
	Variables []string `json:"variables"`
}

var commonVars = []string{"{{ .ConfirmationURL }}", "{{ .Token }}", "{{ .TokenHash }}", "{{ .SiteURL }}", "{{ .Email }}", "{{ .Data }}", "{{ .RedirectTo }}"}

// TemplateDefs lists the templates in screen order. The default texts are the
// ones GoTrue ships.
var TemplateDefs = []TemplateDef{
	{Slug: "confirm-sign-up", Name: "Confirm sign up", Desc: "Ask users to confirm their address after they sign up.", Env: "CONFIRMATION",
		Subject: "Confirm Your Signup", Variables: commonVars,
		Body: "<h2>Confirm your signup</h2>\n\n<p>Follow this link to confirm your user:</p>\n<p><a href=\"{{ .ConfirmationURL }}\">Confirm your mail</a></p>\n"},
	{Slug: "invite-user", Name: "Invite user", Desc: "Invite a person to create an account.", Env: "INVITE",
		Subject: "You have been invited", Variables: commonVars,
		Body: "<h2>You have been invited</h2>\n\n<p>You have been invited to create a user on {{ .SiteURL }}. Follow this link to accept the invite:</p>\n<p><a href=\"{{ .ConfirmationURL }}\">Accept the invite</a></p>\n"},
	{Slug: "magic-link", Name: "Magic link or OTP", Desc: "Let users sign in with a link or a one-time code.", Env: "MAGIC_LINK",
		Subject: "Your Magic Link", Variables: commonVars,
		Body: "<h2>Magic Link</h2>\n\n<p>Follow this link to login:</p>\n<p><a href=\"{{ .ConfirmationURL }}\">Log In</a></p>\n"},
	{Slug: "change-email", Name: "Change email address", Desc: "Ask users to confirm a new address.", Env: "EMAIL_CHANGE",
		Subject: "Confirm Email Change", Variables: append([]string{"{{ .NewEmail }}"}, commonVars...),
		Body: "<h2>Confirm Change of Email</h2>\n\n<p>Follow this link to confirm the update of your email from {{ .Email }} to {{ .NewEmail }}:</p>\n<p><a href=\"{{ .ConfirmationURL }}\">Change Email</a></p>\n"},
	{Slug: "reset-password", Name: "Reset password", Desc: "Send a link that lets users choose a new password.", Env: "RECOVERY",
		Subject: "Reset Your Password", Variables: commonVars,
		Body: "<h2>Reset Password</h2>\n\n<p>Follow this link to reset the password for your user:</p>\n<p><a href=\"{{ .ConfirmationURL }}\">Reset Password</a></p>\n"},
	{Slug: "reauthentication", Name: "Reauthentication", Desc: "Send a code that confirms a sensitive change.", Env: "REAUTHENTICATION",
		Subject: "Confirm reauthentication", Variables: commonVars,
		Body: "<h2>Confirm reauthentication</h2>\n\n<p>Enter the code: {{ .Token }}</p>\n"},
}

func templateDef(slug string) *TemplateDef {
	for i := range TemplateDefs {
		if TemplateDefs[i].Slug == slug {
			return &TemplateDefs[i]
		}
	}
	return nil
}

func init() {
	dbschema.Register(dbschema.Migration{ID: "0650_auth_templates", Target: dbschema.Meta, SQL: templatesSQL})
	gateway.Register("/_tpl", func(a *app.App) (gateway.Handler, error) {
		return gateway.HandlerFunc(func(w http.ResponseWriter, r *http.Request, p *project.Project) { serveTemplate(a, w, r, p) }), nil
	}, gateway.SkipAPIKey(func(*http.Request) bool { return true }))
	project.OnProjectDelete(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		_, err := m.Meta.Exec(ctx, `delete from auth_email_templates where ref = $1`, p.Ref)
		return err
	})
}

func registerTemplates(r routeFn, b string) {
	r("GET "+b+"/templates", (*api).templateList)
	r("GET "+b+"/templates/{slug}", (*api).templateGet)
	r("PUT "+b+"/templates/{slug}", (*api).templatePut)
	r("DELETE "+b+"/templates/{slug}", (*api).templateReset)
	r("POST "+b+"/templates/{slug}/preview", (*api).templatePreview)
}

type storedTemplate struct {
	Subject   string
	Body      string
	UpdatedAt time.Time
}

func (x *api) stored(ctx context.Context, ref string) (map[string]storedTemplate, error) {
	rows, err := x.a.Manager.Meta.Query(ctx, `select slug, subject, body, updated_at from auth_email_templates where ref = $1`, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]storedTemplate{}
	for rows.Next() {
		var slug string
		var t storedTemplate
		if err := rows.Scan(&slug, &t.Subject, &t.Body, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out[slug] = t
	}
	return out, rows.Err()
}

func (x *api) templateList(w http.ResponseWriter, r *http.Request, p *project.Project) {
	st, err := x.stored(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	type row struct {
		Slug    string `json:"slug"`
		Name    string `json:"name"`
		Desc    string `json:"desc"`
		Subject string `json:"subject"`
		Custom  bool   `json:"custom"`
	}
	out := []row{}
	for _, d := range TemplateDefs {
		x := row{Slug: d.Slug, Name: d.Name, Desc: d.Desc, Subject: d.Subject}
		if t, ok := st[d.Slug]; ok {
			x.Custom = true
			if t.Subject != "" {
				x.Subject = t.Subject
			}
		}
		out = append(out, x)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"templates": out})
}

func (x *api) templateGet(w http.ResponseWriter, r *http.Request, p *project.Project) {
	d := templateDef(r.PathValue("slug"))
	if d == nil {
		admin.WriteError(w, http.StatusNotFound, "unknown template")
		return
	}
	st, err := x.stored(r.Context(), p.Ref)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{"def": d, "subject": d.Subject, "body": d.Body, "custom": false}
	if t, ok := st[d.Slug]; ok {
		out["custom"] = true
		if t.Subject != "" {
			out["subject"] = t.Subject
		}
		out["body"] = t.Body
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

// checkTemplate parses the text the way GoTrue does.
func checkTemplate(body string) error {
	_, err := template.New("t").Parse(body)
	return err
}

func (x *api) templatePut(w http.ResponseWriter, r *http.Request, p *project.Project) {
	d := templateDef(r.PathValue("slug"))
	if d == nil {
		admin.WriteError(w, http.StatusNotFound, "unknown template")
		return
	}
	var b struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	b.Subject = strings.TrimSpace(b.Subject)
	if strings.TrimSpace(b.Body) == "" {
		admin.WriteError(w, http.StatusUnprocessableEntity, "The message body is empty.")
		return
	}
	if len(b.Body) > 200_000 || len(b.Subject) > 300 || strings.ContainsAny(b.Subject, "\r\n") {
		admin.WriteError(w, http.StatusUnprocessableEntity, "The subject must be one line of at most 300 characters, and the body at most 200 KB.")
		return
	}
	if err := checkTemplate(b.Body); err != nil {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Template error: "+err.Error())
		return
	}
	if err := checkTemplate(b.Subject); err != nil {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Subject error: "+err.Error())
		return
	}
	now := time.Now()
	if _, err := x.a.Manager.Meta.Exec(r.Context(), `insert into auth_email_templates(ref, slug, subject, body, updated_at) values($1,$2,$3,$4,$5)
		on conflict (ref, slug) do update set subject = excluded.subject, body = excluded.body, updated_at = excluded.updated_at`,
		p.Ref, d.Slug, b.Subject, b.Body, now); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	kv := map[string]string{"GOTRUE_MAILER_TEMPLATES_" + d.Env: x.templateURL(r.Context(), p.Ref, d.Slug, now), "GOTRUE_MAILER_SUBJECTS_" + d.Env: b.Subject}
	if err := x.a.Manager.SetEnvs(r.Context(), p.Ref, project.ScopeAuth, kv); err != nil {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"saved": true, "restart_error": err.Error()})
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"saved": true})
}

func (x *api) templateURL(ctx context.Context, ref, slug string, v time.Time) string {
	base := x.a.Cfg.InternalBaseURL(x.a.Cluster.GatewayIP(ctx))
	return base + "/p/" + ref + "/_tpl/" + slug + "?v=" + strconv.FormatInt(v.Unix(), 10)
}

func (x *api) templateReset(w http.ResponseWriter, r *http.Request, p *project.Project) {
	d := templateDef(r.PathValue("slug"))
	if d == nil {
		admin.WriteError(w, http.StatusNotFound, "unknown template")
		return
	}
	if _, err := x.a.Manager.Meta.Exec(r.Context(), `delete from auth_email_templates where ref = $1 and slug = $2`, p.Ref, d.Slug); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	kv := map[string]string{"GOTRUE_MAILER_TEMPLATES_" + d.Env: "", "GOTRUE_MAILER_SUBJECTS_" + d.Env: ""}
	if err := x.a.Manager.SetEnvs(r.Context(), p.Ref, project.ScopeAuth, kv); err != nil {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"reset": true, "restart_error": err.Error()})
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"reset": true})
}

// sample is the data the preview renders with.
func sampleData(siteURL string) map[string]any {
	if siteURL == "" {
		siteURL = "https://app.example.com"
	}
	return map[string]any{
		"ConfirmationURL": siteURL + "/auth/v1/verify?token=sample-token&type=signup",
		"Token":           "123456", "TokenHash": "sample-token-hash", "SiteURL": siteURL,
		"Email": "person@example.com", "NewEmail": "new-person@example.com",
		"Data": map[string]any{"name": "Sample"}, "RedirectTo": siteURL + "/welcome",
	}
}

func (x *api) templatePreview(w http.ResponseWriter, r *http.Request, p *project.Project) {
	d := templateDef(r.PathValue("slug"))
	if d == nil {
		admin.WriteError(w, http.StatusNotFound, "unknown template")
		return
	}
	var b struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	env, _ := x.a.Manager.ProjectEnv(r.Context(), p.Ref, project.ScopeAuth)
	data := sampleData(env["GOTRUE_SITE_URL"])
	if data["SiteURL"] == "https://app.example.com" {
		data["SiteURL"] = x.a.Manager.ProjectURL(p.Ref)
	}
	render := func(src string) (string, error) {
		t, err := template.New("p").Option("missingkey=zero").Parse(src)
		if err != nil {
			return "", err
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, data); err != nil {
			return "", err
		}
		return buf.String(), nil
	}
	out := map[string]any{}
	body, err := render(b.Body)
	if err != nil {
		out["error"] = "Template error: " + err.Error()
	}
	out["html"] = body
	subj, err := render(b.Subject)
	if err != nil {
		out["error"] = "Subject error: " + err.Error()
	}
	out["subject"] = subj
	admin.WriteJSON(w, http.StatusOK, out)
}

// serveTemplate answers GET /_tpl/<slug> for GoTrue.
func serveTemplate(a *app.App, w http.ResponseWriter, r *http.Request, p *project.Project) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	slug := strings.TrimPrefix(r.URL.Path, "/_tpl/")
	if templateDef(slug) == nil {
		http.NotFound(w, r)
		return
	}
	var body string
	err := a.Manager.Meta.QueryRow(r.Context(), `select body from auth_email_templates where ref = $1 and slug = $2`, p.Ref, slug).Scan(&body)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			http.NotFound(w, r)
			return
		}
		a.Log.Error("auth template", "ref", p.Ref, "err", errors.Unwrap(err))
		http.Error(w, "error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(body))
}
