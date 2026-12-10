package mcp

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// P is a JSON Schema fragment.
type P = map[string]any

// Tool is one MCP tool.
type Tool struct {
	Name        string
	Title       string
	Description string
	Schema      P // inputSchema, type object

	// Annotations (MCP 2025-06-18). They describe the behaviour, so a client
	// can decide when to ask the user.
	ReadOnly    bool // no change at all
	Destructive bool // may delete or overwrite data (meaningful when !ReadOnly)
	Idempotent  bool // the same call twice has the same effect
	OpenWorld   bool // reaches a system outside the kilerstack server

	// AllowReadOnly keeps a non-read-only tool available in read-only mode.
	// Its handler must enforce read-only itself (run_sql does).
	AllowReadOnly bool
	// Untrusted marks tools whose result holds data written by other people or
	// programs (rows, logs, function output). A notice precedes the text.
	Untrusted bool
	// Timeout of one call; zero means one minute.
	Timeout time.Duration

	Handler func(ctx context.Context, e *Env, a Args) (any, error)
}

func (t *Tool) timeout() time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return time.Minute
}

// Output is a result with options. A handler may return a plain value (it is
// printed as JSON) or an *Output.
type Output struct {
	Value any    // printed as indented JSON
	Text  string // used when Value is nil
	// IsError sets isError in the MCP result. The text still holds the report.
	IsError bool
	// Relaxed skips the pattern masking (JWT, "token" fields) and keeps only the
	// literal secrets. Only for tools whose job is to return such a value.
	Relaxed bool
	// NoMask skips all masking. Only for a value the caller asked for by name
	// (a new admin token, the keys of get_project_keys with include_secret).
	NoMask bool
}

// ---- schema helpers ----

func str(desc string) P { return P{"type": "string", "description": desc} }

func strMax(desc string, max int) P {
	return P{"type": "string", "description": desc, "maxLength": max}
}

func enumStr(desc string, vals ...string) P {
	e := make([]any, len(vals))
	for i, v := range vals {
		e[i] = v
	}
	return P{"type": "string", "description": desc, "enum": e}
}

func boolean(desc string) P { return P{"type": "boolean", "description": desc} }

func integer(desc string, min, max int) P {
	return P{"type": "integer", "description": desc, "minimum": min, "maximum": max}
}

func strList(desc string) P {
	return P{"type": "array", "description": desc, "items": P{"type": "string"}}
}

