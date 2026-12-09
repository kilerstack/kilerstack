package dbadmin

import (
	"strings"
	"testing"
)

func TestPolicySQL(t *testing.T) {
	sql, err := PolicySQL(PolicySpec{Schema: "public", Table: "todos", Name: "Own rows", Command: "select", Roles: []string{"authenticated"}, Using: "(select auth.uid()) = user_id"})
	if err != nil {
		t.Fatal(err)
	}
	want := "create policy \"Own rows\"\non \"public\".\"todos\"\nas permissive\nfor select\nto authenticated\nusing (\n  (select auth.uid()) = user_id\n);"
	if sql != want {
		t.Fatalf("got\n%s\nwant\n%s", sql, want)
	}
}

func TestPolicySQLDefaults(t *testing.T) {
	sql, err := PolicySQL(PolicySpec{Schema: "public", Table: "t", Name: "n", Command: "INSERT", Check: "true", Using: "ignored"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "to public") || !strings.Contains(sql, "with check (") || strings.Contains(sql, "using") || strings.Contains(sql, "ignored") {
		t.Fatalf("bad statement:\n%s", sql)
	}
	// Quote handling: a name with a double quote is refused, a role that needs quoting is quoted.
	if _, err := PolicySQL(PolicySpec{Schema: "public", Table: "t", Name: `a"b`, Command: "SELECT", Using: "true"}); err == nil {
		t.Fatal("quote in name accepted")
	}
	sql, _ = PolicySQL(PolicySpec{Schema: "public", Table: "t", Name: "n", Command: "SELECT", Using: "true", Roles: []string{"Mixed Role", "user"}})
	if !strings.Contains(sql, `to "Mixed Role", "user"`) {
		t.Fatalf("roles not quoted:\n%s", sql)
	}
}

func TestPolicyValidation(t *testing.T) {
	cases := map[string]PolicySpec{
		"name":  {Schema: "public", Table: "t", Command: "SELECT", Using: "true"},
		"using": {Schema: "public", Table: "t", Name: "n", Command: "SELECT"},
		"check": {Schema: "public", Table: "t", Name: "n", Command: "INSERT"},
		"table": {Name: "n", Command: "SELECT", Using: "true"},
	}
	for field, spec := range cases {
		err := spec.Validate()
		fe, ok := err.(FieldErrors)
		if !ok || fe[field] == "" {
			t.Errorf("%s: got %v", field, err)
		}
	}
}

func TestCheckExprRejectsStatementBreakers(t *testing.T) {
	bad := []string{
		"true); drop table x; --",
		"true; select 1",
		"a = 1 -- comment",
		"a = 1 /* c */",
		"(a = 1",
		"a = 1)",
		"a = 'open",
		"$$ x $$",
		"$tag$ x $tag$",
		"E'\\'' or true",
		"a = \"open",
	}
	for _, e := range bad {
		if err := checkExpr(e); err == nil {
			t.Errorf("accepted %q", e)
		}
	}
	good := []string{
		"true",
		"(select auth.uid()) = user_id",
		"name ~ '\\d+'",
		"note <> 'a;b -- not a comment'",
		"x = 'it''s'",
		"team_id in (\n  select team_id from public.members where user_id = (select auth.uid())\n)",
		`"Odd;Name" = 1`,
	}
	for _, e := range good {
		if err := checkExpr(e); err != nil {
			t.Errorf("rejected %q: %v", e, err)
		}
	}
}

func TestDropPolicySQL(t *testing.T) {
	s, err := DropPolicySQL("public", "t", "My policy")
	if err != nil || s != `drop policy "My policy" on "public"."t";` {
		t.Fatalf("%q %v", s, err)
	}
	if _, err := DropPolicySQL("public", "t", `x" on y; --`); err == nil {
		t.Fatal("injection accepted")
	}
}
