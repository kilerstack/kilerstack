package panel

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
)

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

type authUser struct {
	ID           string   `json:"id"`
	Email        string   `json:"email"`
	Phone        string   `json:"phone"`
	DisplayName  string   `json:"display_name"`
	Providers    []string `json:"providers"`
	ProviderType string   `json:"provider_type"`
	Confirmed    bool     `json:"confirmed"`
	Anonymous    bool     `json:"anonymous"`
	CreatedAt    string   `json:"created_at"`
	LastSignIn   *string  `json:"last_sign_in_at"`
	BannedUntil  *string  `json:"banned_until"`
}

// userDetail is the answer of GET .../auth/users/{id}.
type userDetail struct {
	authUser
	ConfirmedAt    *string         `json:"confirmed_at"`
	InvitedAt      *string         `json:"invited_at"`
	RecoverySentAt *string         `json:"recovery_sent_at"`
	AppMeta        json.RawMessage `json:"app_metadata"`
	UserMeta       json.RawMessage `json:"user_metadata"`
	Sessions       int             `json:"sessions"`
	Recent         []struct {
		ID        string `json:"id"`
		CreatedAt string `json:"created_at"`
		UpdatedAt string `json:"updated_at"`
		UserAgent string `json:"user_agent"`
		IP        string `json:"ip"`
	} `json:"recent_sessions"`
	Identities []struct {
		Provider   string  `json:"provider"`
		CreatedAt  string  `json:"created_at"`
		LastSignIn *string `json:"last_sign_in_at"`
	} `json:"identities"`
}

type userCol struct{ ID, Label, Sort string }

var userCols = []userCol{
	{"id", "UID", "id"}, {"name", "Display name", ""}, {"email", "Email", "email"}, {"phone", "Phone", ""},
	{"providers", "Providers", ""}, {"ptype", "Provider type", ""}, {"created", "Created at", "created_at"}, {"last", "Last sign in at", "last_sign_in_at"},
}

var authDefaultCols = []string{"id", "name", "email", "providers", "created", "last"}

type colView struct {
	ID, Label string
	On        bool
	Only      string // URL that shows only this column
	Sort      string // sort key, empty when not sortable
	SortURL   string
	Arrow     string // "asc", "desc" or ""
}

type usersView struct {
	Ref    string
	Field  string
	Q      string
	Sort   string
	Dir    string
	Cols   []colView
	ColCSV string
	Users  []authUser
	Total  int
	Page   int
	Pager  map[string]any
	Base   string
	Fields []optDef
	Sorts  []optDef
	// sheet
	U        *userDetail
	App      string
	User     string
	Err      string
	EditID   string
	ListHref string
}

var userFields = []optDef{{"email", "Email address"}, {"id", "User ID"}, {"phone", "Phone number"}, {"unified", "Unified search"}}
var userSorts = []optDef{{"created_at", "Created at"}, {"last_sign_in_at", "Last sign in at"}, {"email", "Email"}, {"id", "User ID"}}

