package panel

import (
	"html/template"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// PolicyEditorData is the data contract of the "policy-editor" partial
// (templates/shared_policies.html). The Authentication module (prefix auth_*,
// policies_*) owns the partial and the handlers behind it. Storage and
// Database/Realtime only fill the first fields and embed the partial:
//
//	d.PolicyEditor = &PolicyEditorData{Ref: ref, Schema: "storage", Table: "objects", Target: "storage",
//		Templates: PolicyTemplates("storage")}
//	{{template "policy-editor" .PolicyEditor}}
//
// FormAction may stay empty: the form then posts to /projects/<ref>/policies/save, which
// the Authentication module serves for every target. After a save the browser
// returns to the page it came from (without ?new= and ?edit=).
// c.NewPolicyEditor builds a fully filled value (roles, tables, SQL).
//
// Target says where the policy lives and so which templates and hints apply.
type PolicyEditorData struct {
	Ref    string // project ref
	Schema string // schema of the table, for example public, storage or realtime
	Table  string // table the policy protects, for example items, objects or messages
	Target string // PolicyTarget*: "table", "storage" or "realtime"
	// Templates are starting points (name, command, roles, USING and WITH CHECK).
	Templates []PolicyTemplate
	// FormAction is the URL the form posts to. Empty: the default of the Authentication module.
	FormAction string
	// Errors maps a field name to a message (422 answers re-render the partial).
	Errors map[string]string

	// Optional. Filled by NewPolicyEditor; the partial copes when they are empty.
	Spec     dbadmin.PolicySpec // current form values
	Original string             // name of the policy being edited (empty: new policy)
	Tables   []string           // tables of Schema, for the Table select (target "table")
	Roles    []string           // roles for "Target roles"
	SQL      template.HTML      // highlighted preview, filled by the partial itself when empty
	Message  string             // an error that belongs to the whole form (the database refused it)
	Close    string             // where Cancel goes (default: close the sheet)

	// Bucket (target "storage"): the bucket id that replaces my-bucket in a template.
	Bucket string
	// NoTemplates hides the template list (the page offers its own).
	NoTemplates bool
}

// Policy targets.
const (
	PolicyTargetTable    = "table"
	PolicyTargetStorage  = "storage"
	PolicyTargetRealtime = "realtime"
)

// PolicyTemplate is one starting point in the editor.
type PolicyTemplate struct {
	ID       string
	Name     string
	Desc     string
	Command  string   // ALL, SELECT, INSERT, UPDATE or DELETE
	Roles    []string // for example authenticated
	Using    string   // USING expression
	Check    string   // WITH CHECK expression
	Behavior string   // permissive (default) or restrictive
}

// Cmd is the selected command (SELECT when none).
func (d *PolicyEditorData) Cmd() string {
	if d.Spec.Command == "" {
		return "SELECT"
	}
	return d.Spec.Command
}

// Beh is the selected behavior (permissive when none).
func (d *PolicyEditorData) Beh() string {
	if d.Spec.Behavior == "" {
		return "permissive"
	}
	return d.Spec.Behavior
}

// Action is the form URL.
func (d *PolicyEditorData) Action() string {
	if d.FormAction != "" {
		return d.FormAction
	}
	return "/projects/" + pathEsc(d.Ref) + "/policies/save"
}

// Base is the URL prefix of the generic editor routes.
func (d *PolicyEditorData) Base() string { return "/projects/" + pathEsc(d.Ref) + "/policies" }

// HasRole says whether a role is ticked.
func (d *PolicyEditorData) HasRole(r string) bool {
	for _, x := range d.Spec.Roles {
		if x == r {
			return true
		}
	}
	return false
}

// RoleList is the list of roles to offer: the known roles plus any ticked role.
func (d *PolicyEditorData) RoleList() []string {
	base := d.Roles
	if len(base) == 0 {
		base = []string{"anon", "authenticated", "service_role", "postgres"}
	}
	out := append([]string{}, base...)
	for _, r := range d.Spec.Roles {
		found := false
		for _, x := range out {
			if x == r {
				found = true
			}
		}
		if !found {
			out = append(out, r)
		}
	}
	return out
}

// TableList is the tables to offer in the Table select.
func (d *PolicyEditorData) TableList() []string {
	out := append([]string{}, d.Tables...)
	for _, t := range out {
		if t == d.Table {
			return out
		}
	}
	if d.Table != "" {
		out = append([]string{d.Table}, out...)
	}
	return out
}

// Locked is true when the table cannot change (storage and realtime).
func (d *PolicyEditorData) Locked() bool { return d.Target != PolicyTargetTable }

const ownRow = "(select auth.uid()) = user_id"

// PolicyTemplates returns the built-in templates for a target.
func PolicyTemplates(target string) []PolicyTemplate {
	switch target {
	case PolicyTargetStorage:
		return []PolicyTemplate{
			{ID: "bucket-public-read", Name: "Public read access to one bucket", Desc: "Anyone can read the objects of a bucket. Replace my-bucket with your bucket id.",
				Command: "SELECT", Using: "bucket_id = 'my-bucket'"},
			{ID: "bucket-auth-upload", Name: "Signed-in users can upload to one bucket", Desc: "Any signed-in user can add objects to a bucket.",
				Command: "INSERT", Roles: []string{"authenticated"}, Check: "bucket_id = 'my-bucket'"},
			{ID: "bucket-own-folder", Name: "Users manage their own folder", Desc: "Each user reads, writes and deletes only inside a folder named after the user id.",
				Command: "ALL", Roles: []string{"authenticated"},
				Using: "bucket_id = 'my-bucket' and (storage.foldername(name))[1] = (select auth.uid())::text",
				Check: "bucket_id = 'my-bucket' and (storage.foldername(name))[1] = (select auth.uid())::text"},
			{ID: "bucket-owner-delete", Name: "Users delete their own objects", Desc: "A signed-in user can delete the objects they uploaded.",
				Command: "DELETE", Roles: []string{"authenticated"}, Using: "bucket_id = 'my-bucket' and owner = (select auth.uid())"},
			{ID: "bucket-jpg-public", Name: "Public read access to JPG images", Desc: "Anyone can read .jpg files of a bucket.",
				Command: "SELECT", Using: "bucket_id = 'my-bucket' and lower(storage.extension(name)) = 'jpg'"},
		}
	case PolicyTargetRealtime:
		return []PolicyTemplate{
			{ID: "rt-broadcast-receive", Name: "Signed-in users receive broadcasts", Desc: "Allow signed-in users to listen to broadcast messages on private channels.",
				Command: "SELECT", Roles: []string{"authenticated"}, Using: "realtime.messages.extension in ('broadcast')"},
			{ID: "rt-broadcast-send", Name: "Signed-in users send broadcasts", Desc: "Allow signed-in users to publish broadcast messages on private channels.",
				Command: "INSERT", Roles: []string{"authenticated"}, Check: "realtime.messages.extension in ('broadcast')"},
			{ID: "rt-presence-receive", Name: "Signed-in users receive presence", Desc: "Allow signed-in users to see who is present on private channels.",
				Command: "SELECT", Roles: []string{"authenticated"}, Using: "realtime.messages.extension in ('presence')"},
			{ID: "rt-presence-send", Name: "Signed-in users track presence", Desc: "Allow signed-in users to announce their presence on private channels.",
				Command: "INSERT", Roles: []string{"authenticated"}, Check: "realtime.messages.extension in ('presence')"},
			{ID: "rt-topic", Name: "Channel named after the user", Desc: "Users read broadcasts only on the topic that equals their user id.",
				Command: "SELECT", Roles: []string{"authenticated"}, Using: "realtime.topic() = (select auth.uid())::text and realtime.messages.extension in ('broadcast')"},
		}
	}
	return []PolicyTemplate{
		{ID: "public-read", Name: "Enable read access for all users", Desc: "Anyone, signed in or not, can read every row.",
			Command: "SELECT", Using: "true"},
		{ID: "authenticated-read", Name: "Read access for signed-in users", Desc: "Any signed-in user can read.",
			Command: "SELECT", Roles: []string{"authenticated"}, Using: "true"},
		{ID: "auth-insert", Name: "Enable insert for authenticated users only", Desc: "Any signed-in user can add rows.",
			Command: "INSERT", Roles: []string{"authenticated"}, Check: "true"},
		{ID: "own-select", Name: "Enable users to view their own data only", Desc: "Assumes a user_id column. Users read only the rows that carry their id.",
			Command: "SELECT", Roles: []string{"authenticated"}, Using: ownRow},
		{ID: "own-insert", Name: "Enable insert for users based on user_id", Desc: "Assumes a user_id column. Users add only rows that carry their own id.",
			Command: "INSERT", Roles: []string{"authenticated"}, Check: ownRow},
		{ID: "own-update", Name: "Enable update for users based on user_id", Desc: "Assumes a user_id column. Users change only their own rows and cannot hand them to someone else.",
			Command: "UPDATE", Roles: []string{"authenticated"}, Using: ownRow, Check: ownRow},
		{ID: "own-delete", Name: "Enable delete for users based on user_id", Desc: "Assumes a user_id column. Users delete only their own rows.",
			Command: "DELETE", Roles: []string{"authenticated"}, Using: ownRow},
		{ID: "team-join", Name: "Policy with table joins", Desc: "Assumes tables teams and members. Members of a team can update the rows of that team.",
			Command: "UPDATE", Roles: []string{"authenticated"},
			Using: "team_id in (\n  select team_id from public.members where user_id = (select auth.uid())\n)",
			Check: "team_id in (\n  select team_id from public.members where user_id = (select auth.uid())\n)"},
		{ID: "ttl", Name: "Policy to implement Time To Live (TTL)", Desc: "Rows are readable only for 24 hours after they were created. Assumes a created_at column.",
			Command: "SELECT", Using: "created_at > now() - interval '24 hours'"},
		{ID: "deny-anon", Name: "Block the anonymous role (restrictive)", Desc: "A restrictive policy that every other policy must also pass. It blocks anonymous callers.",
			Command: "ALL", Behavior: "restrictive", Roles: []string{"anon"}, Using: "false", Check: "false"},
	}
}

// FindPolicyTemplate looks a template up by id.
func FindPolicyTemplate(target, id string) (PolicyTemplate, bool) {
	for _, t := range PolicyTemplates(target) {
		if t.ID == id {
			return t, true
		}
	}
	return PolicyTemplate{}, false
}

// highlightPolicySQL colors keywords, quoted names and strings of a statement the
// editor previews. The input is escaped first, so it cannot add markup.
func highlightPolicySQL(sql string) template.HTML {
	kw := map[string]bool{"create": true, "policy": true, "on": true, "as": true, "for": true, "to": true, "using": true, "with": true, "check": true,
		"permissive": true, "restrictive": true, "select": true, "insert": true, "update": true, "delete": true, "all": true, "from": true, "where": true,
		"in": true, "and": true, "or": true, "not": true, "true": true, "false": true, "is": true, "null": true, "interval": true, "exists": true}
	var b strings.Builder
	rs := []rune(sql)
	for i := 0; i < len(rs); {
		ch := rs[i]
		switch {
		case ch == '"' || ch == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != ch {
				j++
			}
			if j < len(rs) {
				j++
			}
			cls := "sq-id"
			if ch == '\'' {
				cls = "sq-str"
			}
			b.WriteString(`<span class="` + cls + `">` + template.HTMLEscapeString(string(rs[i:j])) + `</span>`)
			i = j
		case ch == '_' || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z'):
			j := i
			for j < len(rs) && (rs[j] == '_' || (rs[j] >= 'a' && rs[j] <= 'z') || (rs[j] >= 'A' && rs[j] <= 'Z') || (rs[j] >= '0' && rs[j] <= '9')) {
				j++
			}
			w := string(rs[i:j])
			if kw[strings.ToLower(w)] {
				b.WriteString(`<span class="sq-kw">` + template.HTMLEscapeString(w) + `</span>`)
			} else {
				b.WriteString(template.HTMLEscapeString(w))
			}
			i = j
		default:
			b.WriteString(template.HTMLEscapeString(string(ch)))
			i++
		}
	}
	return template.HTML(b.String())
}
