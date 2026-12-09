package panel

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/cron"
)

type cronJob struct {
	ID       int64         `json:"id"`
	Name     *string       `json:"name"`
	Schedule string        `json:"schedule"`
	Command  string        `json:"command"`
	Active   bool          `json:"active"`
	NextRun  *time.Time    `json:"next_run"`
	LastRun  *cron.RunView `json:"last_run"`
}

type cronData struct {
	Ref     string
	Tab     string
	Jobs    []cronJob
	Job     *cronJob
	Runs    []cron.RunView
	Reqs    []netReq
	Status  string
	Queued  int64
	Missing bool
	NewJob  string
}

type netReq struct {
	ID         int64     `json:"id"`
	Method     string    `json:"method"`
	URL        string    `json:"url"`
	StatusCode *int      `json:"status_code"`
	TimedOut   bool      `json:"timed_out"`
	ErrorMsg   *string   `json:"error_msg"`
	DurationMS *int      `json:"duration_ms"`
	Created    time.Time `json:"created"`
}

func (n netReq) Failed() bool {
	return n.ErrorMsg != nil || n.TimedOut || (n.StatusCode != nil && *n.StatusCode >= 400)
}

const newJobSQL = "select cron.schedule('job-name', '0 6 * * *', $$ select 1 $$);"

func (p *Panel) cronView(c *Ctx, tab string) (*View, *cronData) {
	v := c.newView("Cron", "database")
	v.Crumb, v.Section = "Cron", "database/cron"
	return v, &cronData{Ref: c.Proj.Ref, Tab: tab, NewJob: "/projects/" + c.Proj.Ref + "/sql?sql=" + urlQ(newJobSQL)}
}

func (p *Panel) cronBanner(res string) *Banner {
	if strings.Contains(res, "cron.") && (strings.Contains(res, "does not exist") || strings.Contains(res, "42P01")) {
		return nil
	}
	return &Banner{Kind: "error", Title: "Could not load the cron jobs.", Detail: res}
}

func (p *Panel) loadJobs(c *Ctx, d *cronData) *Banner {
	var out struct {
		Jobs []cronJob `json:"jobs"`
	}
	res := c.call(http.MethodGet, c.api("cron/jobs"), nil)
	if !res.OK() {
		msg := res.Message()
		if strings.Contains(msg, "cron.job") || strings.Contains(msg, "42P01") {
			d.Missing = true
			return &Banner{Kind: "error", Title: "Cron shim is not installed in this database.", Detail: msg,
				Links: []Link{{Label: "Install", Post: "/projects/" + c.Proj.Ref + "/database/cron/install"}}}
		}
		return &Banner{Kind: "error", Title: "Could not load the cron jobs.", Detail: msg, Retry: "/projects/" + c.Proj.Ref + "/database/cron/_list", Target: "#cron-jobs"}
	}
	_ = res.JSON(&out)
	d.Jobs = out.Jobs
	return nil
}

func (p *Panel) cronPage(c *Ctx) {
	v, d := p.cronView(c, "jobs")
	v.Banner = p.loadJobs(c, d)
	v.Data = d
	c.Render("cron_page", v)
}

func (p *Panel) cronList(c *Ctx) {
	_, d := p.cronView(c, "jobs")
	bn := p.loadJobs(c, d)
	c.Frag("cron_page", "cron-jobs", map[string]any{"D": d, "Banner": bn})
}

func (p *Panel) cronInstall(c *Ctx) {
	r := p.a.Cluster.Runner
	err := r.WithLock(context.WithoutCancel(c.R.Context()), r.ApplyProjects)
	if err != nil {
		c.Toast("Install failed: "+err.Error(), true)
	} else {
		c.Toast("Cron shim installed.", false)
	}
	c.Redirect("/projects/" + c.Proj.Ref + "/database/cron")
}

func (p *Panel) cronActive(c *Ctx) {
	id := c.R.PathValue("id")
	on := c.F("value") == "on"
	res := c.call(http.MethodPut, c.api("cron/jobs/"+id), map[string]any{"active": on})
	msg := ""
	if !res.OK() {
		msg = res.Message()
		on = !on
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	c.Frag("cron_page", "job-active", map[string]any{"Ref": c.Proj.Ref, "ID": n, "On": on, "Err": msg})
}

func (p *Panel) cronDetail(c *Ctx) {
	v, d := p.cronView(c, "detail")
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	v.Banner = p.loadJobs(c, d)
	for i := range d.Jobs {
		if d.Jobs[i].ID == id {
			d.Job = &d.Jobs[i]
		}
	}
	if v.Banner == nil && d.Job == nil {
		c.notFound("Cron job "+c.R.PathValue("id")+" does not exist.", "projects/"+c.Proj.Ref+"/database/cron")
		return
	}
	var out struct {
		Runs []cron.RunView `json:"runs"`
	}
	if bn := c.get(c.api("cron/runs?limit=50&job_id="+strconv.FormatInt(id, 10)), &out); bn == nil {
		d.Runs = out.Runs
	}
	v.Data = d
	c.Render("cron_page", v)
}

func (p *Panel) cronRuns(c *Ctx) {
	var out struct {
		Runs []cron.RunView `json:"runs"`
	}
	d := &cronData{Ref: c.Proj.Ref}
	var bn *Banner
	if bn = c.get(c.api("cron/runs?limit=50&job_id="+c.R.PathValue("id")), &out); bn == nil {
		d.Runs = out.Runs
	}
	c.Frag("cron_page", "job-runs", map[string]any{"D": d, "Banner": bn})
}

func (p *Panel) cronNet(c *Ctx) {
	v, d := p.cronView(c, "net")
	d.Status = c.Q("status")
	if d.Status != "error" {
		d.Status = "all"
	}
	var out struct {
		Requests []netReq `json:"requests"`
		Queued   int64    `json:"queued"`
	}
	if bn := c.get(c.api("net/requests?limit=100&status="+d.Status), &out); bn != nil {
		bn.Title = "Could not load the HTTP requests."
		bn.Retry, bn.Target = "/projects/"+c.Proj.Ref+"/database/cron/net"+qs("status", c.Q("status")), "#net-requests"
		v.Banner = bn
	}
	d.Reqs, d.Queued = out.Requests, out.Queued
	v.Data = d
	c.Render("cron_page", v)
}
