package plugin

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/kilerstack/kilerstack/internal/cron"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/functions/runner"
)

var (
	settingKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	secretKeyRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,39}$`)
	cronNameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	pageIDRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	linkHostRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

// maxAllowLinks caps ui.allow_links.
const maxAllowLinks = 20

const (
	maxCronSQL  = 8 << 10
	maxBlockSQL = 4 << 10
)

// Validate checks every value of the manifest against the formats of the
// standard. It fills the parsed permissions. Each problem names the key.
func (m *Manifest) Validate() Problems {
	var ps Problems
	add := func(key, format string, a ...any) {
		ps = append(ps, Problem{File: ManifestFile, Key: key, Msg: fmt.Sprintf(format, a...)})
	}
	if m.Schema != 1 {
		add("schema", "must be 1 (the version of the standard this kilerstack knows); got %d", m.Schema)
	}
	if !ValidID(m.ID) {
		add("id", "%q is not a plugin id: 2-24 characters, [a-z][a-z0-9-], starts with a letter, no double or trailing -", m.ID)
	}
	if t := strings.TrimSpace(m.Name); t == "" || len(t) > 64 || hasControl(t) {
		add("name", "is required: 1-64 characters, one line")
	}
	if _, err := ParseVersion(m.Version); err != nil {
		add("version", "%v", err)
	}
	if t := strings.TrimSpace(m.Summary); t == "" || len(t) > 200 || hasControl(t) {
		add("summary", "is required: one line, at most 200 characters")
	}
	if m.Kilerstack != "" {
		if _, err := ParseRange(m.Kilerstack); err != nil {
			add("kilerstack", "%v", err)
		}
	}
	for i, r := range m.Requires {
		key := fmt.Sprintf("requires[%d]", i)
		if !ValidID(r.ID) {
			add(key+".id", "%q is not a plugin id", r.ID)
		} else if r.ID == m.ID {
			add(key+".id", "a plugin cannot require itself")
		}
		if r.Version != "" {
			if _, err := ParseRange(r.Version); err != nil {
				add(key+".version", "%v", err)
			}
		}
	}
	m.validatePerms(add)
	m.validateFields(add)
	m.validateFunctions(add)
	m.validateCron(add)
	m.validateTriggers(add)
	m.validateExports(add)
	m.validateUI(add)
	if m.Health != "" {
		if !safeRelPath(m.Health) || !strings.HasSuffix(m.Health, ".sql") {
			add("health", "%q must be a relative path to a .sql file inside the package", m.Health)
		}
	}
	return ps
}

type addFunc func(key, format string, a ...any)

func (m *Manifest) validatePerms(add addFunc) {
	m.perms = nil
	seen := map[string]bool{}
	nets := 0
	for i, s := range m.Permissions {
		key := fmt.Sprintf("permissions[%d]", i)
		p, err := ParsePermission(s)
		if err != nil {
			add(key, "%v", err)
			continue
		}
		if seen[p.String()] {
			add(key, "%s is listed twice", p)
			continue
		}
		seen[p.String()] = true
		if p.Kind == PermNet {
			if nets++; nets > runner.MaxNetHosts-1 {
				add(key, "at most %d net: hosts", runner.MaxNetHosts-1)
			}
		}
		m.perms = append(m.perms, p)
	}
}

func (m *Manifest) validateFields(add addFunc) {
	check := func(section string, list []Field, keyRe *regexp.Regexp, secret bool) {
		seen := map[string]bool{}
		for i, f := range list {
			key := fmt.Sprintf("%s[%d]", section, i)
			switch {
			case !keyRe.MatchString(f.Key) && secret:
				add(key+".key", "%q must match [A-Z][A-Z0-9_]{0,39} (it becomes part of an env name)", f.Key)
			case !keyRe.MatchString(f.Key):
				add(key+".key", "%q must match [a-z][a-z0-9_]{0,39}", f.Key)
			case secret && strings.HasPrefix(f.Key, "SETTING_"):
				add(key+".key", "secret keys cannot start with SETTING_ (that prefix is for settings in the env)")
			case seen[f.Key]:
				add(key+".key", "%s is listed twice", f.Key)
			}
			seen[f.Key] = true
			if t := strings.TrimSpace(f.Label); t == "" || len(t) > 80 || hasControl(t) {
				add(key+".label", "is required: one line, at most 80 characters")
			}
			if len(f.Help) > 500 {
				add(key+".help", "at most 500 characters")
			}
			if !slices.Contains(fieldTypes, f.Type) {
				add(key+".type", "%q is not a type (%s)", f.Type, strings.Join(fieldTypes, ", "))
				continue
			}
			if f.Type == "select" {
				if len(f.Options) == 0 {
					add(key+".options", "a select needs a list of options")
				}
				for j, o := range f.Options {
					if o == "" || len(o) > 100 || slices.Index(f.Options, o) != j {
						add(fmt.Sprintf("%s.options[%d]", key, j), "options are unique, non-empty, at most 100 characters")
					}
				}
			} else if f.Options != nil {
				add(key+".options", "only a select has options")
			}
			if f.Type != "number" && (f.Min != nil || f.Max != nil) {
				add(key, "min and max apply to numbers only")
			}
			if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
				add(key, "min is larger than max")
			}
			if secret && f.Default != nil {
				add(key+".default", "a secret has no default")
			} else if f.Default != nil {
				if v, err := ValidateValue(f, f.Default); err != nil {
					add(key+".default", "%v", err)
				} else {
					list[i].Default = v
				}
			}
			if !secret && f.Required && f.Default == nil {
				add(key+".required", "a required setting needs a default")
			}
		}
	}
	check("settings", m.Settings, settingKeyRe, false)
	check("secrets", m.Secrets, secretKeyRe, true)
}

func (m *Manifest) validateFunctions(add addFunc) {
	seen := map[string]bool{}
	for i, f := range m.Functions {
		key := fmt.Sprintf("functions[%d].slug", i)
		switch {
		case len(f.Slug) > maxSlugLen || !slugRe.MatchString(f.Slug):
			add(key, "%q is not a function slug: 1-32 characters, [a-z][a-z0-9-], no double or trailing -", f.Slug)
		case seen[f.Slug]:
			add(key, "%s is listed twice", f.Slug)
		case ValidID(m.ID) && !functions.ValidSlug(FunctionName(m.ID, f.Slug)):
			add(key, "%s is not a valid function name", FunctionName(m.ID, f.Slug))
		}
		seen[f.Slug] = true
	}
}

func (m *Manifest) validateCron(add addFunc) {
	if len(m.Cron) > 0 && !m.hasPerm(PermCron) {
		add("cron", `cron jobs need the "cron" permission`)
	}
	seen := map[string]bool{}
	for i, j := range m.Cron {
		key := fmt.Sprintf("cron[%d]", i)
		if !cronNameRe.MatchString(j.Name) {
			add(key+".name", "%q must match [a-z][a-z0-9-]{0,39}", j.Name)
		} else if seen[j.Name] {
			add(key+".name", "%s is listed twice", j.Name)
		}
		seen[j.Name] = true
		if _, err := cron.ParseSchedule(j.Schedule); err != nil {
			add(key+".schedule", "%q: %v", j.Schedule, err)
		}
		if j.Function != "" {
			i := slices.IndexFunc(m.Functions, func(f Function) bool { return f.Slug == j.Function })
			switch {
			case j.SQL != "":
				add(key, "has sql and function: a job runs one of them")
			case i < 0:
				add(key+".function", "%q is not a function of the manifest", j.Function)
			case m.Functions[i].UI:
				add(key+".function", "%s is a ui function: a cron job cannot call it", j.Function)
			}
			continue
		}
		if strings.TrimSpace(j.SQL) == "" || len(j.SQL) > maxCronSQL {
			add(key+".sql", "is required (or function), at most %d KB", maxCronSQL>>10)
		}
	}
}

var triggerEvents = []string{"insert", "update", "delete"}

func (m *Manifest) validateTriggers(add addFunc) {
	own := SchemaName(m.ID) + "."
	for i, t := range m.Triggers {
		key := fmt.Sprintf("triggers[%d]", i)
		schema, table, ok := strings.Cut(t.Table, ".")
		if !ok || !identRe.MatchString(schema) || !identRe.MatchString(table) {
			add(key+".table", "%q: use <schema>.<table> with lower case, unquoted names", t.Table)
		} else if err := checkSchema(schema); err != nil {
			add(key+".table", "%v", err)
		}
		if len(t.Events) == 0 {
			add(key+".events", "name at least one of insert, update, delete")
		}
		for j, e := range t.Events {
			if !slices.Contains(triggerEvents, e) || slices.Index(t.Events, e) != j {
				add(fmt.Sprintf("%s.events[%d]", key, j), "%q: events are insert, update, delete, each once", e)
			}
		}
		fn, ok := strings.CutPrefix(t.Run, own)
		if !ok || !identRe.MatchString(fn) {
			add(key+".run", "%q must be a function in the plugin schema: %s<function>", t.Run, own)
		}
	}
}

// maxExports caps the exports of a manifest.
const maxExports = 20

var (
	exportRe     = regexp.MustCompile(`^([a-z_][a-z0-9_]{0,62})\.([a-z_][a-z0-9_]{0,62})\((.*)\)$`)
	exportTypeRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)?( [a-z_][a-z0-9_]*)*(\[\])?$`)
)

