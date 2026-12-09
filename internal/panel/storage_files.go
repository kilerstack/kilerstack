package panel

import (
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type bucketView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Public           bool       `json:"public"`
	FileSizeLimit    *int64     `json:"file_size_limit"`
	AllowedMimeTypes []string   `json:"allowed_mime_types"`
	Objects          int64      `json:"objects"`
	Bytes            int64      `json:"bytes"`
	CreatedAt        *time.Time `json:"created_at"`
}

type entryView struct {
	Name    string
	Path    string
	Folder  bool
	Size    int64
	Type    string
	Kind    string // image, video, audio, text, pdf, file
	Updated *time.Time
	Href    string // folder: explorer URL; file: preview URL
	DL      string // inline download URL (thumbnails)
}

type crumb struct{ Label, Href string }

// previewView is the data of the preview sheet.
type previewView struct {
	Path, Name, Kind, Type string
	Size                   int64
	Created, Updated       *time.Time
	Text                   string
	Truncated, Binary      bool
	Raw, Download          string // inline and attachment URLs
	Public                 bool
	PublicURL              string
	Err                    string
}

type storageData struct {
	Ref      string
	Buckets  []bucketView
	Sel      string
	Bucket   *bucketView
	Prefix   string
	Search   string
	Sort     string
	View     string // list or grid
	Crumbs   []crumb
	Entries  []entryView
	Page     int
	Pager    map[string]any
	MaxBytes int64
	FileURL  string // current explorer URL, reloaded after a change
	BaseURL  string // explorer URL of the bucket without state
	Err      *Banner
	Preview  *previewView
	OpenNew  bool
	Folders  int
	Files    int
	Tabs     map[string]any
	ListURL  string
	GridURL  string
}

const storagePageSize = 100

func (p *Panel) loadBuckets(c *Ctx) ([]bucketView, int64, *Banner) {
	var out struct {
		Buckets  []bucketView `json:"buckets"`
		MaxBytes int64        `json:"max_file_bytes"`
	}
	if bn := c.get(c.api("storage/buckets"), &out); bn != nil {
		bn.Title = "Could not load the buckets."
		return nil, 0, bn
	}
	return out.Buckets, out.MaxBytes, nil
}

func (c *Ctx) storageTabs(cur string) map[string]any {
	ref := pathEsc(c.Proj.Ref)
	return map[string]any{"Cur": cur, "Items": []any{
		map[string]any{"Key": "buckets", "Label": "Buckets", "Href": "/projects/" + ref + "/storage"},
		map[string]any{"Key": "policies", "Label": "Policies", "Href": "/projects/" + ref + "/storage/policies"},
		map[string]any{"Key": "settings", "Label": "Settings", "Href": "/projects/" + ref + "/storage/settings"},
	}}
}

func bucketURL(ref, bucket string) string {
	return "/projects/" + pathEsc(ref) + "/storage/buckets/" + pathEsc(bucket)
}

