package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

type fnView struct {
	Slug       string    `json:"slug"`
	VerifyJWT  bool      `json:"verify_jwt"`
	Version    int       `json:"version"`
	DeployedAt time.Time `json:"deployed_at"`
	URL        string    `json:"url"`
	Isolated   bool      `json:"isolated"`
	NetAllow   []string  `json:"net_allow"` // nil: any host
	// Filled by the panel.
	Updated     string `json:"-"` // "3 days ago"
	UpdatedFull string `json:"-"`
}

type fnData struct {
	Ref     string
	Fns     []fnView
	Total   int
	Q       string
	Sort    string
	Deploy  string
	RTDown  bool
	Starter string
	Banner  *Banner
}

const fnStarter = `Deno.serve(async (req) => {
  const { name } = await req.json().catch(() => ({ name: "world" }))
  return new Response(JSON.stringify({ message: ` + "`Hello ${name}!`" + ` }), {
    headers: { "Content-Type": "application/json" },
  })
})
`

// AnyHost reports a function without a network list.
func (f fnView) AnyHost() bool { return f.NetAllow == nil }

func (p *Panel) fnView(c *Ctx, nav string) (*View, *fnData) {
	v := c.newView("Edge Functions", "functions")
	v.Crumb, v.Section = "Edge Functions", "functions"
	d := &fnData{Ref: c.Proj.Ref, Deploy: "kilerstack functions deploy " + c.Proj.Ref + " ./supabase/functions", Starter: fnStarter}
	return v, d
}

func (c *Ctx) loadFns() ([]fnView, *Banner) {
	var out struct {
		Functions []fnView `json:"functions"`
	}
	if bn := c.get(c.api("functions"), &out); bn != nil {
		bn.Title = "Could not load the functions."
		return nil, bn
	}
	for i := range out.Functions {
		f := &out.Functions[i]
		f.Updated, f.UpdatedFull = relTime(f.DeployedAt), fmtTime(f.DeployedAt)
	}
	return out.Functions, nil
}

func (p *Panel) functionsPage(c *Ctx) {
	v, d := p.fnView(c, "functions")
	all, bn := c.loadFns()
	v.Banner = bn
	d.Total = len(all)
	d.Q = strings.TrimSpace(c.Q("q"))
	d.Sort = c.Q("sort")
	if d.Sort != "updated" {
		d.Sort = "name"
	}
	for _, f := range all {
		if d.Q == "" || strings.Contains(strings.ToLower(f.Slug), strings.ToLower(d.Q)) {
			d.Fns = append(d.Fns, f)
		}
	}
	if d.Sort == "updated" {
		sort.SliceStable(d.Fns, func(i, j int) bool { return d.Fns[i].DeployedAt.After(d.Fns[j].DeployedAt) })
	}
	if len(all) > 0 {
		if res := c.call(http.MethodGet, "/api/admin/logs?service=functions&tail=1", nil); res.Status == http.StatusNotFound {
			d.RTDown = true
		}
	}
	v.Data = d
	c.Render("functions_list", v)
}

// functionsNew is the guide for a new function: CLI command and upload.
func (p *Panel) functionsNew(c *Ctx) {
	v, d := p.fnView(c, "new")
	v.Crumb = "New function"
	v.Data = d
	c.Render("functions_new", v)
}

// functionsDeploy takes a tar.gz or zip body (the page script posts the file),
// deploys it through the admin API and, when asked, turns verify_jwt off for
// what was deployed. The answer is JSON for the script.
func (p *Panel) functionsDeploy(c *Ctx) {
	body, err := io.ReadAll(http.MaxBytesReader(c.W, c.R.Body, 64<<20+1))
	w := c.W
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if err != nil {
		reply(http.StatusRequestEntityTooLarge, map[string]string{"message": "The archive is larger than 64 MB."})
		return
	}
	if len(body) == 0 {
		reply(http.StatusBadRequest, map[string]string{"message": "The file is empty."})
		return
	}
	res := admin.Call(c.R.Context(), http.MethodPost, c.api("functions"), body, "application/octet-stream")
	if !res.OK() {
		reply(res.Status, map[string]string{"message": res.Message()})
		return
	}
	var out struct {
		Deployed []fnView `json:"deployed"`
	}
	_ = res.JSON(&out)
	if c.Q("verify_jwt") == "0" {
		for _, f := range out.Deployed {
			if r := c.call(http.MethodPatch, c.api("functions/"+pathEsc(f.Slug)), map[string]any{"verify_jwt": false}); !r.OK() {
				reply(r.Status, map[string]string{"message": "Deployed, but verify_jwt of " + f.Slug + " stayed on: " + r.Message()})
				return
			}
		}
	}
	names := make([]string, 0, len(out.Deployed))
	for _, f := range out.Deployed {
		names = append(names, f.Slug)
	}
	reply(http.StatusOK, map[string]any{"deployed": names, "verify_jwt": c.Q("verify_jwt") != "0"})
}
