package dbadmin

// Table Editor admin API, part 5: DDL text for the table sheets. These
// functions return SQL only. The panel shows it as a preview and runs it
// through the SQL editor route, so there is one way to run SQL.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// ColumnSpec is one column of a new table or an added column.
type ColumnSpec struct {
	Name     string
	Type     string
	Default  string
	PK       bool
	Nullable bool
	Unique   bool
	Array    bool
}

// FKSpec is one foreign key of a new table.
type FKSpec struct {
	Cols      []string
	RefSchema string
	RefTable  string
	RefCols   []string
	OnUpdate  string // no action, restrict, cascade, set null, set default
	OnDelete  string
}

// TableSpec is the form of "New table".
type TableSpec struct {
	Schema   string
	Name     string
	Comment  string
	RLS      bool
	Realtime bool
	DataAPI  bool
	Columns  []ColumnSpec
	FKs      []FKSpec
}

var typeSpecRe = regexp.MustCompile(`^(?:"[A-Za-z_][A-Za-z0-9_ ]{0,62}"\.)?(?:[A-Za-z_][A-Za-z0-9_]{0,62}\.)?(?:"[A-Za-z_][A-Za-z0-9_ ]{0,62}"|[A-Za-z_][A-Za-z0-9_ ]{0,40})(?:\([0-9, ]{1,20}\))?(?:\[\])?$`)

// FKActions are the referential actions the sheet offers.
var FKActions = []string{"no action", "restrict", "cascade", "set null", "set default"}

func validAction(a string) bool {
	for _, x := range FKActions {
		if x == a {
			return true
		}
	}
	return false
}

func balanced(s string) bool {
	d := 0
	for _, r := range s {
		switch r {
		case '(':
			d++
		case ')':
			d--
			if d < 0 {
				return false
			}
		}
	}
	return d == 0
}

func columnDef(i int, c ColumnSpec) (string, string, error) {
	f := "col" + strconv.Itoa(i)
	if !identRe.MatchString(c.Name) {
		return "", f, fmt.Errorf("Column %d: use letters, digits and _ for the name.", i+1)
	}
	t := strings.TrimSpace(c.Type)
	if !typeSpecRe.MatchString(t) {
		return "", f, fmt.Errorf("Column %q: the type is not valid.", c.Name)
	}
	if c.Array && !strings.HasSuffix(t, "[]") {
		t += "[]"
	}
	d := strings.TrimSpace(c.Default)
	if strings.ContainsAny(d, ";") || strings.Contains(d, "--") || strings.Contains(d, "/*") || !balanced(d) {
		return "", f, fmt.Errorf("Column %q: the default must be one expression.", c.Name)
	}
	def := "  " + pg.QuoteIdent(c.Name) + " " + t
	if d != "" {
		def += " default " + d
	}
	if !c.Nullable || c.PK {
		def += " not null"
	}
	if c.Unique && !c.PK {
		def += " unique"
	}
	return def, "", nil
}

// BuildTableSQL returns the SQL for a new table, or the first field error as
// (field, message).
func BuildTableSQL(t TableSpec) (sql string, field string, err error) {
	if !identRe.MatchString(t.Schema) {
		return "", "schema", fmt.Errorf("Schema name is not valid.")
	}
	if !identRe.MatchString(t.Name) {
		return "", "name", fmt.Errorf("Use letters, digits and _ (start with a letter or _, max 63).")
	}
	if len(t.Columns) == 0 {
		return "", "columns", fmt.Errorf("Add at least one column.")
	}
	seen := map[string]bool{}
	var defs, pks []string
	for i, c := range t.Columns {
		def, f, err := columnDef(i, c)
		if err != nil {
			return "", f, err
		}
		if seen[c.Name] {
			return "", "col" + strconv.Itoa(i), fmt.Errorf("Column %q is listed twice.", c.Name)
		}
		seen[c.Name] = true
		if c.PK {
			pks = append(pks, pg.QuoteIdent(c.Name))
		}
		defs = append(defs, def)
	}
	if len(pks) > 0 {
		defs = append(defs, "  primary key ("+strings.Join(pks, ", ")+")")
	}
	for i, fk := range t.FKs {
		f := "fk" + strconv.Itoa(i)
		if len(fk.Cols) == 0 || len(fk.Cols) != len(fk.RefCols) {
			return "", f, fmt.Errorf("Foreign key %d: pick matching columns.", i+1)
		}
		if !identRe.MatchString(fk.RefSchema) && fk.RefSchema != "" {
			return "", f, fmt.Errorf("Foreign key %d: the schema is not valid.", i+1)
		}
		var lc, rc []string
		for j := range fk.Cols {
			if !seen[fk.Cols[j]] {
				return "", f, fmt.Errorf("Foreign key %d: column %q is not in this table.", i+1, fk.Cols[j])
			}
			lc, rc = append(lc, pg.QuoteIdent(fk.Cols[j])), append(rc, pg.QuoteIdent(fk.RefCols[j]))
		}
		if fk.RefTable == "" {
			return "", f, fmt.Errorf("Foreign key %d: pick a table.", i+1)
		}
		line := "  foreign key (" + strings.Join(lc, ", ") + ") references " + qualified(fk.RefSchema, fk.RefTable) + " (" + strings.Join(rc, ", ") + ")"
		if fk.OnUpdate != "" && fk.OnUpdate != "no action" {
			if !validAction(fk.OnUpdate) {
				return "", f, fmt.Errorf("Foreign key %d: unknown update action.", i+1)
			}
			line += " on update " + fk.OnUpdate
		}
		if fk.OnDelete != "" && fk.OnDelete != "no action" {
			if !validAction(fk.OnDelete) {
				return "", f, fmt.Errorf("Foreign key %d: unknown delete action.", i+1)
			}
			line += " on delete " + fk.OnDelete
		}
		defs = append(defs, line)
	}
	qn := qualified(t.Schema, t.Name)
	var b strings.Builder
	b.WriteString("create table " + qn + " (\n" + strings.Join(defs, ",\n") + "\n);")
	if c := strings.TrimSpace(t.Comment); c != "" {
		b.WriteString("\ncomment on table " + qn + " is " + pg.QuoteLiteral(c) + ";")
	}
	if t.RLS {
		b.WriteString("\nalter table " + qn + " enable row level security;")
	}
	if t.Realtime {
		b.WriteString("\nalter publication supabase_realtime add table " + qn + ";")
	}
	if !t.DataAPI {
		b.WriteString("\nrevoke all on table " + qn + " from anon, authenticated;")
	}
	return b.String(), "", nil
}