func (p *Panel) storagePage(c *Ctx) {
	ref := c.Proj.Ref
	v := c.newView("Storage", "storage")
	v.Crumb, v.Section = "Storage", "storage"
	d := &storageData{Tabs: c.storageTabs("buckets"), Ref: ref, Sel: c.R.PathValue("bucket"), Prefix: strings.Trim(c.Q("path"), "/"), Page: 1,
		Search: strings.TrimSpace(c.Q("search")), Sort: c.Q("sort"), View: c.Q("view"), OpenNew: c.Q("newbucket") == "1"}
	if d.View != "grid" {
		d.View = "list"
	}
	if d.Sort != "updated_at" && d.Sort != "created_at" {
		d.Sort = "name"
	}
	buckets, maxb, bn := p.loadBuckets(c)
	if bn != nil {
		bn.Retry, bn.Target = "/projects/"+ref+"/storage", "#main"
		v.Banner, v.Data = bn, d
		c.Render("storage_files", v)
		return
	}
	d.Buckets, d.MaxBytes = buckets, maxb
	for i := range buckets {
		if buckets[i].ID == d.Sel {
			d.Bucket = &buckets[i]
		}
	}
	if d.Sel != "" && d.Bucket == nil {
		c.notFound("Bucket \""+d.Sel+"\" does not exist.", "projects/"+ref+"/storage")
		return
	}
	if d.Bucket != nil {
		d.BaseURL = bucketURL(ref, d.Sel)
		d.ListURL = d.BaseURL + qs("path", d.Prefix, "search", d.Search, "sort", strOnly(d.Sort, "name"))
		d.GridURL = d.BaseURL + qs("path", d.Prefix, "search", d.Search, "sort", strOnly(d.Sort, "name"), "view", "grid")
		d.FileURL = d.BaseURL + qs("path", d.Prefix, "search", d.Search, "sort", strOnly(d.Sort, "name"), "view", strOnly(d.View, "list"), "page", pageArg(c))
		if open := c.Q("edit"); open != "" {
			d.Preview = p.loadPreview(c, d, open)
		}
		if !c.SheetOnly() {
			p.loadFiles(c, d)
		}
	}
	v.Data = d
	c.Render("storage_files", v)
}

// strOnly returns "" when s equals the default, so the URL stays short.
func strOnly(s, def string) string {
	if s == def {
		return ""
	}
	return s
}

func pageArg(c *Ctx) int {
	n, _ := strconv.Atoi(c.Q("page"))
	if n < 1 {
		return 0
	}
	return n
}

func fileKind(mime, name string) string {
	m := strings.ToLower(mime)
	switch {
	case strings.HasPrefix(m, "image/"):
		return "image"
	case strings.HasPrefix(m, "video/"):
		return "video"
	case strings.HasPrefix(m, "audio/"):
		return "audio"
	case m == "application/pdf":
		return "pdf"
	case strings.HasPrefix(m, "text/"), strings.Contains(m, "json"), strings.Contains(m, "xml"), strings.Contains(m, "javascript"), strings.Contains(m, "yaml"):
		return "text"
	}
	ext := strings.ToLower(name[strings.LastIndex(name, ".")+1:])
	switch ext {
	case "md", "txt", "json", "csv", "log", "ts", "tsx", "js", "mjs", "yml", "yaml", "toml", "sql", "html", "css", "xml", "env", "sh", "py", "go":
		return "text"
	case "png", "jpg", "jpeg", "gif", "webp", "svg", "avif", "bmp", "ico":
		return "image"
	}
	return "file"
}

