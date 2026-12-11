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
`
	rest, per := splitTOC(toc, []string{"notes-demo"})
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
		"SCHEMA - plugin_other", "; Archive created"} {
		if !strings.Contains(rest, keep) {
			t.Errorf("%q belongs to the superuser pass", keep)
		}
	}
}
