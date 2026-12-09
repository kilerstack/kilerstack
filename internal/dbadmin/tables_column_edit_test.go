package dbadmin

import (
	"strings"
	"testing"
)

func TestBuildAlterColumnSQL(t *testing.T) {
	cur := ColumnEdit{Name: "title", Type: "text", Default: "", Nullable: true}
	if _, _, err := BuildAlterColumnSQL("public", "notes", cur, cur); err == nil {
		t.Error("equal columns must report nothing changed")
	}
	got, _, err := BuildAlterColumnSQL("public", "notes", cur, ColumnEdit{Name: "heading", Type: "varchar(80)", Default: "'x'", Nullable: false, Unique: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`alter column "title" type varchar(80) using "title"::varchar(80)`, `set default 'x'`, `set not null`, `add constraint "notes_title_key" unique ("title")`, `rename column "title" to "heading"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Index(got, "rename column") < strings.Index(got, "unique") {
		t.Error("the rename must come last")
	}
	for _, bad := range []ColumnEdit{{Name: "a b", Type: "text"}, {Name: "a", Type: "text; drop table x"}, {Name: "a", Type: "text", Default: "1; select 2"}} {
		if _, _, err := BuildAlterColumnSQL("public", "notes", cur, bad); err == nil {
			t.Errorf("want an error for %+v", bad)
		}
	}
	drop, _, _ := BuildAlterColumnSQL("public", "notes", ColumnEdit{Name: "a", Type: "text", Default: "'x'", Nullable: true, Unique: true}, ColumnEdit{Name: "a", Type: "text", Nullable: true})
	if !strings.Contains(drop, "drop default") || !strings.Contains(drop, "drop constraint") {
		t.Errorf("drop: %s", drop)
	}
}
