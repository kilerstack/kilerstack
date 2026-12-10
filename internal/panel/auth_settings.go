package panel

// Settings engine of the Authentication module. A card is a group of fields
// that maps to GoTrue environment variables (project_env, scope auth) and has
// its own Save. Pages list cards; POST /projects/{ref}/auth/config/{card}
// saves one. All names below were checked against the GoTrue version that
// kilerstack runs (see docs/dev.md, "Auth settings").

import (
	"github.com/kilerstack/kilerstack/internal/config"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type optDef struct{ V, L string }

type fieldDef struct {
	Name, Label, Desc string
	Kind              string   // bool, int, text, url, secret, select, hours, seconds
	Envs              []string // all written; the first is read
	On, Off           string   // bool encodings (default "true" / "false")
	Default           string   // bool: "on" or "off"; others: shown as placeholder
	Unit              string
	Min, Max          int
	Opts              []optDef
	Placeholder       string
	PerHour           int  // int rate limits: requests per hour = value * PerHour
	NeedsSMTP         bool // turning it on needs SMTP
	Mono              bool
}

type cardDef struct {
	ID, Title, Desc string
	Fields          []fieldDef
	Validate        func(env envMap, v map[string]string, bools map[string]bool) map[string]string
}

var cardDefs = map[string]*cardDef{}

func regCard(c *cardDef) *cardDef {
	for i := range c.Fields {
		f := &c.Fields[i]
		if f.On == "" {
			f.On = "true"
		}
		if f.Off == "" {
			f.Off = "false"
		}
	}
	cardDefs[c.ID] = c
	return c
}

type rowView struct {
	F       *fieldDef
	Val     string // text value
	On      bool
	Set     bool   // secret stored
	Err     string // field message
	Hourly  string // "1800 requests per hour"
	Default string
}

type cardView struct {
	Def    *cardDef
	Ref    string
	Rows   []rowView
	Note   string // after a save
	NoteOK bool
	Logs   string
	NoSMTP bool
	Sheet  bool // rendered in a sheet (no footer of its own)
}

// ---- cards ----

var (
	cSignups = regCard(&cardDef{ID: "signups", Title: "User signups", Fields: []fieldDef{
		{Name: "signup", Label: "Allow new users to sign up", Desc: "If this is disabled, new users will not be able to sign up to your application.",
			Kind: "bool", Envs: []string{"GOTRUE_DISABLE_SIGNUP"}, On: "false", Off: "true", Default: "on"},
		{Name: "linking", Label: "Allow manual linking", Desc: "Enable the manual linking APIs: signed-in users can link another sign-in method to their account.",
			Kind: "bool", Envs: []string{"GOTRUE_SECURITY_MANUAL_LINKING_ENABLED"}, Default: "off"},
		{Name: "anon", Label: "Allow anonymous sign-ins", Desc: "Enable anonymous sign-ins for your project. Anonymous users get a user row and a signed-in session without any credentials.",
			Kind: "bool", Envs: []string{"GOTRUE_EXTERNAL_ANONYMOUS_USERS_ENABLED"}, Default: "off"},
		{Name: "confirm", Label: "Confirm email", Desc: "Users must confirm their e-mail address before they sign in for the first time. This needs SMTP.",
			Kind: "bool", Envs: []string{"GOTRUE_MAILER_AUTOCONFIRM"}, On: "false", Off: "true", Default: "off", NeedsSMTP: true},
	}, Validate: func(env envMap, v map[string]string, b map[string]bool) map[string]string {
		if b["confirm"] && !hasSMTP(env) {
			return map[string]string{"confirm": "Set up SMTP first. Without a mail server nobody could receive the confirmation link."}
		}
		return nil
	}})

	cSessUser = regCard(&cardDef{ID: "sessions-user", Title: "User sessions", Desc: "Control how long a person stays signed in and on how many devices.", Fields: []fieldDef{
		{Name: "single", Label: "Enforce single session per user", Desc: "Users can sign in on one device at a time. A new sign-in ends the older session.",
			Kind: "bool", Envs: []string{"GOTRUE_SESSIONS_SINGLE_PER_USER"}, Default: "off"},
		{Name: "timebox", Label: "Time-box user sessions", Desc: "Force a new sign-in after this many hours, whatever the activity. Empty or 0 means never.",
			Kind: "hours", Envs: []string{"GOTRUE_SESSIONS_TIMEBOX"}, Unit: "hours", Min: 0, Max: 8760, Placeholder: "0"},
		{Name: "inactivity", Label: "Inactivity timeout", Desc: "End a session that has not refreshed its token for this many hours. Empty or 0 means never.",
			Kind: "hours", Envs: []string{"GOTRUE_SESSIONS_INACTIVITY_TIMEOUT"}, Unit: "hours", Min: 0, Max: 8760, Placeholder: "0"},
	}})
	cSessAccess = regCard(&cardDef{ID: "sessions-access", Title: "Access tokens", Desc: "How long an access token (JWT) stays valid.", Fields: []fieldDef{
		{Name: "jwt_exp", Label: "Access token expiry time", Desc: "Seconds an access token is valid. Short values mean more refresh calls. Between 300 and 604800.",
			Kind: "int", Envs: []string{"GOTRUE_JWT_EXP"}, Unit: "seconds", Min: 300, Max: 604800, Placeholder: "3600"},
	}})
	cSessRefresh = regCard(&cardDef{ID: "sessions-refresh", Title: "Refresh tokens", Desc: "Rotation and reuse of refresh tokens.", Fields: []fieldDef{
		{Name: "rotation", Label: "Detect and revoke potentially compromised refresh tokens", Desc: "A refresh token that is used twice after the reuse interval ends the whole session.",
			Kind: "bool", Envs: []string{"GOTRUE_SECURITY_REFRESH_TOKEN_ROTATION_ENABLED"}, Default: "on"},
		{Name: "reuse", Label: "Refresh token reuse interval", Desc: "Seconds in which a used refresh token still works. It covers slow networks and parallel tabs. Between 0 and 300.",
			Kind: "int", Envs: []string{"GOTRUE_SECURITY_REFRESH_TOKEN_REUSE_INTERVAL"}, Unit: "seconds", Min: 0, Max: 300, Placeholder: "10"},
	}})

	cRates = regCard(&cardDef{ID: "rate-limits", Title: "Rate limits", Fields: []fieldDef{
		{Name: "email", Label: "Rate limit for sending emails", Desc: "Number of e-mails that can be sent per hour from your project.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_EMAIL_SENT"}, Unit: "emails/h", Min: 1, Max: 100000, Placeholder: "30"},
		{Name: "sms", Label: "Rate limit for sending SMS messages", Desc: "Number of SMS messages that can be sent per hour from your project.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_SMS_SENT"}, Unit: "sms/h", Min: 1, Max: 100000, Placeholder: "30"},
		{Name: "refresh", Label: "Rate limit for token refreshes", Desc: "Number of sessions that can be refreshed in a 5 minute interval per IP address.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_TOKEN_REFRESH"}, Unit: "requests/5 min", Min: 1, Max: 100000, Placeholder: "150", PerHour: 12},
		{Name: "verify", Label: "Rate limit for token verifications", Desc: "Number of OTP and magic link verifications in a 5 minute interval per IP address.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_VERIFY"}, Unit: "requests/5 min", Min: 1, Max: 100000, Placeholder: "30", PerHour: 12},
		{Name: "anon", Label: "Rate limit for anonymous users", Desc: "Number of anonymous sign-ins per hour per IP address.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_ANONYMOUS_USERS"}, Unit: "requests/h", Min: 1, Max: 100000, Placeholder: "30"},
		{Name: "otp", Label: "Rate limit for OTP and magic-link requests", Desc: "Number of sign-in requests by OTP or magic link in a 5 minute interval per IP address.",
			Kind: "int", Envs: []string{"GOTRUE_RATE_LIMIT_OTP"}, Unit: "requests/5 min", Min: 1, Max: 100000, Placeholder: "30", PerHour: 12},
		{Name: "freq", Label: "Minimum interval per user", Desc: "Minimum time between e-mails sent to the same user. It applies when custom SMTP is configured.",
			Kind: "seconds", Envs: []string{"GOTRUE_SMTP_MAX_FREQUENCY"}, Unit: "seconds", Min: 1, Max: 86400, Placeholder: "60"},
	}})
	cIPFwd = regCard(&cardDef{ID: "rate-ip", Title: "IP address forwarding", Desc: "Control how Auth determines the source IP address for rate limiting.", Fields: []fieldDef{
		{Name: "fwd", Label: "Use the X-Forwarded-For header", Desc: "The kilerstack gateway puts the address of the caller in X-Forwarded-For. With this on, each caller has their own limit. Turn it off only when auth is reached without the gateway.",
			Kind: "bool", Envs: []string{"GOTRUE_RATE_LIMIT_HEADER"}, On: "X-Forwarded-For", Off: "off", Default: "on"},
	}})

	cMFA = regCard(&cardDef{ID: "mfa", Title: "Multi-factor authentication (MFA)", Desc: "Let users add a second factor to their account.", Fields: []fieldDef{
		{Name: "totp", Label: "TOTP (app authenticator)", Desc: "Allow users to enroll and verify an authenticator app.",
			Kind: "select", Envs: []string{"GOTRUE_MFA_TOTP_ENROLL_ENABLED", "GOTRUE_MFA_TOTP_VERIFY_ENABLED"}, Default: "true",
			Opts: []optDef{{"true", "Enabled"}, {"false", "Disabled"}}},
		{Name: "max", Label: "Maximum number of per-user MFA factors", Desc: "How many factors one user may enroll.",
			Kind: "int", Envs: []string{"GOTRUE_MFA_MAX_ENROLLED_FACTORS"}, Unit: "factors", Min: 1, Max: 100, Placeholder: "10"},
	}})

	cSite = regCard(&cardDef{ID: "site-url", Title: "Site URL", Desc: "Configure the default redirect URL used when a redirect URL is not specified or does not match an allowed URL. Wildcards cannot be used here.", Fields: []fieldDef{
		{Name: "site_url", Label: "Site URL", Kind: "url", Envs: []string{"GOTRUE_SITE_URL"}, Placeholder: "https://app.example.com", Mono: true},
	}, Validate: func(env envMap, v map[string]string, b map[string]bool) map[string]string {
		if v["site_url"] == "" {
			return map[string]string{"site_url": "Enter the Site URL."}
		}
		return nil
	}})

	cCaptcha = regCard(&cardDef{ID: "captcha", Title: "Bot and abuse protection", Desc: "Protect sign-up, sign-in and password recovery against bots.", Fields: []fieldDef{
		{Name: "captcha", Label: "Enable captcha protection", Desc: "Protect authentication endpoints from abuse with a captcha. Your client sends the captcha token with each request.",
			Kind: "bool", Envs: []string{"GOTRUE_SECURITY_CAPTCHA_ENABLED"}, Default: "off"},
		{Name: "provider", Label: "Captcha provider", Desc: "Where tokens are checked.",
			Kind: "select", Envs: []string{"GOTRUE_SECURITY_CAPTCHA_PROVIDER"}, Default: "hcaptcha",
			Opts: []optDef{{"hcaptcha", "hCaptcha"}, {"turnstile", "Turnstile by Cloudflare"}}},
		{Name: "secret", Label: "Captcha secret", Desc: "The secret key of your captcha account. It is stored and never shown again.",
			Kind: "secret", Envs: []string{"GOTRUE_SECURITY_CAPTCHA_SECRET"}},
		{Name: "hibp", Label: "Prevent use of leaked passwords", Desc: "Reject passwords found in known breaches (HaveIBeenPwned range API) on sign-up and password change. The auth container needs internet access.",
			Kind: "bool", Envs: []string{"GOTRUE_PASSWORD_HIBP_ENABLED"}, Default: "off"},
	}, Validate: func(env envMap, v map[string]string, b map[string]bool) map[string]string {
		if b["captcha"] && v["secret"] == "" && !env.has("GOTRUE_SECURITY_CAPTCHA_SECRET") {
			return map[string]string{"secret": "Enter the captcha secret before you turn captcha on."}
		}
		return nil
	}})

	cAudit = regCard(&cardDef{ID: "audit", Title: "Settings", Fields: []fieldDef{
		{Name: "audit", Label: "Write audit logs to the database", Desc: "Sign-ins, sign-ups and admin actions are written to auth.audit_log_entries. Turn it off to save disk space; auth still writes them to its container log.",
			Kind: "bool", Envs: []string{"GOTRUE_AUDIT_LOG_DISABLE_POSTGRES"}, On: "false", Off: "true", Default: "on"},
	}})

	cNotify = regCard(&cardDef{ID: "notifications", Title: "Security notifications", Desc: "Send an e-mail to the user when something about their account changes. These need SMTP.", Fields: []fieldDef{
		{Name: "pw", Label: "Password changed", Desc: "Tell the user that their password was changed.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_PASSWORD_CHANGED_ENABLED"}, Default: "off"},
		{Name: "email", Label: "Email address changed", Desc: "Tell the user that their e-mail address was changed.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_EMAIL_CHANGED_ENABLED"}, Default: "off"},
		{Name: "phone", Label: "Phone number changed", Desc: "Tell the user that their phone number was changed.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_PHONE_CHANGED_ENABLED"}, Default: "off"},
		{Name: "linked", Label: "Sign-in method linked", Desc: "Tell the user that a new identity was linked.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_IDENTITY_LINKED_ENABLED"}, Default: "off"},
		{Name: "unlinked", Label: "Sign-in method removed", Desc: "Tell the user that an identity was removed.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_IDENTITY_UNLINKED_ENABLED"}, Default: "off"},
		{Name: "mfa_add", Label: "MFA method added", Desc: "Tell the user that a factor was enrolled.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_MFA_FACTOR_ENROLLED_ENABLED"}, Default: "off"},
		{Name: "mfa_del", Label: "MFA method removed", Desc: "Tell the user that a factor was removed.", Kind: "bool", Envs: []string{"GOTRUE_MAILER_NOTIFICATIONS_MFA_FACTOR_UNENROLLED_ENABLED"}, Default: "off"},
	}})
)

