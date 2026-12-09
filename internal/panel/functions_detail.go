package panel

import (
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type tabItem struct{ Key, Label, Href string }

type rangeOpt struct {
	Key, Label, Href string
	On               bool
}

type fnOverview struct {
	Range      string
	Ranges     []rangeOpt
	Calls      string
	Rate4      string
	Rate5      string
	Avg, Max   string
	CallsChart chartView
	PerfChart  chartView
	Since      string
	DayText    string
	DayErrors  bool
	LastCall   string
}

type invRow struct {
	Time, Method, Path string
	Status             int
	Class              string
	Ms                 string
}

type fnLogsData struct {
	Ref, Slug   string
	Base        string
	Q, Level    string
	Live        bool
	Invocations []invRow
	Lines       []string
	Note        string
	Since       string
}

type codeRow struct {
	Name, Path, Href string
	Dir, Active      bool
	Size             string
}

type fnCode struct {
	Ref, Slug, Base string
	Rows            []codeRow
	Sel             string
	Lines           []string
	Binary, Trunc   bool
	Size            string
	Err             string
	None            bool
}

type fnSettings struct {
	Ref, Slug, Base string
	VerifyJWT       bool
	Warn            bool
	Saved           bool
	Err             string
	Lang            string
	Langs           []tabItem
	Snippet         string
	ShowKey         bool
	Note            string
	KeyLink         string
	Local           []string
}

type fnTest struct {
	Base    string
	Slug    string
	Methods []string
	Body    string
	URL     string
	Err     string
	Anon    bool
	Open    bool
}

type fnDetail struct {
	Ref      string
	Fn       *fnView
	Tab      string
	Tabs     map[string]any
	Base     string
	Overview *fnOverview
	Logs     *fnLogsData
	Code     *fnCode
	Settings *fnSettings
	Test     *fnTest
}

func fnBase(ref, slug string) string {
	return "/projects/" + pathEsc(ref) + "/functions/" + pathEsc(slug)
}

func detailTab(urlPath string) string {
	for _, t := range []string{"logs", "code", "settings"} {
		if strings.HasSuffix(urlPath, "/"+t) {
			return t
		}
	}
	return "overview"
}

func (p *Panel) functionDetail(c *Ctx) {
	ref, slug := c.Proj.Ref, c.R.PathValue("slug")
	v := c.newView(slug+" - Edge Functions", "functions")
	v.Crumb, v.Section = slug, "functions"
	fns, bn := c.loadFns()
	v.Banner = bn
	d := &fnDetail{Ref: ref, Tab: detailTab(c.R.URL.Path), Base: fnBase(ref, slug)}
	for i := range fns {
		if fns[i].Slug == slug {
			d.Fn = &fns[i]
		}
	}
	if bn == nil && d.Fn == nil {
		c.notFound("Function \""+slug+"\" is not deployed in this project.", "projects/"+ref+"/functions")
		return
	}
	d.Tabs = map[string]any{"Cur": d.Tab, "Items": []any{
		tabItem{"overview", "Overview", d.Base},
		tabItem{"logs", "Logs", d.Base + "/logs"},
		tabItem{"code", "Code", d.Base + "/code"},
		tabItem{"settings", "Settings", d.Base + "/settings"},
	}}
	v.Data = d
	if d.Fn == nil {
		c.Render("functions_detail", v)
		return
	}
	if c.Q("new") == "test" {
		d.Test = p.newFnTest(c, d)
	}
	if !c.SheetOnly() {
		switch d.Tab {
		case "overview":
			d.Overview = p.loadOverview(c, d)
		case "logs":
			d.Logs = p.loadFnLogs(c, d)
		case "code":
			d.Code = p.loadCode(c, d)
		case "settings":
			d.Settings = p.loadFnSettings(c, d, nil)
		}
	}
	c.Render("functions_detail", v)
}

// ---- Overview ----

var rangeLabels = []struct{ Key, Label string }{{"15m", "15 min"}, {"1h", "1 hour"}, {"3h", "3 hours"}, {"1d", "1 day"}}

func (p *Panel) loadOverview(c *Ctx, d *fnDetail) *fnOverview {
	rng := c.Q("range")
	if rng != "15m" && rng != "3h" && rng != "1d" {
		rng = "1h"
	}
	ov := &fnOverview{Range: rng, Since: "--", LastCall: "never"}
	for _, r := range rangeLabels {
		ov.Ranges = append(ov.Ranges, rangeOpt{Key: r.Key, Label: r.Label, Href: d.Base + qs("range", strOnly(r.Key, "1h")), On: r.Key == rng})
	}
	var m metricsAnswer
	if bn := c.get(c.api("functions/"+pathEsc(d.Fn.Slug)+"/metrics")+"?range="+rng, &m); bn != nil {
		ov.CallsChart = chartView{Empty: true, Label: "No data"}
		ov.PerfChart = chartView{Empty: true, Label: "No data"}
		ov.DayText = "The counters could not be read: " + bn.Detail
		ov.Calls, ov.Rate4, ov.Rate5, ov.Avg, ov.Max = "--", "--", "--", "--", "--"
		return ov
	}
	ov.Calls = thousands(int(m.Calls))
	ov.Rate4, ov.Rate5 = fmtRate(m.C4, m.Calls), fmtRate(m.C5, m.Calls)
	ov.Avg, ov.Max = fmtMs(m.AvgMs), fmtMs(float64(m.MaxMs))
	ov.CallsChart, ov.PerfChart = callsChart(&m), perfChart(&m)
	ov.Since = fmtTime(m.Since)
	if m.LastCall != nil {
		ov.LastCall = relTime(*m.LastCall)
	}
	errs := m.Day.C4 + m.Day.C5
	ov.DayErrors = errs > 0
	if errs == 0 {
		ov.DayText = strconv.FormatUint(m.Day.Calls, 10) + " " + map[bool]string{true: "invocation", false: "invocations"}[m.Day.Calls == 1] + " in the last 24 hours and no errors."
	} else {
		ov.DayText = strconv.FormatUint(m.Day.Calls, 10) + " invocations in the last 24 hours: " + strconv.FormatUint(m.Day.C5, 10) + " server errors (5xx) and " + strconv.FormatUint(m.Day.C4, 10) + " client errors (4xx)."
	}
	return ov
}

// ---- Logs ----

var invErrRe = regexp.MustCompile(`(?i)\b(error|fatal|panic|exception|uncaught)\b`)

// fnRuntimeLines returns the lines of the shared runtime; with slug set, the lines that mention the slug.
func (p *Panel) fnRuntimeLines(c *Ctx, slug string) ([]string, string) {
	var out struct {
		Logs string `json:"logs"`
	}
	res := c.call(http.MethodGet, c.api("functions/logs?tail=800"), nil)
	if !res.OK() {
		return nil, "Could not read the runtime output: " + res.Message()
	}
	_ = res.JSON(&out)
	var all, mine []string
	for _, l := range strings.Split(strings.TrimRight(out.Logs, "\n"), "\n") {
		if l == "" {
			continue
		}
		all = append(all, l)
		if slug != "" && strings.Contains(l, slug) {
			mine = append(mine, l)
		}
	}
	if slug == "" {
		return all, "The runtime is shared by all projects and functions: their lines are mixed."
	}
	if len(mine) > 0 {
		return mine, "Lines of the shared runtime that mention " + slug + "."
	}
	return nil, "The runtime has no line that mentions " + slug + " yet. Output of a function without its name in the message is in the shared runtime log."
}

func (p *Panel) loadFnLogs(c *Ctx, d *fnDetail) *fnLogsData {
	l := &fnLogsData{Ref: d.Ref, Slug: d.Fn.Slug, Base: d.Base + "/logs", Q: strings.TrimSpace(c.Q("q")), Level: c.Q("level"), Live: c.Q("live") == "1"}
	if l.Level != "error" {
		l.Level = "all"
	}
	var inv struct {
		Invocations []struct {
			Time       time.Time `json:"time"`
			Method     string    `json:"method"`
			Path       string    `json:"path"`
			Status     int       `json:"status"`
			DurationMS int64     `json:"duration_ms"`
		} `json:"invocations"`
		Since time.Time `json:"counting_since"`
	}
	if bn := c.get(c.api("functions/"+pathEsc(d.Fn.Slug)+"/invocations"), &inv); bn == nil {
		l.Since = fmtTime(inv.Since)
		ql := strings.ToLower(l.Q)
		for _, e := range inv.Invocations {
			if l.Level == "error" && e.Status < 400 {
				continue
			}
			row := invRow{Time: e.Time.Local().Format("2006-01-02 15:04:05"), Method: e.Method, Path: e.Path, Status: e.Status, Ms: fmtMs(float64(e.DurationMS))}
			if row.Path == "" {
				row.Path = "/"
			}
			switch {
			case e.Status >= 500:
				row.Class = "danger"
			case e.Status >= 400:
				row.Class = "warn"
			default:
				row.Class = "ok"
			}
			if ql != "" && !strings.Contains(strings.ToLower(row.Method+" "+row.Path+" "+strconv.Itoa(row.Status)), ql) {
				continue
			}
			l.Invocations = append(l.Invocations, row)
		}
	}
	lines, note := p.fnRuntimeLines(c, d.Fn.Slug)
	l.Note = note
	ql := strings.ToLower(l.Q)
	for _, ln := range lines {
		if ql != "" && !strings.Contains(strings.ToLower(ln), ql) {
			continue
		}
		if l.Level == "error" && !invErrRe.MatchString(ln) {
			continue
		}
		l.Lines = append(l.Lines, ln)
	}
	if len(l.Lines) > 200 {
		l.Lines = l.Lines[len(l.Lines)-200:]
	}
	return l
}

// functionsLogs shows the output of the whole runtime (every function).
func (p *Panel) functionsLogs(c *Ctx) {
	v, d := p.fnView(c, "logs")
	type logsAll struct {
		Ref   string
		Q     string
		Live  bool
		Lines []string
		Note  string
	}
	a := &logsAll{Ref: d.Ref, Q: strings.TrimSpace(c.Q("q")), Live: c.Q("live") == "1"}
	lines, note := p.fnRuntimeLines(c, "")
	ql := strings.ToLower(a.Q)
	for _, ln := range lines {
		if ql == "" || strings.Contains(strings.ToLower(ln), ql) {
			a.Lines = append(a.Lines, ln)
		}
	}
	if len(a.Lines) > 300 {
		a.Lines = a.Lines[len(a.Lines)-300:]
	}
	a.Note = note
	v.Data = a
	c.Render("functions_logs", v)
}

// ---- Code ----

func (p *Panel) loadCode(c *Ctx, d *fnDetail) *fnCode {
	slug := d.Fn.Slug
	cd := &fnCode{Ref: d.Ref, Slug: slug, Base: d.Base + "/code"}
	var tree struct {
		Files []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			Shared bool   `json:"shared"`
		} `json:"files"`
	}
	if bn := c.get(c.api("functions/"+pathEsc(slug)+"/files"), &tree); bn != nil {
		cd.Err = bn.Detail
		return cd
	}
	if len(tree.Files) == 0 {
		cd.None = true
		return cd
	}
	cd.Sel = c.Q("file")
	known := false
	for _, f := range tree.Files {
		if f.Path == cd.Sel {
			known = true
		}
	}
	if !known {
		cd.Sel = ""
		for _, f := range tree.Files {
			if !f.Shared && strings.HasPrefix(path.Base(f.Path), "index.") {
				cd.Sel = f.Path
				break
			}
		}
		if cd.Sel == "" {
			cd.Sel = tree.Files[0].Path
		}
	}
	lastDir := ""
	for _, f := range tree.Files {
		dir := path.Dir(f.Path)
		if dir != lastDir && dir != "." {
			cd.Rows = append(cd.Rows, codeRow{Name: dir + "/", Dir: true})
		}
		lastDir = dir
		cd.Rows = append(cd.Rows, codeRow{Name: path.Base(f.Path), Path: f.Path, Href: cd.Base + qs("file", f.Path), Active: f.Path == cd.Sel, Size: humanBytes(f.Size)})
	}
	var file struct {
		Size      int64  `json:"size"`
		Text      string `json:"text"`
		Binary    bool   `json:"binary"`
		Truncated bool   `json:"truncated"`
	}
	if bn := c.get(c.api("functions/"+pathEsc(slug)+"/file")+"?path="+url.QueryEscape(cd.Sel), &file); bn != nil {
		cd.Err = bn.Detail
		return cd
	}
	cd.Binary, cd.Trunc, cd.Size = file.Binary, file.Truncated, humanBytes(file.Size)
	if !file.Binary {
		cd.Lines = strings.Split(strings.TrimSuffix(strings.ReplaceAll(file.Text, "\r\n", "\n"), "\n"), "\n")
	}
	return cd
}

