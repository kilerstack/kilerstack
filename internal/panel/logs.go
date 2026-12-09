package panel

// Logs screen (prefix logs_*): one collection per service, time range, level
// and text filter, a volume chart, a detail panel per line and live follow.
// The data comes from the admin route GET /api/admin/logs/entries.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var logCollections = []struct{ Key, Label string }{
	{"db", "Postgres"},
	{"auth", "Auth"},
	{"rest", "PostgREST"},
	{"realtime", "Realtime"},
	{"functions", "Edge Functions"},
	{"kilerstack", "Gateway (kilerstack)"},
}

type logRange struct{ Key, Label string }

var logRanges = []logRange{
	{"5m", "Last 5 minutes"}, {"15m", "Last 15 minutes"}, {"30m", "Last 30 minutes"}, {"1h", "Last hour"},
	{"3h", "Last 3 hours"}, {"6h", "Last 6 hours"}, {"24h", "Last 24 hours"}, {"7d", "Last 7 days"},
}

func boolS(b bool) string {
	if b {
		return "1"
	}
	return ""
}

var freeRangeRe = regexp.MustCompile(`^\d{1,4}(\.\d)?[smhd]$`)

type logEntry struct {
	ID    string `json:"id"`
	Time  string `json:"time"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Raw   string `json:"raw"`
}

type logBucket struct {
	Start string `json:"start"`
	Error int    `json:"error"`
	Warn  int    `json:"warn"`
	Other int    `json:"other"`
}

// logBar is one drawn bar of the volume chart (SVG units, viewBox 480 x 72).
type logBar struct {
	X, W                int
	YOther, HOther      int
	YWarn, HWarn        int
	YErr, HErr          int
	Title               string
	OtherN, WarnN, ErrN int
}

type logData struct {
	Ref, Service, Label string
	Collections         []struct{ Key, Label string }
	Ranges              []logRange
	Range, RangeLabel   string // preset key or "custom"
	Free                string // free text of the range field
	From, To            string // custom range, RFC 3339
	Level               []string
	Q                   string
	Limit               int
	Live                bool
	Chart               bool
	Entries             []logEntry
	Total               int
	Bars                []logBar
	AxisFrom, AxisTo    string
	Truncated           bool
	Err                 *Banner
	Sel                 *logEntry
	SelJSON             string
	SelTab              string
	Base                string // /projects/<ref>/logs
	Query               string // query string without log= and limit=
	HasErr              bool
}

func (p *Panel) logParams(c *Ctx) *logData {
	d := &logData{Ref: c.Proj.Ref, Collections: logCollections, Ranges: logRanges, Q: strings.TrimSpace(c.Q("q")), Live: c.Q("live") == "1", Chart: c.Q("chart") != "0",
		Base: "/projects/" + pathEsc(c.Proj.Ref) + "/logs", SelTab: c.Q("lt")}
	d.Service = c.Q("service")
	d.Label = ""
	for _, x := range logCollections {
		if x.Key == d.Service {
			d.Label = x.Label
		}
	}
	if d.Label == "" {
		d.Service, d.Label = "db", "Postgres"
	}
	d.Limit, _ = strconv.Atoi(c.Q("limit"))
	if d.Limit < 200 {
		d.Limit = 200
	}
	d.Limit = min(d.Limit, 2000)
	if d.Live {
		// Follow mode fetches again every few seconds: keep each answer small.
		d.Limit = 200
	}
	seenLv := map[string]bool{}
	for _, raw := range c.R.URL.Query()["level"] {
		for _, l := range strings.Split(raw, ",") {
			switch l = strings.TrimSpace(l); l {
			case "error", "warn", "info", "debug":
				if !seenLv[l] {
					seenLv[l] = true
					d.Level = append(d.Level, l)
				}
			}
		}
	}
	d.Range = c.Q("range")
	d.From, d.To = c.Q("from"), c.Q("to")
	if _, err := time.Parse(time.RFC3339, d.From); err != nil {
		d.From = ""
	}
	if _, err := time.Parse(time.RFC3339, d.To); err != nil {
		d.To = ""
	}
	switch {
	case d.From != "":
		d.Range, d.RangeLabel = "custom", "Custom range"
	case d.Range == "":
		d.Range, d.RangeLabel = "1h", "Last hour"
	default:
		found := false
		for _, r := range logRanges {
			if r.Key == d.Range {
				d.RangeLabel, found = r.Label, true
			}
		}
		if !found {
			if freeRangeRe.MatchString(d.Range) {
				d.Free, d.RangeLabel = d.Range, "Last "+d.Range
			} else {
				d.Range, d.RangeLabel = "1h", "Last hour"
			}
		}
	}
	// the query string that keeps the filters (not the open line, not the limit)
	d.Query = qs("service", d.Service, "range", d.Range, "from", d.From, "to", d.To, "level", strings.Join(d.Level, ","), "q", d.Q, "live", boolS(d.Live), "chart", map[bool]string{true: "", false: "0"}[d.Chart])
	return d
}

// URL builds the page URL with the current filters. Pairs of key and value override a filter; an empty value drops it.
func (d *logData) URL(over ...string) string {
	v := url.Values{}
	set := func(k, s string) {
		if s != "" {
			v.Set(k, s)
		}
	}
	set("service", d.Service)
	set("range", d.Range)
	set("from", d.From)
	set("to", d.To)
	set("level", strings.Join(d.Level, ","))
	set("q", d.Q)
	set("live", boolS(d.Live))
	if !d.Chart {
		v.Set("chart", "0")
	}
	if d.Limit > 200 {
		v.Set("limit", strconv.Itoa(d.Limit))
	}
	for i := 0; i+1 < len(over); i += 2 {
		if over[i+1] == "" {
			v.Del(over[i])
		} else {
			v.Set(over[i], over[i+1])
		}
	}
	return d.Base + "?" + v.Encode()
}

// LiveURL is the address that Follow mode polls. It carries the id of the newest line on screen:
// when nothing new arrived the answer is empty (204) and the list is not rebuilt.
func (d *logData) LiveURL() string {
	if len(d.Entries) > 0 {
		return d.URL("after", d.Entries[0].ID)
	}
	return d.URL()
}

// DownloadHref is the full link of the download button: the filters, without the limit.
// It is built here, whole, so the template does not escape the query string a second time.
func (d *logData) DownloadHref() string {
	u := d.URL("limit", "")
	return d.Base + "/_download" + u[strings.Index(u, "?"):]
}

// LimitMore is the limit that "Load older" asks for.
func (d *logData) LimitMore() string { return strconv.Itoa(d.Limit + 200) }

// entriesURL is the admin API call for the parameters.
func (d *logData) entriesURL(limit int) string {
	v := url.Values{}
	v.Set("service", d.Service)
	v.Set("ref", d.Ref)
	if d.From != "" {
		v.Set("since", d.From)
		if d.To != "" {
			v.Set("until", d.To)
		}
	} else {
		v.Set("since", d.Range)
	}
	if len(d.Level) > 0 {
		v.Set("level", strings.Join(d.Level, ","))
	}
	if d.Q != "" {
		v.Set("q", d.Q)
	}
	v.Set("limit", strconv.Itoa(limit))
	return "/api/admin/logs/entries?" + v.Encode()
}

func (p *Panel) loadLogEntries(c *Ctx, d *logData, wantID string) {
	limit := d.Limit
	if wantID != "" {
		limit = 2000
	}
	var out struct {
		Entries   []logEntry  `json:"entries"`
		Total     int         `json:"total"`
		Buckets   []logBucket `json:"buckets"`
		From, To  string      `json:"-"`
		Truncated bool        `json:"truncated"`
		FromS     string      `json:"from"`
		ToS       string      `json:"to"`
		Message   string      `json:"message"`
	}
	res := c.call(http.MethodGet, d.entriesURL(limit), nil)
	if !res.OK() {
		d.Err = &Banner{Kind: "error", Title: "Could not read the logs.", Detail: res.Message(), Retry: d.Base + d.Query, Target: "#log-region"}
		if res.Status == http.StatusNotFound {
			d.Err.Kind = "warn"
			d.Err.Title = "No logs for this service."
			d.Err.Links = []Link{{Label: "Go to Overview", Href: "/projects/" + pathEsc(d.Ref)}}
		}
		return
	}
	_ = res.JSON(&out)
	d.Total, d.Truncated, d.AxisFrom, d.AxisTo = out.Total, out.Truncated, out.FromS, out.ToS
	d.Bars = drawBars(out.Buckets)
	for i, e := range out.Entries {
		if e.Level == "error" {
			d.HasErr = true
		}
		if wantID != "" && e.ID == wantID {
			x := out.Entries[i]
			d.Sel = &x
		}
	}
	if wantID != "" {
		if len(out.Entries) > d.Limit {
			out.Entries = out.Entries[:d.Limit]
		}
	}
	d.Entries = out.Entries
	if d.Sel != nil {
		var pretty bytes.Buffer
		if strings.HasPrefix(strings.TrimSpace(d.Sel.Raw), "{") && json.Indent(&pretty, []byte(d.Sel.Raw), "", "  ") == nil {
			d.SelJSON = pretty.String()
		}
	}
}

// drawBars turns histogram buckets into stacked bars for the SVG chart.
func drawBars(bs []logBucket) []logBar {
	const h = 64
	maxN := 1
	for _, b := range bs {
		maxN = max(maxN, b.Error+b.Warn+b.Other)
	}
	var out []logBar
	for i, b := range bs {
		bar := logBar{X: i*10 + 1, W: 8, ErrN: b.Error, WarnN: b.Warn, OtherN: b.Other}
		hs := func(n int) int {
			if n == 0 {
				return 0
			}
			return max(2, n*h/maxN)
		}
		bar.HErr, bar.HWarn, bar.HOther = hs(b.Error), hs(b.Warn), hs(b.Other)
		y := 68
		bar.YErr = y - bar.HErr
		bar.YWarn = bar.YErr - bar.HWarn
		bar.YOther = bar.YWarn - bar.HOther
		if t, err := time.Parse(time.RFC3339, b.Start); err == nil {
			bar.Title = fmt.Sprintf("%s: %d errors, %d warnings, %d other", t.UTC().Format("15:04"), b.Error, b.Warn, b.Other)
		}
		out = append(out, bar)
	}
	return out
}

func (p *Panel) logsPage(c *Ctx) {
	v := c.newView("Logs", "logs")
	v.Crumb, v.Section = "Logs", "logs"
	d := p.logParams(c)
	p.loadLogEntries(c, d, c.Q("edit"))
	if after := c.Q("after"); d.Live && after != "" && c.HX() && d.Err == nil && len(d.Entries) > 0 && d.Entries[0].ID == after {
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	v.Data = d
	c.Render("logs", v)
}

// logsDownload sends the lines of the current filter as a text file.
func (p *Panel) logsDownload(c *Ctx) {
	// A download must never fall back to another service: refuse an unknown or missing one.
	known := false
	for _, x := range logCollections {
		if x.Key == c.Q("service") {
			known = true
		}
	}
	if !known {
		c.Text(http.StatusBadRequest, "unknown or missing service")
		return
	}
	d := p.logParams(c)
	d.Limit = 2000
	p.loadLogEntries(c, d, "")
	if d.Err != nil {
		c.Text(http.StatusBadGateway, d.Err.Detail)
		return
	}
	var sb strings.Builder
	for i := len(d.Entries) - 1; i >= 0; i-- {
		e := d.Entries[i]
		sb.WriteString(e.Time + " " + strings.ToUpper(e.Level) + " " + e.Raw + "\n")
	}
	c.W.Header().Set("Content-Disposition", `attachment; filename="`+d.Ref+"-"+d.Service+`.log"`)
	c.Text(http.StatusOK, sb.String())
}
