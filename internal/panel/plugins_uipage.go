package panel

// Server-driven plugin pages: the panel asks the admin API to run the
// plugin's ui function (POST .../plugins/{id}/ui/{page}) and draws the
// validated answer with the shared renderer (plugins_ui.go). A click or a
// submit posts here; the answer swaps the content region of the page. The
// state of the page comes back signed by the server; the panel only carries it.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var uiNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// uiRootView is the content region of a server-driven page.
type uiRootView struct {
	U       *uiCtx
	Nodes   []*uiNode
	Err     *Banner
	Refresh int
}

// uiAnswerJSON is the answer of the ui route.
type uiAnswerJSON struct {
	UI       int               `json:"ui"`
	Title    string            `json:"title"`
	Blocks   []any             `json:"blocks"`
	State    string            `json:"state"`
	Refresh  int               `json:"refresh"`
	Redirect string            `json:"redirect"`
	Close    bool              `json:"close"`
	Errors   map[string]string `json:"errors"`
	Toast    *struct {
		Tone string `json:"tone"`
		Text string `json:"text"`
	} `json:"toast"`
	Download *struct {
		Filename string `json:"filename"`
		Mime     string `json:"mime"`
		Text     string `json:"text"`
	} `json:"download"`
}

// userAccess reads what a plugin may read of auth.users from its permission list.
func userAccess(perms []string) (ids, emails bool) {
	for _, p := range perms {
		rest, ok := strings.CutPrefix(p, "read:auth.users")
		if !ok {
			continue
		}
		if rest == "" {
			return true, true
		}
		cols := strings.Split(strings.Trim(rest, "()"), ",")
		for _, c := range cols {
			switch strings.TrimSpace(c) {
			case "id":
				ids = true
			case "email":
				emails = true
			}
		}
	}
	return ids, ids && emails
}

// newUICtx prepares the shared state of a page of plugin id.
func (c *Ctx) newUICtx(id, pageID string, d *plDetail) *uiCtx {
	base := plBase(c.Proj.Ref, id)
	u := &uiCtx{Root: "ui-root", Post: base + "/pages/" + pathEsc(pageID) + "/_ui", Download: base + "/pages/" + pathEsc(pageID) + "/_download",
		CSRF: c.CSRF, PageURL: func(pg string) string { return base + "/pages/" + pathEsc(pg) }}
	if d != nil {
		if ids, emails := userAccess(d.Permissions); ids {
			u.Users, u.Emails = base+"/_users", emails
		}
	}
	return u
}

// uiCall runs the ui function through the admin API.
func (c *Ctx) uiCall(id, pageID string, req map[string]any) (*uiAnswerJSON, *Banner) {
	res := c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/ui/"+pathEsc(pageID)), req)
	if !res.OK() {
		return nil, &Banner{Kind: "error", Title: "The plugin page could not be shown.", Detail: res.Message()}
	}
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	var ans uiAnswerJSON
	if err := dec.Decode(&ans); err != nil {
		return nil, &Banner{Kind: "error", Title: "Could not read the answer of the plugin.", Detail: err.Error()}
	}
	return &ans, nil
}

// uiRoot builds the content region from an answer (or an error).
func uiRoot(u *uiCtx, ans *uiAnswerJSON, bn *Banner) *uiRootView {
	rv := &uiRootView{U: u, Err: bn}
	if ans != nil {
		u.Errors, u.Close = ans.Errors, ans.Close
		if ans.State != "" {
			u.State = ans.State
		}
		rv.Nodes = u.nodes(ans.Blocks)
		if ans.Refresh >= 3 && ans.Refresh <= 300 {
			rv.Refresh = ans.Refresh
		}
	}
	return rv
}

// pluginUIPage: GET /plugins/{id}/pages/{page} of a page a ui function draws.
func (p *Panel) pluginUIPage(c *Ctx, d *plDetail, pg plPage) {
	id := c.R.PathValue("id")
	u := c.newUICtx(id, pg.ID, d)
	ans, bn := c.uiCall(id, pg.ID, map[string]any{})
	pv := &plPageView{Ref: c.Proj.Ref, ID: id, Base: plBase(c.Proj.Ref, id), PageID: pg.ID, Title: pg.Title, Name: d.Name,
		UI: uiRoot(u, ans, bn)}
	v := p.plView(c, pg.Title+" - "+id+" - Plugins", pg.Title)
	v.Data = pv
	c.Render("plugins_page", v)
}

// uiFormValues reads the values of an action: the JSON of _values, then the
// fields. A field name says how to read it: s:text, n:number, b:toggle,
// m:list, j:json. A field whose JSON does not parse is an error, not a value.
func uiFormValues(form url.Values) (map[string]any, map[string]string) {
	values, errs := map[string]any{}, map[string]string{}
	if raw := form.Get("_values"); raw != "" {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var v map[string]any
		if dec.Decode(&v) == nil {
			for k, x := range v {
				if uiNameRe.MatchString(k) {
					values[k] = x
				}
			}
		}
	}
	for key, vals := range form {
		kind, name, ok := strings.Cut(key, ":")
		if !ok || !uiNameRe.MatchString(name) || len(vals) == 0 {
			continue
		}
		last := vals[len(vals)-1]
		switch kind {
		case "s":
			values[name] = vals[0]
		case "n":
			t := strings.TrimSpace(vals[0])
			if t == "" {
				values[name] = nil
			} else if json.Valid([]byte(t)) && (t[0] == '-' || t[0] >= '0' && t[0] <= '9') {
				values[name] = json.Number(t)
			} else {
				errs[name] = "Enter a number."
			}
		case "b":
			values[name] = last == "true"
		case "m":
			values[name] = vals
		case "j":
			t := strings.TrimSpace(vals[0])
			if t == "" {
				values[name] = nil
			} else if json.Valid([]byte(t)) {
				values[name] = json.RawMessage(t)
			} else {
				var x any
				err := json.Unmarshal([]byte(t), &x)
				errs[name] = "Not valid JSON: " + strings.TrimPrefix(err.Error(), "json: ")
			}
		}
	}
	return values, errs
}