func (p *Panel) functionDownload(c *Ctx) {
	slug := c.R.PathValue("slug")
	target := c.api("functions/"+pathEsc(slug)+"/download") + "?format=" + url.QueryEscape(c.Q("format"))
	p.passthrough(c, http.MethodGet, target)
}

// ---- Settings ----

var invokeLangs = []tabItem{{"curl", "cURL", ""}, {"js", "JavaScript", ""}, {"python", "Python", ""}}

func (p *Panel) loadFnSettings(c *Ctx, d *fnDetail, prev *fnSettings) *fnSettings {
	slug := d.Fn.Slug
	s := &fnSettings{Ref: d.Ref, Slug: slug, Base: d.Base, VerifyJWT: d.Fn.VerifyJWT, Lang: c.Q("lang"), ShowKey: c.Q("reveal") == "1"}
	s.Note = "The change works at once."
	if prev != nil {
		s.Warn, s.Err, s.VerifyJWT = prev.Warn, prev.Err, prev.VerifyJWT
	}
	switch s.Lang {
	case "js", "python":
	default:
		s.Lang = "curl"
	}
	for _, t := range invokeLangs {
		s.Langs = append(s.Langs, tabItem{t.Key, t.Label, d.Base + "/settings" + qs("lang", strOnly(t.Key, "curl"), "reveal", boolStr(s.ShowKey))})
	}
	s.KeyLink = d.Base + "/settings" + qs("lang", strOnly(s.Lang, "curl"), "reveal", boolStr(!s.ShowKey))
	key := "<your-anon-key>"
	if s.ShowKey {
		key = c.Proj.AnonKey
	}
	projectURL := p.a.Manager.ProjectURL(d.Ref)
	switch s.Lang {
	case "js":
		s.Snippet = "import { createClient } from '@supabase/supabase-js'\n\nconst supabase = createClient('" + projectURL + "', '" + key + "')\n\n" +
			"const { data, error } = await supabase.functions.invoke('" + slug + "', {\n  body: { name: 'Functions' },\n})\n"
	case "python":
		s.Snippet = "from supabase import create_client\n\nsupabase = create_client(\"" + projectURL + "\", \"" + key + "\")\n\n" +
			"res = supabase.functions.invoke(\"" + slug + "\", invoke_options={\"body\": {\"name\": \"Functions\"}})\n"
	default:
		s.Snippet = "curl -i --request POST '" + d.Fn.URL + "' \\\n  --header 'Authorization: Bearer " + key + "' \\\n  --header 'Content-Type: application/json' \\\n  --data '{\"name\":\"Functions\"}'\n"
	}
	s.Local = []string{
		"kilerstack functions deploy " + d.Ref + " ./supabase/functions --only " + slug,
		"kilerstack functions list " + d.Ref,
	}
	return s
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return ""
}

