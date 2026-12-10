package panel

import (
	"net/http"
	"regexp"
	"strings"
	"time"
)

type secretRow struct {
	Name      string     `json:"name"`
	Digest    string     `json:"digest"`
	UpdatedAt *time.Time `json:"updated_at"`
	Functions []string   `json:"functions"` // empty: every function that is not isolated
	Updated   string     `json:"-"`
	Full      string     `json:"-"`
}

type defaultSecret struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
}

type secretsData struct {
	Ref      string
	Secrets  []secretRow
	Defaults []defaultSecret
	Form     *secretForm
	Banner   *Banner
}

type secretPair struct {
	Name, Value string
	Err         string
}

type secretForm struct {
	Ref     string
	Rows    []secretPair
	Env     string
	Err     string
	Saved   bool
	OpenEnv bool
	Replace string // name that "Replace value" prefilled
}

var secretNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func (p *Panel) loadSecrets(c *Ctx, d *secretsData) *Banner {
	var out struct {
		Secrets  []secretRow     `json:"secrets"`
		Defaults []defaultSecret `json:"defaults"`
	}
	if bn := c.get(c.api("functions/secrets/meta"), &out); bn != nil {
		bn.Title = "Could not load the secrets."
		return bn
	}
	for i := range out.Secrets {
		s := &out.Secrets[i]
		if s.UpdatedAt != nil {
			s.Updated, s.Full = relTime(*s.UpdatedAt), fmtTime(*s.UpdatedAt)
		}
	}
	d.Secrets, d.Defaults = out.Secrets, out.Defaults
	return nil
}

func (p *Panel) secretsPage(c *Ctx) {
	v := c.newView("Secrets - Edge Functions", "functions")
	v.Crumb, v.Section = "Secrets", "functions"
	d := &secretsData{Ref: c.Proj.Ref, Form: &secretForm{Ref: c.Proj.Ref, Rows: []secretPair{{}}}}
	d.Banner = p.loadSecrets(c, d)
	v.Banner = d.Banner
	v.Data = d
	c.Render("functions_secrets", v)
}

// secretList answers the refresh after a change (target #secret-list).
func (p *Panel) secretList(c *Ctx) {
	d := &secretsData{Ref: c.Proj.Ref}
	d.Banner = p.loadSecrets(c, d)
	c.Frag("functions_secrets", "fn-secret-list", d)
}

// secretFormFrag gives a fresh form, optionally prefilled with a name to replace.
func (p *Panel) secretFormFrag(c *Ctx) {
	f := &secretForm{Ref: c.Proj.Ref, Rows: []secretPair{{Name: c.Q("name")}}, Replace: c.Q("name")}
	c.Frag("functions_secrets", "fn-secret-form", f)
}

// parseEnv reads KEY=value lines (a pasted .env file).
func parseEnv(text string) (map[string]string, []string) {
	out := map[string]string{}
	var order []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		if _, seen := out[k]; !seen {
			order = append(order, k)
		}
		out[k] = v
	}
	return out, order
}

// secretSave takes rows (sn[], sv[]) and an optional pasted .env text. Legacy
// single fields name and value work too.
func (p *Panel) secretSave(c *Ctx) {
	_ = c.R.ParseForm()
	f := &secretForm{Ref: c.Proj.Ref, Env: c.Raw("env")}
	names, values := c.R.PostForm["sn"], c.R.PostForm["sv"]
	// The first version of this screen posted name and value from a dialog. Keep
	// that contract: it answers 204 and closes the dialog.
	legacy := len(names) == 0 && c.R.PostForm.Has("name")
	if legacy {
		names, values = []string{c.F("name")}, []string{c.Raw("value")}
	}
	set := map[string]string{}
	bad := false
	for i, n := range names {
		n = strings.TrimSpace(n)
		v := ""
		if i < len(values) {
			v = values[i]
		}
		row := secretPair{Name: n}
		if n == "" && strings.TrimSpace(v) == "" {
			continue
		}
		switch {
		case strings.HasPrefix(strings.ToUpper(n), "SUPABASE_"):
			row.Err = "Reserved name. Names that start with SUPABASE_ are built in."
		case !secretNameRe.MatchString(n):
			row.Err = "Use A-Z, 0-9 and _, and start with a letter."
		case v == "":
			row.Err = "Enter a value for " + n + "."
		default:
			set[n] = v
		}
		if row.Err != "" {
			bad = true
		}
		f.Rows = append(f.Rows, row) // the value is not sent back
	}
	if strings.TrimSpace(f.Env) != "" {
		kv, order := parseEnv(f.Env)
		f.OpenEnv = true
		if len(order) == 0 {
			f.Err = "No KEY=value lines found in the pasted text."
			bad = true
		}
		for _, k := range order {
			switch {
			case strings.HasPrefix(strings.ToUpper(k), "SUPABASE_"):
				f.Err = k + " is a reserved name. Names that start with SUPABASE_ are built in."
				bad = true
			case !secretNameRe.MatchString(k):
				f.Err = k + ": use A-Z, 0-9 and _, and start with a letter."
				bad = true
			case kv[k] == "":
				f.Err = "Enter a value for " + k + "."
				bad = true
			default:
				set[k] = kv[k]
			}
		}
	}
	if !bad && len(set) == 0 {
		f.Err = "Enter at least one name and value."
		bad = true
	}
	if !bad {
		res := c.call(http.MethodPut, c.api("functions/secrets"), map[string]any{"set": set})
		if !res.OK() {
			f.Err = res.Message()
			bad = true
		}
	}
	if bad {
		if len(f.Rows) == 0 {
			f.Rows = []secretPair{{}}
		}
		c.FragStatus(http.StatusUnprocessableEntity, "#secret-form", "outerHTML", "functions_secrets", "fn-secret-form", f)
		return
	}
	c.Trigger("refreshSecrets", "")
	c.Toast("Saved "+plural2(len(set))+". Functions use the new values on the next request.", false)
	if legacy {
		c.Trigger("closeModal", "")
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Frag("functions_secrets", "fn-secret-form", &secretForm{Ref: c.Proj.Ref, Rows: []secretPair{{}}, Saved: true})
}

func plural2(n int) string {
	if n == 1 {
		return "1 secret"
	}
	return itoa(n) + " secrets"
}

func (p *Panel) secretDeleteDialog(c *Ctx) {
	c.Frag("functions_secrets", "fn-secret-delete-dialog", map[string]any{"Ref": c.Proj.Ref, "Name": c.Q("name"), "Err": ""})
}

func (p *Panel) secretDelete(c *Ctx) {
	name := c.F("name")
	res := c.call(http.MethodPut, c.api("functions/secrets"), map[string]any{"delete": []string{name}})
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#secret-delete-form", "outerHTML", "functions_secrets", "fn-secret-delete-form",
			map[string]any{"Ref": c.Proj.Ref, "Name": name, "Err": res.Message()})
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("refreshSecrets", "")
	c.Toast("Secret "+name+" deleted.", false)
	c.W.WriteHeader(http.StatusNoContent)
}