// NormalizeExport checks one exports entry, <plugin schema>.<function>(<types>),
// and returns it with single spaces after the commas.
func NormalizeExport(schema, s string) (string, error) {
	mm := exportRe.FindStringSubmatch(strings.TrimSpace(s))
	if mm == nil {
		return "", fmt.Errorf("%q: use <schema>.<function>(<argument types>), lower case and unquoted, such as %s.is_premium(uuid, text)", s, schema)
	}
	if mm[1] != schema {
		return "", fmt.Errorf("%q: an exported function must be in the plugin schema %s", s, schema)
	}
	types := []string{}
	if strings.TrimSpace(mm[3]) != "" {
		for _, t := range strings.Split(mm[3], ",") {
			t = strings.Join(strings.Fields(t), " ")
			if !exportTypeRe.MatchString(t) {
				return "", fmt.Errorf("%q: %q is not a type name (lower case, unquoted, no argument names)", s, t)
			}
			types = append(types, t)
		}
	}
	return mm[1] + "." + mm[2] + "(" + strings.Join(types, ", ") + ")", nil
}

// validateExports checks the SQL functions the plugin offers to the roles of
// the app (anon, authenticated, service_role, postgres).
func (m *Manifest) validateExports(add addFunc) {
	if len(m.Exports) > maxExports {
		add("exports", "at most %d functions", maxExports)
	}
	seen := map[string]bool{}
	for i, e := range m.Exports {
		key := fmt.Sprintf("exports[%d]", i)
		n, err := NormalizeExport(SchemaName(m.ID), e)
		if err != nil {
			add(key, "%v", err)
			continue
		}
		if seen[n] {
			add(key, "%s is listed twice", n)
			continue
		}
		seen[n] = true
		m.Exports[i] = n
	}
}