func (p *Panel) functionSettingsSave(c *Ctx) {
	slug := c.R.PathValue("slug")
	fns, bn := c.loadFns()
	if bn != nil {
		c.Toast(bn.Detail, true)
		c.W.WriteHeader(http.StatusBadGateway)
		return
	}
	var fn *fnView
	for i := range fns {
		if fns[i].Slug == slug {
			fn = &fns[i]
		}
	}
	if fn == nil {
		c.notFound("Function \""+slug+"\" is not deployed in this project.", "projects/"+c.Proj.Ref+"/functions")
		return
	}
	d := &fnDetail{Ref: c.Proj.Ref, Fn: fn, Base: fnBase(c.Proj.Ref, slug)}
	want := c.Raw("verify_jwt") != ""
	st := &fnSettings{VerifyJWT: want}
	if !want && fn.VerifyJWT && c.F("ack") != "1" {
		st.Warn = true
		c.Frag("functions_detail", "fn-config-card", p.loadFnSettings(c, d, st))
		return
	}
	if want != fn.VerifyJWT {
		res := c.call(http.MethodPatch, c.api("functions/"+pathEsc(slug)), map[string]any{"verify_jwt": want})
		if !res.OK() {
			st.Err = res.Message()
			c.FragStatus(http.StatusUnprocessableEntity, "", "", "functions_detail", "fn-config-card", p.loadFnSettings(c, d, st))
			return
		}
		fn.VerifyJWT = want
	}
	out := p.loadFnSettings(c, d, nil)
	out.Saved, out.Note = true, "Saved."
	c.Toast("Saved. verify_jwt is "+map[bool]string{true: "on", false: "off"}[want]+" for "+slug+".", false)
	c.Frag("functions_detail", "fn-config-card", out)
}

