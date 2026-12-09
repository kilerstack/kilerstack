package dbadmin

import "testing"

func TestNeedsAutocommit(t *testing.T) {
	yes := []string{
		"vacuum analyze public.items",
		"COMMIT",
		"begin",
		"create index concurrently idx on t (a)",
		"CREATE UNIQUE INDEX CONCURRENTLY idx ON t (a)",
		"drop index concurrently idx",
		"alter system set work_mem = '8MB'",
		"-- note\ncreate database other",
	}
	no := []string{
		"select 1",
		"create table t (id int)",
		"create index idx on t (a)",
		"insert into t values ('vacuum')",
		"select 'commit'",
		"/* begin */ select 1",
	}
	for _, s := range yes {
		if !NeedsAutocommit(s) {
			t.Errorf("want autocommit: %q", s)
		}
	}
	for _, s := range no {
		if NeedsAutocommit(s) {
			t.Errorf("want transaction: %q", s)
		}
	}
}

func TestSwitchesRole(t *testing.T) {
	yes := []string{"set role postgres", "SET LOCAL ROLE supabase_admin", "reset role", "set session authorization 'x'", "RESET ALL", "set session role x"}
	no := []string{"select 'set role x'", "-- reset role\nselect 1", "select role from t", "create role r", "alter role r set statement_timeout = 1"}
	for _, s := range yes {
		if !SwitchesRole(s) {
			t.Errorf("want role switch: %q", s)
		}
	}
	for _, s := range no {
		if SwitchesRole(s) {
			t.Errorf("want no role switch: %q", s)
		}
	}
}

func TestRowLimit(t *testing.T) {
	cases := map[int]int{-1: MaxExecRows, 0: DefaultRowLimit, 100: 100, 500: 500, 1000: 1000, 999999: MaxExecRows}
	for in, want := range cases {
		if got := RowLimit(in); got != want {
			t.Errorf("RowLimit(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestCleanSnippetName(t *testing.T) {
	if got := CleanSnippetName("  a \n b\t"); got != "a b" {
		t.Errorf("got %q", got)
	}
	long := ""
	for i := 0; i < 300; i++ {
		long += "x"
	}
	if got := CleanSnippetName(long); len([]rune(got)) != MaxSnippetName {
		t.Errorf("len %d", len(got))
	}
}
