package panel

// Data for the command menu (Cmd/Ctrl+K): tables and edge functions of the
// project in context. cmdk.js fetches it when the menu opens. Owner prefix: cmdk_*.

import (
	"encoding/json"
	"net/http"
	"net/url"
)

func init() {
	RegisterScript("cmdk.js")
	RegisterRoutes(func(r *Router) {
		r.Proj("GET /projects/{ref}/_cmdk", r.P.cmdkData)
		r.Proj("GET /projects/{ref}/_home/url", r.P.homeURL)
	})
}

type cmdkTable struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
}

// cmdkData lists the tables of the exposed schemas (at most 300) and the function slugs.
func (p *Panel) cmdkData(c *Ctx) {
	out := struct {
		Tables    []cmdkTable `json:"tables"`
		Functions []string    `json:"functions"`
	}{Tables: []cmdkTable{}, Functions: []string{}}
	var sc struct {
		Schemas []struct {
			Name   string `json:"name"`
			System bool   `json:"system"`
			Tables int    `json:"tables"`
		} `json:"schemas"`
	}
	if res := c.call(http.MethodGet, c.api("db/schemas"), nil); res.OK() && res.JSON(&sc) == nil {
		for _, s := range sc.Schemas {
			if s.System || s.Tables == 0 || len(out.Tables) >= 300 {
				continue
			}
			var tb struct {
				Tables []struct {
					Name string `json:"name"`
					Kind string `json:"kind"`
				} `json:"tables"`
			}
			if res := c.call(http.MethodGet, c.api("db/tables?schema="+url.QueryEscape(s.Name)), nil); res.OK() && res.JSON(&tb) == nil {
				for _, t := range tb.Tables {
					if len(out.Tables) < 300 {
						out.Tables = append(out.Tables, cmdkTable{Schema: s.Name, Name: t.Name, Kind: t.Kind})
					}
				}
			}
		}
	}
	var fn struct {
		Functions []struct {
			Slug string `json:"slug"`
		} `json:"functions"`
	}
	if res := c.call(http.MethodGet, c.api("functions"), nil); res.OK() && res.JSON(&fn) == nil {
		for _, f := range fn.Functions {
			out.Functions = append(out.Functions, f.Slug)
		}
	}
	b, _ := json.Marshal(out)
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = c.W.Write(b)
}

// homeURL answers the API URL as plain text (the "Copy API URL" command).
func (p *Panel) homeURL(c *Ctx) { c.Text(http.StatusOK, p.a.Manager.ProjectURL(c.Proj.Ref)) }