// ---- reading and writing ----

func (f *fieldDef) read(env envMap) rowView {
	rv := rowView{F: f, Default: f.Placeholder}
	raw := env.val(f.Envs[0])
	switch f.Kind {
	case "bool":
		switch {
		case env.has(f.Envs[0]) && raw == f.On:
			rv.On = true
		case env.has(f.Envs[0]) && raw == f.Off:
			rv.On = false
		default:
			rv.On = f.Default == "on"
		}
	case "secret":
		rv.Set = env.has(f.Envs[0])
	case "hours":
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			rv.Val = strconv.Itoa(int(d.Hours() + 0.5))
		}
	case "seconds":
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			rv.Val = strconv.Itoa(int(d.Seconds()))
		}
	case "select":
		rv.Val = raw
		if raw == "" {
			rv.Val = f.Default
		}
	default:
		rv.Val = raw
	}
	if f.PerHour > 0 && rv.Val != "" {
		if n, err := strconv.Atoi(rv.Val); err == nil {
			rv.Hourly = strconv.Itoa(n*f.PerHour) + " requests per hour"
		}
	}
	return rv
}

// view builds the card for a page.
func (c *cardDef) view(ref string, env envMap) *cardView {
	cv := &cardView{Def: c, Ref: ref, NoSMTP: env != nil && !hasSMTP(env)}
	for i := range c.Fields {
		cv.Rows = append(cv.Rows, c.Fields[i].read(env))
	}
	return cv
}

