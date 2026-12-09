package monitor

import (
	"strings"
	"testing"
)

func TestRedactLine(t *testing.T) {
	cases := []struct{ in, gone string }{
		{`[local] 2026-12-08 22:38:53.407 UTC [81] postgres@postgres LOG:  statement: ALTER USER supabase_admin WITH PASSWORD 'S3cr3t-Pw'`, "S3cr3t-Pw"},
		{`statement: create role x login password E'it''s-secret'`, "secret"},
		{`statement: ALTER ROLE a PASSWORD $$dollar-pw$$ VALID UNTIL 'infinity'`, "dollar-pw"},
		{`statement: alter role a with encrypted password 'SCRAM-SHA-256$4096:abcd$xxxx:yyyy'`, "abcd"},
		{`connect postgres://app:Sup3rS3cret@db:5432/app failed`, "Sup3rS3cret"},
		{`hash md5` + strings.Repeat("a", 32), strings.Repeat("a", 32)},
	}
	for _, c := range cases {
		got := RedactLine(c.in)
		if strings.Contains(got, c.gone) {
			t.Errorf("not redacted: %q -> %q", c.in, got)
		}
	}
	plain := `LOG:  statement: select 1 as password_check`
	if got := RedactLine(plain); got != plain {
		t.Errorf("plain line changed: %q", got)
	}
}

func TestScoper(t *testing.T) {
	a, b := strings.Repeat("a", 20), strings.Repeat("b", 20)
	s := newScoper("db", a)
	lines := []struct {
		l    string
		want bool
	}{
		{`[local] 2026-12-08 22:38:53.407 UTC [81] postgres@p_` + a + ` LOG:  statement: select 1`, true},
		{`[local] 2026-12-08 22:38:53.407 UTC [82] postgres@p_` + b + ` LOG:  statement: insert into x values ('CARD')`, false},
		{"\t continuation of the statement of B", false},
		{`2026-12-08 22:38:54.000 UTC [1] LOG:  checkpoint starting: time`, true},
		{"\t continuation of an instance line", true},
		{`[local] 2026-12-08 22:38:55.000 UTC [83] postgres@kilerstack LOG:  statement: select 2`, false},
	}
	for _, c := range lines {
		if got := s.keep(c.l); got != c.want {
			t.Errorf("keep(%q) = %v, want %v", c.l, got, c.want)
		}
	}
	g := newScoper("kilerstack", a)
	if !g.keep(`level=INFO msg=x ref=`+a) || g.keep(`level=INFO msg=x ref=`+b) || !g.keep(`level=INFO msg=started`) {
		t.Error("kilerstack scoping")
	}
	if newScoper("db", "") != nil || newScoper("auth", a) != nil {
		t.Error("only db and kilerstack with a ref are scoped")
	}
}
