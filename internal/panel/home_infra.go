package panel

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

// ---- infrastructure card (CPU, RAM, disk, connections) ----

type resReply struct {
	Docker struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"docker"`
	DBContainer string `json:"db_container"`
	Containers  []struct {
		Name     string  `json:"name"`
		State    string  `json:"state"`
		CPU      float64 `json:"cpu_percent"`
		MemBytes int64   `json:"mem_bytes"`
		MemLimit int64   `json:"mem_limit"`
	} `json:"containers"`
	Disk struct {
		Free  int64 `json:"free"`
		Total int64 `json:"total"`
	} `json:"disk"`
	Connections struct {
		Used int `json:"used"`
		Max  int `json:"max"`
	} `json:"connections"`
	StatsError string `json:"stats_error"`
	DBBytes    int64  `json:"db_bytes"`
	WALBytes   int64  `json:"wal_bytes"`
}

// resCache keeps the answer of /api/admin/resources for a few seconds: it runs
// docker stats (about a second) and two pages poll it.
type resCacheT struct {
	mu   sync.Mutex
	at   time.Time
	data *resReply
}

var resCache = &resCacheT{}

func (c *Ctx) resources() *resReply {
	resCache.mu.Lock()
	defer resCache.mu.Unlock()
	if resCache.data != nil && time.Since(resCache.at) < 8*time.Second {
		return resCache.data
	}
	// The answer is shared, so one browser that leaves the page must not cancel it.
	var r resReply
	res := admin.CallJSON(context.WithoutCancel(c.R.Context()), http.MethodGet, "/api/admin/resources", nil)
	if !res.OK() || res.JSON(&r) != nil {
		return &resReply{}
	}
	if r.StatsError == "" && r.Connections.Max > 0 { // keep only complete answers
		resCache.data, resCache.at = &r, time.Now()
	}
	return &r
}

type ctrView struct {
	Service, Name, State string
	CPU                  float64
	Mem, Limit           int64
	MemPct               int
	Shared               bool
}

type infraView struct {
	OK                  bool
	Err                 string
	DBName              string
	CPU, Disk, RAM      int
	DBState             string
	Conns, MaxConns     int
	ConnPct             int
	DiskFree, DiskTotal int64
	DiskUsed            int64
	DBBytes, WAL        int64
	Mem, MemLimit       int64
	Ctrs                []ctrView
	Ref                 string
	Image               string
}

func pct(a, b int64) int {
	if b <= 0 {
		return 0
	}
	p := int(float64(a) / float64(b) * 100)
	if p > 100 {
		p = 100
	}
	if p == 0 && a > 0 {
		p = 1
	}
	return p
}

// infraFor builds the numbers of the infrastructure card for one project.
func (c *Ctx) infraFor(ref string) *infraView {
	r := c.resources()
	v := &infraView{Ref: ref, OK: r.Docker.OK, DBName: c.P.a.Cfg.DBHost()}
	if !r.Docker.OK {
		v.Err = "Docker is not reachable."
		if r.Docker.Error != "" {
			v.Err += " " + cut(r.Docker.Error, 160)
		}
		return v
	}
	cfg := c.P.a.Cfg
	pre := cfg.Name(ref) + "-"
	shared := map[string]string{cfg.DBHost(): "postgres", cfg.Name("realtime"): "realtime", cfg.Name("functions"): "functions"}
	for _, x := range r.Containers {
		cv := ctrView{Name: x.Name, State: x.State, CPU: x.CPU, Mem: x.MemBytes, Limit: x.MemLimit, MemPct: pct(x.MemBytes, x.MemLimit)}
		if x.Name == cfg.DBHost() {
			v.DBState, v.CPU, v.Mem, v.MemLimit = x.State, int(x.CPU+0.5), x.MemBytes, x.MemLimit
			v.RAM = pct(x.MemBytes, x.MemLimit)
		}
		if svc, ok := shared[x.Name]; ok {
			cv.Service, cv.Shared = svc, true
		} else if strings.HasPrefix(x.Name, pre) {
			cv.Service = strings.TrimPrefix(x.Name, pre)
		} else {
			continue
		}
		v.Ctrs = append(v.Ctrs, cv)
	}
	if p := c.Proj; p != nil && p.Ref == ref && p.AuthMode == project.AuthBuiltin {
		// Built-in auth has no container: it runs in the kilerstack process.
		v.Ctrs = append(v.Ctrs, ctrView{Service: "auth", Name: "kilerstack (in process)", State: c.P.a.Manager.AuthState(p)})
	}
	order := map[string]int{"postgres": 0, "auth": 1, "rest": 2, "realtime": 3, "functions": 4}
	sort.SliceStable(v.Ctrs, func(i, j int) bool { return order[v.Ctrs[i].Service] < order[v.Ctrs[j].Service] })
	v.DiskFree, v.DiskTotal = r.Disk.Free, r.Disk.Total
	v.DiskUsed = r.Disk.Total - r.Disk.Free
	v.Disk = pct(v.DiskUsed, v.DiskTotal)
	v.Conns, v.MaxConns = r.Connections.Used, r.Connections.Max
	v.ConnPct = pct(int64(v.Conns), int64(v.MaxConns))
	v.DBBytes, v.WAL = r.DBBytes, r.WALBytes
	return v
}

func (p *Panel) homeInfraFrag(c *Ctx) {
	c.Frag("home_overview", "home-infra", c.infraFor(c.Proj.Ref))
}

// ---- requests per service ----

type svcBar struct{ X, Y, H, FY, FH int }

type svcCard struct {
	Label, ID           string
	Total               int64
	Warnings, Errors    int64
	Bars                []svcBar
	W                   int
	Idle                bool
	From, To            string
	MaxLabel            int64
	DetailHref, Tooltip string
}

type servicesView struct {
	Ref          string
	Minutes      int
	Total        int64
	Failed       int64
	SuccessRate  string
	Cards        []svcCard
	HasRequests  bool
	UnknownError string
}

var svcLabels = map[string]string{"rest": "REST API", "auth": "Auth", "storage": "Storage", "functions": "Edge functions", "realtime": "Realtime", "other": "Other"}

func (p *Panel) homeServicesFrag(c *Ctx) {
	c.Frag("home_overview", "home-services", c.servicesFor(c.Proj.Ref, atoiSafe(c.Q("minutes"))))
}

func (c *Ctx) servicesFor(ref string, minutes int) *servicesView {
	if minutes != 15 && minutes != 30 && minutes != 60 {
		minutes = 60
	}
	v := &servicesView{Ref: ref, Minutes: minutes}
	var reply struct {
		Total    int64 `json:"total"`
		Failed   int64 `json:"failed"`
		Services []struct {
			Service  string  `json:"service"`
			Total    int64   `json:"total"`
			Warnings int64   `json:"warnings"`
			Errors   int64   `json:"errors"`
			Requests []int64 `json:"requests"`
			Failed   []int64 `json:"failed"`
		} `json:"services"`
	}
	res := c.call(http.MethodGet, c.api("gateway-stats?minutes="+strconvItoa(minutes)), nil)
	if !res.OK() || res.JSON(&reply) != nil {
		v.UnknownError = "Request counters are not available."
		return v
	}
	v.Total, v.Failed = reply.Total, reply.Failed
	v.HasRequests = reply.Total > 0
	v.SuccessRate = "100%"
	if reply.Total > 0 {
		v.SuccessRate = formatRate(float64(reply.Total-reply.Failed) / float64(reply.Total) * 100)
	}
	now := time.Now()
	from := now.Add(-time.Duration(minutes) * time.Minute).Format("Jan 2, 15:04")
	to := now.Format("Jan 2, 15:04")
	for _, s := range reply.Services {
		if s.Service == "other" && s.Total == 0 {
			continue
		}
		card := svcCard{Label: svcLabels[s.Service], ID: s.Service, Total: s.Total, Warnings: s.Warnings, Errors: s.Errors, Idle: s.Total == 0, From: from, To: to}
		var max int64
		for _, n := range s.Requests {
			if n > max {
				max = n
			}
		}
		card.MaxLabel = max
		const step, barW, h = 5, 4, 40
		card.W = len(s.Requests) * step
		for i, n := range s.Requests {
			if n == 0 {
				continue
			}
			bh := int(float64(n) / float64(max) * (h - 2))
			if bh < 2 {
				bh = 2
			}
			b := svcBar{X: i * step, H: bh, Y: h - bh}
			if f := s.Failed[i]; f > 0 {
				fh := int(float64(f) / float64(max) * (h - 2))
				if fh < 2 {
					fh = 2
				}
				if fh > bh {
					fh = bh
				}
				b.FH, b.FY = fh, h-fh
			}
			card.Bars = append(card.Bars, b)
		}
		v.Cards = append(v.Cards, card)
	}
	return v
}

func formatRate(f float64) string {
	if f >= 99.95 {
		return "100%"
	}
	return strings1(f) + "%"
}

func strings1(f float64) string {
	n := int(f*10 + 0.5)
	return strconvItoa(n/10) + "." + strconvItoa(n%10)
}
