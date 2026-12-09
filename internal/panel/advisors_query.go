package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type qpRow struct {
	QueryID  string  `json:"query_id"`
	Query    string  `json:"query"`
	Role     string  `json:"role"`
	Calls    int64   `json:"calls"`
	TotalMS  float64 `json:"total_ms"`
	MeanMS   float64 `json:"mean_ms"`
	MinMS    float64 `json:"min_ms"`
	MaxMS    float64 `json:"max_ms"`
	Rows     int64   `json:"rows"`
	CacheHit float64 `json:"cache_hit"`
	Pct      int     `json:"-"`
}

type qpSummary struct {
	Statements  int     `json:"statements"`
	Slow        int     `json:"slow"`
	TotalMS     float64 `json:"total_ms"`
	CacheHit    float64 `json:"cache_hit"`
	RowsPerCall float64 `json:"rows_per_call"`
}

type qpData struct {
	Ref                  string
	Available, Installed bool
	Preloaded, Loaded    bool
	Message              string
	Order, Q, Role       string
	Rows                 []qpRow
	Roles                []string
	Sum                  qpSummary
	Total                float64
	Sel                  *qpRow
	Base                 string
	SortLinks            map[string]string
}

func (p *Panel) queryPerfPage(c *Ctx) {
	v := c.newView("Query Performance", "advisors")
	v.Crumb = "Query Performance"
	d := &qpData{Ref: c.Proj.Ref, Q: strings.TrimSpace(c.Q("q")), Role: c.Q("role"), Order: c.Q("order"), Base: "/projects/" + pathEsc(c.Proj.Ref) + "/advisors/query-performance"}
	if d.Order == "" {
		d.Order = "total"
	}
	var out struct {
		Available bool      `json:"available"`
		Installed bool      `json:"installed"`
		Preloaded bool      `json:"preloaded"`
		Loaded    bool      `json:"loaded"`
		Message   string    `json:"message"`
		Rows      []qpRow   `json:"rows"`
		Summary   qpSummary `json:"summary"`
		TotalMS   float64   `json:"total_ms"`
	}
	target := c.api("advisors/query-stats?order=" + url.QueryEscape(d.Order) + "&q=" + url.QueryEscape(d.Q))
	if bn := c.get(target, &out); bn != nil {
		bn.Title = "Could not read the query statistics."
		bn.Retry, bn.Target = d.Base, "#main"
		v.Banner = bn
	}
	d.Available, d.Installed, d.Preloaded, d.Loaded, d.Message, d.Sum, d.Total = out.Available, out.Installed, out.Preloaded, out.Loaded, out.Message, out.Summary, out.TotalMS
	seen := map[string]bool{}
	for _, r := range out.Rows {
		if !seen[r.Role] && r.Role != "" {
			seen[r.Role] = true
			d.Roles = append(d.Roles, r.Role)
		}
		if d.Role != "" && r.Role != d.Role {
			continue
		}
		if d.Total > 0 {
			r.Pct = int(r.TotalMS * 100 / d.Total)
		}
		if id := c.Q("id"); id != "" && r.QueryID == id {
			x := r
			d.Sel = &x
		}
		d.Rows = append(d.Rows, r)
	}
	v.Data = d
	c.Render("advisors_query", v)
}

func (p *Panel) queryPerfResetDialog(c *Ctx) {
	c.dbConfirm("advisors_query", "qp-reset", "Reset the query report?",
		"This clears the statistics of every statement for the whole Postgres instance. The numbers start again from zero.",
		"", "/projects/"+pathEsc(c.Proj.Ref)+"/advisors/query-performance/reset", "Reset report", nil, "")
}

func (p *Panel) queryPerfReset(c *Ctx) {
	res := c.call(http.MethodPost, c.api("advisors/query-stats/reset"), nil)
	if !res.OK() {
		c.dbConfirmErr("advisors_query", "qp-reset", "Reset the query report?", "This clears the statistics of every statement for the whole Postgres instance. The numbers start again from zero.",
			"", "/projects/"+pathEsc(c.Proj.Ref)+"/advisors/query-performance/reset", "Reset report", nil, res.Message())
		return
	}
	c.dbDone("Query report reset.", "/projects/"+pathEsc(c.Proj.Ref)+"/advisors/query-performance")
}

func (p *Panel) queryPerfEnable(c *Ctx) {
	res := c.call(http.MethodPost, c.api("advisors/query-stats/enable"), nil)
	if !res.OK() {
		c.dbDone("Could not enable pg_stat_statements: "+res.Message(), "/projects/"+pathEsc(c.Proj.Ref)+"/advisors/query-performance")
		return
	}
	c.dbDone("pg_stat_statements is on.", "/projects/"+pathEsc(c.Proj.Ref)+"/advisors/query-performance")
}