func (p *Panel) functionDeleteDialog(c *Ctx) {
	c.Frag("functions_detail", "fn-delete-dialog", map[string]any{"Ref": c.Proj.Ref, "Slug": c.R.PathValue("slug"), "Err": ""})
}

func (p *Panel) functionDelete(c *Ctx) {
	slug := c.R.PathValue("slug")
	if c.Raw("confirm") != slug {
		c.FragStatus(http.StatusUnprocessableEntity, "#fn-delete-form", "outerHTML", "functions_detail", "fn-delete-form",
			map[string]any{"Ref": c.Proj.Ref, "Slug": slug, "Err": "The name does not match. Type " + slug + " exactly."})
		return
	}
	res := c.call(http.MethodDelete, c.api("functions/"+pathEsc(slug)), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#fn-delete-form", "outerHTML", "functions_detail", "fn-delete-form",
			map[string]any{"Ref": c.Proj.Ref, "Slug": slug, "Err": res.Message()})
		return
	}
	c.Flash("Function " + slug + " deleted.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/functions")
}

// ---- verify_jwt switch (the list keeps a button pair) ----

func (p *Panel) jwtSwitch(c *Ctx, slug string, on bool, errMsg string) {
	c.Frag("functions_list", "fn-jwt-switch", map[string]any{"Ref": c.Proj.Ref, "Slug": slug, "On": on, "Err": errMsg})
}

