package dbadmin

import "testing"

func TestSafeExpr(t *testing.T) {
	ok := []string{"", "true", "(select auth.uid()) = user_id", "name = 'x'", "realtime.messages.extension = 'broadcast'"}
	bad := []string{"true; drop table x", "true -- c", "true /* c */", "(true", "true)", "'open"}
	for _, s := range ok {
		if !safeExpr(s) {
			t.Errorf("safeExpr(%q) = false", s)
		}
	}
	for _, s := range bad {
		if safeExpr(s) {
			t.Errorf("safeExpr(%q) = true", s)
		}
	}
}

func TestAdvisorRulesAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range advisorRules {
		if seen[r.Name] {
			t.Errorf("duplicate rule %s", r.Name)
		}
		seen[r.Name] = true
		if r.Title == "" || r.Description == "" || r.Remediation == "" || r.SQL == "" {
			t.Errorf("rule %s is incomplete", r.Name)
		}
		if r.Category != CategorySecurity && r.Category != CategoryPerformance {
			t.Errorf("rule %s has category %q", r.Name, r.Category)
		}
	}
	if len(advisorRules) < 8 {
		t.Errorf("only %d rules", len(advisorRules))
	}
}
