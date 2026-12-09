package panel

import (
	"net/http"
	"net/url"
	"strings"
)

// Sign In / Providers: the signup switches, the provider list and one sheet per provider.
// Every provider is a set of GOTRUE_EXTERNAL_<KEY>_* settings. A secret is
// never read back: the sheet shows only "set" or "not set".

type provDef struct {
	Key, Label  string
	IDLabel     string
	SecretLabel string
	URLLabel    string // extra URL field (Azure, KeyCloak, GitLab)
	URLRequired bool
	SkipNonce   bool // Google: iOS ID-token sign-in
	Hint        string
	Warn        string
}

func (d provDef) env() string { return strings.ToUpper(d.Key) }

// providerDefs is the list in screen order. They are the OAuth providers of the GoTrue version that kilerstack runs.
var providerDefs = []provDef{
	{Key: "apple", Label: "Apple", IDLabel: "Client IDs", SecretLabel: "Secret key (for OAuth)", Hint: "Comma separated: the services ID for web sign-in and the bundle ID of each iOS app.",
		Warn: "Apple OAuth secret keys expire every 6 months. Generate a new one before then and paste it here."},
	{Key: "azure", Label: "Azure", IDLabel: "Application (client) ID", SecretLabel: "Secret value", URLLabel: "Azure tenant URL", Hint: "Use the application ID of your Azure app."},
	{Key: "bitbucket", Label: "Bitbucket", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "discord", Label: "Discord", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "facebook", Label: "Facebook", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "figma", Label: "Figma", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "github", Label: "GitHub", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "gitlab", Label: "GitLab", IDLabel: "Application ID", SecretLabel: "Secret", URLLabel: "Self-hosted GitLab URL (optional)"},
	{Key: "google", Label: "Google", IDLabel: "Client IDs", SecretLabel: "Client secret (for OAuth)", SkipNonce: true,
		Hint: "Comma separated: the web client ID first, then the client IDs of your Android and iOS apps."},
	{Key: "kakao", Label: "Kakao", IDLabel: "REST API key", SecretLabel: "Client secret"},
	{Key: "keycloak", Label: "KeyCloak", IDLabel: "Client ID", SecretLabel: "Client secret", URLLabel: "Realm URL", URLRequired: true},
	{Key: "linkedin_oidc", Label: "LinkedIn (OIDC)", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "notion", Label: "Notion", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "slack_oidc", Label: "Slack (OIDC)", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "spotify", Label: "Spotify", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "twitch", Label: "Twitch", IDLabel: "Client ID", SecretLabel: "Client secret"},
	{Key: "zoom", Label: "Zoom", IDLabel: "Client ID", SecretLabel: "Client secret"},
}

func findProv(key string) *provDef {
	for i := range providerDefs {
		if providerDefs[i].Key == key {
			return &providerDefs[i]
		}
	}
	return nil
}

type provView struct {
	Ref           string
	Def           provDef
	Enabled       bool
	ClientIDs     string
	HasSecret     bool
	SkipNonce     bool
	EmailOptional bool
	URL           string
	Callback      string
	Errors        map[string]string
	Message       string
}

type provListItem struct {
	Key, Label string
	Enabled    bool
}

type providersView struct {
	Ref     string
	Signups *cardView
	Items   []provListItem
	Edit    string
	Prov    *provView
	Email   *cardView
	Phone   *cardView
}

func (p *Panel) callbackURL(c *Ctx) string {
	return p.a.Manager.ProjectURL(c.Proj.Ref) + "/auth/v1/callback"
}

func provFromEnv(ref string, d provDef, env envMap, callback string) *provView {
	pre := "GOTRUE_EXTERNAL_" + d.env() + "_"
	return &provView{Ref: ref, Def: d, Enabled: env.val(pre+"ENABLED") == "true", ClientIDs: env.val(pre + "CLIENT_ID"), HasSecret: env.has(pre + "SECRET"),
		SkipNonce: env.val(pre+"SKIP_NONCE_CHECK") == "true", EmailOptional: env.val(pre+"EMAIL_OPTIONAL") == "true", URL: env.val(pre + "URL"),
		Callback: callback, Errors: map[string]string{}}
}

