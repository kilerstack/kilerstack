package dbadmin

import (
	"fmt"
	"strings"

	"github.com/kilerstack/kilerstack/internal/pg"
)

// ColumnEdit is what the "Edit column" panel can change.
type ColumnEdit struct {
	Name     string
	Type     string // format_type text, for example "character varying(255)"
	Default  string // expression text, empty for none
	Nullable bool
	Unique   bool
}

// BuildAlterColumnSQL returns the ALTER TABLE statements that turn the column
// cur into want: type, default, nullability, unique, and last the new name.
// It returns "Nothing changed." as an error when both are equal. The SQL is
// only text: the panel shows it as a preview and runs it as role postgres.
func BuildAlterColumnSQL(schema, table string, cur, want ColumnEdit) (sql string, field string, err error) {
	if !identRe.MatchString(want.Name) {
		return "", "name", fmt.Errorf("Use letters, digits and _ (start with a letter or _, max 63).")
	}
	t := strings.TrimSpace(want.Type)
	if !typeSpecRe.MatchString(t) {
		return "", "type", fmt.Errorf("The type is not valid.")
	}
	d := strings.TrimSpace(want.Default)
	if strings.ContainsAny(d, ";") || strings.Contains(d, "--") || strings.Contains(d, "/*") || !balanced(d) {
		return "", "def", fmt.Errorf("The default must be one expression.")
	}
	tbl := qualified(schema, table)
	col := pg.QuoteIdent(cur.Name)
	var out []string
	if t != strings.TrimSpace(cur.Type) {
		out = append(out, "alter table "+tbl+" alter column "+col+" type "+t+" using "+col+"::"+t+";")
	}
	if d != strings.TrimSpace(cur.Default) {
		if d == "" {
			out = append(out, "alter table "+tbl+" alter column "+col+" drop default;")
		} else {
			out = append(out, "alter table "+tbl+" alter column "+col+" set default "+d+";")
		}
	}
	if want.Nullable != cur.Nullable {
		if want.Nullable {
			out = append(out, "alter table "+tbl+" alter column "+col+" drop not null;")
		} else {
			out = append(out, "alter table "+tbl+" alter column "+col+" set not null;")
		}
	}
	if want.Unique != cur.Unique {
		if want.Unique {
			out = append(out, "alter table "+tbl+" add constraint "+pg.QuoteIdent(table+"_"+cur.Name+"_key")+" unique ("+col+");")
		} else {
			// The constraint name is not known here: find the single-column unique constraint of this column.
			out = append(out, "do $$ declare c text; begin\n"+
				"  select con.conname into c from pg_constraint con join pg_attribute a on a.attrelid = con.conrelid and a.attnum = con.conkey[1]\n"+
				"   where con.conrelid = "+pg.QuoteLiteral(tbl)+"::regclass and con.contype = 'u' and array_length(con.conkey, 1) = 1 and a.attname = "+pg.QuoteLiteral(cur.Name)+";\n"+
				"  if c is not null then execute format('alter table %s drop constraint %I', "+pg.QuoteLiteral(tbl)+"::regclass, c); end if;\n"+
				"end $$;")
		}
	}
	if want.Name != cur.Name {
		out = append(out, "alter table "+tbl+" rename column "+col+" to "+pg.QuoteIdent(want.Name)+";")
	}
	if len(out) == 0 {
		return "", "", fmt.Errorf("Nothing changed.")
	}
	return strings.Join(out, "\n"), "", nil
}
