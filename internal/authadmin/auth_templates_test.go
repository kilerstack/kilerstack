package authadmin

import "testing"

func TestTemplateDefs(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range TemplateDefs {
		if seen[d.Slug] || seen[d.Env] {
			t.Errorf("duplicate %s / %s", d.Slug, d.Env)
		}
		seen[d.Slug], seen[d.Env] = true, true
		if err := checkTemplate(d.Body); err != nil {
			t.Errorf("%s: default body does not parse: %v", d.Slug, err)
		}
		if err := checkTemplate(d.Subject); err != nil {
			t.Errorf("%s: default subject does not parse: %v", d.Slug, err)
		}
		if templateDef(d.Slug) == nil {
			t.Errorf("%s not found", d.Slug)
		}
	}
	if templateDef("../etc/passwd") != nil {
		t.Error("unknown slug accepted")
	}
	if checkTemplate("{{ .Foo ") == nil {
		t.Error("broken template accepted")
	}
}

func TestBanRe(t *testing.T) {
	for _, ok := range []string{"none", "24h", "876000h"} {
		if !banRe.MatchString(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "24", "1d", "24h; drop", "-5h", "none "} {
		if banRe.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