// parse reads the posted form into env changes. It fills row views with the
// values as typed, so an error answer keeps the input.
func (c *cardDef) parse(cx *Ctx, env envMap) (set map[string]string, del []string, cv *cardView, ok bool) {
	cv = &cardView{Def: c, Ref: cx.Proj.Ref, NoSMTP: !hasSMTP(env)}
	vals, bools := map[string]string{}, map[string]bool{}
	_ = cx.R.ParseForm()
	set = map[string]string{}
	ok = true
	for i := range c.Fields {
		f := &c.Fields[i]
		rv := rowView{F: f, Default: f.Placeholder}
		put := func(v string) {
			for _, e := range f.Envs {
				set[e] = v
			}
		}
		drop := func() { del = append(del, f.Envs...) }
		fail := func(m string) { rv.Err, ok = m, false }
		posted := strings.TrimSpace(cx.R.PostForm.Get(f.Name))
		vals[f.Name] = posted
		switch f.Kind {
		case "bool":
			rv.On = posted == "1"
			bools[f.Name] = rv.On
			if rv.On {
				put(f.On)
			} else {
				put(f.Off)
			}
		case "secret":
			rv.Set = env.has(f.Envs[0])
			raw := cx.R.PostForm.Get(f.Name)
			switch {
			case raw != "":
				put(raw)
				rv.Set = true
			case cx.R.PostForm.Get("clear_"+f.Name) == "1":
				drop()
				rv.Set = false
			}
		case "select":
			rv.Val = posted
			valid := false
			for _, o := range f.Opts {
				if o.V == posted {
					valid = true
				}
			}
			switch {
			case !valid:
				fail("Choose one of the options.")
			case posted == "":
				drop()
			default:
				put(posted)
			}
		case "int", "hours", "seconds":
			rv.Val = posted
			if posted == "" || (f.Kind != "int" && posted == "0") {
				drop()
				break
			}
			n, err := strconv.Atoi(posted)
			if err != nil || n < f.Min || n > f.Max {
				fail("Use a whole number from " + strconv.Itoa(f.Min) + " to " + strconv.Itoa(f.Max) + ".")
				break
			}
			switch f.Kind {
			case "hours":
				put(strconv.Itoa(n) + "h")
			case "seconds":
				put(strconv.Itoa(n) + "s")
			default:
				put(strconv.Itoa(n))
			}
		case "url":
			rv.Val = posted
			if posted == "" {
				drop()
				break
			}
			if u, err := url.Parse(posted); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				fail("Enter a full URL such as https://app.example.com.")
				break
			}
			put(strings.TrimRight(posted, "/"))
		default:
			rv.Val = posted
			if posted == "" {
				drop()
			} else {
				put(posted)
			}
		}
		cv.Rows = append(cv.Rows, rv)
	}
	if c.Validate != nil {
		if errs := c.Validate(env, vals, bools); len(errs) > 0 {
			for i := range cv.Rows {
				if m, has := errs[cv.Rows[i].F.Name]; has {
					cv.Rows[i].Err, ok = m, false
				}
			}
		}
	}
	return
}

