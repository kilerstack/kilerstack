package builtin

import (
	"errors"
	"fmt"
	"strings"
)

// A postgres_changes filter string is what realtime-js sends: conditions
// joined by "," (AND), each "column=[not.]op.value". Values follow PostgREST
// quoting: a value with , ( ) " or \ is wrapped in double quotes and the quote
// and backslash are escaped with a backslash.

type pgFilter struct {
	Column string `json:"c"`
	Op     string `json:"o"`
	Value  string `json:"v"`
	Negate bool   `json:"n"`
}

var filterOps = map[string]bool{
	"eq": true, "neq": true, "lt": true, "lte": true, "gt": true, "gte": true, "in": true,
	"like": true, "ilike": true, "is": true, "match": true, "imatch": true, "isdistinct": true,
}

// parseFilters turns a filter string into conditions. An empty string means no filter.
func parseFilters(s string) ([]pgFilter, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts, err := splitTop(s, ',')
	if err != nil {
		return nil, err
	}
	out := make([]pgFilter, 0, len(parts))
	for _, p := range parts {
		col, rest, ok := strings.Cut(p, "=")
		col = strings.TrimSpace(col)
		if !ok || col == "" {
			return nil, fmt.Errorf("invalid filter %q: expected column=op.value", p)
		}
		f := pgFilter{Column: col}
		if r, ok := strings.CutPrefix(rest, "not."); ok {
			f.Negate, rest = true, r
		}
		op, val, ok := strings.Cut(rest, ".")
		if !ok || !filterOps[op] {
			return nil, fmt.Errorf("invalid filter %q: unknown operator", p)
		}
		f.Op = op
		if op == "in" {
			if !strings.HasPrefix(val, "(") || !strings.HasSuffix(val, ")") {
				return nil, fmt.Errorf("invalid filter %q: in needs (a,b,c)", p)
			}
			inner := val[1 : len(val)-1]
			items, err := splitTop(inner, ',')
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(inner) == "" {
				return nil, errors.New("in filter needs at least one value")
			}
			var b strings.Builder
			b.WriteByte('{')
			for i, it := range items {
				if i > 0 {
					b.WriteByte(',')
				}
				b.WriteString(pgArrayElem(unquote(strings.TrimSpace(it))))
			}
			b.WriteByte('}')
			f.Value = b.String()
		} else {
			f.Value = unquote(val)
		}
		out = append(out, f)
	}
	return out, nil
}

// pgArrayElem quotes one element of a Postgres array literal.
func pgArrayElem(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// splitTop splits s at sep, ignoring separators inside quotes or parentheses.
func splitTop(s string, sep byte) ([]string, error) {
	var out []string
	depth, start := 0, 0
	inQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ:
			if c == '\\' && i+1 < len(s) {
				i++
			} else if c == '"' {
				inQ = false
			}
		case c == '"':
			inQ = true
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth < 0 {
				return nil, errors.New("unbalanced parentheses in filter")
			}
		case c == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if inQ || depth != 0 {
		return nil, errors.New("unbalanced quotes or parentheses in filter")
	}
	out = append(out, s[start:])
	return out, nil
}

// unquote removes PostgREST-style quotes from a value.
func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		inner := v[1 : len(v)-1]
		var b strings.Builder
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
			}
			b.WriteByte(inner[i])
		}
		return b.String()
	}
	return v
}