func (m *Manifest) validateUI(add addFunc) {
	// A ui function answers the panel only; a page must name it.
	for i, f := range m.Functions {
		if !f.UI {
			continue
		}
		named := m.UI != nil && slices.ContainsFunc(m.UI.Pages, func(p Page) bool { return p.Function == f.Slug })
		if !named {
			add(fmt.Sprintf("functions[%d].ui", i), "the ui function %s needs a page in ui.pages that names it (function: %s)", f.Slug, f.Slug)
		}
	}
	if m.UI == nil {
		return
	}
	if len(m.UI.AllowLinks) > maxAllowLinks {
		add("ui.allow_links", "at most %d hosts", maxAllowLinks)
	}
	for i, h := range m.UI.AllowLinks {
		key := fmt.Sprintf("ui.allow_links[%d]", i)
		switch {
		case !linkHostRe.MatchString(h) || len(h) > 253:
			add(key, "%q must be a lower case host name such as docs.example.com (no scheme, port or path)", h)
		case slices.Index(m.UI.AllowLinks, h) != i:
			add(key, "%s is listed twice", h)
		}
	}
	seen := map[string]bool{}
	for i, p := range m.UI.Pages {
		key := fmt.Sprintf("ui.pages[%d]", i)
		if !pageIDRe.MatchString(p.ID) || seen[p.ID] {
			add(key+".id", "%q must be unique and match [a-z][a-z0-9-]{0,39}", p.ID)
		}
		seen[p.ID] = true
		if t := strings.TrimSpace(p.Title); t == "" || len(t) > 80 || hasControl(t) {
			add(key+".title", "is required: one line, at most 80 characters")
		}
		switch {
		case p.Function != "" && len(p.Blocks) > 0:
			add(key, "a page has either function or blocks, not both")
		case p.Function == "" && len(p.Blocks) == 0:
			add(key, "a page needs function or blocks")
		case p.Function != "":
			i := slices.IndexFunc(m.Functions, func(f Function) bool { return f.Slug == p.Function })
			switch {
			case i < 0:
				add(key+".function", "%q is not in functions", p.Function)
			case !m.Functions[i].UI:
				add(key+".function", "%q is not a ui function: mark it ui: true in functions", p.Function)
			}
		}
		for j, b := range p.Blocks {
			validateBlock(fmt.Sprintf("%s.blocks[%d]", key, j), b, add)
		}
	}
}