// authCardSave answers POST /projects/{ref}/auth/config/{card}. A card on a
// page swaps itself. A card in a sheet (field _sheet=1) re-renders the sheet
// form on error and sends the browser back to the page on success.
func (p *Panel) authCardSave(c *Ctx) {
	def := cardDefs[c.R.PathValue("card")]
	if def == nil {
		http.NotFound(c.W, c.R)
		return
	}
	sheet := c.F("_sheet") == "1"
	page, tpl, target := "auth_config", "settings-card", ""
	if sheet {
		page, tpl, target = "auth_providers", "settings-sheet-form", "#sheet-form"
	}
	swap := ""
	if sheet {
		swap = "outerHTML"
	}
	env, bn := c.authEnv()
	if bn != nil {
		cv := def.view(c.Proj.Ref, envMap{})
		cv.Note, cv.Sheet = "Not saved: "+bn.Detail, sheet
		c.FragStatus(http.StatusBadGateway, target, swap, page, tpl, cv)
		return
	}
	set, del, cv, ok := def.parse(c, env)
	cv.Sheet = sheet
	if !ok {
		c.FragStatus(http.StatusUnprocessableEntity, target, swap, page, tpl, cv)
		return
	}
	// Keep writes small: only keys that change.
	for k, v := range set {
		if env.has(k) && env.val(k) == v {
			delete(set, k)
		}
	}
	var realDel []string
	for _, k := range del {
		if env.has(k) {
			realDel = append(realDel, k)
		}
	}
	stored, msg := true, ""
	if len(set) > 0 || len(realDel) > 0 {
		stored, msg = c.putAuthEnv(set, realDel)
	}
	switch {
	case stored && msg == "":
		cv.Note, cv.NoteOK = "Saved. Auth restarted.", true
	case stored:
		cv.Note, cv.Logs = "Saved, but auth did not restart: "+msg, "/projects/"+pathEsc(c.Proj.Ref)+"/logs?service=auth"
	default:
		cv.Note = "Not saved: " + msg
		c.FragStatus(http.StatusUnprocessableEntity, target, swap, page, tpl, cv)
		return
	}
	if sheet {
		c.Flash(def.Title + " settings saved.")
		c.Redirect(c.backURL("/projects/" + pathEsc(c.Proj.Ref) + "/auth/providers"))
		return
	}
	if cv.NoteOK {
		c.Toast("Saved. Auth restarted.", false)
	}
	// Show what the server holds now (secret state included).
	if env2, _ := c.authEnv(); env2 != nil {
		fresh := def.view(c.Proj.Ref, env2)
		fresh.Note, fresh.NoteOK, fresh.Logs = cv.Note, cv.NoteOK, cv.Logs
		cv = fresh
	}
	c.Frag(page, tpl, cv)
}

// hasSMTP: the project has its own SMTP, or the server has a shared one.
func hasSMTP(env envMap) bool { return env.has("GOTRUE_SMTP_HOST") || config.SMTPDefaults() != nil }
