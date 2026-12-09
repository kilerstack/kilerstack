package panel

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

type advFinding struct {
	ID          string `json:"id"`
	Rule        string `json:"rule"`
	Level       string `json:"level"`
	Category    string `json:"category"`
	Title       string `json:"title"`
	Entity      string `json:"entity"`
	Detail      string `json:"detail"`
	Description string `json:"description"`
	Remediation string `json:"remediation"`
	FixSQL      string `json:"fix_sql"`
}

type advRule struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Level string `json:"level"`
}

type advCounts struct {
	Error int `json:"ERROR"`
	Warn  int `json:"WARN"`
	Info  int `json:"INFO"`
}

type advData struct {
	Ref, Kind, Heading string
	Level, Rule        string // tab and rule filter
	All                []advFinding
	Shown              []advFinding
	Counts             advCounts
	Rules              []advRule
	Sel                *advFinding
	Errors             []string
	CheckedAt          string
	Base               string
}

func (p *Panel) advisorsIndex(c *Ctx) {
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/advisors/security")
}

func advKind(c *Ctx) (kind, heading string) {
	if c.R.PathValue("kind") == "performance" {
		return "performance", "Performance Advisor"
	}
	return "security", "Security Advisor"
}

// loadAdvisors runs the rules of one kind.
func (p *Panel) loadAdvisors(c *Ctx, v *View) *advData {
	kind, heading := advKind(c)
	d := &advData{Ref: c.Proj.Ref, Kind: kind, Heading: heading, Rule: c.Q("rule"), Base: "/projects/" + pathEsc(c.Proj.Ref) + "/advisors/" + kind}
	var out struct {
		Findings  []advFinding `json:"findings"`
		Counts    advCounts    `json:"counts"`
		Rules     []advRule    `json:"rules"`
		Errors    []string     `json:"errors"`
		CheckedAt string       `json:"checked_at"`
	}
	if bn := c.get(c.api("advisors?kind="+kind), &out); bn != nil {
		bn.Title = "Could not run the checks."
		bn.Retry, bn.Target = d.Base, "#adv-region"
		v.Banner = bn
		return d
	}
	d.All, d.Counts, d.Rules, d.Errors, d.CheckedAt = out.Findings, out.Counts, out.Rules, out.Errors, out.CheckedAt
	// Tab: the one in the URL, else the most severe tab that has findings.
	d.Level = strings.ToLower(c.Q("level"))
	if d.Level != "error" && d.Level != "warn" && d.Level != "info" {
		switch {
		case d.Counts.Error > 0:
			d.Level = "error"
		case d.Counts.Warn > 0:
			d.Level = "warn"
		case d.Counts.Info > 0:
			d.Level = "info"
		default:
			d.Level = "error"
		}
	}
	for i := range d.All {
		f := d.All[i]
		if f.ID == c.Q("id") {
			x := f
			d.Sel = &x
		}
		if strings.ToLower(f.Level) != strings.ToLower(map[string]string{"error": "ERROR", "warn": "WARN", "info": "INFO"}[d.Level]) {
			continue
		}
		if d.Rule != "" && f.Rule != d.Rule {
			continue
		}
		d.Shown = append(d.Shown, f)
	}
	return d
}

func (p *Panel) advisorsPage(c *Ctx) {
	v := c.newView(map[string]string{"security": "Security Advisor", "performance": "Performance Advisor"}[c.R.PathValue("kind")], "advisors")
	if c.R.PathValue("kind") != "security" && c.R.PathValue("kind") != "performance" {
		c.notFound("There is no advisor named "+c.R.PathValue("kind")+".", "projects/"+c.Proj.Ref+"/advisors/security")
		return
	}
	d := p.loadAdvisors(c, v)
	v.Title, v.Crumb = d.Heading, d.Heading
	v.Data = d
	c.Render("advisors_page", v)
}

// advisorsExport answers the Export menu: markdown, json or csv, as text or as a download.
func (p *Panel) advisorsExport(c *Ctx) {
	v := &View{}
	d := p.loadAdvisors(c, v)
	if v.Banner != nil {
		c.Text(http.StatusBadGateway, v.Banner.Detail)
		return
	}
	format := c.Q("format")
	name := c.Proj.Ref + "-" + d.Kind + "-advisor"
	var body, ctype, ext string
	switch format {
	case "csv", "csv-download":
		var sb strings.Builder
		w := csv.NewWriter(&sb)
		_ = w.Write([]string{"level", "rule", "title", "entity", "detail", "remediation", "fix_sql"})
		for _, f := range d.All {
			_ = w.Write([]string{f.Level, f.Rule, f.Title, f.Entity, f.Detail, f.Remediation, f.FixSQL})
		}
		w.Flush()
		body, ctype, ext = sb.String(), "text/csv; charset=utf-8", "csv"
	case "json":
		body, ctype, ext = advJSON(d.All), "application/json; charset=utf-8", "json"
	default:
		body, ctype, ext = advMarkdown(c.Proj.Name, d), "text/markdown; charset=utf-8", "md"
	}
	if c.Q("download") == "1" {
		c.W.Header().Set("Content-Disposition", `attachment; filename="`+name+"."+ext+`"`)
	}
	c.W.Header().Set("Content-Type", ctype)
	c.W.WriteHeader(http.StatusOK)
	_, _ = c.W.Write([]byte(body))
}

func advMarkdown(project string, d *advData) string {
	var sb strings.Builder
	sb.WriteString("# " + d.Heading + ": " + project + "\n\n")
	if d.CheckedAt != "" {
		sb.WriteString("Checked at " + d.CheckedAt + ".\n\n")
	}
	sb.WriteString("| Errors | Warnings | Info |\n|---|---|---|\n")
	sb.WriteString("| " + advItoa(d.Counts.Error) + " | " + advItoa(d.Counts.Warn) + " | " + advItoa(d.Counts.Info) + " |\n\n")
	for _, lvl := range []struct{ key, name string }{{"ERROR", "Errors"}, {"WARN", "Warnings"}, {"INFO", "Info"}} {
		var list []advFinding
		for _, f := range d.All {
			if f.Level == lvl.key {
				list = append(list, f)
			}
		}
		if len(list) == 0 {
			continue
		}
		sb.WriteString("## " + lvl.name + " (" + advItoa(len(list)) + ")\n\n")
		for _, f := range list {
			sb.WriteString("### " + f.Title + ": `" + f.Entity + "`\n\n" + f.Detail + "\n\n")
			sb.WriteString("**Fix:** " + f.Remediation + "\n\n")
			if f.FixSQL != "" {
				sb.WriteString("```sql\n" + f.FixSQL + "\n```\n\n")
			}
		}
	}
	if len(d.All) == 0 {
		sb.WriteString("No issues detected.\n")
	}
	return sb.String()
}

func advItoa(n int) string { return strconv.Itoa(n) }

func advJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "[]"
	}
	return string(b)
}
