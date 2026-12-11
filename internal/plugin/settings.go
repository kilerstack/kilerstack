package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Setting and secret types of version 1.
var fieldTypes = []string{"text", "number", "boolean", "select", "json", "url"}

const (
	maxTextValue = 4096
	maxJSONValue = 16 << 10
)

// ValidateValue checks a setting or secret value against its field and
// returns the value in its stored form (string, float64, bool or a JSON
// value). Strings are accepted for every type, so the CLI can send key=value.
func ValidateValue(f Field, v any) (any, error) {
	if v == nil {
		return nil, fmt.Errorf("%s: a value is needed", f.Key)
	}
	str, isStr := v.(string)
	switch f.Type {
	case "text":
		if !isStr {
			return nil, fmt.Errorf("%s: must be text", f.Key)
		}
		if len(str) > maxTextValue || !utf8.ValidString(str) || strings.ContainsRune(str, 0) {
			return nil, fmt.Errorf("%s: text must be valid UTF-8, at most %d bytes", f.Key, maxTextValue)
		}
		return str, nil
	case "number":
		var n float64
		switch x := v.(type) {
		case float64:
			n = x
		case int:
			n = float64(x)
		case int64:
			n = float64(x)
		case uint64:
			n = float64(x)
		case string:
			p, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				return nil, fmt.Errorf("%s: %q is not a number", f.Key, x)
			}
			n = p
		default:
			return nil, fmt.Errorf("%s: must be a number", f.Key)
		}
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, fmt.Errorf("%s: must be a finite number", f.Key)
		}
		if f.Min != nil && n < *f.Min {
			return nil, fmt.Errorf("%s: %s is below the minimum %s", f.Key, numText(n), numText(*f.Min))
		}
		if f.Max != nil && n > *f.Max {
			return nil, fmt.Errorf("%s: %s is above the maximum %s", f.Key, numText(n), numText(*f.Max))
		}
		return n, nil
	case "boolean":
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			b, err := strconv.ParseBool(strings.TrimSpace(x))
			if err != nil {
				return nil, fmt.Errorf("%s: %q is not true or false", f.Key, x)
			}
			return b, nil
		}
		return nil, fmt.Errorf("%s: must be true or false", f.Key)
	case "select":
		if !isStr || !slices.Contains(f.Options, str) {
			return nil, fmt.Errorf("%s: must be one of %s", f.Key, strings.Join(f.Options, ", "))
		}
		return str, nil
	case "json":
		if isStr {
			var x any
			if err := json.Unmarshal([]byte(str), &x); err != nil {
				return nil, fmt.Errorf("%s: not valid JSON: %v", f.Key, err)
			}
			v = x
		}
		v = normalizeYAML(v)
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("%s: cannot be stored as JSON: %v", f.Key, err)
		}
		if len(b) > maxJSONValue {
			return nil, fmt.Errorf("%s: JSON is larger than %d KB", f.Key, maxJSONValue>>10)
		}
		return v, nil
	case "url":
		if !isStr {
			return nil, fmt.Errorf("%s: must be a URL", f.Key)
		}
		u, err := url.Parse(strings.TrimSpace(str))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(str) > 2048 {
			return nil, fmt.Errorf("%s: %q is not an http or https URL", f.Key, str)
		}
		return strings.TrimSpace(str), nil
	}
	return nil, fmt.Errorf("%s: unknown type %q", f.Key, f.Type)
}

// ValueText is the text form of a stored value: what SQL (setting()) and the
// function env see. Numbers print without a trailing .0, JSON is compact.
func ValueText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return numText(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func numText(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// normalizeYAML turns map[any]any (older YAML decoders) into map[string]any
// so a value can be stored as JSON.
func normalizeYAML(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = normalizeYAML(e)
		}
		return x
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[fmt.Sprint(k)] = normalizeYAML(e)
		}
		return out
	case []any:
		for i, e := range x {
			x[i] = normalizeYAML(e)
		}
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case uint64:
		return float64(x)
	}
	return v
}

// EffectiveSettings merges stored values over the defaults of the manifest.
// Keys that the manifest no longer has are dropped. A setting without value
// and default is absent.
func EffectiveSettings(m *Manifest, stored map[string]any) map[string]any {
	out := map[string]any{}
	for _, f := range m.Settings {
		if v, ok := stored[f.Key]; ok && v != nil {
			out[f.Key] = v
		} else if f.Default != nil {
			if v, err := ValidateValue(f, f.Default); err == nil {
				out[f.Key] = v
			}
		}
	}
	return out
}

// field finds a setting or secret by key.
func field(list []Field, key string) (Field, bool) {
	for _, f := range list {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}
