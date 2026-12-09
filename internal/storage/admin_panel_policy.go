package storage

// RLS policies on storage.objects and storage.buckets, for the Policies
// screen. The panel shows what runs: SQL() is the exact statement.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// PolicySpec describes one policy.
type PolicySpec struct {
	Table string `json:"table"` // objects or buckets
	Name  string `json:"name"`  // policy name
	// Behavior is "permissive" (default) or "restrictive" (the AS clause).
	Behavior string   `json:"behavior"`
	Command  string   `json:"command"` // ALL, SELECT, INSERT, UPDATE or DELETE
	Roles    []string `json:"roles"`   // empty = public
	Using    string   `json:"using"`
	Check    string   `json:"check"`
}

var roleRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Validate checks the spec. It rejects what would turn the statement into
// more than one statement.
func (s *PolicySpec) Validate() error {
	s.Table = strings.TrimSpace(s.Table)
	if s.Table == "" {
		s.Table = "objects"
	}
	if s.Table != "objects" && s.Table != "buckets" {
		return badRequest("A storage policy belongs to storage.objects or storage.buckets")
	}
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || len(s.Name) > 63 {
		return badRequest("The policy name needs 1 to 63 characters")
	}
	for _, r := range s.Name {
		if r < 0x20 || r == 0x7f {
			return badRequest("The policy name has a control character")
		}
	}
	s.Behavior = strings.ToLower(strings.TrimSpace(s.Behavior))
	if s.Behavior == "" {
		s.Behavior = "permissive"
	}
	if s.Behavior != "permissive" && s.Behavior != "restrictive" {
		return badRequest("The behavior is permissive or restrictive")
	}
	s.Command = strings.ToUpper(strings.TrimSpace(s.Command))
	switch s.Command {
	case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
	default:
		return badRequest("Choose a command: ALL, SELECT, INSERT, UPDATE or DELETE")
	}
	for _, r := range s.Roles {
		if r != "public" && !roleRe.MatchString(r) {
			return badRequest("Bad role name: " + r)
		}
	}
	s.Using, s.Check = strings.TrimSpace(s.Using), strings.TrimSpace(s.Check)
	for _, e := range []string{s.Using, s.Check} {
		if strings.ContainsAny(e, ";") || strings.Contains(e, "--") || strings.Contains(e, "/*") {
			return badRequest("An expression cannot hold ';' or comments")
		}
	}
	switch s.Command {
	case "INSERT":
		if s.Check == "" {
			return badRequest("An INSERT policy needs a WITH CHECK expression")
		}
		s.Using = ""
	case "SELECT", "DELETE":
		if s.Using == "" {
			return badRequest("A " + s.Command + " policy needs a USING expression")
		}
		s.Check = ""
	default:
		if s.Using == "" {
			return badRequest("A " + s.Command + " policy needs a USING expression")
		}
	}
	return nil
}

// SQL is the CREATE POLICY statement for a valid spec.
func (s PolicySpec) SQL() string {
	var b strings.Builder
	// Table is "objects" or "buckets" (Validate), so it needs no quoting.
	fmt.Fprintf(&b, "create policy %s\n  on storage.%s", pg.QuoteIdent(s.Name), s.Table)
	if s.Behavior == "restrictive" {
		b.WriteString("\n  as restrictive")
	}
	fmt.Fprintf(&b, "\n  for %s", strings.ToLower(s.Command))
	roles := make([]string, 0, len(s.Roles))
	for _, r := range s.Roles {
		if r == "public" {
			roles = append(roles, "public")
		} else {
			roles = append(roles, pg.QuoteIdent(r))
		}
	}
	if len(roles) > 0 {
		b.WriteString("\n  to " + strings.Join(roles, ", "))
	}
	if s.Using != "" {
		b.WriteString("\n  using (" + s.Using + ")")
	}
	if s.Check != "" {
		b.WriteString("\n  with check (" + s.Check + ")")
	}
	b.WriteString(";")
	return b.String()
}

// DropSQL is the DROP POLICY statement.
func DropPolicySQL(table, name string) (string, error) {
	if table != "objects" && table != "buckets" {
		return "", badRequest("A storage policy belongs to storage.objects or storage.buckets")
	}
	if strings.TrimSpace(name) == "" {
		return "", badRequest("The policy name is empty")
	}
	return fmt.Sprintf("drop policy %s on storage.%s;", pg.QuoteIdent(name), table), nil
}

