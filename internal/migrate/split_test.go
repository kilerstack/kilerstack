package migrate

import (
	"reflect"
	"testing"
)

func TestSplit(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want []string
	}{
		{"two statements", "select 1; select 2;", []string{"select 1", "select 2"}},
		{"no trailing semicolon", "select 1;\nselect 2", []string{"select 1", "select 2"}},
		{"semicolon in string", "insert into t values ('a;b'); select 1", []string{"insert into t values ('a;b')", "select 1"}},
		{"doubled quote", "select 'it''s;ok'; select 2", []string{"select 'it''s;ok'", "select 2"}},
		{"E string escape", `select E'a\';b'; select 2`, []string{`select E'a\';b'`, "select 2"}},
		{"plain string keeps backslash", `select 'a\'; select 2`, []string{`select 'a\'`, "select 2"}},
		{"quoted identifier", `select "a;b" from t; select 2`, []string{`select "a;b" from t`, "select 2"}},
		{"line comment", "-- a;b\nselect 1; -- trailing; x\nselect 2", []string{"-- a;b\nselect 1", "-- trailing; x\nselect 2"}},
		{"block comment nested", "/* a; /* b; */ c; */ select 1; select 2", []string{"/* a; /* b; */ c; */ select 1", "select 2"}},
		{"only comments dropped", "-- nothing\n;\n/* x */;", nil},
		{"dollar quote", "create function f() returns int as $$ begin return 1; end; $$ language plpgsql; select 2",
			[]string{"create function f() returns int as $$ begin return 1; end; $$ language plpgsql", "select 2"}},
		{"tagged dollar quote", "create function f() returns text as $body$ select ';$$'; $body$ language sql; select 2",
			[]string{"create function f() returns text as $body$ select ';$$'; $body$ language sql", "select 2"}},
		{"positional parameter is not a dollar quote", "select $1; select 2", []string{"select $1", "select 2"}},
		{"begin atomic", "create function f() returns int language sql begin atomic select 1; select case when true then 2 end; end; select 3",
			[]string{"create function f() returns int language sql begin atomic select 1; select case when true then 2 end; end", "select 3"}},
		{"begin block outside function stays split", "begin; select 1; commit;", []string{"begin", "select 1", "commit"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Split(c.sql)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Split(%q)\n got  %q\n want %q", c.sql, got, c.want)
			}
		})
	}
}

func TestSkipAndTxControl(t *testing.T) {
	skip := []string{
		"create extension pg_cron",
		"CREATE EXTENSION IF NOT EXISTS pg_cron WITH SCHEMA extensions",
		`-- enable cron
create extension if not exists "pg_net" with schema extensions`,
		"drop extension if exists pg_net",
		"comment on extension pg_cron is 'x'",
	}
	for _, s := range skip {
		if ok, _ := SkipStatement(s); !ok {
			t.Errorf("want skip: %q", s)
		}
	}
	keep := []string{"create extension if not exists vector", "create extension pg_cron_extra", "select cron.schedule('a','* * * * *','select 1')"}
	for _, s := range keep {
		if ok, _ := SkipStatement(s); ok {
			t.Errorf("must not skip: %q", s)
		}
	}
	for _, s := range []string{"BEGIN", "begin transaction", "COMMIT", "end", "start transaction isolation level serializable"} {
		if !isTxControl(s) {
			t.Errorf("want tx control: %q", s)
		}
	}
	for _, s := range []string{"select 1", "create table begin_x(i int)", "end_user"} {
		if isTxControl(s) {
			t.Errorf("not tx control: %q", s)
		}
	}
}

func TestRewriteConcurrently(t *testing.T) {
	got, note := rewriteStatement("CREATE UNIQUE INDEX CONCURRENTLY i ON t(a)")
	if got != "CREATE UNIQUE INDEX i ON t(a)" || note == "" {
		t.Fatalf("got %q %q", got, note)
	}
	got, note = rewriteStatement("create index i on t(a)")
	if got != "create index i on t(a)" || note != "" {
		t.Fatalf("got %q %q", got, note)
	}
}

func TestVersionAndName(t *testing.T) {
	cases := []struct{ in, v, n string }{
		{"20240101000000_create_profiles.sql", "20240101000000", "create_profiles"},
		{"006_harden_auth_user_triggers.sql", "006", "harden_auth_user_triggers"},
		{"complete_scheme_new.sql", "complete_scheme_new", "complete_scheme_new"},
		{"/tmp/x/007_a.sql", "007", "a"},
	}
	for _, c := range cases {
		v, n := versionAndName(c.in)
		if v != c.v || n != c.n {
			t.Errorf("%s: got %q %q", c.in, v, n)
		}
	}
	if !lessVersion("006_a.sql", "20240101000000_b.sql") || !lessVersion("2_a.sql", "10_b.sql") {
		t.Error("numeric ordering is wrong")
	}
}
