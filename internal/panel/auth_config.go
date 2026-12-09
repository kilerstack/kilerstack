package panel

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type envItem struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type envMap map[string]envItem

func (e envMap) val(k string) string { return e[k].Value }
func (e envMap) has(k string) bool   { _, ok := e[k]; return ok }

func (c *Ctx) authEnv() (envMap, *Banner) {
	var out struct {
		Env []envItem `json:"env"`
	}
	if bn := c.get(c.api("env/auth"), &out); bn != nil {
		bn.Title = "Could not read the auth settings."
		return nil, bn
	}
	m := envMap{}
	for _, it := range out.Env {
		m[it.Key] = it
	}
	return m, nil
}

// putAuthEnv writes settings in one step. GoTrue restarts once. The first
// result is true when the values were stored; msg holds the error text.
func (c *Ctx) putAuthEnv(set map[string]string, del []string) (stored bool, msg string) {
	res := c.call(http.MethodPut, c.api("env/auth"), map[string]any{"set": set, "delete": del})
	if res.OK() {
		return true, ""
	}
	msg = res.Message()
	for _, pre := range []string{"invalid key", "unknown scope", "empty value", "GOTRUE_", "project not found", "invalid JSON"} {
		if strings.HasPrefix(msg, pre) || strings.Contains(msg, "is managed by kilerstack") || strings.Contains(msg, "previous settings were restored") {
			return false, msg
		}
	}
	return true, msg
}

func splitCSV(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// normalizeList turns a comma or line separated list into "a,b,c" (no duplicates).
func normalizeList(raw string) string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' || r == ' ' }) {
		if f = strings.TrimSpace(f); f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return strings.Join(out, ",")
}

// authPageData is the data of the "auth_config" page (every settings screen).
type authPageData struct {
	Kind      string // sessions, rate-limits, mfa, url-configuration, protection, audit-logs, hooks
	Title     string
	Desc      string
	Cards     []*cardView
	Redirects []string
	Entries   []auditEntry
	Total     int
	Pager     map[string]any
	Hooks     []*hookView
	Hook      *hookView // the hook in the sheet
	Functions []hookFn
	Env       string
}

type auditEntry struct {
	CreatedAt string `json:"created_at"`
	Action    string `json:"action"`
	Actor     string `json:"actor"`
	LogType   string `json:"log_type"`
	IP        string `json:"ip"`
}

func (p *Panel) authSettingsView(c *Ctx, kind, title, desc string) (*View, *authPageData) {
	v := c.newView(title, "auth")
	v.Crumb, v.Section = "Auth", "auth/users"
	return v, &authPageData{Kind: kind, Title: title, Desc: desc}
}

// settingsPage builds a page of cards.
func (p *Panel) authCardsPage(kind, title, desc string, cards ...*cardDef) func(*Ctx) {
	return func(c *Ctx) {
		v, d := p.authSettingsView(c, kind, title, desc)
		env, bn := c.authEnv()
		v.Banner = bn
		if env == nil {
			env = envMap{}
		}
		for _, cd := range cards {
			d.Cards = append(d.Cards, cd.view(c.Proj.Ref, env))
		}
		switch kind {
		case "url-configuration":
			p.urlConfigFill(c, d, env)
		case "audit-logs":
			p.auditFill(c, d, v)
		}
		v.Data = d
		c.Render("auth_config", v)
	}
}

// ---- URL configuration ----

func (p *Panel) urlConfigFill(c *Ctx, d *authPageData, env envMap) {
	for _, row := range d.Cards[0].Rows {
		if row.F.Name == "site_url" && row.Val == "" {
			d.Cards[0].Rows[0].Val = p.a.Manager.ProjectURL(c.Proj.Ref)
		}
	}
	d.Redirects = splitCSV(env.val("GOTRUE_URI_ALLOW_LIST"))
}

var redirectRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://\S+$`)

func (p *Panel) authRedirectDialog(c *Ctx) {
	c.Frag("auth_config", "redirect-dialog", map[string]any{"Ref": c.Proj.Ref})
}

