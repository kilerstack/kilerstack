package panel

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
)

// ---- General ----

type generalData struct {
	Ref, Name, URL string
	Created        time.Time
	Status         string
	Images         map[string]string
	Err            string
	Saved          bool
	Instance       string
}

func (c *Ctx) imageTags() map[string]string {
	var info struct {
		Images map[string]string `json:"images"`
	}
	if res := c.call(http.MethodGet, "/api/admin/instance", nil); res.OK() {
		_ = res.JSON(&info)
	}
	return info.Images
}

func (p *Panel) settingsGeneral(c *Ctx) {
	pr := c.Proj
	v := c.newView("General - Settings", "settings")
	v.Crumb = "General"
	v.Data = &generalData{Ref: pr.Ref, Name: pr.Name, URL: p.a.Manager.ProjectURL(pr.Ref), Created: pr.CreatedAt,
		Status: displayStatus(pr.Status), Images: c.imageTags(), Instance: p.a.Cfg.Instance}
	c.Render("settings_general", v)
}

// settingsRename saves the project name. The card answers itself.
func (p *Panel) settingsRename(c *Ctx) {
	pr := c.Proj
	d := &generalData{Ref: pr.Ref, Name: c.F("name"), Created: pr.CreatedAt, URL: p.a.Manager.ProjectURL(pr.Ref)}
	if d.Name == "" || len([]rune(d.Name)) > 64 {
		d.Err = "Enter a name of 1 to 64 characters."
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "settings_general", "name-card", d)
		return
	}
	res := c.call(http.MethodPatch, "/api/admin/projects/"+pathEsc(pr.Ref), map[string]string{"name": d.Name})
	if !res.OK() {
		d.Err = res.Message()
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "settings_general", "name-card", d)
		return
	}
	d.Saved = true
	c.Toast("Project name saved.", false)
	c.Frag("settings_general", "name-card", d)
}

// settingsStopDialog asks before a stop: apps that use the project fail.
func (p *Panel) settingsStopDialog(c *Ctx) {
	c.Frag("settings_general", "stop-dialog", map[string]string{"Ref": c.Proj.Ref, "Name": c.Proj.Name})
}

