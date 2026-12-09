package panel

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
)

// ---- delete ----

func (p *Panel) fileDeleteDialog(c *Ctx) {
	c.Frag("storage_files", "st-file-delete-dialog", map[string]any{"Ref": c.Proj.Ref, "Bucket": c.R.PathValue("bucket"), "Path": c.Q("path"), "Folder": c.Q("folder") == "1", "Err": ""})
}

func (p *Panel) fileDelete(c *Ctx) {
	b, path, folder := c.R.PathValue("bucket"), c.F("path"), c.F("folder") == "1"
	body := map[string]any{"paths": []string{path}}
	if folder {
		body = map[string]any{"folders": []string{path}}
	}
	res := c.call(http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/remove"), body)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#file-delete-form", "outerHTML", "storage_files", "st-file-delete-form",
			map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Path": path, "Folder": folder, "Err": res.Message()})
		return
	}
	c.Trigger("closeModal", "")
	c.Toast("Deleted "+path+".", false)
	c.Trigger("refreshFiles", "")
	c.Trigger("closeSheet", "")
	c.W.WriteHeader(http.StatusNoContent)
}

func (p *Panel) bulkDeleteDialog(c *Ctx) {
	files, dirs := c.R.URL.Query()["file"], c.R.URL.Query()["dir"]
	c.Frag("storage_files", "st-bulk-delete-dialog", map[string]any{"Ref": c.Proj.Ref, "Bucket": c.R.PathValue("bucket"), "Files": files, "Dirs": dirs, "Err": ""})
}

func (p *Panel) bulkDelete(c *Ctx) {
	b := c.R.PathValue("bucket")
	_ = c.R.ParseForm()
	files, dirs := c.R.PostForm["file"], c.R.PostForm["dir"]
	if len(files)+len(dirs) == 0 {
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	res := c.call(http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/remove"), map[string]any{"paths": files, "folders": dirs})
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#bulk-delete-form", "outerHTML", "storage_files", "st-bulk-delete-form",
			map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Files": files, "Dirs": dirs, "Err": res.Message()})
		return
	}
	c.Trigger("closeModal", "")
	c.Toast("Deleted "+strconv.Itoa(len(files)+len(dirs))+" items.", false)
	c.Trigger("refreshFiles", "")
	c.W.WriteHeader(http.StatusNoContent)
}

// passthrough runs an admin storage route with the body and headers of this request.
func (p *Panel) passthrough(c *Ctx, method, target string) {
	r2 := c.R.Clone(c.R.Context())
	u, _ := url.Parse(target)
	r2.URL, r2.Method, r2.RequestURI = u, method, ""
	admin.ServeLocal(c.W, r2)
}

func (p *Panel) fileDownload(c *Ctx) {
	b := c.R.PathValue("bucket")
	target := c.api("storage/buckets/"+pathEsc(b)+"/object") + "?path=" + url.QueryEscape(c.Q("path"))
	if c.Q("inline") != "1" {
		target += "&download=" + url.QueryEscape(pathBase(c.Q("path")))
	} else {
		// A file of a user is served from the panel origin. Only the types the file explorer previews
		// (image, video, audio, PDF) may show inline; everything else is a download, in a sandbox.
		c.W = &inlineGuard{ResponseWriter: c.W, name: pathBase(c.Q("path"))}
	}
	p.passthrough(c, http.MethodGet, target)
}

// inlineGuard turns an inline answer of an unsafe type into an attachment with a sandbox CSP.
type inlineGuard struct {
	http.ResponseWriter
	name string
	done bool
}

func inlineSafe(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	switch ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon", "application/pdf":
		return true
	}
	return strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/")
}

