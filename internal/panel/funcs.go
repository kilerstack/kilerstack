package panel

import (
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func funcMap() template.FuncMap {
	return template.FuncMap{
		"bytes": humanBytes,
		"mem":   humanMem,
		"num":   thousands,
		"ts":    fmtTime,
		"tsp":   fmtTimeP,
		"day":   func(t time.Time) string { return t.Local().Format("2006-01-02") },
		"dict":  dict,
		"list":  func(v ...any) []any { return v },
		"add":   func(a, b int) int { return a + b },
		"sub":   func(a, b int) int { return a - b },
		"mul":   func(a, b int) int { return a * b },
		"seq": func(n int) []int {
			s := make([]int, n)
			for i := range s {
				s[i] = i
			}
			return s
		},
		"str":   func(v any) string { return fmt.Sprint(v) },
		"deref": deref,
		"cut":   cut,
		"qs":    qs,
		"esc":   url.QueryEscape,
		"path":  url.PathEscape,
		"cur":   cur,
		"icon":  icon,
		"title": func(s string) string {
			if s == "" {
				return s
			}
			return strings.ToUpper(s[:1]) + s[1:]
		},
		"urlSet":   urlSet,
		"urlClose": urlClose,
		"json":     jsonString,
		"loglines": logLines,
		"cell":     cell,
		"sel": func(a, b string) template.HTMLAttr {
			if a == b {
				return "selected"
			}
			return ""
		},
		"chk": func(b bool) template.HTMLAttr {
			if b {
				return "checked"
			}
			return ""
		},
		"pct": func(a, b int) int {
			if b <= 0 {
				return 0
			}
			return a * 100 / b
		},
		"plural": func(n int, one, many string) string {
			if n == 1 {
				return one
			}
			return many
		},
		"lower": strings.ToLower,
		"join":  strings.Join,
		"has": func(list []string, s string) bool {
			for _, x := range list {
				if x == s {
					return true
				}
			}
			return false
		},
		"kindOf": func(s string) string { return s },
		"minutes": func(sec int) int {
			if m := (sec + 30) / 60; m > 1 {
				return m
			}
			return 1
		},
		"tail":    tail,
		"int64":   func(n int64) int { return int(n) },
		"nextDir": nextDir,
		"ago":     ago,
		"boolS":   boolS,
		"derefInt": func(n *int) int {
			if n == nil {
				return 0
			}
			return *n
		},
		"dur": dur,
		"infoInt": func(m map[string]any, k string) int64 {
			f, _ := m[k].(float64)
			return int64(f)
		},
		"deref64": func(n *int64) int64 {
			if n == nil {
				return 0
			}
			return *n
		},
	}
}

func humanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB", "TB"} {
		if f < 1024 || u == "TB" {
			if u == "B" {
				return fmt.Sprintf("%d B", n)
			}
			if f >= 100 {
				return fmt.Sprintf("%.0f %s", f, u)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= 1024
	}
	return ""
}

// humanMem shows container memory; 0 means unknown.
func humanMem(n int64) string {
	if n <= 0 {
		return "--"
	}
	return humanBytes(n)
}

func thousands(v any) string {
	var n int64
	switch x := v.(type) {
	case int:
		n = int64(x)
	case int64:
		n = x
	case int32:
		n = int64(x)
	}
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var out []string
	for len(s) > 3 {
		out = append([]string{s[len(s)-3:]}, out...)
		s = s[:len(s)-3]
	}
	out = append([]string{s}, out...)
	r := strings.Join(out, ",")
	if neg {
		r = "-" + r
	}
	return r
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "--"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func fmtTimeP(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "never"
	}
	return fmtTime(*t)
}

func dict(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return m
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// qs builds a query string from key/value pairs. Empty values are left out.
func qs(kv ...any) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if s := fmt.Sprint(kv[i+1]); s != "" && s != "0" {
			v.Set(fmt.Sprint(kv[i]), s)
		}
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// cur marks the active menu item.
func cur(nav, key string) template.HTMLAttr {
	if nav == key {
		return `aria-current="page"`
	}
	return ""
}

var (
	errWord  = regexp.MustCompile(`\b(ERROR|FATAL|PANIC|CRITICAL|error)\b`)
	warnWord = regexp.MustCompile(`\b(WARN|WARNING|warn|warning)\b`)
)

// logLines escapes log text and marks level words (bold + color).
func logLines(lines []string) template.HTML {
	var sb strings.Builder
	for _, l := range lines {
		l = html.EscapeString(l)
		l = errWord.ReplaceAllString(l, `<span class="lv lv-err">$1</span>`)
		l = warnWord.ReplaceAllString(l, `<span class="lv lv-warn">$1</span>`)
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	return template.HTML(sb.String())
}

// cell prepares a table cell value: NULL, shortened text and the full value.
type CellView struct {
	Null bool
	Text string // shown
	Full string // set when the text was shortened or is long
}

func cell(s *string) CellView {
	if s == nil {
		return CellView{Null: true}
	}
	v := *s
	flat := strings.ReplaceAll(strings.ReplaceAll(v, "\n", " "), "\r", " ")
	cv := CellView{Text: cut(flat, 80)}
	if len([]rune(v)) > 40 || strings.Contains(v, "\n") {
		cv.Full = v
	}
	return cv
}

func strconvItoa(n int) string { return strconv.Itoa(n) }

// tail returns the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// nextDir picks the sort direction a column header link asks for.
func nextDir(r dbadmin.RowsPage, col string) string {
	if r.Sort == col && r.Dir == "asc" {
		return "desc"
	}
	return "asc"
}

// ago shows an RFC 3339 time as a short local date.
func ago(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return fmtTime(t)
}

func urlQ(s string) string { return url.QueryEscape(s) }

func atoiSafe(s string) int { n, _ := strconv.Atoi(s); return n }

// dur shows how long a run took.
func dur(a, b *time.Time) string {
	if a == nil || b == nil {
		return "--"
	}
	d := b.Sub(*a)
	if d < time.Second {
		return strconv.Itoa(int(d.Milliseconds())) + " ms"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 1, 64) + " s"
}

// urlSet returns the URL with one query pair set or replaced. Other pairs stay.
func urlSet(raw string, kv ...string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// urlClose drops the sheet state (sheet, new, edit) from a URL.
func urlClose(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for _, k := range []string{"sheet", "new", "edit"} {
		q.Del(k)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// jsonString encodes a value for a data attribute (the template escapes it).
func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}
