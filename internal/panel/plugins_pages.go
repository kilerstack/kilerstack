package panel

// Declarative plugin pages. The admin API evaluates the blocks (SQL runs as
// the plugin login, read-only) and answers JSON; the panel draws that JSON
// with its own components. Every string from the plugin or from SQL goes
// through html/template (markdown through the safe subset), so a plugin can
// never put markup into the panel. Phase 2 draws the blocks of a UI
// function with the same code.

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// plBlockJSON is one evaluated block as the API sends it.
type plBlockJSON struct {
	Type  string `json:"type"`
	Items []struct {
		Label string `json:"label"`
		Value any    `json:"value"`
		Error string `json:"error"`
	} `json:"items"`
	Source    string   `json:"source"`
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Page      int      `json:"page"`
	PageSize  int      `json:"page_size"`
	HasMore   bool     `json:"has_more"`
	Sort      string   `json:"sort"`
	Desc      bool     `json:"desc"`
	Truncated bool     `json:"truncated"`
	Text      string   `json:"text"`
	Level     string   `json:"level"`
	Error     string   `json:"error"`
}

type plPageJSON struct {
	UI     int           `json:"ui"`
	Plugin string        `json:"plugin"`
	Page   string        `json:"page"`
	Title  string        `json:"title"`
	Blocks []plBlockJSON `json:"blocks"`
}

// plPageView is a page of blocks (declarative) or the content region of a ui function.
type plPageView struct {
	Ref, ID, Base string
	PageID, Title string
	Name          string // plugin name
	Blocks        []*uiNode
	Err           *Banner
	Target        string      // id of the element the blocks replace (paging)
	URL           string      // the page URL (with ?embed=1 for paging)
	UI            *uiRootView // a page drawn by a ui function
}

// alertKind maps an alert level of the standard to a banner kind.
func alertKind(level string) string {
	switch level {
	case "danger":
		return "error"
	case "warn":
		return "warn"
	case "ok":
		return "ok"
	}
	return ""
}

// fmtValue formats a stat value: numbers with thousands separators.
func fmtValue(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return thousands(int(i)), true
		}
		if strings.ContainsAny(x.String(), ".eE") {
			if f, err := x.Float64(); err == nil && !math.IsInf(f, 0) {
				return fmtFloat(f), true
			}
		}
		return x.String(), true // an integer too large for int64 stays exact
	case float64:
		return fmtFloat(x), true
	case bool:
		return strconv.FormatBool(x), false
	case string:
		return x, false
	}
	b, _ := json.Marshal(v)
	return string(b), false
}

