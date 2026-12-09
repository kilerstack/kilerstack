package builtin

import (
	"reflect"
	"testing"
)

func TestParseFilters(t *testing.T) {
	cases := []struct {
		in   string
		want []pgFilter
	}{
		{"", nil},
		{"id=eq.5", []pgFilter{{"id", "eq", "5", false}}},
		{"family_id=eq.0b9e1c1e-0000-4000-8000-000000000001", []pgFilter{{"family_id", "eq", "0b9e1c1e-0000-4000-8000-000000000001", false}}},
		{"n=gte.3,n=lt.10", []pgFilter{{"n", "gte", "3", false}, {"n", "lt", "10", false}}},
		{"status=neq.done", []pgFilter{{"status", "neq", "done", false}}},
		{"id=in.(1,2,3)", []pgFilter{{"id", "in", `{"1","2","3"}`, false}}},
		{`name=in.("a,b",c)`, []pgFilter{{"name", "in", `{"a,b","c"}`, false}}},
		{`name=eq."a,b (c)"`, []pgFilter{{"name", "eq", "a,b (c)", false}}},
		{`name=eq."say \"hi\""`, []pgFilter{{"name", "eq", `say "hi"`, false}}},
		{"name=not.like.a%", []pgFilter{{"name", "like", "a%", true}}},
		{"done=is.null", []pgFilter{{"done", "is", "null", false}}},
		{"v=isdistinct.3", []pgFilter{{"v", "isdistinct", "3", false}}},
		{"t=match.^a.*z$", []pgFilter{{"t", "match", "^a.*z$", false}}},
	}
	for _, c := range cases {
		got, err := parseFilters(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %+v want %+v", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"id", "=eq.1", "id=zz.1", "id=in.1,2", "id=in.()", `n=eq."open`, "n=eq.(1", "id=eq.1)"} {
		if _, err := parseFilters(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
