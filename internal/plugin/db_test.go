package plugin

import (
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/config"
)

func TestGrantStatements(t *testing.T) {
	perms := []Permission{}
	for _, s := range []string{"read:auth.users(id,email)", "write:public.orders", "write:public.profiles(push_token)", "read:public.orders", "net:x.com", "cron"} {
		p, err := ParsePermission(s)
		if err != nil {
			t.Fatal(err)
		}
		perms = append(perms, p)
	}
	info := map[string]tableInfo{"public.orders": {Exists: true, Table: true, Sequences: []string{"public.orders_id_seq"}},
		"auth.users": {Exists: true, Table: true}, "public.profiles": {Exists: true}}
	got := strings.Join(grantStatements("p_ab_pl_x", perms, info), "\n")
	want := strings.Join([]string{
		`grant usage on schema "auth" to "p_ab_pl_x"`,
		`grant select ("email", "id") on table "auth"."users" to "p_ab_pl_x"`,
		`create policy "plugin_x_select" on "auth"."users" as permissive for select to "p_ab_pl_x" using (true)`,
		`grant usage on schema "public" to "p_ab_pl_x"`,
		`grant insert, update, delete on table "public"."orders" to "p_ab_pl_x"`,
		`grant usage on sequence public.orders_id_seq to "p_ab_pl_x"`,
		`create policy "plugin_x_insert" on "public"."orders" as permissive for insert to "p_ab_pl_x" with check (true)`,
		`create policy "plugin_x_update" on "public"."orders" as permissive for update to "p_ab_pl_x" using (true) with check (true)`,
		`create policy "plugin_x_delete" on "public"."orders" as permissive for delete to "p_ab_pl_x" using (true)`,
		`grant insert ("push_token"), update ("push_token") on table "public"."profiles" to "p_ab_pl_x"`,
		`grant select on table "public"."orders" to "p_ab_pl_x"`,
		`create policy "plugin_x_select" on "public"."orders" as permissive for select to "p_ab_pl_x" using (true)`,
	}, "\n")
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestTriggerSQL(t *testing.T) {
	got := triggerSQL("fcm-push", 2, Trigger{Table: "public.profiles", Events: []string{"insert", "delete"}, Run: "plugin_fcm_push.on_change"})
	want := `create trigger "plugin_fcm_push__2" after INSERT or DELETE on "public"."profiles" for each row execute function "plugin_fcm_push"."on_change"()`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestSplitMigration(t *testing.T) {
	stmts, err := splitMigration("001.sql", "create table a (id int);\n-- c\ncreate function f() returns int language sql as $$ select 1; $$;")
	if err != nil || len(stmts) != 2 {
		t.Fatalf("%v %v", stmts, err)
	}
	for _, bad := range []string{"commit", "BEGIN", "/* x */ rollback", "-- x\nsavepoint s", "end", "start transaction"} {
		if _, err := splitMigration("002.sql", "create table a (id int);\n"+bad+";"); err == nil || !strings.Contains(err.Error(), "002.sql: statement 2") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestLoginNames(t *testing.T) {
	if id, ok := idFromLogin("p_abcd", "p_abcd_pl_fcm_push"); !ok || id != "fcm-push" {
		t.Fatalf("%q %v", id, ok)
	}
	for _, bad := range []string{"postgres", "p_abcd_fn", "p_abcde_pl_x", "p_abcd_pl_", "p_abcd_pl_a__b", "p_abcd_pl_X"} {
		if _, ok := idFromLogin("p_abcd", bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	cfg := &config.Config{DBPassword: "cluster"}
	a, b := loginPassword(cfg, "p_abcd", "x1"), loginPassword(cfg, "p_abcd", "x2")
	if a == b || a == loginPassword(cfg, "p_abce", "x1") || len(a) != 64 || strings.Contains(a, "cluster") {
		t.Fatal("passwords must differ per database and plugin")
	}
	if pw, ok := jobLogin(cfg, "p_abcd", "p_abcd_pl_x1"); !ok || pw != a {
		t.Fatal("job login")
	}
	if _, ok := jobLogin(cfg, "p_abcd", "postgres"); ok {
		t.Fatal("postgres is not a plugin login")
	}
	if _, ok := jobLogin(cfg, "p_abcd", "p_other_pl_x1"); ok {
		t.Fatal("a login of another database")
	}
}

func TestStatusAndPending(t *testing.T) {
	r := &Record{}
	if statusOf(r, nil) != StatusInstalled || statusOf(r, []string{"K"}) != StatusNeedsSetup {
		t.Fatal("status")
	}
	r.Disabled = true
	if statusOf(r, []string{"K"}) != StatusDisabled {
		t.Fatal("disabled wins")
	}
	r.Orphaned = true
	if statusOf(r, nil) != StatusOrphaned {
		t.Fatal("orphaned wins")
	}
	pkg := &Package{Migrations: []Migration{{File: "001.sql", Checksum: "a"}, {File: "002.sql", Checksum: "b"}}}
	got, err := pendingMigrations(pkg, []AppliedMigration{{File: "001.sql", Checksum: "a"}, {File: "000_gone.sql", Checksum: "z"}})
	if err != nil || len(got) != 1 || got[0].File != "002.sql" {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := pendingMigrations(pkg, []AppliedMigration{{File: "001.sql", Checksum: "changed"}}); err == nil {
		t.Fatal("a changed recorded file must be refused")
	}
}

func TestFirstWord(t *testing.T) {
	for in, want := range map[string]string{"  Create table x": "create", "-- a\n/* b */ COMMIT": "commit", "-- only": "", "begin;": "begin"} {
		if got := firstWord(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