func fmtFloat(f float64) string {
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return thousands(int(f))
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// tableParams are the query keys of table block i: page, sort, desc.
func tableParams(i int) (string, string, string) {
	n := strconv.Itoa(i)
	return "p" + n, "s" + n, "d" + n
}

// blockViews turns the blocks of a declarative page into nodes of the
// shared renderer. link builds the URL of the same page with other paging or
// sort for table block i.
func blockViews(blocks []plBlockJSON, link func(i, page int, sort string, desc bool) string, target string) []*uiNode {
	u := &uiCtx{Decl: true}
	out := make([]*uiNode, 0, len(blocks))
	for i, b := range blocks {
		v := &uiNode{U: u, Type: b.Type, ID: u.newID(), Error: b.Error}
		switch b.Type {
		case "stats":
			for _, it := range b.Items {
				s := uiStat{Label: it.Label, Error: it.Error}
				if s.Value, _ = fmtValue(it.Value); it.Value == nil && it.Error == "" {
					s.Value = "-"
				}
				v.Stats = append(v.Stats, s)
			}
		case "table":
			t := &uiTable{Empty: "No rows.", Truncated: b.Truncated, Swap: target}
			for _, c := range b.Columns {
				desc := b.Sort == c && !b.Desc
				t.Cols = append(t.Cols, uiCol{Key: c, Label: c, Sorted: b.Sort == c, Desc: b.Sort == c && b.Desc, Href: link(i, 1, c, desc)})
			}
			for _, r := range b.Rows {
				row := uiRow{}
				for _, x := range r {
					txt, num := fmtValue(x)
					if n, isNum := x.(json.Number); isNum {
						txt = n.String() // ids and amounts as stored, no separators
					}
					row.Cells = append(row.Cells, uiCell{Text: txt, Full: txt, Sort: txt, Null: x == nil, Num: num})
				}
				t.Rows = append(t.Rows, row)
			}
			for j := range t.Cols {
				num, seen := true, false
				for _, r := range t.Rows {
					if j < len(r.Cells) && !r.Cells[j].Null {
						seen, num = true, num && r.Cells[j].Num
					}
				}
				t.Cols[j].Num = seen && num
			}
			t.Paged, t.Page, t.Size, t.Total, t.HasMore = true, max(b.Page, 1), b.PageSize, -1, b.HasMore
			t.First = (t.Page-1)*t.Size + 1
			t.Last = t.First + len(t.Rows) - 1
			t.Prev, t.Next = link(i, t.Page-1, b.Sort, b.Desc), link(i, t.Page+1, b.Sort, b.Desc)
			v.Table = t
		case "markdown":
			v.Markdown = renderMarkdown(b.Text)
		case "alert":
			v.Text, v.Tone = b.Text, alertKind(b.Level)
		default:
			v.Type, v.Text = "invalid", "This block type ("+b.Type+") is not known to this panel."
		}
		out = append(out, v)
	}
	return out
}

// decodePage reads the answer of the pages route; numbers stay exact.
func decodePage(body []byte) (*plPageJSON, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out plPageJSON
	return &out, dec.Decode(&out)
}

// loadPage asks the API for a page with the paging and sort of the query.
func (c *Ctx) loadPage(id, pageID string) (*plPageJSON, *Banner) {
	tables := map[string]any{}
	q := c.R.URL.Query()
	for k := range q {
		if len(k) < 2 || (k[0] != 'p' && k[0] != 's' && k[0] != 'd') {
			continue
		}
		i, err := strconv.Atoi(k[1:])
		if err != nil || i < 0 || i > 100 {
			continue
		}
		pk, sk, dk := tableParams(i)
		n, _ := strconv.Atoi(q.Get(pk))
		tables[strconv.Itoa(i)] = map[string]any{"page": max(n, 1), "sort": q.Get(sk), "desc": q.Get(dk) == "1"}
	}
	res := c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/pages/"+pathEsc(pageID)), map[string]any{"tables": tables})
	if !res.OK() {
		return nil, apiError("Could not load this page.", res)
	}
	pg, err := decodePage(res.Body)
	if err != nil {
		return nil, &Banner{Kind: "error", Title: "Could not read the page.", Detail: err.Error()}
	}
	return pg, nil
}

// pageView loads and prepares a page. embed: links reload only the blocks.
func (c *Ctx) pageView(id, pageID string) *plPageView {
	base := plBase(c.Proj.Ref, id)
	pv := &plPageView{Ref: c.Proj.Ref, ID: id, Base: base, PageID: pageID, Target: "pl-blocks-" + pageID,
		URL: base + "/pages/" + pathEsc(pageID)}
	pg, bn := c.loadPage(id, pageID)
	if bn != nil {
		pv.Err = bn
		return pv
	}
	pv.Title = pg.Title
	q := c.R.URL.Query()
	link := func(i, page int, sort string, desc bool) string {
		v := url.Values(cloneValues(q))
		v.Del("embed")
		pk, sk, dk := tableParams(i)
		v.Set(pk, strconv.Itoa(max(page, 1)))
		v.Del(sk)
		v.Del(dk)
		if sort != "" {
			v.Set(sk, sort)
			if desc {
				v.Set(dk, "1")
			}
		}
		return pv.URL + "?" + v.Encode()
	}
	pv.Blocks = blockViews(pg.Blocks, link, pv.Target)
	return pv
}

func cloneValues(v map[string][]string) map[string][]string {
	out := make(map[string][]string, len(v))
	for k, x := range v {
		out[k] = append([]string(nil), x...)
	}
	return out
}

// pluginPage: GET /plugins/{id}/pages/{page}. With embed=1 (overview, paging)
// it answers only the blocks.
func (p *Panel) pluginPage(c *Ctx) {
	id, pageID := c.R.PathValue("id"), c.R.PathValue("page")
	if c.Q("embed") == "1" {
		c.Frag("plugins_page", "pl-blocks", c.pageView(id, pageID))
		return
	}
	d, res := c.loadPlugin(id)
	if res == nil {
		for _, pg := range d.Manifest.Pages() {
			if pg.ID == pageID && pg.Function != "" {
				p.pluginUIPage(c, d, pg)
				return
			}
		}
	}
	pv := c.pageView(id, pageID)
	if res != nil {
		if res.Status == http.StatusNotFound {
			c.notFound("Plugin \""+id+"\" is not installed in this project.", "projects/"+c.Proj.Ref+"/plugins")
			return
		}
		pv.Err = apiError("Could not load the plugin.", res)
	} else {
		pv.Name = d.Name
	}
	title := pv.Title
	if title == "" {
		title = pageID
	}
	v := p.plView(c, title+" - "+id+" - Plugins", title)
	v.Data = pv
	c.Render("plugins_page", v)
}

// embedURL is the URL that loads the blocks of a page into the overview.
func (x *plDetailView) EmbedURL(pageID string) string {
	return x.Base + "/pages/" + pathEsc(pageID) + "?embed=1"
}

// DeclarativePages are the pages drawn from blocks (not from a function).
func (x *plDetailView) DeclarativePages() []plPage {
	var out []plPage
	for _, pg := range x.Pages {
		if pg.Function == "" {
			out = append(out, pg)
		}
	}
	return out
}

// FunctionPages are the pages a ui function draws (not embedded: each view calls the plugin).
func (x *plDetailView) FunctionPages() []plPage {
	var out []plPage
	for _, pg := range x.Pages {
		if pg.Function != "" {
			out = append(out, pg)
		}
	}
	return out
}
