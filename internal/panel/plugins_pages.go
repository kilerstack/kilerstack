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
	"html/template"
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

type plStatView struct{ Label, Value, Error string }

type plColView struct {
	Name, Href string
	Sorted     bool
	Desc       bool
	Num        bool // every value of the column is a number
}

type plCellView struct {
	Text      string
	Null, Num bool
}

// plBlockView is one block ready for the template.
type plBlockView struct {
	Type      string
	Stats     []plStatView
	Cols      []plColView
	Rows      [][]plCellView
	Pager     map[string]any
	Markdown  template.HTML
	Text      string
	Kind      string // banner kind of an alert
	Error     string
	Truncated bool
}

// plPageView is a page of blocks.
type plPageView struct {
	Ref, ID, Base string
	PageID, Title string
	Name          string // plugin name
	Blocks        []plBlockView
	Err           *Banner
	Target        string // id of the element the blocks replace (paging)
	URL           string // the page URL (with ?embed=1 for paging)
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

// blockViews turns the API blocks into template data. link builds the URL
// of the same page with other paging or sort for table block i.
func blockViews(blocks []plBlockJSON, link func(i, page int, sort string, desc bool) string) []plBlockView {
	out := make([]plBlockView, 0, len(blocks))
	for i, b := range blocks {
		v := plBlockView{Type: b.Type, Error: b.Error, Truncated: b.Truncated}
		switch b.Type {
		case "stats":
			for _, it := range b.Items {
				s := plStatView{Label: it.Label, Error: it.Error}
				if s.Value, _ = fmtValue(it.Value); it.Value == nil && it.Error == "" {
					s.Value = "-"
				}
				v.Stats = append(v.Stats, s)
			}
		case "table":
			for _, c := range b.Columns {
				desc := b.Sort == c && !b.Desc
				v.Cols = append(v.Cols, plColView{Name: c, Sorted: b.Sort == c, Desc: b.Sort == c && b.Desc, Href: link(i, 1, c, desc)})
			}
			for _, r := range b.Rows {
				row := make([]plCellView, len(r))
				for j, x := range r {
					t, num := fmtValue(x)
					if _, isNum := x.(json.Number); isNum {
						t = x.(json.Number).String() // ids and amounts as stored, no separators
					}
					row[j] = plCellView{Text: t, Null: x == nil, Num: num}
				}
				v.Rows = append(v.Rows, row)
			}
			for j := range v.Cols {
				num, seen := true, false
				for _, r := range v.Rows {
					if j < len(r) && !r[j].Null {
						seen, num = true, num && r[j].Num
					}
				}
				v.Cols[j].Num = seen && num
			}
			page := max(b.Page, 1)
			v.Pager = map[string]any{"Page": page, "Size": b.PageSize, "Count": len(b.Rows), "HasMore": b.HasMore, "Total": 0,
				"Prev": link(i, page-1, b.Sort, b.Desc), "Next": link(i, page+1, b.Sort, b.Desc), "Swap": "outerHTML"}
		case "markdown":
			v.Markdown = renderMarkdown(b.Text)
		case "alert":
			v.Text, v.Kind = b.Text, alertKind(b.Level)
		default:
			v.Error = "This block type (" + b.Type + ") is not known to this panel."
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
	pv.Blocks = blockViews(pg.Blocks, link)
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
	pv := c.pageView(id, pageID)
	if c.Q("embed") == "1" {
		c.Frag("plugins_page", "pl-blocks", pv)
		return
	}
	d, res := c.loadPlugin(id)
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
