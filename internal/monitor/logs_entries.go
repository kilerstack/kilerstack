package monitor

// Log entries with timestamps, level and a time histogram. The panel Logs
// screen reads this route; the older plain-line route (GET /api/admin/logs)
// stays for the CLI and the Functions screen.
//
//	GET /api/admin/logs/entries?service=db|auth|rest|functions|realtime|kilerstack&ref=
//	      &since=1h|<RFC 3339>&until=<RFC 3339>&level=error,warn&q=text&limit=200
//
// The answer: entries (newest first), total (matches before the limit), buckets
// (equal time slices with counts per level), from, to.

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/logbuf"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

func init() {
	admin.Register("GET /api/admin/logs/entries", func(a *app.App) http.Handler {
		s := &svc{a: a}
		return http.HandlerFunc(s.logEntries)
	})
}

// LogEntry is one log line.
type LogEntry struct {
	ID    string `json:"id"`
	Time  string `json:"time"`
	Level string `json:"level"` // error, warn, info, debug
	Msg   string `json:"msg"`
	Raw   string `json:"raw"`
}

// Bucket is one slice of the histogram.
type Bucket struct {
	Start string `json:"start"`
	Error int    `json:"error"`
	Warn  int    `json:"warn"`
	Other int    `json:"other"`
}

const maxFetchLines = 6000

