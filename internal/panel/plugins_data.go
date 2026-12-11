package panel

// Answers of the plugin admin API (/api/admin/projects/{ref}/plugins,
// /api/admin/plugins/catalog) as the panel reads them.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

type plRecord struct {
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	Status      string     `json:"status"`
	Disabled    bool       `json:"disabled"`
	Orphaned    bool       `json:"data_orphaned"`
	Error       string     `json:"error"`
	HealthOK    *bool      `json:"health_ok"`
	HealthError string     `json:"health_error"`
	HealthAt    *time.Time `json:"health_at"`
	InstalledAt time.Time  `json:"installed_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// StatusKind is the badge kind of a status.
func (r plRecord) StatusKind() string { return statusKind(r.Status) }

func statusKind(s string) string {
	switch s {
	case "installed":
		return "ok"
	case "needs-setup", "orphaned":
		return "warn"
	case "error":
		return "danger"
	}
	return ""
}

// Health is ok, bad or unknown (never checked).
func (r plRecord) Health() string {
	switch {
	case r.HealthOK == nil:
		return "unknown"
	case *r.HealthOK:
		return "ok"
	}
	return "bad"
}

// HealthDot is the dot class of the health state.
func (r plRecord) HealthDot() string {
	return map[string]string{"ok": "running", "bad": "error", "unknown": "unknown"}[r.Health()]
}

func (r plRecord) HealthText() string {
	switch r.Health() {
	case "ok":
		return "Healthy"
	case "bad":
		return "Not healthy"
	}
	return "Not checked"
}

func (r plRecord) Updated() string     { return relTime(r.UpdatedAt) }
func (r plRecord) UpdatedFull() string { return fmtTime(r.UpdatedAt) }

type plItem struct {
	plRecord
	Name           string   `json:"name"`
	Summary        string   `json:"summary"`
	Functions      []string `json:"functions"`
	MissingSecrets []string `json:"missing_secrets"`
	Pages          []plPage `json:"pages"`
	UpdateTo       string   `json:"-"` // a newer catalog version
}

type plField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Help     string   `json:"help"`
	Default  any      `json:"default"`
	Min      *float64 `json:"min"`
	Max      *float64 `json:"max"`
	Options  []string `json:"options"`
	Required bool     `json:"required"`
}

type plFunction struct {
	Slug      string `json:"slug"`
	VerifyJWT *bool  `json:"verify_jwt"`
	UI        bool   `json:"ui"`
}

func (f plFunction) JWT() bool { return f.VerifyJWT == nil || *f.VerifyJWT }

type plCron struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	SQL      string `json:"sql"`
	Function string `json:"function"`
}

type plRequire struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Optional bool   `json:"optional"`
}

type plTrigger struct {
	Table  string   `json:"table"`
	Events []string `json:"events"`
	Run    string   `json:"run"`
}

type plStatItem struct {
	Label string `json:"label"`
	SQL   string `json:"sql"`
}

type plBlockDef struct {
	Type     string       `json:"type"`
	Items    []plStatItem `json:"items"`
	Source   string       `json:"source"`
	Columns  []string     `json:"columns"`
	PageSize int          `json:"page_size"`
	Text     string       `json:"text"`
	Level    string       `json:"level"`
}

type plPage struct {
	ID       string       `json:"id"`
	Title    string       `json:"title"`
	Function string       `json:"function"`
	Blocks   []plBlockDef `json:"blocks"`
}

type plManifest struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Summary     string       `json:"summary"`
	Kilerstack  string       `json:"kilerstack"`
	Requires    []plRequire  `json:"requires"`
	Permissions []string     `json:"permissions"`
	Settings    []plField    `json:"settings"`
	Secrets     []plField    `json:"secrets"`
	Functions   []plFunction `json:"functions"`
	Cron        []plCron     `json:"cron"`
	Triggers    []plTrigger  `json:"triggers"`
	Exports     []string     `json:"exports"`
	UI          *struct {
		Pages []plPage `json:"pages"`
	} `json:"ui"`
	Health string `json:"health"`
}

// uses lists the plugins whose exports this one calls, as uses:<id>[(optional)].
func (m *plManifest) uses() []string {
	var out []string
	for _, r := range m.Requires {
		u := "uses:" + r.ID
		if r.Optional {
			u += "(optional)"
		}
		out = append(out, u)
	}
	return out
}

// Pages are the UI pages of the manifest.
func (m *plManifest) Pages() []plPage {
	if m == nil || m.UI == nil {
		return nil
	}
	return m.UI.Pages
}

// plResult is an install or update answer (dry run or done).
type plResult struct {
	ID             string      `json:"id"`
	Version        string      `json:"version"`
	Status         string      `json:"status"`
	DryRun         bool        `json:"dry_run"`
	Permissions    []string    `json:"permissions"`
	NewPermissions []string    `json:"new_permissions"`
	Functions      []string    `json:"functions"`
	Cron           []string    `json:"cron"`
	Triggers       []string    `json:"triggers"`
	Exports        []string    `json:"exports"`
	Uses           []string    `json:"uses"`
	Migrations     []string    `json:"migrations"`
	MissingSecrets []string    `json:"missing_secrets"`
	Notes          []string    `json:"notes"`
	Name           string      `json:"name"`
	Summary        string      `json:"summary"`
	Manifest       *plManifest `json:"manifest"`
	Readme         string      `json:"readme"`
}

type plSetting struct {
	plField
	Value     any  `json:"value"`
	IsDefault bool `json:"is_default"`
}

type plSecret struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Help     string `json:"help"`
	Required bool   `json:"required"`
	Env      string `json:"env"`
	IsSet    bool   `json:"is_set"`
}

type plFn struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	VerifyJWT bool   `json:"verify_jwt"`
	UI        bool   `json:"ui"`
}

type plMigration struct {
	File      string    `json:"file"`
	Checksum  string    `json:"checksum"`
	AppliedAt time.Time `json:"applied_at"`
}

type plGrant struct {
	Object     string   `json:"object"`
	Kind       string   `json:"kind"`
	Privileges []string `json:"privileges"`
	Columns    []string `json:"columns"`
}

type plDetail struct {
	Plugin         plRecord      `json:"plugin"`
	Name           string        `json:"name"`
	Summary        string        `json:"summary"`
	Manifest       plManifest    `json:"manifest"`
	Permissions    []string      `json:"permissions"`
	Schema         string        `json:"schema"`
	Login          string        `json:"login"`
	Grants         []plGrant     `json:"grants"`
	Functions      []plFn        `json:"functions"`
	Settings       []plSetting   `json:"settings"`
	Secrets        []plSecret    `json:"secrets"`
	MissingSecrets []string      `json:"missing_secrets"`
	Migrations     []plMigration `json:"migrations"`
}

type plCatEntry struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Version         string   `json:"version"`
	Summary         string   `json:"summary"`
	Permissions     []string `json:"permissions"`
	SHA256          string   `json:"sha256"`
	Size            int64    `json:"size"`
	Source          string   `json:"source"`
	Installed       string   `json:"installed_version"`
	Status          string   `json:"status"`
	UpdateAvailable bool     `json:"update_available"`
}

func (e plCatEntry) Perms() []permLabel { return permissionLabels(e.Permissions) }

type plSource struct {
	Kind    string `json:"kind"`
	Where   string `json:"where"`
	Plugins int    `json:"plugins"`
	Error   string `json:"error"`
}

type plCatalog struct {
	Plugins          []plCatEntry `json:"plugins"`
	Sources          []plSource   `json:"sources"`
	FunctionsBuiltin bool         `json:"functions_builtin"`
}

// ---- loaders ----

func (c *Ctx) plAPI(rest string) string {
	if rest == "" || strings.HasPrefix(rest, "?") {
		return c.api("plugins" + rest)
	}
	return c.api("plugins/" + rest)
}

func (c *Ctx) loadPlugins() ([]plItem, *Banner) {
	var out struct {
		Plugins []plItem `json:"plugins"`
	}
	if bn := c.get(c.plAPI(""), &out); bn != nil {
		bn.Title = "Could not load the plugins."
		return nil, bn
	}
	return out.Plugins, nil
}

func (c *Ctx) loadCatalog() (*plCatalog, *Banner) {
	var out plCatalog
	if bn := c.get("/api/admin/plugins/catalog?ref="+urlQ(c.Proj.Ref), &out); bn != nil {
		bn.Title = "Could not load the plugin catalog."
		return nil, bn
	}
	return &out, nil
}

func (c *Ctx) loadPlugin(id string) (*plDetail, *admin.Result) {
	res := c.call(http.MethodGet, c.plAPI(pathEsc(id)), nil)
	if !res.OK() {
		return nil, res
	}
	var d plDetail
	if err := res.JSON(&d); err != nil {
		return nil, &admin.Result{Status: http.StatusBadGateway, Body: []byte(`{"message":"` + jsonEsc(err.Error()) + `"}`)}
	}
	return &d, nil
}

func jsonEsc(s string) string {
	b, _ := json.Marshal(s)
	return strings.Trim(string(b), `"`)
}

// apiError is a plain-language error of an admin answer: a title for what
// failed and the API's message as the detail.
func apiError(title string, res *admin.Result) *Banner {
	msg := res.Message()
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", res.Status)
	}
	return &Banner{Kind: "error", Title: title, Detail: msg}
}

// valueText is how a setting value appears in a form field.
func valueText(v any, typ string) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	if typ == "json" {
		b, _ := json.MarshalIndent(v, "", "  ")
		return string(b)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func numAttr(f *float64) string {
	if f == nil {
		return ""
	}
	return strconv.FormatFloat(*f, 'f', -1, 64)
}
