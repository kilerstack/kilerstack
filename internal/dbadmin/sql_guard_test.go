package dbadmin

import "testing"

func TestIsPlainRead(t *testing.T) {
	yes := []string{"select * from t", "SELECT a.id, b.a from big a, nopk b", "with x as (select 1) select * from x", "table t", "values (1),(2)", "select 'insert into'"}
	no := []string{"insert into t values (1) returning *", "update t set a=1 returning *", "with d as (delete from t returning *) select * from d",
		"select nextval('s') from generate_series(1,10)", "select * into n from t", "select * from t for update", "create table x(a int)", "select pg_terminate_backend(1)"}
	for _, s := range yes {
		if !isPlainRead(s) {
			t.Errorf("want plain read: %q", s)
		}
	}
	for _, s := range no {
		if isPlainRead(s) {
			t.Errorf("want not a plain read: %q", s)
		}
	}
}

func TestElevationRefusal(t *testing.T) {
	deny := []string{"copy o from program 'id'", "select pg_read_file('/etc/passwd',0,40)", "select pg_terminate_backend(pid) from pg_stat_activity",
		"alter system set work_mem='1GB'", "select dblink_connect('x')", "copy t from '/etc/passwd'", "create extension adminpack"}
	ok := []string{"create policy p on storage.objects for select using (true)", "alter table storage.objects enable row level security", "select 1"}
	for _, s := range deny {
		if elevationRefusal(s) == "" {
			t.Errorf("want refusal: %q", s)
		}
	}
	for _, s := range ok {
		if elevationRefusal(s) != "" {
			t.Errorf("want no refusal: %q", s)
		}
	}
}

func TestRunKeyIsPerProject(t *testing.T) {
	r := runningSet{m: map[string]int32{}}
	r.set("a", "run1", 7)
	if _, ok := r.get("b", "run1"); ok {
		t.Error("project b must not see the run of project a")
	}
	if pid, ok := r.get("a", "run1"); !ok || pid != 7 {
		t.Error("project a lost its run")
	}
}

func TestSwitchesRoleQuoted(t *testing.T) {
	for _, s := range []string{`set "role" to postgres`, "set session_authorization to default", "SET LOCAL ROLE x"} {
		if !SwitchesRole(s) {
			t.Errorf("want role switch: %q", s)
		}
	}
}
