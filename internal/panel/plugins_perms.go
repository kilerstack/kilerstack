package panel

import (
	"regexp"
	"sort"
	"strings"
)

// The panel cannot import internal/plugin (import cycle through the server),
// so it reads the permission strings of the standard itself, for display
// only. The admin API has validated them.

// perm is a parsed permission string.
type perm struct {
	Kind          string // read, write, net, cron
	Schema, Table string
	Columns       []string // nil: the whole table
	Host          string
}

func (p perm) QualifiedTable() string { return p.Schema + "." + p.Table }

var (
	permIdentRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	permHostRe  = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]{1,5})?$|^\[[0-9a-f:.]+\](:[0-9]{1,5})?$`)
)

// parsePerm reads read:<schema.table>[(<cols>)], write:..., net:<host>, cron.
func parsePerm(raw string) (perm, bool) {
	kind, rest, hasArg := strings.Cut(strings.TrimSpace(raw), ":")
	switch kind {
	case "cron":
		return perm{Kind: kind}, !hasArg
	case "net":
		h := strings.ToLower(rest)
		return perm{Kind: kind, Host: h}, permHostRe.MatchString(h)
	case "read", "write":
		p := perm{Kind: kind}
		name, cols, hasCols := strings.Cut(rest, "(")
		if hasCols {
			if !strings.HasSuffix(cols, ")") {
				return p, false
			}
			p.Columns = []string{}
			for _, c := range strings.Split(strings.TrimSuffix(cols, ")"), ",") {
				c = strings.TrimSpace(c)
				if !permIdentRe.MatchString(c) {
					return p, false
				}
				p.Columns = append(p.Columns, c)
			}
			sort.Strings(p.Columns)
		}
		schema, table, ok := strings.Cut(strings.TrimSpace(name), ".")
		if !ok || !permIdentRe.MatchString(schema) || !permIdentRe.MatchString(table) {
			return p, false
		}
		p.Schema, p.Table = schema, table
		return p, true
	}
	return perm{}, false
}

// permLabel is a plugin permission in plain language, with the raw string.
type permLabel struct {
	Raw  string
	Text string
	Kind string // read, write, net, cron, trigger, export, uses, unknown
}

// userColumns names the columns of auth.users in plain words.
var userColumns = map[string]string{
	"id": "user ids", "email": "e-mails", "phone": "phone numbers", "created_at": "sign-up times",
	"last_sign_in_at": "last sign-in times", "raw_user_meta_data": "profile data", "raw_app_meta_data": "app data",
	"email_confirmed_at": "e-mail confirmation times", "banned_until": "bans", "deleted_at": "deletion times",
}

// columnOrder puts ids first, so "user ids and e-mails" reads well.
func columnOrder(cols []string) []string {
	out := []string{}
	for _, c := range cols {
		if c == "id" {
			out = append(out, c)
		}
	}
	for _, c := range cols {
		if c != "id" {
			out = append(out, c)
		}
	}
	return out
}

// andList joins words: "a", "a and b", "a, b and c".
func andList(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// tableWords describes the data of a table permission: "user ids and e-mails",
// "every column of public.profiles", "columns a, b of public.profiles".
func tableWords(p perm) string {
	t := p.QualifiedTable()
	if t == "auth.users" {
		if p.Columns == nil {
			return "all user data (every column of auth.users)"
		}
		words := []string{}
		for _, c := range columnOrder(p.Columns) {
			if w, ok := userColumns[c]; ok {
				words = append(words, w)
			} else {
				words = append(words, "user "+c)
			}
		}
		return andList(words)
	}
	if p.Columns == nil {
		return "every column of " + t
	}
	return "columns " + strings.Join(columnOrder(p.Columns), ", ") + " of " + t
}

// permissionLabel turns a permission string of the standard into a sentence.
// An unknown string falls back to the raw text.
func permissionLabel(raw string) permLabel {
	l := permLabel{Raw: raw, Text: raw, Kind: "unknown"}
	if rest, ok := strings.CutPrefix(raw, "trigger:"); ok {
		// trigger:<schema.table>(<events>)-><function> (from an update's permission diff)
		target, fn, _ := strings.Cut(rest, "->")
		table, events, _ := strings.Cut(target, "(")
		events = strings.TrimSuffix(events, ")")
		if table != "" && fn != "" {
			l.Kind = "trigger"
			l.Text = "Run " + fn + " when rows of " + table + " change (" + strings.ReplaceAll(events, ",", ", ") + ")"
		}
		return l
	}
	if id, ok := strings.CutPrefix(raw, "uses:"); ok {
		// uses:<id>[(optional)]: the plugin calls the exports of another plugin
		id, opt := strings.CutSuffix(id, "(optional)")
		if id != "" {
			l.Kind = "uses"
			l.Text = "Calls the SQL functions plugin " + id + " offers (its exports)"
			if opt {
				l.Text += ", when that plugin is installed"
			}
		}
		return l
	}
	if fn, ok := strings.CutPrefix(raw, "export:"); ok {
		// export:<schema.function(types)>: a function the app's roles may call
		if fn != "" {
			l.Kind = "export"
			l.Text = "Offers SQL functions: " + fn + " (anon, authenticated and service_role may call it)"
		}
		return l
	}
	p, ok := parsePerm(raw)
	if !ok {
		return l
	}
	l.Kind = p.Kind
	switch p.Kind {
	case "read":
		l.Text = "Read " + tableWords(p)
	case "write":
		if p.Columns == nil {
			l.Text = "Add, change and delete rows of " + p.QualifiedTable()
		} else if p.QualifiedTable() == "auth.users" {
			l.Text = "Change " + tableWords(p)
		} else {
			l.Text = "Add rows and change " + tableWords(p) + " (no delete)"
		}
	case "net":
		l.Text = "Send requests to " + p.Host
	case "cron":
		l.Text = "Run scheduled jobs"
	}
	return l
}

func permissionLabels(raw []string) []permLabel {
	out := make([]permLabel, 0, len(raw))
	for _, r := range raw {
		out = append(out, permissionLabel(r))
	}
	return out
}

// manifestLabels is the permission list of a manifest plus one entry per
// exported function.
func manifestLabels(perms, exports, uses []string) []permLabel {
	out := permissionLabels(perms)
	for _, e := range exports {
		out = append(out, permissionLabel("export:"+e))
	}
	for _, u := range uses {
		out = append(out, permissionLabel(u))
	}
	return out
}