// BuildAddColumnSQL returns ALTER TABLE ... ADD COLUMN for an existing table.
func BuildAddColumnSQL(schema, table string, c ColumnSpec) (string, string, error) {
	def, f, err := columnDef(0, c)
	if err != nil {
		return "", f, err
	}
	if c.PK {
		def += " primary key"
	}
	return "alter table " + qualified(schema, table) + "\n  add column " + strings.TrimSpace(def) + ";", "", nil
}

// BuildDropColumnSQL returns ALTER TABLE ... DROP COLUMN.
func BuildDropColumnSQL(schema, table, col string) string {
	return "alter table " + qualified(schema, table) + " drop column " + pg.QuoteIdent(col) + ";"
}

// EditState is what the "Edit table" sheet can change.
type EditState struct {
	Name     string
	Comment  string
	RLS      bool
	Realtime bool
}

// BuildEditTableSQL returns the statements for the differences between two states.
func BuildEditTableSQL(schema string, cur, want EditState) (string, string, error) {
	if !identRe.MatchString(want.Name) {
		return "", "name", fmt.Errorf("Use letters, digits and _ (start with a letter or _, max 63).")
	}
	var out []string
	name := cur.Name
	q := func() string { return qualified(schema, name) }
	if want.Name != cur.Name {
		out = append(out, "alter table "+q()+" rename to "+pg.QuoteIdent(want.Name)+";")
		name = want.Name
	}
	if strings.TrimSpace(want.Comment) != cur.Comment {
		c := strings.TrimSpace(want.Comment)
		if c == "" {
			out = append(out, "comment on table "+q()+" is null;")
		} else {
			out = append(out, "comment on table "+q()+" is "+pg.QuoteLiteral(c)+";")
		}
	}
	if want.RLS != cur.RLS {
		if want.RLS {
			out = append(out, "alter table "+q()+" enable row level security;")
		} else {
			out = append(out, "alter table "+q()+" disable row level security;")
		}
	}
	if want.Realtime != cur.Realtime {
		if want.Realtime {
			out = append(out, "alter publication supabase_realtime add table "+q()+";")
		} else {
			out = append(out, "alter publication supabase_realtime drop table "+q()+";")
		}
	}
	if len(out) == 0 {
		return "", "", fmt.Errorf("Nothing changed.")
	}
	return strings.Join(out, "\n"), "", nil
}

// BuildDuplicateSQL copies a table: structure with defaults, indexes and
// identity, and optionally the rows.
func BuildDuplicateSQL(schema, name, newName string, withData, rls bool) (string, string, error) {
	if !identRe.MatchString(newName) {
		return "", "name", fmt.Errorf("Use letters, digits and _ (start with a letter or _, max 63).")
	}
	if newName == name {
		return "", "name", fmt.Errorf("Pick a name that is not taken.")
	}
	src, dst := qualified(schema, name), qualified(schema, newName)
	out := "create table " + dst + " (like " + src + " including all);"
	if rls {
		out += "\nalter table " + dst + " enable row level security;"
	}
	if withData {
		out += "\ninsert into " + dst + " select * from " + src + ";"
	}
	return out, "", nil
}

// BuildDropTableSQL returns DROP for a table or view.
func BuildDropTableSQL(schema, name, kind string, cascade bool) string {
	obj := "table"
	switch kind {
	case "view":
		obj = "view"
	case "materialized view":
		obj = "materialized view"
	case "foreign table":
		obj = "foreign table"
	}
	s := "drop " + obj + " " + qualified(schema, name)
	if cascade {
		s += " cascade"
	}
	return s + ";"
}

// BuildRealtimeSQL toggles the table in the Realtime publication.
func BuildRealtimeSQL(schema, name string, on bool) string {
	if on {
		return "alter publication supabase_realtime add table " + qualified(schema, name) + ";"
	}
	return "alter publication supabase_realtime drop table " + qualified(schema, name) + ";"
}
