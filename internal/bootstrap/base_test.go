package bootstrap

import (
	"regexp"
	"strings"
	"testing"
)

// The base layer runs on every start of a non-default image, so it must stay idempotent
// and must never destroy anything. These checks catch the usual mistakes.
func TestImageBaseSQLIsSafeToRepeat(t *testing.T) {
	sql := ImageBaseSQL()
	if strings.TrimSpace(sql) == "" {
		t.Fatal("image_base.sql is empty")
	}
	lower := strings.ToLower(sql)
	for _, bad := range []string{"drop role", "drop schema", "drop database", "drop table", "truncate", "delete from", "\\connect", "\\c "} {
		if strings.Contains(lower, bad) {
			t.Errorf("image_base.sql contains %q", bad)
		}
	}
	// Every CREATE ROLE sits behind a "not exists" check.
	roleRe := regexp.MustCompile(`(?i)if not exists \(select from pg_roles where rolname = '([a-z_]+)'\) then\s+create role ([a-z_]+)`)
	guarded := map[string]bool{}
	for _, m := range roleRe.FindAllStringSubmatch(sql, -1) {
		if m[1] != m[2] {
			t.Errorf("guard checks %q but creates %q", m[1], m[2])
		}
		guarded[m[2]] = true
	}
	if n := len(regexp.MustCompile(`(?i)\bcreate role\b`).FindAllString(sql, -1)); n != len(guarded) {
		t.Errorf("%d create role statements, %d guarded", n, len(guarded))
	}
	for _, r := range baseRoles {
		if !guarded[r] {
			t.Errorf("role %s is not created by the base layer", r)
		}
	}
	// Every schema and table is created "if not exists".
	for _, line := range strings.Split(lower, "\n") {
		l := strings.TrimSpace(line)
		if (strings.HasPrefix(l, "create schema ") || strings.HasPrefix(l, "create table ") || strings.HasPrefix(l, "create extension ")) &&
			!strings.Contains(l, "if not exists") {
			t.Errorf("not idempotent: %s", l)
		}
	}
}