func (p *Panel) authProvidersPage(c *Ctx) {
	v := c.newView("Sign In / Providers", "auth")
	v.Crumb, v.Section = "Auth", "auth/users"
	env, bn := c.authEnv()
	v.Banner = bn
	if env == nil {
		env = envMap{}
	}
	d := &providersView{Ref: c.Proj.Ref, Signups: cSignups.view(c.Proj.Ref, env)}
	d.Items = append(d.Items, provListItem{"email", "Email", env.val("GOTRUE_EXTERNAL_EMAIL_ENABLED") != "false"})
	d.Items = append(d.Items, provListItem{"phone", "Phone (SMS)", env.val("GOTRUE_EXTERNAL_PHONE_ENABLED") == "true"})
	for _, pd := range providerDefs {
		d.Items = append(d.Items, provListItem{pd.Key, pd.Label, env.val("GOTRUE_EXTERNAL_"+pd.env()+"_ENABLED") == "true"})
	}
	if key := c.Q("edit"); key != "" {
		d.Edit = key
		if key == "email" {
			d.Email = cProvEmail.view(c.Proj.Ref, env)
		} else if key == "phone" {
			d.Phone = cProvPhone.view(c.Proj.Ref, env)
		} else if pd := findProv(key); pd != nil {
			d.Prov = provFromEnv(c.Proj.Ref, *pd, env, p.callbackURL(c))
		}
	}
	v.Data = d
	c.Render("auth_providers", v)
}