// PolicyTemplate is a starting point for the bucket policy form. In the text
// fields, {bucket} stands for the quoted bucket id.
type PolicyTemplate struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Desc    string   `json:"desc"`
	Command string   `json:"command"`
	Roles   []string `json:"roles"`
	Using   string   `json:"using"`
	Check   string   `json:"check"`
}

// PolicyTemplates are the ready-made policies for one bucket.
func PolicyTemplates() []PolicyTemplate {
	return []PolicyTemplate{
		{ID: "public-read", Name: "Public read", Desc: "Anyone can list and download the files of this bucket.",
			Command: "SELECT", Roles: []string{"public"}, Using: "bucket_id = {bucket}"},
		{ID: "authenticated-read", Name: "Signed-in users can read", Desc: "Every signed-in user can list and download the files.",
			Command: "SELECT", Roles: []string{"authenticated"}, Using: "bucket_id = {bucket}"},
		{ID: "authenticated-upload", Name: "Signed-in users can upload", Desc: "Every signed-in user can add files.",
			Command: "INSERT", Roles: []string{"authenticated"}, Check: "bucket_id = {bucket}"},
		{ID: "owner-only", Name: "Owner only", Desc: "A signed-in user reaches only the files that user uploaded.",
			Command: "ALL", Roles: []string{"authenticated"},
			Using: "bucket_id = {bucket} and owner_id = (select auth.uid()::text)",
			Check: "bucket_id = {bucket} and owner_id = (select auth.uid()::text)"},
		{ID: "own-folder", Name: "Own folder only", Desc: "A signed-in user reaches the folder named after the user id.",
			Command: "ALL", Roles: []string{"authenticated"},
			Using: "bucket_id = {bucket} and (storage.foldername(name))[1] = (select auth.uid()::text)",
			Check: "bucket_id = {bucket} and (storage.foldername(name))[1] = (select auth.uid()::text)"},
		{ID: "jpg-public", Name: "Public read of JPG images", Desc: "Anyone can read files with the jpg extension.",
			Command: "SELECT", Roles: []string{"public"}, Using: "bucket_id = {bucket} and storage.extension(name) = 'jpg'"},
	}
}

// PolicyFromTemplate fills a template for one bucket.
func PolicyFromTemplate(id, bucket string) (PolicySpec, error) {
	if e := validBucketID(bucket); e != nil {
		return PolicySpec{}, e
	}
	for _, t := range PolicyTemplates() {
		if t.ID == id {
			q := pg.QuoteLiteral(bucket)
			return PolicySpec{Table: "objects", Name: t.Name + " (" + bucket + ")", Command: t.Command, Roles: t.Roles,
				Using: strings.ReplaceAll(t.Using, "{bucket}", q), Check: strings.ReplaceAll(t.Check, "{bucket}", q)}, nil
		}
	}
	return PolicySpec{}, badRequest("Unknown policy template")
}

// PolicyRow is a policy as it exists in the database.
type PolicyRow struct {
	Table      string   `json:"table"`
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Permissive bool     `json:"permissive"`
	Roles      []string `json:"roles"`
	Using      *string  `json:"using"`
	Check      *string  `json:"check"`
	Bucket     string   `json:"bucket"` // bucket named in the expressions, "" when none
}

var bucketRefRe = regexp.MustCompile(`bucket_id\s*=\s*'((?:[^']|'')+)'`)

// ListPolicies reads the policies of storage.objects and storage.buckets.
func ListPolicies(ctx context.Context, conn *pgx.Conn) ([]PolicyRow, error) {
	rows, err := conn.Query(ctx, `
		select c.relname, p.polname,
		       case p.polcmd when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' else 'ALL' end,
		       p.polpermissive,
		       array(select case when r = 0 then 'public' else (select rolname from pg_roles where oid = r) end from unnest(p.polroles) r),
		       pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)
		  from pg_policy p
		  join pg_class c on c.oid = p.polrelid
		  join pg_namespace n on n.oid = c.relnamespace
		 where n.nspname = 'storage' and c.relname in ('objects', 'buckets')
		 order by c.relname, p.polname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PolicyRow{}
	for rows.Next() {
		var r PolicyRow
		if err := rows.Scan(&r.Table, &r.Name, &r.Command, &r.Permissive, &r.Roles, &r.Using, &r.Check); err != nil {
			return nil, err
		}
		for _, e := range []*string{r.Using, r.Check} {
			if e == nil {
				continue
			}
			if m := bucketRefRe.FindStringSubmatch(*e); m != nil {
				r.Bucket = strings.ReplaceAll(m[1], "''", "'")
				break
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