// settingsRestart stops and starts the containers of one project.
func (p *Panel) settingsRestart(c *Ctx) {
	ref := c.Ref()
	res := c.call(http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/stop", nil)
	if res.OK() {
		res = c.call(http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/start", nil)
	}
	if !res.OK() {
		c.Toast("Restart failed: "+res.Message(), true)
	} else {
		c.Toast("Project "+c.Proj.Name+" restarted.", false)
	}
	c.W.WriteHeader(http.StatusNoContent)
}

// ---- Infrastructure ----

func (p *Panel) settingsInfra(c *Ctx) {
	v := c.newView("Infrastructure - Settings", "settings")
	v.Crumb = "Infrastructure"
	v.Data = map[string]any{"Ref": c.Proj.Ref, "Images": c.imageTags(), "Instance": p.a.Cfg.Instance}
	c.Render("settings_infra", v)
}

func (p *Panel) settingsInfraBody(c *Ctx) {
	c.Frag("settings_infra", "infra-body", c.infraFor(c.Proj.Ref))
}

// ---- Data API ----

type dataAPIData struct {
	Ref        string
	Schemas    []dataSchema
	MaxRows    string
	ExtraPath  string
	Pool       int
	Err        string
	Saved      bool
	APIURL     string
	Restarting bool
}

type dataSchema struct {
	Name    string
	Tables  int
	Checked bool
	System  bool
}

const (
	defSchemas   = "public"
	defMaxRows   = "1000"
	defExtraPath = "public,extensions"
)

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (p *Panel) loadDataAPI(c *Ctx) *dataAPIData {
	d := &dataAPIData{Ref: c.Proj.Ref, MaxRows: defMaxRows, ExtraPath: defExtraPath, Pool: config.PostgRESTPool, APIURL: p.a.Manager.ProjectURL(c.Proj.Ref) + "/rest/v1/"}
	selected := splitList(defSchemas)
	var env struct {
		Env []struct{ Key, Value string } `json:"env"`
	}
	if res := c.call(http.MethodGet, c.api("env/rest"), nil); res.OK() && res.JSON(&env) == nil {
		for _, e := range env.Env {
			switch e.Key {
			case "PGRST_DB_SCHEMAS":
				selected = splitList(e.Value)
			case "PGRST_DB_MAX_ROWS":
				d.MaxRows = e.Value
			case "PGRST_DB_EXTRA_SEARCH_PATH":
				d.ExtraPath = e.Value
			}
		}
	}
	var sc struct {
		Schemas []struct {
			Name   string `json:"name"`
			System bool   `json:"system"`
			Tables int    `json:"tables"`
		} `json:"schemas"`
	}
	if res := c.call(http.MethodGet, c.api("db/schemas"), nil); res.OK() && res.JSON(&sc) == nil {
		have := map[string]bool{}
		for _, s := range sc.Schemas {
			have[s.Name] = true
			d.Schemas = append(d.Schemas, dataSchema{Name: s.Name, Tables: s.Tables, System: s.System, Checked: has(selected, s.Name)})
		}
		for _, n := range selected { // a schema in the setting that no longer exists stays visible
			if !have[n] {
				d.Schemas = append(d.Schemas, dataSchema{Name: n, Checked: true})
			}
		}
	}
	return d
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (p *Panel) settingsDataAPI(c *Ctx) {
	v := c.newView("Data API - Settings", "settings")
	v.Crumb = "Data API"
	v.Data = p.loadDataAPI(c)
	c.Render("settings_dataapi", v)
}

// settingsDataAPISave writes PGRST_DB_SCHEMAS, PGRST_DB_MAX_ROWS and
// PGRST_DB_EXTRA_SEARCH_PATH to project_env (scope rest). The admin API
// restarts PostgREST and puts the old values back when it does not come up.
func (p *Panel) settingsDataAPISave(c *Ctx) {
	_ = c.R.ParseForm()
	d := p.loadDataAPI(c)
	schemas := c.R.PostForm["schemas"]
	valid := map[string]bool{}
	for _, s := range d.Schemas {
		valid[s.Name] = true
	}
	var chosen []string
	for _, s := range schemas {
		if valid[s] && !has(chosen, s) {
			chosen = append(chosen, s)
		}
	}
	for i := range d.Schemas {
		d.Schemas[i].Checked = has(chosen, d.Schemas[i].Name)
	}
	d.MaxRows, d.ExtraPath = c.F("max_rows"), c.F("extra_path")
	fail := func(msg string) {
		d.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "settings_dataapi", "dataapi-card", d)
	}
	if len(chosen) == 0 {
		fail("Expose at least one schema.")
		return
	}
	if n, err := strconv.Atoi(d.MaxRows); err != nil || n < 1 || n > 1000000 {
		fail("Max rows must be a number from 1 to 1,000,000.")
		return
	}
	extra := splitList(d.ExtraPath)
	for _, e := range extra {
		if !identRe.MatchString(e) {
			fail("Extra search path: " + e + " is not a valid schema name.")
			return
		}
	}
	if len(extra) == 0 {
		fail("Extra search path needs at least one schema (for example public).")
		return
	}
	d.ExtraPath = strings.Join(extra, ",")
	res := c.call(http.MethodPut, c.api("env/rest"), map[string]any{"set": map[string]string{
		"PGRST_DB_SCHEMAS":           strings.Join(chosen, ","),
		"PGRST_DB_MAX_ROWS":          d.MaxRows,
		"PGRST_DB_EXTRA_SEARCH_PATH": d.ExtraPath,
	}})
	if !res.OK() {
		fail(res.Message())
		return
	}
	d.Saved = true
	c.Toast("Data API settings saved. PostgREST restarted.", false)
	c.Frag("settings_dataapi", "dataapi-card", d)
}

// ---- API Keys ----

func (p *Panel) settingsKeys(c *Ctx) {
	v := c.newView("API Keys - Settings", "settings")
	v.Crumb = "API Keys"
	v.Data = map[string]any{"Ref": c.Proj.Ref, "URL": p.a.Manager.ProjectURL(c.Proj.Ref), "Name": c.Proj.Name}
	c.Render("settings_keys", v)
}

// ---- JWT ----

type jwtInfo struct {
	Ref, Alg, Issuer, Audience string
	IssuedAt, Expires          string
	ExpiresIn                  string
	Roles                      []string
	SecretSet                  bool
	Lifetime                   string
}

// claimsOf reads the payload of a JWT without checking it (the panel made the
// token itself). Nothing secret is in a payload.
func claimsOf(tok string) map[string]any {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func headerAlg(tok string) string {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return ""
	}
	var h struct{ Alg string }
	_ = json.Unmarshal(b, &h)
	return h.Alg
}

func (p *Panel) settingsJWT(c *Ctx) {
	pr := c.Proj
	v := c.newView("JWT Keys - Settings", "settings")
	v.Crumb = "JWT"
	info := &jwtInfo{Ref: pr.Ref, Alg: headerAlg(pr.AnonKey), Audience: "authenticated", SecretSet: pr.JWTSecret != ""}
	if info.Alg == "" {
		info.Alg = "HS256"
	}
	info.Issuer = p.a.Manager.ProjectURL(pr.Ref) + "/auth/v1"
	cl := claimsOf(pr.AnonKey)
	if f, ok := cl["iat"].(float64); ok {
		info.IssuedAt = time.Unix(int64(f), 0).Local().Format("2006-01-02")
	}
	if f, ok := cl["exp"].(float64); ok {
		exp := time.Unix(int64(f), 0)
		info.Expires = exp.Local().Format("2006-01-02")
		info.ExpiresIn = fmt.Sprintf("%.0f years", time.Until(exp).Hours()/24/365)
	}
	if cl != nil {
		if iss, ok := cl["iss"].(string); ok {
			info.Lifetime = "issued by " + iss
		}
	}
	info.Roles = []string{"anon", "service_role"}
	v.Data = info
	c.Render("settings_jwt", v)
}

// ---- Database ----

type dbSettings struct {
	Ref, Host, Port, DB, User string
	PostgRESTPool, GoTruePool int
	Conns, MaxConns           int
	DBBytes                   int64
	Image                     string
	Direct                    string
	Open                      bool
}

func (p *Panel) settingsDatabase(c *Ctx) {
	pr := c.Proj
	v := c.newView("Database - Settings", "settings")
	v.Crumb = "Database"
	cfg := p.a.Cfg
	d := &dbSettings{Ref: pr.Ref, Host: "127.0.0.1", Port: strconv.Itoa(cfg.DBPort()), DB: pr.DBName, User: "supabase_admin",
		PostgRESTPool: config.PostgRESTPool, GoTruePool: config.GoTruePool, Image: c.imageTags()["postgres"], Direct: p.directString(pr)}
	var st statsReply
	if res := c.call(http.MethodGet, "/api/admin/stats", nil); res.OK() && res.JSON(&st) == nil {
		d.Conns, d.MaxConns = st.Connections.Used, st.Connections.Max
		d.DBBytes = st.Projects[pr.Ref].DBBytes
	}
	v.Data = d
	c.Render("settings_database", v)
}

// ---- Vault ----

type vaultSecret struct {
	ID, Name, Description string
	UpdatedAt             time.Time
}

type vaultData struct {
	Ref       string
	Installed bool
	Secrets   []vaultSecret
	Functions []string
	Err       string
}

func (p *Panel) settingsVault(c *Ctx) {
	v := c.newView("Vault - Settings", "settings")
	v.Crumb = "Vault"
	d := &vaultData{Ref: c.Proj.Ref}
	var vr struct {
		Installed bool   `json:"installed"`
		Error     string `json:"error"`
		Secrets   []struct {
			ID          string    `json:"id"`
			Name        string    `json:"name"`
			Description string    `json:"description"`
			UpdatedAt   time.Time `json:"updated_at"`
		} `json:"secrets"`
	}
	if res := c.call(http.MethodGet, c.api("db/vault"), nil); res.OK() && res.JSON(&vr) == nil {
		d.Installed, d.Err = vr.Installed, vr.Error
		for _, s := range vr.Secrets {
			d.Secrets = append(d.Secrets, vaultSecret{ID: s.ID, Name: s.Name, Description: s.Description, UpdatedAt: s.UpdatedAt})
		}
	}
	var fs struct {
		Secrets []string `json:"secrets"`
	}
	if res := c.call(http.MethodGet, c.api("functions/secrets"), nil); res.OK() && res.JSON(&fs) == nil {
		d.Functions = fs.Secrets
		sort.Strings(d.Functions)
	}
	v.Data = d
	c.Render("settings_vault", v)
}