func (p *Panel) authProviderSave(c *Ctx) {
	pd := findProv(c.R.PathValue("key"))
	if pd == nil {
		http.NotFound(c.W, c.R)
		return
	}
	env, bn := c.authEnv()
	if bn != nil {
		c.Toast("Could not read the auth settings.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	pre := "GOTRUE_EXTERNAL_" + pd.env() + "_"
	pv := &provView{Ref: c.Proj.Ref, Def: *pd, Callback: p.callbackURL(c), Errors: map[string]string{}, HasSecret: env.has(pre + "SECRET"),
		Enabled: c.F("enabled") == "1", ClientIDs: normalizeList(c.F("client_ids")), SkipNonce: c.F("skip_nonce") == "1", EmailOptional: c.F("email_optional") == "1", URL: c.F("url")}
	secret := c.Raw("secret")
	if pv.Enabled {
		if pv.ClientIDs == "" {
			pv.Errors["client_ids"] = "Enter the " + strings.ToLower(pd.IDLabel) + "."
		}
		if secret == "" && !pv.HasSecret {
			pv.Errors["secret"] = "Enter the secret. It is stored and never shown again."
		}
		if pd.URLRequired && pv.URL == "" {
			pv.Errors["url"] = "Enter the " + strings.ToLower(pd.URLLabel) + "."
		}
	}
	if pv.URL != "" {
		if u, err := url.Parse(pv.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			pv.Errors["url"] = "Enter a full URL, such as https://example.com."
		}
	}
	if len(pv.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#prov-form", "outerHTML", "auth_providers", "prov-form", pv)
		return
	}
	set, del := map[string]string{}, []string(nil)
	set[pre+"ENABLED"] = map[bool]string{true: "true", false: "false"}[pv.Enabled]
	if pv.ClientIDs != "" {
		set[pre+"CLIENT_ID"] = pv.ClientIDs
	}
	if secret != "" {
		set[pre+"SECRET"] = secret
	} else if c.F("clear_secret") == "1" {
		del = append(del, pre+"SECRET")
		if pv.Enabled {
			pv.Errors["secret"] = "Enter a new secret, or turn the provider off before you remove it."
			c.FragStatus(http.StatusUnprocessableEntity, "#prov-form", "outerHTML", "auth_providers", "prov-form", pv)
			return
		}
	}
	if pv.Enabled {
		set[pre+"REDIRECT_URI"] = pv.Callback
	}
	set[pre+"EMAIL_OPTIONAL"] = map[bool]string{true: "true", false: "false"}[pv.EmailOptional]
	if pd.SkipNonce {
		set[pre+"SKIP_NONCE_CHECK"] = map[bool]string{true: "true", false: "false"}[pv.SkipNonce]
	}
	if pd.URLLabel != "" {
		if pv.URL != "" {
			set[pre+"URL"] = pv.URL
		} else {
			del = append(del, pre+"URL")
		}
	}
	var realDel []string
	for _, k := range del {
		if env.has(k) {
			realDel = append(realDel, k)
		}
	}
	stored, msg := c.putAuthEnv(set, realDel)
	if !stored || msg != "" {
		pv.Message = "Not saved: " + msg
		c.FragStatus(http.StatusUnprocessableEntity, "#prov-form", "outerHTML", "auth_providers", "prov-form", pv)
		return
	}
	c.Flash(pd.Label + " settings saved. Auth restarted.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/providers")
}

// cProvEmail is the card behind the Email sheet. It reuses the card engine.
var cProvEmail = regCard(&cardDef{ID: "provider-email", Title: "Email", Fields: []fieldDef{
	{Name: "enabled", Label: "Enable email provider", Desc: "Allow email-based sign up and log in for your application.",
		Kind: "bool", Envs: []string{"GOTRUE_EXTERNAL_EMAIL_ENABLED"}, Default: "on"},
	{Name: "secure_change", Label: "Secure email change", Desc: "Users must confirm any email change on both the old and the new address. If disabled, only the new address needs to confirm.",
		Kind: "bool", Envs: []string{"GOTRUE_MAILER_SECURE_EMAIL_CHANGE_ENABLED"}, Default: "on"},
	{Name: "secure_pw", Label: "Secure password change", Desc: "Users must have signed in recently to change their password without reauthentication. If disabled, a user can change their password at any time.",
		Kind: "bool", Envs: []string{"GOTRUE_SECURITY_UPDATE_PASSWORD_REQUIRE_REAUTHENTICATION"}, Default: "off"},
	{Name: "hibp", Label: "Prevent use of leaked passwords", Desc: "Rejects known or easy to guess passwords on sign up or password change. Uses the HaveIBeenPwned range API, so the auth container needs internet access.",
		Kind: "bool", Envs: []string{"GOTRUE_PASSWORD_HIBP_ENABLED"}, Default: "off"},
	{Name: "min_len", Label: "Minimum password length", Desc: "Passwords shorter than this value are rejected as weak. 8 or more is recommended.",
		Kind: "int", Envs: []string{"GOTRUE_PASSWORD_MIN_LENGTH"}, Unit: "characters", Min: 6, Max: 128, Placeholder: "6"},
	{Name: "required", Label: "Password requirements", Desc: "Passwords that do not have at least one character of each group are rejected as weak.",
		Kind: "select", Envs: []string{"GOTRUE_PASSWORD_REQUIRED_CHARACTERS"}, Default: "", Opts: []optDef{
			{"", "No required characters (default)"},
			{"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ:0123456789", "Letters and digits"},
			{"abcdefghijklmnopqrstuvwxyz:ABCDEFGHIJKLMNOPQRSTUVWXYZ:0123456789", "Lowercase, uppercase letters and digits"},
			{"abcdefghijklmnopqrstuvwxyz:ABCDEFGHIJKLMNOPQRSTUVWXYZ:0123456789:!@#$%^&*()_+-=[]{};'\\:\"|<>?,./`~", "Lowercase, uppercase letters, digits and symbols"},
		}},
	{Name: "magic", Label: "Enable magic links and email OTP", Desc: "Allow users to sign in with a magic link or a one-time password sent to their email. Passwords and other methods are not affected.",
		Kind: "bool", Envs: []string{"GOTRUE_EXTERNAL_EMAIL_MAGIC_LINK_ENABLED"}, Default: "on"},
	{Name: "otp_exp", Label: "Email OTP expiration", Desc: "Time before an email OTP or link expires.",
		Kind: "int", Envs: []string{"GOTRUE_MAILER_OTP_EXP"}, Unit: "seconds", Min: 60, Max: 86400, Placeholder: "3600"},
	{Name: "otp_len", Label: "Email OTP length", Desc: "Number of digits in the email OTP.",
		Kind: "int", Envs: []string{"GOTRUE_MAILER_OTP_LENGTH"}, Unit: "digits", Min: 6, Max: 10, Placeholder: "6"},
}})

// cProvPhone is the card behind the Phone sheet: sign in with a one-time code sent by SMS.
// kilerstack sends nothing itself: the SMS provider below does, with your account.
var cProvPhone = regCard(&cardDef{ID: "provider-phone", Title: "Phone (SMS)", Fields: []fieldDef{
	{Name: "enabled", Label: "Enable phone sign-in", Desc: "Allow sign up and log in with a phone number and a one-time code sent by SMS. Choose an SMS provider and enter its keys first.",
		Kind: "bool", Envs: []string{"GOTRUE_EXTERNAL_PHONE_ENABLED"}, Default: "off"},
	{Name: "provider", Label: "SMS provider", Desc: "The service that sends the messages. You need an account with it.",
		Kind: "select", Envs: []string{"GOTRUE_SMS_PROVIDER"}, Default: "twilio", Opts: []optDef{
			{"twilio", "Twilio"}, {"twilio_verify", "Twilio Verify"}, {"messagebird", "MessageBird"}, {"textlocal", "Textlocal (community)"}, {"vonage", "Vonage"}}},
	{Name: "tw_sid", Label: "Twilio account SID", Desc: "Used by Twilio.", Kind: "text", Envs: []string{"GOTRUE_SMS_TWILIO_ACCOUNT_SID"}, Mono: true},
	{Name: "tw_token", Label: "Twilio auth token", Desc: "Stored and never shown again.", Kind: "secret", Envs: []string{"GOTRUE_SMS_TWILIO_AUTH_TOKEN"}},
	{Name: "tw_msid", Label: "Twilio message service SID", Desc: "The messaging service that sends the code.", Kind: "text", Envs: []string{"GOTRUE_SMS_TWILIO_MESSAGE_SERVICE_SID"}, Mono: true},
	{Name: "twv_sid", Label: "Twilio Verify account SID", Desc: "Used by Twilio Verify.", Kind: "text", Envs: []string{"GOTRUE_SMS_TWILIO_VERIFY_ACCOUNT_SID"}, Mono: true},
	{Name: "twv_token", Label: "Twilio Verify auth token", Desc: "Stored and never shown again.", Kind: "secret", Envs: []string{"GOTRUE_SMS_TWILIO_VERIFY_AUTH_TOKEN"}},
	{Name: "twv_msid", Label: "Twilio Verify service SID", Desc: "The Verify service.", Kind: "text", Envs: []string{"GOTRUE_SMS_TWILIO_VERIFY_MESSAGE_SERVICE_SID"}, Mono: true},
	{Name: "mb_key", Label: "MessageBird access key", Desc: "Stored and never shown again.", Kind: "secret", Envs: []string{"GOTRUE_SMS_MESSAGEBIRD_ACCESS_KEY"}},
	{Name: "mb_from", Label: "MessageBird originator", Desc: "The sender name or number.", Kind: "text", Envs: []string{"GOTRUE_SMS_MESSAGEBIRD_ORIGINATOR"}},
	{Name: "tl_key", Label: "Textlocal API key", Desc: "Stored and never shown again.", Kind: "secret", Envs: []string{"GOTRUE_SMS_TEXTLOCAL_API_KEY"}},
	{Name: "tl_from", Label: "Textlocal sender", Desc: "The sender name.", Kind: "text", Envs: []string{"GOTRUE_SMS_TEXTLOCAL_SENDER"}},
	{Name: "vo_key", Label: "Vonage API key", Desc: "", Kind: "text", Envs: []string{"GOTRUE_SMS_VONAGE_API_KEY"}, Mono: true},
	{Name: "vo_secret", Label: "Vonage API secret", Desc: "Stored and never shown again.", Kind: "secret", Envs: []string{"GOTRUE_SMS_VONAGE_API_SECRET"}},
	{Name: "vo_from", Label: "Vonage sender", Desc: "The sender name or number.", Kind: "text", Envs: []string{"GOTRUE_SMS_VONAGE_FROM"}},
	{Name: "template", Label: "SMS message", Desc: "The text of the message. Use {{ .Code }} for the code.", Kind: "text", Envs: []string{"GOTRUE_SMS_TEMPLATE"}, Placeholder: "Your code is {{ .Code }}"},
	{Name: "otp_exp", Label: "SMS OTP expiration", Desc: "Time before a code expires.", Kind: "int", Envs: []string{"GOTRUE_SMS_OTP_EXP"}, Unit: "seconds", Min: 60, Max: 86400, Placeholder: "60"},
	{Name: "otp_len", Label: "SMS OTP length", Desc: "Number of digits in the code.", Kind: "int", Envs: []string{"GOTRUE_SMS_OTP_LENGTH"}, Unit: "digits", Min: 6, Max: 10, Placeholder: "6"},
}})