func (g *inlineGuard) WriteHeader(status int) {
	if !g.done {
		g.done = true
		h := g.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if status < 300 && !inlineSafe(h.Get("Content-Type")) {
			h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
			h.Set("Content-Disposition", `attachment; filename="`+strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(g.name)+`"`)
		}
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *inlineGuard) Write(b []byte) (int, error) {
	if !g.done {
		g.WriteHeader(http.StatusOK)
	}
	return g.ResponseWriter.Write(b)
}

func (g *inlineGuard) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (p *Panel) fileUpload(c *Ctx) {
	b := c.R.PathValue("bucket")
	p.passthrough(c, http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/objects")+"?path="+url.QueryEscape(c.Q("path"))+"&upsert="+url.QueryEscape(c.Q("upsert")))
}

// ---- folders ----

func (p *Panel) folderDialog(c *Ctx) {
	c.Frag("storage_files", "st-folder-dialog", map[string]any{"Ref": c.Proj.Ref, "Bucket": c.R.PathValue("bucket"), "Prefix": c.Q("path")})
}

func (p *Panel) folderOpen(c *Ctx) {
	name := strings.Trim(c.F("name"), "/ ")
	prefix := strings.Trim(c.F("prefix"), "/")
	if name == "" {
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	if prefix != "" {
		name = prefix + "/" + name
	}
	c.Redirect(bucketURL(c.Proj.Ref, c.R.PathValue("bucket")) + qs("path", name))
}

// ---- rename and move ----

type moveForm struct {
	Ref, Bucket, From, To, ToBucket string
	Folder                          bool
	Buckets                         []bucketView
	Err                             string
}

func (p *Panel) moveDialog(c *Ctx) {
	buckets, _, _ := p.loadBuckets(c)
	b := c.R.PathValue("bucket")
	c.Frag("storage_files", "st-move-dialog", &moveForm{Ref: c.Proj.Ref, Bucket: b, From: c.Q("path"), To: c.Q("path"), ToBucket: b, Folder: c.Q("folder") == "1", Buckets: buckets})
}

func (p *Panel) moveSave(c *Ctx) {
	b := c.R.PathValue("bucket")
	f := &moveForm{Ref: c.Proj.Ref, Bucket: b, From: c.F("from"), To: strings.Trim(c.F("to"), "/ "), ToBucket: c.F("to_bucket"), Folder: c.F("folder") == "1"}
	if f.ToBucket == "" {
		f.ToBucket = b
	}
	f.Buckets, _, _ = p.loadBuckets(c)
	if f.To == "" {
		f.Err = "Enter the new path."
	} else if f.To == f.From && f.ToBucket == b {
		f.Err = "The new path is the same as the old one."
	}
	if f.Err == "" {
		res := c.call(http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/move"), map[string]any{"from": f.From, "to": f.To, "to_bucket": f.ToBucket, "folder": f.Folder})
		if !res.OK() {
			f.Err = res.Message()
		}
	}
	if f.Err != "" {
		c.FragStatus(http.StatusUnprocessableEntity, "#move-form", "outerHTML", "storage_files", "st-move-form", f)
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("closeSheet", "")
	c.Toast("Moved to "+f.To+".", false)
	c.Trigger("refreshFiles", "")
	c.W.WriteHeader(http.StatusNoContent)
}

// ---- signed and public URLs ----

var signChoices = []struct {
	Label string
	Secs  int
}{{"1 hour", 3600}, {"1 day", 86400}, {"7 days", 604800}, {"30 days", 2592000}, {"1 year", 31536000}}

// signDialog makes a signed URL of a private object.
func (p *Panel) signDialog(c *Ctx) {
	b, path := c.R.PathValue("bucket"), c.Q("path")
	exp, _ := strconv.Atoi(c.Q("expires"))
	if exp <= 0 {
		exp = 3600
	}
	data := map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Path": path, "Expires": strconv.Itoa(exp), "Choices": signChoices}
	var out struct {
		URL string `json:"url"`
	}
	res := c.call(http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/sign"), map[string]any{"path": path, "expires_in": exp})
	if !res.OK() {
		data["Err"] = res.Message()
	} else if err := res.JSON(&out); err != nil {
		data["Err"] = err.Error()
	} else {
		data["URL"] = out.URL
	}
	if c.R.Header.Get("HX-Target") == "sign-result" {
		c.Frag("storage_files", "st-sign-result", data)
		return
	}
	c.Frag("storage_files", "st-sign-dialog", data)
}

// fileURL answers the copy button of a public file with its permanent URL.
func (p *Panel) fileURL(c *Ctx) {
	c.Text(http.StatusOK, p.a.Manager.ProjectURL(c.Proj.Ref)+"/storage/v1/object/public/"+pathEsc(c.R.PathValue("bucket"))+"/"+escPathKeepSlash(c.Q("path")))
}