func (p *Panel) authRedirectAdd(c *Ctx) {
	u := c.F("url")
	env, bn := c.authEnv()
	errMsg := ""
	switch {
	case bn != nil:
		errMsg = bn.Detail
	case !redirectRe.MatchString(u):
		errMsg = "Enter a URL with a scheme, such as https://app.example.com/** or myapp://callback."
	case len(u) > 500:
		errMsg = "The URL is too long."
	default:
		list := splitCSV(env.val("GOTRUE_URI_ALLOW_LIST"))
		for _, x := range list {
			if x == u {
				errMsg = "This URL is already in the list."
			}
		}
		if errMsg == "" {
			stored, msg := c.putAuthEnv(map[string]string{"GOTRUE_URI_ALLOW_LIST": strings.Join(append(list, u), ",")}, nil)
			if !stored {
				errMsg = msg
			}
		}
	}
	if errMsg != "" {
		c.FragStatus(http.StatusUnprocessableEntity, "#redirect-form", "outerHTML", "auth_config", "redirect-form", map[string]any{"Ref": c.Proj.Ref, "URL": u, "Err": errMsg})
		return
	}
	c.Flash("Redirect URL added.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/url-configuration")
}

func (p *Panel) authRedirectDelete(c *Ctx) {
	_ = c.R.ParseForm()
	drop := map[string]bool{}
	for _, u := range c.R.PostForm["url"] {
		drop[u] = true
	}
	env, bn := c.authEnv()
	if bn != nil || len(drop) == 0 {
		c.Toast("Nothing was removed.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	var keep []string
	for _, x := range splitCSV(env.val("GOTRUE_URI_ALLOW_LIST")) {
		if !drop[x] {
			keep = append(keep, x)
		}
	}
	set, del := map[string]string{}, []string(nil)
	if len(keep) > 0 {
		set["GOTRUE_URI_ALLOW_LIST"] = strings.Join(keep, ",")
	} else {
		del = append(del, "GOTRUE_URI_ALLOW_LIST")
	}
	stored, msg := c.putAuthEnv(set, del)
	if !stored {
		c.Toast("Not saved: "+msg, true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Flash(strconv.Itoa(len(drop)) + " redirect URL(s) removed.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/url-configuration")
}

// ---- audit logs ----

func (p *Panel) auditFill(c *Ctx, d *authPageData, v *View) {
	page, _ := strconv.Atoi(c.Q("page"))
	if page < 1 {
		page = 1
	}
	var out struct {
		Entries []auditEntry `json:"entries"`
		Total   int          `json:"total"`
		PerPage int          `json:"per_page"`
	}
	if bn := c.get(c.api("auth/audit-logs?page="+strconv.Itoa(page)), &out); bn != nil {
		bn.Title = "Could not load the audit log."
		v.Banner = bn
	}
	d.Entries, d.Total = out.Entries, out.Total
	per := out.PerPage
	if per == 0 {
		per = 50
	}
	base := "/projects/" + pathEsc(c.Proj.Ref) + "/auth/audit-logs"
	d.Pager = map[string]any{"Page": page, "Size": per, "Count": len(d.Entries), "HasMore": page*per < d.Total, "Total": d.Total,
		"Prev": base + qs("page", page-1), "Next": base + qs("page", page+1), "Target": "#main", "Swap": "innerHTML", "Push": true}
}

// ---- hooks ----

type hookDef struct{ Key, Env, Title, Desc string }

var hookDefs = []hookDef{
	{"custom-access-token", "CUSTOM_ACCESS_TOKEN", "Customize Access Token (JWT) claims", "Add or change claims in the access token before it is issued."},
	{"before-user-created", "BEFORE_USER_CREATED", "Before User Created", "Accept, change or reject a sign-up before the user row exists."},
	{"send-email", "SEND_EMAIL", "Send Email", "Send auth e-mails through your own service instead of SMTP."},
	{"send-sms", "SEND_SMS", "Send SMS", "Send auth SMS messages through your own service."},
	{"mfa-verification", "MFA_VERIFICATION_ATTEMPT", "MFA Verification Attempt", "Run your own check when a user submits an MFA code."},
	{"password-verification", "PASSWORD_VERIFICATION_ATTEMPT", "Password Verification Attempt", "Run your own check when a user submits a password."},
}

type hookFn struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

type hookView struct {
	Def       hookDef
	Enabled   bool
	Kind      string // pg or https
	Schema    string
	Fn        string
	URL       string
	HasSecret bool
	Errors    map[string]string
	Secret    string // a freshly generated secret, shown once
}

func hookFromEnv(d hookDef, env envMap) *hookView {
	h := &hookView{Def: d, Kind: "pg", Schema: "public", Errors: map[string]string{}}
	pre := "GOTRUE_HOOK_" + d.Env + "_"
	h.Enabled = env.val(pre+"ENABLED") == "true"
	h.HasSecret = env.has(pre + "SECRETS")
	uri := env.val(pre + "URI")
	switch {
	case strings.HasPrefix(uri, "pg-functions://"):
		parts := strings.Split(strings.TrimPrefix(uri, "pg-functions://"), "/")
		if len(parts) == 3 {
			h.Schema, h.Fn = parts[1], parts[2]
		}
	case uri != "":
		h.Kind, h.URL = "https", uri
	}
	return h
}

func (p *Panel) authHooksPage(c *Ctx) {
	v, d := p.authSettingsView(c, "hooks", "Auth Hooks", "Use Postgres functions or HTTPS endpoints to customize your authentication flow.")
	env, bn := c.authEnv()
	v.Banner = bn
	if env == nil {
		env = envMap{}
	}
	for _, hd := range hookDefs {
		d.Hooks = append(d.Hooks, hookFromEnv(hd, env))
	}
	if key := c.Q("edit"); key != "" {
		for _, h := range d.Hooks {
			if h.Def.Key == key {
				d.Hook = h
			}
		}
		var fns struct {
			Functions []hookFn `json:"functions"`
		}
		if c.get(c.api("auth/hook-functions"), &fns) == nil {
			d.Functions = fns.Functions
		}
	}
	v.Data = d
	c.Render("auth_config", v)
}

var hookSecretRe = regexp.MustCompile(`^v1,whsec_[A-Za-z0-9+/=]{16,}(\|v1,whsec_[A-Za-z0-9+/=]{16,})*$`)

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func (p *Panel) authHookSave(c *Ctx) {
	var def *hookDef
	for i := range hookDefs {
		if hookDefs[i].Key == c.R.PathValue("key") {
			def = &hookDefs[i]
		}
	}
	if def == nil {
		http.NotFound(c.W, c.R)
		return
	}
	env, bn := c.authEnv()
	if bn != nil {
		c.Toast("Could not read the auth settings.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	h := &hookView{Def: *def, Errors: map[string]string{}, Kind: c.F("kind"), Schema: c.F("schema"), Fn: c.F("function"), URL: c.F("url"), Enabled: c.F("enabled") == "1"}
	pre := "GOTRUE_HOOK_" + def.Env + "_"
	h.HasSecret = env.has(pre + "SECRETS")
	secret := c.Raw("secret")
	set, del := map[string]string{}, []string(nil)
	switch h.Kind {
	case "https":
		u, err := url.Parse(h.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			h.Errors["url"] = "Enter the full URL of your endpoint, such as https://example.com/hooks/auth."
		}
		if secret == "" && !h.HasSecret && h.Enabled {
			h.Errors["secret"] = "Enter a secret. kilerstack signs each call with it (use Generate)."
		}
		// Auth refuses to start with a secret in another format, so check it here.
		if secret != "" && !hookSecretRe.MatchString(secret) {
			h.Errors["secret"] = "Use the format v1,whsec_<base64>. The Generate button makes one."
		}
		set[pre+"URI"] = h.URL
		if secret != "" {
			set[pre+"SECRETS"] = secret
		}
	default:
		h.Kind = "pg"
		if !identRe.MatchString(h.Schema) {
			h.Errors["schema"] = "Enter a schema name."
		}
		if !identRe.MatchString(h.Fn) {
			h.Errors["function"] = "Enter the function name."
		}
		set[pre+"URI"] = "pg-functions://postgres/" + h.Schema + "/" + h.Fn
		del = append(del, pre+"SECRETS")
	}
	if len(h.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#hook-form", "outerHTML", "auth_config", "hook-form", map[string]any{"H": h, "Ref": c.Proj.Ref, "Functions": []hookFn{}})
		return
	}
	set[pre+"ENABLED"] = strconv.FormatBool(h.Enabled)
	stored, msg := c.putAuthEnv(set, del)
	if !stored || msg != "" {
		h.Errors["form"] = "Not saved: " + msg
		c.FragStatus(http.StatusUnprocessableEntity, "#hook-form", "outerHTML", "auth_config", "hook-form", map[string]any{"H": h, "Ref": c.Proj.Ref, "Functions": []hookFn{}})
		return
	}
	c.Flash(def.Title + " hook saved. Auth restarted.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/hooks")
}

// authHookSecret makes a signing secret for an HTTPS hook. The value is shown
// once, in the field, and stored only when the form is saved.
func (p *Panel) authHookSecret(c *Ctx) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	c.Frag("auth_config", "hook-secret", "v1,whsec_"+base64.StdEncoding.EncodeToString(b))
}
