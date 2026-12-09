package dbadmin

import (
	"strings"
	"testing"
)

func TestDangerous(t *testing.T) {
	cases := map[string]int{
		"select 1":                                              0,
		"delete from t where id = 1":                            0,
		"delete from public.t":                                  1,
		"update t set a = 1":                                    1,
		"update t set a = 1 where b = 2":                        0,
		"drop table t":                                          1,
		"truncate t":                                            1,
		"select 'delete from x'":                                0,
		"-- drop table t\nselect 1":                             0,
		"select 1; drop table a; delete from b":                 2,
		"alter table public.todos drop column title":            1,
		"alter table t add column x int":                        0,
		"DELETE FROM public.todos WHERE true":                   1,
		"delete from t where 1=1":                               1,
		"delete from t where id = 1 or true":                    0,
		"do $$ begin delete from public.todos; end $$":          1,
		"with d as (delete from t returning *) select * from d": 1,
		"drop owned by foo":                                     1,
	}
	for sql, want := range cases {
		if got := len(Dangerous(sql)); got != want {
			t.Errorf("Dangerous(%q) = %d, want %d", sql, got, want)
		}
	}
}

func TestBuildCreateTable(t *testing.T) {
	sql, _, err := BuildCreateTable(NewTable{Schema: "public", Name: "todos", RLS: true, Columns: []NewColumn{
		{Name: "id", Type: "uuid", Default: "gen_random_uuid()", PK: true}, {Name: "title", Type: "text", Nullable: true}}})
	if err != nil || !strings.Contains(sql, `primary key ("id")`) || !strings.Contains(sql, "enable row level security") {
		t.Fatalf("%v\n%s", err, sql)
	}
	for _, bad := range []NewTable{
		{Schema: "public", Name: "1x", Columns: []NewColumn{{Name: "a", Type: "text"}}},
		{Schema: "public", Name: "x", Columns: []NewColumn{{Name: "a", Type: "text; drop table y"}}},
		{Schema: "public", Name: "x", Columns: []NewColumn{{Name: "a", Type: "text", Default: "1; drop"}}},
		{Schema: "public", Name: "x", Columns: []NewColumn{{Name: "a", Type: "text"}, {Name: "a", Type: "int4"}}},
		{Schema: "public", Name: "x"},
	} {
		if _, _, err := BuildCreateTable(bad); err == nil {
			t.Errorf("expected an error for %+v", bad)
		}
	}
}

func TestLineCol(t *testing.T) {
	if l, c := lineCol("select 1\nfrom x", 12, 3); l != 4 || c != 3 {
		t.Errorf("got %d:%d", l, c)
	}
}