var (
	pgLevelRe   = regexp.MustCompile(`\]\s+(LOG|ERROR|WARNING|FATAL|PANIC|NOTICE|INFO|DEBUG\d?|STATEMENT|DETAIL|HINT|CONTEXT):`)
	slogLevelRe = regexp.MustCompile(`\blevel=(ERROR|WARN|INFO|DEBUG)\b`)
	elixirLvlRe = regexp.MustCompile(`\[(error|warning|warn|info|debug|notice)\]`)
	jsonLvlRe   = regexp.MustCompile(`"(?:level|severity|log_level)"\s*:\s*"([A-Za-z]+)"`)
	jsonMsgRe   = regexp.MustCompile(`"(?:msg|message)"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	statusRe    = regexp.MustCompile(`"status"\s*:\s*(\d{3})`)
	// the prefix Postgres puts before a message: [client address] time zone [pid] [user@db app] LEVEL:
	pgPrefixRe = regexp.MustCompile(`^(?:\S+ )?\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? \S+ \[\d+\] (?:\S+@\S+ )?(?:LOG|ERROR|WARNING|FATAL|PANIC|NOTICE|INFO|DEBUG\d?|STATEMENT|DETAIL|HINT|CONTEXT):\s+`)
)

func normLevel(s string) string {
	switch strings.ToLower(s) {
	case "error", "fatal", "panic", "critical", "err":
		return "error"
	case "warn", "warning":
		return "warn"
	case "debug", "debug1", "debug2", "debug3", "debug4", "debug5", "trace":
		return "debug"
	}
	return "info"
}

// detectLevel finds the severity of a line. Services log in different formats.
func detectLevel(line string) string {
	if m := pgLevelRe.FindStringSubmatch(line); m != nil {
		return normLevel(m[1])
	}
	if m := slogLevelRe.FindStringSubmatch(line); m != nil {
		return normLevel(m[1])
	}
	if m := jsonLvlRe.FindStringSubmatch(line); m != nil {
		return normLevel(m[1])
	}
	if m := elixirLvlRe.FindStringSubmatch(line); m != nil {
		return normLevel(m[1])
	}
	if m := statusRe.FindStringSubmatch(line); m != nil {
		if n, _ := strconv.Atoi(m[1]); n >= 500 {
			return "error"
		} else if n >= 400 {
			return "warn"
		}
	}
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "panic") || strings.Contains(low, "fatal") || strings.Contains(low, " error"):
		return "error"
	case strings.Contains(low, "warn"):
		return "warn"
	}
	return "info"
}

// shortMsg is what the list shows: the message field of a JSON line, else the line.
func shortMsg(line string) string {
	if loc := pgPrefixRe.FindStringIndex(line); loc != nil {
		return line[loc[1]:]
	}
	if strings.HasPrefix(strings.TrimSpace(line), "{") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			for _, k := range []string{"msg", "message", "event_message"} {
				if v, ok := m[k].(string); ok && v != "" {
					return v
				}
			}
		}
		if m := jsonMsgRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return line
}

// parseSince accepts a duration (30m, 2h, 7d) or an RFC 3339 time.
func parseWhen(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if n := len(s); n > 1 {
		num, err := strconv.ParseFloat(s[:n-1], 64)
		if err == nil && num > 0 {
			unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour}[s[n-1]]
			if unit > 0 {
				return now.Add(-time.Duration(num * float64(unit))), true
			}
		}
	}
	return time.Time{}, false
}

func entryID(ts, raw string) string {
	h := sha1.Sum([]byte(ts + "\x00" + raw))
	return hex.EncodeToString(h[:6])
}

func (s *svc) logEntries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	service := q.Get("service")
	if service == "" {
		service = "db"
	}
	if !logServices[service] {
		admin.WriteError(w, http.StatusBadRequest, "service must be auth, rest, db, functions, realtime or kilerstack")
		return
	}
	now := time.Now()
	from, ok := parseWhen(q.Get("since"), now)
	if !ok {
		from = now.Add(-time.Hour)
	}
	to, ok := parseWhen(q.Get("until"), now)
	if !ok || to.After(now) {
		to = now
	}
	if !to.After(from) {
		admin.WriteError(w, http.StatusBadRequest, "until must be later than since")
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 2000)
	want := map[string]bool{}
	for _, l := range strings.Split(q.Get("level"), ",") {
		if l = strings.TrimSpace(l); l != "" {
			want[normLevel(l)] = true
		}
	}
	filter := strings.ToLower(strings.TrimSpace(q.Get("q")))

	type rawLine struct {
		t    time.Time
		text string
	}
	var lines []rawLine
	container := ""
	scope := newScoper(service, q.Get("ref"))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if scope != nil {
		if _, err := s.a.Manager.Get(ctx, scope.ref); err != nil {
			admin.WriteError(w, http.StatusNotFound, "project not found")
			return
		}
	}
	// The built-in Realtime server has no container: its lines are in the kilerstack log.
	builtinRT := service == "realtime" && s.a.Cfg.RealtimeBuiltin()
	if service == "kilerstack" || builtinRT {
		container = names.Current().Product
		for _, l := range logbuf.Default.Tail(0) {
			if !scope.keep(l) {
				continue
			}
			if builtinRT && !strings.Contains(l, "realtime") {
				continue
			}
			l = RedactLine(l)
			t := now
			if i := strings.Index(l, "time="); i >= 0 {
				rest := l[i+5:]
				if j := strings.IndexByte(rest, ' '); j > 0 {
					if pt, err := time.Parse(time.RFC3339Nano, rest[:j]); err == nil {
						t = pt
					}
				}
			}
			lines = append(lines, rawLine{t, l})
		}
	} else {
		cfg := s.a.Cfg
		var builtinLogs []byte
		switch service {
		case "db":
			container = cfg.DBHost()
		case "functions", "realtime":
			container = cfg.Name(service)
		default:
			ref := q.Get("ref")
			p, err := s.a.Manager.Get(ctx, ref)
			if err != nil {
				admin.WriteError(w, http.StatusNotFound, "project not found")
				return
			}
			container = cfg.Name(ref, service)
			if rt := s.a.Manager.AuthRuntime(); service == "auth" && p.AuthMode == project.AuthBuiltin && rt != nil {
				// GoTrue runs in this process: same line format as docker logs --timestamps.
				builtinLogs, container = []byte(rt.LogsTimed(ref)), "builtin"
			}
		}
		b := builtinLogs
		if builtinLogs == nil {
			info, err := s.a.Manager.Docker.Inspect(ctx, container)
			if err != nil {
				admin.WriteError(w, http.StatusServiceUnavailable, "docker is not reachable: "+err.Error())
				return
			}
			if info == nil {
				admin.WriteJSON(w, http.StatusNotFound, map[string]any{"message": "Container " + container + " does not exist.", "container": container})
				return
			}
			args := []string{"logs", "--timestamps", "--since", from.UTC().Format(time.RFC3339Nano), "--until", to.UTC().Format(time.RFC3339Nano),
				"--tail", strconv.Itoa(maxFetchLines), container}
			b, err = exec.CommandContext(ctx, cfg.DockerBin, args...).CombinedOutput()
			if err != nil {
				admin.WriteError(w, http.StatusServiceUnavailable, "docker logs failed: "+strings.TrimSpace(string(b)))
				return
			}
		}
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimRight(l, "\r")
			if l == "" {
				continue
			}
			t := now
			text := l
			if sp := strings.IndexByte(l, ' '); sp > 20 {
				if pt, err := time.Parse(time.RFC3339Nano, l[:sp]); err == nil {
					t, text = pt, l[sp+1:]
				}
			}
			if !scope.keep(text) {
				continue
			}
			lines = append(lines, rawLine{t, RedactLine(text)})
		}
	}

	const nb = 48
	step := to.Sub(from) / nb
	buckets := make([]Bucket, nb)
	for i := range buckets {
		buckets[i].Start = from.Add(step * time.Duration(i)).UTC().Format(time.RFC3339)
	}
	entries := []LogEntry{}
	total := 0
	for i := len(lines) - 1; i >= 0; i-- {
		ln := lines[i]
		if ln.t.Before(from) || ln.t.After(to) {
			continue
		}
		lvl := detectLevel(ln.text)
		if filter != "" && !strings.Contains(strings.ToLower(ln.text), filter) {
			continue
		}
		// The histogram counts every line of the text filter; the level filter narrows the list only.
		bi := int(ln.t.Sub(from) / step)
		if bi >= nb {
			bi = nb - 1
		}
		if bi < 0 {
			bi = 0
		}
		switch lvl {
		case "error":
			buckets[bi].Error++
		case "warn":
			buckets[bi].Warn++
		default:
			buckets[bi].Other++
		}
		if len(want) > 0 && !want[lvl] {
			continue
		}
		total++
		if len(entries) < limit {
			ts := ln.t.UTC().Format(time.RFC3339Nano)
			raw := ln.text
			if len(raw) > 20000 {
				raw = raw[:20000] + "..."
			}
			entries = append(entries, LogEntry{ID: entryID(ts, ln.text), Time: ts, Level: lvl, Msg: shortMsg(raw), Raw: raw})
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"service": service, "container": container, "entries": entries, "total": total, "buckets": buckets,
		"from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339),
		"truncated": len(lines) >= maxFetchLines,
	})
}
