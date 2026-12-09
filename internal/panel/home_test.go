package panel

import (
	"strings"
	"testing"
	"time"
)

func TestListOptsApply(t *testing.T) {
	rows := []projRow{
		{Name: "Zeta", Ref: "zetaa", Status: "running", Created: time.Unix(300, 0), DBBytes: 5},
		{Name: "alpha", Ref: "alphb", Status: "stopped", Created: time.Unix(100, 0), DBBytes: 50},
		{Name: "Mid", Ref: "midcc", Status: "running", Created: time.Unix(200, 0), DBBytes: 20},
	}
	names := func(r []projRow) string {
		var s []string
		for _, x := range r {
			s = append(s, x.Name)
		}
		return strings.Join(s, ",")
	}
	if got := names(listOpts{Sort: "name"}.apply(rows)); got != "alpha,Mid,Zeta" {
		t.Errorf("name sort: %s", got)
	}
	if got := names(listOpts{Sort: "created"}.apply(rows)); got != "Zeta,Mid,alpha" {
		t.Errorf("created sort: %s", got)
	}
	if got := names(listOpts{Sort: "size"}.apply(rows)); got != "alpha,Mid,Zeta" {
		t.Errorf("size sort: %s", got)
	}
	if got := names(listOpts{Sort: "name", Status: "running"}.apply(rows)); got != "Mid,Zeta" {
		t.Errorf("status filter: %s", got)
	}
	if got := names(listOpts{Sort: "name", Q: "ALPH"}.apply(rows)); got != "alpha" {
		t.Errorf("search (case-insensitive, name): %s", got)
	}
	if got := names(listOpts{Sort: "name", Q: "midc"}.apply(rows)); got != "Mid" {
		t.Errorf("search by ref: %s", got)
	}
	if o := (listOpts{Q: "x", View: "list", Sort: "created"}); o.QS() != "q=x&sort=created&view=list" || !o.Filtered() {
		t.Errorf("QS = %s", o.QS())
	}
}

func TestHomeHelpers(t *testing.T) {
	if migrationDate("20240115103000") != "Jan 15, 2024" {
		t.Error("migrationDate")
	}
	if migrationDate("abc") != "version abc" {
		t.Error("migrationDate fallback")
	}
	if relTime(time.Now().Add(-3*time.Hour)) != "3 hours ago" || relTime(time.Now().Add(-5*24*time.Hour)) != "5 days ago" {
		t.Error("relTime")
	}
	if envSnippet("next", "http://x", "k") != "NEXT_PUBLIC_SUPABASE_URL=http://x\nNEXT_PUBLIC_SUPABASE_ANON_KEY=k\n" {
		t.Error("envSnippet")
	}
	if pct(1, 1000) != 1 || pct(0, 10) != 0 || pct(50, 100) != 50 || pct(5, 0) != 0 || pct(300, 100) != 100 {
		t.Error("pct")
	}
	if formatRate(99.97) != "100%" || formatRate(98.94) != "98.9%" {
		t.Errorf("formatRate: %s %s", formatRate(99.97), formatRate(98.94))
	}
}

func TestClaimsOf(t *testing.T) {
	// header {"alg":"HS256"}, payload {"role":"anon","exp":4102444800}
	tok := "eyJhbGciOiJIUzI1NiJ9.eyJyb2xlIjoiYW5vbiIsImV4cCI6NDEwMjQ0NDgwMH0.sig"
	if headerAlg(tok) != "HS256" {
		t.Error("alg")
	}
	cl := claimsOf(tok)
	if cl["role"] != "anon" || cl["exp"].(float64) != 4102444800 {
		t.Errorf("claims: %v", cl)
	}
	if claimsOf("nope") != nil {
		t.Error("bad token must give nil")
	}
}

func TestShortcutGroups(t *testing.T) {
	g := shortcutGroups()
	var goTo shortcutGroup
	for _, x := range g {
		if strings.HasPrefix(x.Title, "Go to") {
			goTo = x
		}
	}
	if len(goTo.Rows) < 3 {
		t.Fatalf("go-to rows: %v", goTo.Rows)
	}
	found := false
	for _, r := range goTo.Rows {
		found = found || (len(r.Keys) == 2 && r.Keys[0] == "G" && r.Keys[1] == "H" && r.What == "Home")
	}
	if !found {
		t.Error("G H Home missing")
	}
}

func TestConnectSteps(t *testing.T) {
	steps := frameworkSteps("vite", "http://p.test", "ANON")
	if len(steps) != 3 || !strings.Contains(steps[1].Blocks[0].Text, "VITE_SUPABASE_URL=http://p.test") || !strings.Contains(steps[2].Blocks[0].Text, "import.meta.env.VITE_SUPABASE_URL") {
		t.Errorf("vite steps: %+v", steps)
	}
	for _, s := range append(frameworkSteps("next", "u", "a"), curlSteps("u", "a")...) {
		for _, b := range s.Blocks {
			if strings.Contains(b.Text, "service_role") {
				t.Error("the Connect sheet must never mention a service_role key")
			}
		}
	}
}
