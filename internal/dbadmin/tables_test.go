package dbadmin

import (
	"strings"
	"testing"
)

func TestBuildTableSQL(t *testing.T) {
	sql, _, err := BuildTableSQL(TableSpec{Schema: "public", Name: "notes", RLS: true, Realtime: true, DataAPI: true, Comment: "it's a note",
		Columns: []ColumnSpec{
			{Name: "id", Type: "uuid", Default: "gen_random_uuid()", PK: true},
			{Name: "tags", Type: "text", Array: true, Nullable: true},
			{Name: "slug", Type: "text", Unique: true},
			{Name: "owner", Type: "uuid", Nullable: true},
		},
		FKs: []FKSpec{{Cols: []string{"owner"}, RefSchema: "auth", RefTable: "users", RefCols: []string{"id"}, OnDelete: "cascade"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`create table "public"."notes"`, `"tags" text[]`, `"slug" text not null unique`, `primary key ("id")`,
		`foreign key ("owner") references "auth"."users" ("id") on delete cascade`, `comment on table "public"."notes" is 'it''s a note'`,
		`enable row level security`, `supabase_realtime add table`} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %q in\n%s", want, sql)
		}
	}
	if strings.Contains(sql, "revoke") {
		t.Error("Data API on must not revoke")
	}
	off, _, _ := BuildTableSQL(TableSpec{Schema: "public", Name: "x", Columns: []ColumnSpec{{Name: "a", Type: "int4"}}})
	if !strings.Contains(off, "revoke all on table") {
		t.Error("Data API off must revoke")
	}
}

func TestBuildTableSQLRejects(t *testing.T) {
	bad := []ColumnSpec{
		{Name: "a b", Type: "text"},
		{Name: "a", Type: "text; drop table x"},
		{Name: "a", Type: "text", Default: "1); drop table x; --"},
		{Name: "a", Type: "text", Default: "1) , b int default (2"},
		{Name: "a", Type: "text", Default: "now() -- x"},
	}
	for _, c := range bad {
		if _, _, err := BuildTableSQL(TableSpec{Schema: "public", Name: "x", Columns: []ColumnSpec{c}}); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	if _, _, err := BuildTableSQL(TableSpec{Schema: "public", Name: "1x", Columns: []ColumnSpec{{Name: "a", Type: "text"}}}); err == nil {
		t.Error("accepted a bad table name")
	}
	for _, ty := range []string{"public.status", `"My Type"`, "numeric(10, 2)", "timestamp with time zone", "vector(1536)", "int4[]"} {
		if _, _, err := BuildTableSQL(TableSpec{Schema: "public", Name: "x", Columns: []ColumnSpec{{Name: "a", Type: ty}}}); err != nil {
			t.Errorf("rejected type %q: %v", ty, err)
		}
	}
}

func TestParseFilterAndSort(t *testing.T) {
	cols := []string{"id", "a.b", "name"}
	cases := map[string]FilterSpec{
		"id.eq.5":           {"id", "eq", "5"},
		"a.b.ilike.%x.y%":   {"a.b", "ilike", "%x.y%"},
		"name.is.null":      {"name", "is", "null"},
		"*.search.hello wd": {"*", "search", "hello wd"},
	}
	for in, want := range cases {
		got, ok := ParseFilter(in, cols)
		if !ok || got != want {
			t.Errorf("%q: got %+v ok=%v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"nope.eq.1", "id.zzz.1", "id", "id.search.x"} {
		if _, ok := ParseFilter(in, cols); ok {
			t.Errorf("accepted %q", in)
		}
	}
	s := ParseSort("id:desc, name , x:up,a:asc,b:asc")
	if FormatSort(s) != "id:desc,name:asc,x:asc" {
		t.Errorf("sort: %s", FormatSort(s))
	}
}

func TestBuildWhere(t *testing.T) {
	cols := []ColumnMeta{{Name: "id", Type: "integer"}, {Name: "name", Type: "text"}}
	var args sqlArgs
	w, err := buildWhere(cols, []FilterSpec{{"id", "gt", "3"}, {"name", "ilike", "%a%"}, {"name", "is", "not null"}, {"id", "in", "1, 2"}}, &args)
	if err != nil {
		t.Fatal(err)
	}
	want := ` where "id" > $1::integer and "name"::text ilike $2 and "name" is not null and "id" in ($3::integer, $4::integer)`
	if w != want || len(args) != 4 {
		t.Errorf("got %q args=%v", w, args)
	}
	if _, err := buildWhere(cols, []FilterSpec{{"nope", "eq", "1"}}, &sqlArgs{}); err == nil {
		t.Error("unknown column accepted")
	}
	if _, err := buildWhere(cols, []FilterSpec{{"name", "is", "1; drop"}}, &sqlArgs{}); err == nil {
		t.Error("bad is value accepted")
	}
}

func TestBuildEditAndDuplicate(t *testing.T) {
	s, _, err := BuildEditTableSQL("public", EditState{Name: "a", Comment: "", RLS: false}, EditState{Name: "b", Comment: "hi", RLS: true, Realtime: true})
	if err != nil || !strings.Contains(s, `rename to "b"`) || !strings.Contains(s, `"public"."b" is 'hi'`) || !strings.Contains(s, "enable row level") || !strings.Contains(s, "add table") {
		t.Errorf("%v\n%s", err, s)
	}
	if _, _, err := BuildEditTableSQL("public", EditState{Name: "a"}, EditState{Name: "a"}); err == nil {
		t.Error("no change must be an error")
	}
	d, _, _ := BuildDuplicateSQL("public", "a", "a_copy", true, true)
	if !strings.Contains(d, "like") || !strings.Contains(d, "insert into") {
		t.Error(d)
	}
	if _, _, err := BuildDuplicateSQL("public", "a", "a", false, false); err == nil {
		t.Error("same name accepted")
	}
}

func TestJSONAndSQLCells(t *testing.T) {
	if jsonCell("bool", []byte("t")) != "true" || jsonCell("number", []byte("12.5")) != "12.5" || jsonCell("number", []byte("NaN")) != `"NaN"` ||
		jsonCell("json", []byte(`{"a":1}`)) != `{"a":1}` || jsonCell("text", nil) != "null" {
		t.Error("jsonCell")
	}
	if sqlCell("text", []byte("o'k")) != `'o''k'` || sqlCell("number", []byte("5")) != "5" || sqlCell("bool", []byte("f")) != "false" {
		t.Error("sqlCell")
	}
}