func (p *Panel) authIndex(c *Ctx) { c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/auth/users") }

func (p *Panel) authUsersView(c *Ctx) (*View, *usersView) {
	v := c.newView("Users", "auth")
	v.Crumb, v.Section = "Auth", "auth/users"
	return v, &usersView{Ref: c.Proj.Ref}
}

func (c *Ctx) userCols() []string {
	raw := strings.Join(c.R.URL.Query()["cols"], ",")
	fromURL := raw != ""
	if !fromURL {
		if ck, err := c.R.Cookie("gb_auth_cols"); err == nil {
			raw = ck.Value
		}
	}
	valid := map[string]bool{}
	for _, uc := range userCols {
		valid[uc.ID] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range strings.Split(raw, ",") {
		if valid[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return authDefaultCols
	}
	if fromURL {
		// Only known column ids are stored, never the raw query text.
		http.SetCookie(c.W, &http.Cookie{Name: "gb_auth_cols", Value: strings.Join(out, ","), Path: "/", MaxAge: 86400 * 365, SameSite: http.SameSiteLaxMode, Secure: admin.IsSecure(c.R)})
	}
	return out
}

func (p *Panel) authUsers(c *Ctx) {
	v, d := p.authUsersView(c)
	d.Base = "/projects/" + pathEsc(c.Proj.Ref) + "/auth/users"
	d.Field, d.Q = c.Q("field"), strings.TrimSpace(c.Q("q"))
	if d.Field == "" {
		d.Field = "email"
	}
	d.Sort, d.Dir = c.Q("sort"), c.Q("dir")
	if d.Sort == "" {
		d.Sort = "created_at"
	}
	if d.Dir != "asc" {
		d.Dir = "desc"
	}
	d.Fields, d.Sorts = userFields, userSorts
	d.Page, _ = strconv.Atoi(c.Q("page"))
	if d.Page < 1 {
		d.Page = 1
	}
	sel := map[string]bool{}
	chosen := c.userCols()
	for _, id := range chosen {
		sel[id] = true
	}
	d.ColCSV = strings.Join(chosen, ",")
	d.ListHref = d.Base + qs("field", d.Field, "q", d.Q, "sort", d.Sort, "dir", d.Dir, "page", d.Page)
	for _, uc := range userCols {
		cv := colView{ID: uc.ID, Label: uc.Label, On: sel[uc.ID], Only: d.Base + qs("field", d.Field, "q", d.Q, "cols", uc.ID), Sort: uc.Sort}
		if uc.Sort != "" {
			nd := "asc"
			if d.Sort == uc.Sort {
				cv.Arrow = d.Dir
				if d.Dir == "asc" {
					nd = "desc"
				}
			}
			cv.SortURL = d.Base + qs("field", d.Field, "q", d.Q, "sort", uc.Sort, "dir", nd, "cols", d.ColCSV)
		}
		d.Cols = append(d.Cols, cv)
	}
	if !c.SheetOnly() {
		var out struct {
			Users   []authUser `json:"users"`
			Total   int        `json:"total"`
			PerPage int        `json:"per_page"`
		}
		target := c.api("auth/users") + qs("field", d.Field, "q", d.Q, "sort", d.Sort, "dir", d.Dir, "page", d.Page)
		if bn := c.get(target, &out); bn != nil {
			bn.Title = "Could not load users."
			bn.Retry, bn.Target = d.ListHref, "#users-table"
			bn.Links = []Link{{Label: "Open auth logs", Href: "/projects/" + pathEsc(c.Proj.Ref) + "/logs?service=auth"}}
			v.Banner = bn
		}
		d.Users, d.Total = out.Users, out.Total
		per := out.PerPage
		if per == 0 {
			per = 50
		}
		page := func(pg int) string {
			return d.Base + qs("field", d.Field, "q", d.Q, "sort", d.Sort, "dir", d.Dir, "cols", d.ColCSV, "page", pg)
		}
		d.Pager = map[string]any{"Page": d.Page, "Size": per, "Count": len(d.Users), "HasMore": d.Page*per < d.Total, "Total": d.Total,
			"Prev": page(d.Page - 1), "Next": page(d.Page + 1), "Target": "#users-table", "Swap": "innerHTML", "Push": true}
	}
	if id := c.Q("edit"); id != "" {
		d.EditID = id
		p.userSheetData(c, d)
	}
	v.Data = d
	c.Render("auth_users", v)
}

func (p *Panel) userSheetData(c *Ctx, d *usersView) {
	res := c.call(http.MethodGet, c.api("auth/users/"+pathEsc(d.EditID)), nil)
	if !res.OK() {
		d.Err = res.Message()
		return
	}
	var u userDetail
	if err := res.JSON(&u); err != nil {
		d.Err = err.Error()
		return
	}
	d.U = &u
	d.App, d.User = prettyJSON(u.AppMeta), prettyJSON(u.UserMeta)
}

func prettyJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return string(raw)
	}
	return b.String()
}

// currentURL is the page the request came from (htmx sends HX-Current-URL), path and query kept.
func (c *Ctx) currentURL(fallback string) string {
	if raw := c.R.Header.Get("HX-Current-URL"); raw != "" {
		if u, err := url.Parse(raw); err == nil && (u.Host == "" || u.Host == c.R.Host) {
			if rp := u.RequestURI(); strings.HasPrefix(rp, "/") && !strings.HasPrefix(rp, "//") {
				return rp
			}
		}
	}
	return fallback
}

func (p *Panel) usersListURL(c *Ctx) string {
	return "/projects/" + pathEsc(c.Proj.Ref) + "/auth/users"
}

func (p *Panel) userAddDialog(c *Ctx) {
	if c.Q("kind") == "invite" {
		c.Frag("auth_users", "invite-dialog", map[string]any{"Ref": c.Proj.Ref})
		return
	}
	c.Frag("auth_users", "create-dialog", map[string]any{"Ref": c.Proj.Ref, "Auto": true})
}

func (p *Panel) userCreate(c *Ctx) {
	email, pw := c.F("email"), c.Raw("password")
	// A form without the checkbox field (old callers) confirms the user, as before.
	_ = c.R.ParseForm()
	vals, has := c.R.PostForm["auto_confirm"]
	auto := !has || (len(vals) > 0 && vals[len(vals)-1] == "1")
	errs := map[string]string{}
	if !emailRe.MatchString(email) {
		errs["email"] = "Enter a valid e-mail address."
	}
	if len(pw) < 6 {
		errs["password"] = "Password needs at least 6 characters."
	}
	if len(errs) == 0 {
		res := c.call(http.MethodPost, c.api("auth/users"), map[string]any{"email": email, "password": pw, "auto_confirm": auto})
		if !res.OK() {
			errs["email"] = res.Message()
		}
	}
	if len(errs) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#create-user-form", "outerHTML", "auth_users", "create-form", map[string]any{"Ref": c.Proj.Ref, "Email": email, "Auto": auto, "Errors": errs})
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("refreshUsers", "")
	c.Toast("User "+email+" created.", false)
	c.W.WriteHeader(http.StatusNoContent)
}

func (p *Panel) userInvite(c *Ctx) {
	email := c.F("email")
	errs := map[string]string{}
	smtpMissing := false
	if !emailRe.MatchString(email) {
		errs["email"] = "Enter a valid e-mail address."
	} else {
		res := c.call(http.MethodPost, c.api("auth/invite"), map[string]any{"email": email})
		if !res.OK() {
			errs["email"] = res.Message()
			smtpMissing = strings.Contains(res.Message(), "SMTP is not configured")
		}
	}
	if len(errs) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#invite-form", "outerHTML", "auth_users", "invite-form", map[string]any{"Ref": c.Proj.Ref, "Email": email, "Errors": errs, "SMTPMissing": smtpMissing})
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("refreshUsers", "")
	c.Toast("Invitation sent to "+email+".", false)
	c.W.WriteHeader(http.StatusNoContent)
}

// userLabel finds a readable name for a user in a dialog.
func (c *Ctx) userLabel(id string) string {
	var u struct {
		Email string `json:"email"`
		Phone string `json:"phone"`
	}
	if res := c.call(http.MethodGet, c.api("auth/users/"+pathEsc(id)), nil); res.OK() {
		_ = res.JSON(&u)
		switch {
		case u.Email != "":
			return u.Email
		case u.Phone != "":
			return u.Phone
		}
	}
	return id
}

func (p *Panel) userDeleteDialog(c *Ctx) {
	id := c.R.PathValue("id")
	label := c.userLabel(id)
	c.Frag("auth_users", "confirm-dialog", map[string]any{
		"ID": "du", "Title": "Delete user " + label + "?", "Body": "Their sessions end and their identities are removed. Rows that reference the user can be removed with them. This cannot be undone.",
		"Confirm": label, "Action": "/projects/" + pathEsc(c.Proj.Ref) + "/auth/users/" + pathEsc(id) + "/delete", "Button": "Delete user", "Danger": true,
	})
}

func (p *Panel) userDelete(c *Ctx) {
	id := c.R.PathValue("id")
	label := c.userLabel(id)
	if c.F("confirm") != label {
		c.FragStatus(http.StatusUnprocessableEntity, "#du-form", "outerHTML", "auth_users", "confirm-form", map[string]any{
			"ID": "du", "Body": "Their sessions end and their identities are removed. This cannot be undone.", "Confirm": label,
			"Action": c.R.URL.Path, "Button": "Delete user", "Danger": true, "Err": "The text does not match."})
		return
	}
	res := c.call(http.MethodDelete, c.api("auth/users/"+pathEsc(id)), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#du-form", "outerHTML", "auth_users", "confirm-form", map[string]any{
			"ID": "du", "Body": "The user was not deleted.", "Confirm": label, "Action": c.R.URL.Path, "Button": "Delete user", "Danger": true, "Err": res.Message()})
		return
	}
	c.Flash("User deleted.")
	c.Redirect(p.usersListURL(c))
}

