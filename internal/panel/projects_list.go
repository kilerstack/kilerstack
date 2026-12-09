package panel

// Search, status filter, sort and grid/list view of the Projects page.
// Owner prefix: projects_*. State lives in the URL (?q= &status= &sort= &view=),
// so a link or the back button gives the same list.

import (
	"net/url"
	"sort"
	"strings"
)

type listOpts struct {
	Q, Status, Sort, View string
}

var (
	statusChoices = []struct{ Key, Label string }{
		{"", "All statuses"}, {"running", "Running"}, {"stopped", "Stopped"}, {"starting", "Starting"}, {"degraded", "Degraded"}, {"error", "Error"},
	}
	sortChoices = []struct{ Key, Label string }{
		{"name", "Sorted by name"}, {"created", "Newest first"}, {"oldest", "Oldest first"}, {"status", "Sorted by status"}, {"size", "Largest database"}, {"ram", "Most memory"},
	}
)

// listOpts reads the list state. A POST (restart from the card menu) has no
// query, so it reads the page the browser is on (HX-Current-URL).
func (c *Ctx) listOpts() listOpts {
	q := c.R.URL.Query()
	if len(q) == 0 {
		if cu := c.R.Header.Get("HX-Current-URL"); cu != "" {
			if u, err := url.Parse(cu); err == nil && u.Path == "/projects" {
				q = u.Query()
			}
		}
	}
	o := listOpts{Q: strings.TrimSpace(q.Get("q")), Status: q.Get("status"), Sort: q.Get("sort"), View: q.Get("view")}
	if len(o.Q) > 100 {
		o.Q = o.Q[:100]
	}
	okS := o.Status == ""
	for _, s := range statusChoices {
		okS = okS || s.Key == o.Status
	}
	if !okS {
		o.Status = ""
	}
	okO := false
	for _, s := range sortChoices {
		okO = okO || s.Key == o.Sort
	}
	if !okO {
		o.Sort = "name"
	}
	if o.View != "list" && o.View != "grid" {
		o.View = "grid"
		if ck, err := c.R.Cookie("gb_pview"); err == nil && ck.Value == "list" {
			o.View = "list"
		}
	}
	return o
}

// QS is the query string that reproduces the state (for polling and links).
func (o listOpts) QS() string {
	v := url.Values{}
	if o.Q != "" {
		v.Set("q", o.Q)
	}
	if o.Status != "" {
		v.Set("status", o.Status)
	}
	if o.Sort != "name" {
		v.Set("sort", o.Sort)
	}
	v.Set("view", o.View)
	return v.Encode()
}

// Href is the link of the grid or list toggle: same filters, other view.
func (o listOpts) Href(view string) string {
	o.View = view
	return "/projects?" + o.QS()
}

// StatusChoices and SortChoices fill the two selects.
func (o listOpts) StatusChoices() []struct{ Key, Label string } { return statusChoices }
func (o listOpts) SortChoices() []struct{ Key, Label string }   { return sortChoices }

// Filtered says whether a search or status filter is active.
func (o listOpts) Filtered() bool { return o.Q != "" || o.Status != "" }

// apply filters and sorts the rows.
func (o listOpts) apply(rows []projRow) []projRow {
	out := make([]projRow, 0, len(rows))
	q := strings.ToLower(o.Q)
	for _, r := range rows {
		if q != "" && !strings.Contains(strings.ToLower(r.Name), q) && !strings.Contains(strings.ToLower(r.Ref), q) {
			continue
		}
		if o.Status != "" && r.Status != o.Status {
			continue
		}
		out = append(out, r)
	}
	less := map[string]func(a, b projRow) bool{
		"name":    func(a, b projRow) bool { return strings.ToLower(a.Name) < strings.ToLower(b.Name) },
		"created": func(a, b projRow) bool { return a.Created.After(b.Created) },
		"oldest":  func(a, b projRow) bool { return a.Created.Before(b.Created) },
		"status":  func(a, b projRow) bool { return a.Status < b.Status || a.Status == b.Status && a.Name < b.Name },
		"size":    func(a, b projRow) bool { return a.DBBytes > b.DBBytes },
		"ram":     func(a, b projRow) bool { return a.RAM > b.RAM },
	}[o.Sort]
	sort.SliceStable(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out
}

// ---- usage card ----

type usageRow struct {
	Label, Value, Sub string
	Pct               int
	HasMeter          bool
	Tone              string
}

type usageView struct {
	Rows []usageRow
	OK   bool
	Err  string
}

func (p *Panel) projectsUsage(c *Ctx) {
	c.Frag("projects", "usage-card", c.usage())
}

func (c *Ctx) usage() *usageView {
	r := c.resources()
	u := &usageView{OK: r.Docker.OK}
	if !r.Docker.OK {
		u.Err = "Docker is not reachable."
		return u
	}
	var projects, running int
	var mem, limit int64
	for _, x := range r.Containers {
		mem += x.MemBytes
		if x.MemLimit > limit {
			limit = x.MemLimit
		}
	}
	if ps, err := c.P.a.Manager.List(c.R.Context()); err == nil {
		projects = len(ps)
		for _, x := range ps {
			if x.Status == "running" {
				running++
			}
		}
	}
	used := r.Disk.Total - r.Disk.Free
	tone := func(p int) string {
		switch {
		case p >= 85:
			return "bad"
		case p >= 70:
			return "warn"
		}
		return ""
	}
	dp := pct(used, r.Disk.Total)
	mp := pct(mem, limit)
	cp := pct(int64(r.Connections.Used), int64(r.Connections.Max))
	u.Rows = []usageRow{
		{Label: "Disk", Value: humanBytes(used) + " / " + humanBytes(r.Disk.Total), Pct: dp, HasMeter: true, Tone: tone(dp)},
		{Label: "Memory", Value: humanMem(mem) + " / " + humanMem(limit), Pct: mp, HasMeter: true, Tone: tone(mp)},
		{Label: "Database size", Value: humanBytes(r.DBBytes), Sub: "all projects"},
		{Label: "DB connections", Value: itoa(r.Connections.Used) + " / " + itoa(r.Connections.Max), Pct: cp, HasMeter: true, Tone: tone(cp)},
		{Label: "Projects", Value: itoa(running) + " running", Sub: "of " + itoa(projects)},
	}
	return u
}