func (p *Panel) jwtSet(c *Ctx) {
	slug := c.R.PathValue("slug")
	on := c.F("value") == "on"
	res := c.call(http.MethodPatch, c.api("functions/"+pathEsc(slug)), map[string]any{"verify_jwt": on})
	if !res.OK() {
		p.jwtSwitch(c, slug, !on, res.Message())
		return
	}
	if !on {
		c.Trigger("closeModal", "")
	}
	p.jwtSwitch(c, slug, on, "")
}

func (p *Panel) jwtOffDialog(c *Ctx) {
	c.Frag("functions_list", "fn-jwt-off-dialog", map[string]any{"Ref": c.Proj.Ref, "Slug": c.R.PathValue("slug")})
}

// ---- Test panel ----

func (p *Panel) newFnTest(c *Ctx, d *fnDetail) *fnTest {
	return &fnTest{Base: d.Base, Slug: d.Fn.Slug, Methods: []string{"POST", "GET", "PUT", "PATCH", "DELETE", "OPTIONS"}, Body: "{\n  \"name\": \"Functions\"\n}", URL: d.Fn.URL}
}

type invokeShown struct {
	Err        string
	Status     int
	StatusText string
	Class      string
	Ms         string
	Size       string
	Headers    []struct{ Name, Value string }
	Body       string
	Truncated  bool
	Binary     bool
	URL        string
	Method     string
}

func (p *Panel) functionInvoke(c *Ctx) {
	slug := c.R.PathValue("slug")
	_ = c.R.ParseForm()
	f := c.R.PostForm
	var hdrs []map[string]string
	for i, n := range f["hn"] {
		if strings.TrimSpace(n) == "" {
			continue
		}
		v := ""
		if i < len(f["hv"]) {
			v = f["hv"][i]
		}
		hdrs = append(hdrs, map[string]string{"name": n, "value": v})
	}
	q := url.Values{}
	for i, n := range f["qn"] {
		if strings.TrimSpace(n) == "" {
			continue
		}
		v := ""
		if i < len(f["qv"]) {
			v = f["qv"][i]
		}
		q.Add(strings.TrimSpace(n), v)
	}
	body := map[string]any{"method": c.F("method"), "path": c.F("path"), "query": q.Encode(), "headers": hdrs, "body": c.Raw("body"), "auth": c.F("auth"), "user_id": c.F("user_id")}
	res := c.call(http.MethodPost, c.api("functions/"+pathEsc(slug)+"/invoke"), body)
	out := &invokeShown{Method: c.F("method")}
	if !res.OK() {
		out.Err = res.Message()
		c.FragStatus(http.StatusOK, "", "", "functions_detail", "fn-invoke-result", out)
		return
	}
	var r struct {
		Error      string `json:"error"`
		Status     int    `json:"status"`
		StatusText string `json:"status_text"`
		DurationMS int64  `json:"duration_ms"`
		Headers    []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
		Body      string `json:"body"`
		Truncated bool   `json:"truncated"`
		Binary    bool   `json:"binary"`
		Size      int    `json:"size"`
		URL       string `json:"url"`
	}
	if err := res.JSON(&r); err != nil {
		out.Err = err.Error()
	} else if r.Error != "" {
		out.Err = r.Error
		out.Ms = fmtMs(float64(r.DurationMS))
	} else {
		out.Status, out.StatusText, out.Ms, out.Body, out.Truncated, out.Binary, out.URL = r.Status, r.StatusText, fmtMs(float64(r.DurationMS)), r.Body, r.Truncated, r.Binary, r.URL
		out.Size = humanBytes(int64(r.Size))
		for _, h := range r.Headers {
			out.Headers = append(out.Headers, struct{ Name, Value string }{h.Name, h.Value})
		}
		switch {
		case r.Status >= 500:
			out.Class = "danger"
		case r.Status >= 400:
			out.Class = "warn"
		default:
			out.Class = "ok"
		}
	}
	c.Frag("functions_detail", "fn-invoke-result", out)
}