func validateBlock(key string, b Block, add addFunc) {
	switch b.Type {
	case "stats":
		if len(b.Items) == 0 {
			add(key+".items", "a stats block needs items")
		}
		for i, it := range b.Items {
			if strings.TrimSpace(it.Label) == "" || len(it.Label) > 80 {
				add(fmt.Sprintf("%s.items[%d].label", key, i), "is required, at most 80 characters")
			}
			if strings.TrimSpace(it.SQL) == "" || len(it.SQL) > maxBlockSQL {
				add(fmt.Sprintf("%s.items[%d].sql", key, i), "is required, at most %d KB", maxBlockSQL>>10)
			}
		}
	case "table":
		schema, table, ok := strings.Cut(b.Source, ".")
		if !ok || !identRe.MatchString(schema) || !identRe.MatchString(table) {
			add(key+".source", "%q: use <schema>.<table>", b.Source)
		}
		for i, c := range b.Columns {
			if !identRe.MatchString(c) {
				add(fmt.Sprintf("%s.columns[%d]", key, i), "%q is not a column name", c)
			}
		}
		if b.PageSize < 0 || b.PageSize > 500 {
			add(key+".page_size", "must be between 1 and 500")
		}
	case "markdown":
		if strings.TrimSpace(b.Text) == "" || len(b.Text) > 16<<10 {
			add(key+".text", "is required, at most 16 KB")
		}
	case "alert":
		if strings.TrimSpace(b.Text) == "" || len(b.Text) > 2000 {
			add(key+".text", "is required, at most 2000 characters")
		}
		if b.Level != "" && !slices.Contains([]string{"info", "warn", "danger", "ok"}, b.Level) {
			add(key+".level", "%q: use info, warn, danger or ok", b.Level)
		}
	default:
		add(key+".type", "%q is not a block type (stats, table, markdown, alert)", b.Type)
	}
}

// safeRelPath reports whether p is a clean relative slash path inside the package.
func safeRelPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	c := path.Clean(p)
	return c == p && c != "." && !strings.HasPrefix(c, "../") && c != ".."
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}