func objectOf(desc string, props P, required ...string) P {
	o := P{"type": "object", "description": desc, "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

// freeObject is an object with free keys, every value a string.
func stringMap(desc string) P {
	return P{"type": "object", "description": desc, "additionalProperties": P{"type": "string"}}
}

// schema builds the inputSchema of a tool.
func schema(props P, required ...string) P {
	s := P{"type": "object", "properties": props, "additionalProperties": false}
	if props == nil {
		s["properties"] = P{}
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

const refPattern = `^[a-z][a-z0-9]{3,29}$`

var refRe = regexp.MustCompile(refPattern)

func refProp() P {
	return P{"type": "string", "pattern": refPattern, "description": "Project ref, 4 to 30 characters (a-z, 0-9). List refs with list_projects."}
}

// with returns props plus the extra entries.
func with(props P, extra P) P {
	out := P{}
	for k, v := range props {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// proj returns the property set of a tool that works on one project.
func proj(extra P) P { return with(P{"project": refProp()}, extra) }

// confirmProps are the two guard fields of a destructive tool.
func confirmProps(refWhat string) P {
	return P{
		"confirm":     boolean("Must be true. Ask the user first, then repeat the call with true."),
		"confirm_ref": str("Repeat " + refWhat + " exactly. The call fails when it does not match."),
	}
}

// ---- validation ----

// validate checks a value against the small subset of JSON Schema that the
// tools use: type (also a list), enum, required, properties,
// additionalProperties, items, minimum, maximum, minLength, maxLength, pattern.
func validate(s P, v any, path string) error {
	if s == nil {
		return nil
	}
	if t, ok := s["type"]; ok {
		if !typeMatches(t, v) {
			return fmt.Errorf("%s must be of type %v", path, t)
		}
	}
	if e, ok := s["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if x == v {
				found = true
			}
		}
		if !found {
			parts := make([]string, len(e))
			for i, x := range e {
				parts[i] = fmt.Sprint(x)
			}
			return fmt.Errorf("%s must be one of: %s", path, strings.Join(parts, ", "))
		}
	}
	switch x := v.(type) {
	case string:
		if n, ok := toInt(s["minLength"]); ok && len(x) < n {
			return fmt.Errorf("%s is too short (minimum %d)", path, n)
		}
		if n, ok := toInt(s["maxLength"]); ok && len(x) > n {
			return fmt.Errorf("%s is too long (maximum %d characters)", path, n)
		}
		if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(x) {
			return fmt.Errorf("%s has a bad format", path)
		}
	case float64:
		if n, ok := toFloat(s["minimum"]); ok && x < n {
			return fmt.Errorf("%s must be at least %v", path, n)
		}
		if n, ok := toFloat(s["maximum"]); ok && x > n {
			return fmt.Errorf("%s must be at most %v", path, n)
		}
	case []any:
		if n, ok := toInt(s["maxItems"]); ok && len(x) > n {
			return fmt.Errorf("%s has too many items (maximum %d)", path, n)
		}
		if it, ok := s["items"].(P); ok {
			for i, el := range x {
				if err := validate(it, el, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case map[string]any:
		props, _ := s["properties"].(P)
		if req, ok := s["required"].([]string); ok {
			for _, r := range req {
				if _, have := x[r]; !have {
					return fmt.Errorf("%s: %q is required", pathOr(path), r)
				}
			}
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sub, known := props[k].(P)
			switch {
			case known:
				if err := validate(sub, x[k], joinPath(path, k)); err != nil {
					return err
				}
			case s["additionalProperties"] == false:
				return fmt.Errorf("%s: unknown field %q", pathOr(path), k)
			default:
				if ap, ok := s["additionalProperties"].(P); ok {
					if err := validate(ap, x[k], joinPath(path, k)); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func pathOr(p string) string {
	if p == "" {
		return "arguments"
	}
	return p
}

func joinPath(p, k string) string {
	if p == "" {
		return k
	}
	return p + "." + k
}

func typeMatches(t any, v any) bool {
	switch tt := t.(type) {
	case string:
		return oneType(tt, v)
	case []string:
		for _, x := range tt {
			if oneType(x, v) {
				return true
			}
		}
		return false
	case []any:
		for _, x := range tt {
			if s, ok := x.(string); ok && oneType(s, v) {
				return true
			}
		}
		return false
	}
	return true
}

func oneType(t string, v any) bool {
	switch t {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f) && !math.IsInf(f, 0)
	case "number":
		_, ok := v.(float64)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "null":
		return v == nil
	}
	return true
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case float64:
		return int(x), true
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// ---- arguments ----

// Args are the validated arguments of a call.
type Args map[string]any

// Has reports whether the caller sent the field.
func (a Args) Has(k string) bool { _, ok := a[k]; return ok }

// Str returns a string field, or "".
func (a Args) Str(k string) string { s, _ := a[k].(string); return s }

// Bool returns a boolean field, or false.
func (a Args) Bool(k string) bool { b, _ := a[k].(bool); return b }

// BoolOr returns a boolean field, or def when absent.
func (a Args) BoolOr(k string, def bool) bool {
	if b, ok := a[k].(bool); ok {
		return b
	}
	return def
}

// Int returns an integer field, or def when absent.
func (a Args) Int(k string, def int) int {
	if f, ok := a[k].(float64); ok {
		return int(f)
	}
	return def
}

// Map returns an object field, or nil.
func (a Args) Map(k string) map[string]any { m, _ := a[k].(map[string]any); return m }

// List returns an array field, or nil.
func (a Args) List(k string) []any { l, _ := a[k].([]any); return l }

// Strings returns an array of strings.
func (a Args) Strings(k string) []string {
	var out []string
	for _, x := range a.List(k) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Project returns the validated project ref.
func (a Args) Project() (string, error) {
	r := a.Str("project")
	if !refRe.MatchString(r) {
		return "", fmt.Errorf("project: %q is not a valid ref", r)
	}
	return r, nil
}