// pluginUIAction: POST /plugins/{id}/pages/{page}/_ui runs an action (or,
// with no _action, draws the page again) and answers the content region.
func (p *Panel) pluginUIAction(c *Ctx) {
	id, pageID := c.R.PathValue("id"), c.R.PathValue("page")
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 64<<10)
	if err := c.R.ParseForm(); err != nil {
		c.Text(http.StatusRequestEntityTooLarge, "The form is larger than 64 KB.")
		return
	}
	form := c.R.PostForm
	d, res := c.loadPlugin(id)
	u := c.newUICtx(id, pageID, d)
	u.State, u.Sent = form.Get("_state"), form
	if res != nil {
		c.Frag("plugins_page", "ui-root", uiRoot(u, nil, apiError("Could not load the plugin.", res)))
		return
	}
	action, target := form.Get("_action"), form.Get("_target")
	values, badJSON := uiFormValues(form)
	req := map[string]any{"state": form.Get("_state")}
	if action != "" && len(badJSON) == 0 {
		req["action"], req["values"] = action, values
		if uiNameRe.MatchString(target) {
			req["target"] = target
		}
	}
	ans, bn := c.uiCall(id, pageID, req)
	if bn != nil {
		c.Toast(bn.Detail, true)
		c.Frag("plugins_page", "ui-root", uiRoot(u, nil, bn))
		return
	}
	if ans.Redirect != "" && len(badJSON) == 0 {
		if ans.Toast != nil {
			c.Flash(ans.Toast.Text)
		}
		c.Redirect(u.PageURL(ans.Redirect))
		return
	}
	if len(badJSON) > 0 {
		// The function drew the page again without the action; show the JSON errors in the form that was sent.
		if ans.Errors == nil {
			ans.Errors = map[string]string{}
		}
		for k, v := range badJSON {
			ans.Errors[k] = v
		}
		ans.Toast, ans.Close = nil, false
	}
	if len(ans.Errors) > 0 && uiNameRe.MatchString(target) {
		u.Form = target
	}
	if ans.Toast != nil && ans.Toast.Text != "" {
		c.Toast(ans.Toast.Text, ans.Toast.Tone == "danger")
	}
	c.Frag("plugins_page", "ui-root", uiRoot(u, ans, nil))
}

// pluginUIDownload: POST /plugins/{id}/pages/{page}/_download (a plain form)
// runs the action of a download block and answers its file.
func (p *Panel) pluginUIDownload(c *Ctx) {
	id, pageID := c.R.PathValue("id"), c.R.PathValue("page")
	page := plBase(c.Proj.Ref, id) + "/pages/" + pathEsc(pageID)
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 64<<10)
	_ = c.R.ParseForm()
	form := c.R.PostForm
	action, target := form.Get("_action"), form.Get("_target")
	values, _ := uiFormValues(form)
	req := map[string]any{"state": form.Get("_state"), "action": action, "values": values}
	if uiNameRe.MatchString(target) {
		req["target"] = target
	}
	ans, bn := c.uiCall(id, pageID, req)
	switch {
	case bn != nil:
		c.Flash("Download failed: " + bn.Detail)
	case ans.Download == nil:
		c.Flash("The plugin sent no file.")
	default:
		dl := ans.Download
		h := c.W.Header()
		h.Set("Content-Type", dl.Mime+"; charset=utf-8")
		// The server checked the name: [A-Za-z0-9._-] only.
		h.Set("Content-Disposition", `attachment; filename="`+dl.Filename+`"`)
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		c.W.WriteHeader(http.StatusOK)
		_, _ = c.W.Write([]byte(dl.Text))
		return
	}
	http.Redirect(c.W, c.R, page, http.StatusSeeOther)
}

// uiUserOption is one hit of the user picker.
type uiUserOption struct{ ID, Email string }

// pluginUsers: GET /plugins/{id}/_users?<field>=<text> answers the options of a user picker.
func (p *Panel) pluginUsers(c *Ctx) {
	id := c.R.PathValue("id")
	q := c.Q("q")
	for k, v := range c.R.URL.Query() {
		if strings.HasPrefix(k, "s:") && len(v) > 0 {
			q = v[0]
		}
	}
	var out struct {
		Users []struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"users"`
	}
	opts := []uiUserOption{}
	if bn := c.get(c.plAPI(pathEsc(id)+"/users?q="+url.QueryEscape(q)), &out); bn == nil {
		for _, h := range out.Users {
			opts = append(opts, uiUserOption{ID: h.ID, Email: h.Email})
		}
	}
	c.Frag("plugins_page", "ui-user-options", opts)
}