func (p *Panel) userSignout(c *Ctx) {
	res := c.call(http.MethodPost, c.api("auth/users/"+pathEsc(c.R.PathValue("id"))+"/signout"), nil)
	if !res.OK() {
		c.Toast("Could not sign the user out: "+res.Message(), true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	var o struct {
		N int `json:"sessions_ended"`
	}
	_ = res.JSON(&o)
	c.Flash("Signed out " + strconv.Itoa(o.N) + " " + map[bool]string{true: "session", false: "sessions"}[o.N == 1] + ".")
	c.Redirect(c.currentURL(p.usersListURL(c)))
}

func (p *Panel) userBanDialog(c *Ctx) {
	id := c.R.PathValue("id")
	label := c.userLabel(id)
	c.Frag("auth_users", "ban-dialog", map[string]any{"Ref": c.Proj.Ref, "ID": id, "Label": label, "Unban": c.Q("unban") == "1"})
}

func (p *Panel) userBan(c *Ctx) {
	id := c.R.PathValue("id")
	dur := c.F("duration")
	res := c.call(http.MethodPost, c.api("auth/users/"+pathEsc(id)+"/ban"), map[string]any{"duration": dur})
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#ban-form", "outerHTML", "auth_users", "ban-form", map[string]any{"Ref": c.Proj.Ref, "ID": id, "Label": c.userLabel(id), "Unban": dur == "none", "Err": res.Message()})
		return
	}
	if dur == "none" {
		c.Flash("User unbanned.")
	} else {
		c.Flash("User banned.")
	}
	c.Redirect(c.currentURL(p.usersListURL(c)))
}

func (p *Panel) userRecoverDialog(c *Ctx) {
	id := c.R.PathValue("id")
	label := c.userLabel(id)
	c.Frag("auth_users", "confirm-dialog", map[string]any{
		"ID": "ur", "Title": "Send a password recovery e-mail?", "Body": "kilerstack sends a reset link to " + label + ". The link works once.",
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/auth/users/" + pathEsc(id) + "/recover", "Button": "Send e-mail",
	})
}

func (p *Panel) userRecover(c *Ctx) {
	id := c.R.PathValue("id")
	res := c.call(http.MethodPost, c.api("auth/users/"+pathEsc(id)+"/recover"), nil)
	if !res.OK() {
		msg := res.Message()
		if strings.Contains(msg, "SMTP is not configured") {
			msg += ". Set it up under Emails > SMTP Settings."
		}
		c.FragStatus(http.StatusUnprocessableEntity, "#ur-form", "outerHTML", "auth_users", "confirm-form", map[string]any{
			"ID": "ur", "Body": "The e-mail was not sent.", "Action": c.R.URL.Path, "Button": "Send e-mail", "Err": msg})
		return
	}
	c.Flash("Recovery e-mail sent.")
	c.Redirect(c.currentURL(p.usersListURL(c)))
}
