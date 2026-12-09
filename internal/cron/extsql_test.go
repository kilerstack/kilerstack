package cron

import (
	"strings"
	"testing"
)

func TestSkipExtensionStatements(t *testing.T) {
	cases := []struct {
		name string
		in   string
		exts []string // extensions skipped, in order
		keep []string // substrings that must stay
		gone []string // substrings that must be gone
	}{
		{"plain", "create extension pg_cron;", []string{"pg_cron"}, nil, []string{"create extension"}},
		{"if not exists schema", "CREATE EXTENSION IF NOT EXISTS pg_net WITH SCHEMA extensions;", []string{"pg_net"}, nil, []string{"CREATE EXTENSION"}},
		{"quoted name", `create extension if not exists "pg_cron" cascade;`, []string{"pg_cron"}, nil, []string{"create extension"}},
		{"no semicolon at end", "select 1;\ncreate extension pg_cron", []string{"pg_cron"}, []string{"select 1;"}, []string{"create extension"}},
		{"other extension stays", "create extension vector;\ncreate extension pg_cron;", []string{"pg_cron"}, []string{"create extension vector;"}, nil},
		{"two", "create extension pg_cron; create extension pg_net;", []string{"pg_cron", "pg_net"}, nil, []string{"create extension"}},
		{"alter comment drop", "alter extension pg_cron update;\ncomment on extension pg_net is 'x';\ndrop extension if exists pg_cron;",
			[]string{"pg_cron", "pg_net", "pg_cron"}, nil, []string{"alter extension", "comment on", "drop extension"}},
		{"in string", "select 'create extension pg_cron;';", nil, []string{"create extension pg_cron;"}, nil},
		{"in comment", "-- create extension pg_cron;\n/* create extension pg_net; */\nselect 1;", nil, []string{"create extension pg_cron;", "pg_net"}, nil},
		{"in dollar body", "create function f() returns void language plpgsql as $$ begin create extension pg_cron; end $$;", nil,
			[]string{"create extension pg_cron;"}, nil},
		{"in tagged dollar body", "do $x$ begin execute 'create extension pg_net'; end $x$;", nil, []string{"create extension pg_net"}, nil},
		{"leading comment", "-- enable\ncreate extension pg_cron;", []string{"pg_cron"}, []string{"-- enable"}, []string{"create extension"}},
		{"cron name only as prefix", "create extension pg_cron_extra;", nil, []string{"pg_cron_extra"}, nil},
		{"semicolon in E string", `select E'a\';create extension pg_cron;'; create extension pg_net;`, []string{"pg_net"},
			[]string{"create extension pg_cron;"}, []string{"create extension pg_net"}},
		{"mixed drop list stays", "drop extension pg_cron, vector;", nil, []string{"drop extension pg_cron, vector;"}, nil},
	}
	for _, c := range cases {
		out, sk := SkipExtensionStatements(c.in)
		var got []string
		for _, s := range sk {
			got = append(got, s.Extension)
		}
		if strings.Join(got, ",") != strings.Join(c.exts, ",") {
			t.Errorf("%s: skipped %v, want %v\n%s", c.name, got, c.exts, out)
		}
		for _, k := range c.keep {
			if !strings.Contains(out, k) {
				t.Errorf("%s: output lost %q:\n%s", c.name, k, out)
			}
		}
		for _, g := range c.gone {
			if strings.Contains(out, g) {
				t.Errorf("%s: output still has %q:\n%s", c.name, g, out)
			}
		}
		if strings.Count(out, "\n") != strings.Count(c.in, "\n") {
			t.Errorf("%s: line count changed", c.name)
		}
	}
}

func TestSkipExtensionLines(t *testing.T) {
	in := "select 1;\n\n  create extension\n  pg_cron\n  with schema extensions;\nselect 2;\n"
	out, sk := SkipExtensionStatements(in)
	if len(sk) != 1 || sk[0].Line != 3 {
		t.Fatalf("skipped %+v", sk)
	}
	if !strings.Contains(sk[0].Warning(), "line 3") || !strings.Contains(sk[0].Warning(), "pg_cron") {
		t.Fatalf("warning %q", sk[0].Warning())
	}
	if strings.Count(out, "\n") != strings.Count(in, "\n") || !strings.HasSuffix(out, "select 2;\n") {
		t.Fatalf("out %q", out)
	}
}

func TestSkipNothing(t *testing.T) {
	in := "create table t(id int);\ninsert into t values (1);"
	out, sk := SkipExtensionStatements(in)
	if out != in || len(sk) != 0 {
		t.Fatalf("changed: %q %v", out, sk)
	}
}

func TestRewriteAlterDatabase(t *testing.T) {
	out, ok := RewriteAlterDatabase(`ALTER DATABASE postgres SET "app.settings.supabase_url" = 'https://x.test';`)
	if !ok || !strings.Contains(out, "quote_ident(current_database())") || !strings.Contains(out, `"app.settings.supabase_url" = 'https://x.test'`) {
		t.Fatalf("not rewritten: %v %s", ok, out)
	}
	if _, ok := RewriteAlterDatabase(`alter database "postgres" set x.y = 'z'`); !ok {
		t.Fatal("quoted name")
	}
	for _, s := range []string{"alter database other set x.y='1'", "alter table postgres add column a int", "select 'alter database postgres set a=1'"} {
		if _, ok := RewriteAlterDatabase(s); ok {
			t.Fatalf("rewrote %q", s)
		}
	}
}
