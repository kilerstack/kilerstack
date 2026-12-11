package plugin

import (
	"strings"
	"testing"
)

func TestSplitTOC(t *testing.T) {
	toc := `;
; Archive created at 2026-12-11
;
16; 2615 17916 SCHEMA - plugin_notes_demo p_ab_pl_notes_demo
4269; 0 0 ACL - SCHEMA plugin_notes_demo p_ab_pl_notes_demo
309; 1255 17942 FUNCTION plugin_notes_demo on_inbox() p_ab_pl_notes_demo
291; 1259 17926 TABLE plugin_notes_demo notes p_ab_pl_notes_demo
4255; 0 17926 TABLE DATA plugin_notes_demo notes p_ab_pl_notes_demo
4002; 2606 17934 CONSTRAINT plugin_notes_demo notes notes_pkey p_ab_pl_notes_demo
4351; 0 0 ACL plugin_notes_demo FUNCTION on_inbox() p_ab_pl_notes_demo
286; 1259 17843 TABLE public plugin_e2e_inbox supabase_admin
4250; 0 17843 TABLE DATA public plugin_e2e_inbox supabase_admin
4034; 2620 17946 TRIGGER public plugin_e2e_inbox plugin_notes_demo__1 supabase_admin
4035; 2620 17947 TRIGGER public plugin_e2e_inbox plugin_notes_demo_x__1 supabase_admin
17; 2615 17000 SCHEMA - plugin_other p_ab_pl_other
4100; 3256 18000 POLICY public rc_lessons premium_only supabase_admin
4101; 0 0 COMMENT public POLICY premium_only ON rc_lessons supabase_admin
4102; 3256 18001 POLICY plugin_notes_demo notes own_policy p_ab_pl_notes_demo
4103; 0 18002 ROW SECURITY public rc_lessons supabase_admin
`
	rest, late, per := splitTOC(toc, []string{"notes-demo"})
	mine := per["notes-demo"]
	for _, want := range []string{"FUNCTION plugin_notes_demo on_inbox()", "TABLE DATA plugin_notes_demo notes", "CONSTRAINT plugin_notes_demo",
		"ACL plugin_notes_demo FUNCTION"} {
		if !strings.Contains(mine, want) || strings.Contains(rest, want) {
			t.Errorf("%q belongs to the plugin pass", want)
		}
	}
	for _, gone := range []string{"SCHEMA - plugin_notes_demo", "ACL - SCHEMA plugin_notes_demo", "plugin_notes_demo__1"} {
		if strings.Contains(mine, gone) || strings.Contains(rest, gone) {
			t.Errorf("%q must be skipped (kilerstack makes it)", gone)
		}
	}
	for _, keep := range []string{"TABLE public plugin_e2e_inbox", "TABLE DATA public plugin_e2e_inbox", "plugin_notes_demo_x__1",
		"SCHEMA - plugin_other", "; Archive created", "ROW SECURITY public rc_lessons"} {
		if !strings.Contains(rest, keep) {
			t.Errorf("%q belongs to the superuser pass", keep)
		}
	}
	// A policy of the app can call an exported plugin function: it loads after the plugin passes.
	for _, want := range []string{"POLICY public rc_lessons premium_only", "COMMENT public POLICY premium_only"} {
		if !strings.Contains(late, want) || strings.Contains(rest, want) {
			t.Errorf("%q belongs to the late pass", want)
		}
	}
	if !strings.Contains(mine, "POLICY plugin_notes_demo notes own_policy") || strings.Contains(late, "own_policy") {
		t.Error("a policy in the plugin schema stays in the plugin pass")
	}
}