func (p *Panel) loadFiles(c *Ctx, d *storageData) {
	ref := c.Proj.Ref
	d.Page, _ = strconv.Atoi(c.Q("page"))
	if d.Page < 1 {
		d.Page = 1
	}
	base := d.BaseURL
	d.Crumbs = []crumb{{Label: d.Sel, Href: base}}
	acc := ""
	if d.Prefix != "" {
		for _, part := range strings.Split(d.Prefix, "/") {
			acc += part + "/"
			d.Crumbs = append(d.Crumbs, crumb{Label: part, Href: base + qs("path", strings.TrimSuffix(acc, "/"), "view", strOnly(d.View, "list"))})
		}
	}
	target := c.api("storage/buckets/"+pathEsc(d.Sel)+"/objects") + "?prefix=" + url.QueryEscape(d.Prefix) +
		"&limit=" + strconv.Itoa(storagePageSize+1) + "&offset=" + strconv.Itoa((d.Page-1)*storagePageSize) +
		"&sort=" + d.Sort + "&order=" + map[bool]string{true: "asc", false: "desc"}[d.Sort == "name"]
	if d.Search != "" {
		target += "&search=" + url.QueryEscape(d.Search)
	}
	var raw []struct {
		Name      string          `json:"name"`
		ID        *string         `json:"id"`
		UpdatedAt *time.Time      `json:"updated_at"`
		Metadata  json.RawMessage `json:"metadata"`
	}
	if bn := c.get(target, &raw); bn != nil {
		bn.Title = "Could not list the files."
		bn.Retry, bn.Target = d.FileURL, "#file-list"
		d.Err = bn
		return
	}
	more := len(raw) > storagePageSize
	if more {
		raw = raw[:storagePageSize]
	}
	for _, r := range raw {
		e := entryView{Name: r.Name, Folder: r.ID == nil, Updated: r.UpdatedAt, Kind: "file"}
		e.Path = r.Name
		if d.Prefix != "" {
			e.Path = d.Prefix + "/" + r.Name
		}
		if e.Folder {
			e.Href = base + qs("path", e.Path, "view", strOnly(d.View, "list"))
			d.Folders++
		} else {
			var m struct {
				Size     int64  `json:"size"`
				Mimetype string `json:"mimetype"`
			}
			_ = json.Unmarshal(r.Metadata, &m)
			e.Size, e.Type = m.Size, m.Mimetype
			e.Kind = fileKind(m.Mimetype, r.Name)
			e.Href = d.FileURL + sep(d.FileURL) + "edit=" + url.QueryEscape(e.Path)
			e.DL = base + "/_dl" + qs("path", e.Path, "inline", "1")
			d.Files++
		}
		d.Entries = append(d.Entries, e)
	}
	sort.SliceStable(d.Entries, func(i, j int) bool { return d.Entries[i].Folder && !d.Entries[j].Folder })
	pageURL := func(pg int) string {
		return base + qs("path", d.Prefix, "search", d.Search, "sort", strOnly(d.Sort, "name"), "view", strOnly(d.View, "list"), "page", pg)
	}
	d.Pager = map[string]any{"Page": d.Page, "Size": storagePageSize, "Count": len(raw), "HasMore": more, "Total": 0,
		"Prev": pageURL(d.Page - 1), "Next": pageURL(d.Page + 1), "Target": "#file-list", "Swap": "outerHTML", "Push": true}
	if !more {
		d.Pager["Total"] = (d.Page-1)*storagePageSize + len(raw)
	}
	_ = ref
}

func sep(u string) string {
	if strings.Contains(u, "?") {
		return "&"
	}
	return "?"
}

// loadPreview reads the data of the preview sheet: metadata and, for text, the first 64 KB.
func (p *Panel) loadPreview(c *Ctx, d *storageData, path string) *previewView {
	pv := &previewView{Path: path, Name: pathBase(path)}
	max := 1
	kind := fileKind("", pv.Name)
	if kind == "text" {
		max = 64 << 10
	}
	var head struct {
		Size      int64      `json:"size"`
		Mimetype  string     `json:"mimetype"`
		Text      string     `json:"text"`
		Truncated bool       `json:"truncated"`
		Binary    bool       `json:"binary"`
		CreatedAt *time.Time `json:"created_at"`
		UpdatedAt *time.Time `json:"updated_at"`
	}
	if bn := c.get(c.api("storage/buckets/"+pathEsc(d.Sel)+"/object-head")+"?max="+strconv.Itoa(max)+"&path="+url.QueryEscape(path), &head); bn != nil {
		pv.Err = bn.Detail
		return pv
	}
	pv.Size, pv.Type, pv.Created, pv.Updated = head.Size, head.Mimetype, head.CreatedAt, head.UpdatedAt
	pv.Kind = fileKind(head.Mimetype, pv.Name)
	if pv.Kind == "text" && !head.Binary {
		pv.Text, pv.Truncated = head.Text, head.Truncated
	} else if pv.Kind == "text" {
		pv.Kind = "file"
	}
	base := d.BaseURL
	pv.Raw = base + "/_dl" + qs("path", path, "inline", "1")
	pv.Download = base + "/_dl" + qs("path", path)
	if d.Bucket != nil && d.Bucket.Public {
		pv.Public = true
		pv.PublicURL = p.a.Manager.ProjectURL(c.Proj.Ref) + "/storage/v1/object/public/" + pathEsc(d.Sel) + "/" + escPathKeepSlash(path)
	}
	return pv
}

func escPathKeepSlash(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// firstNonEmpty returns the first argument that is not empty.
func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
