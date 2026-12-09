package panel

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"
)

// staticETags hashes every embedded static file once.
func staticETags(f fs.FS) map[string]string {
	out := map[string]string{}
	_ = fs.WalkDir(f, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, err := fs.ReadFile(f, p); err == nil {
			sum := sha256.Sum256(b)
			out[p] = `"` + hex.EncodeToString(sum[:8]) + `"`
		}
		return nil
	})
	return out
}

// routes registers the core routes only: static files, login, logout and the
// landing redirect. Every screen registers itself from its module file with
// RegisterRoutes (see modules.go and docs/dev.md "Panel module pattern").
func (p *Panel) routes() {
	m := p.mux
	static, _ := fs.Sub(assets, "static")
	fsrv := http.StripPrefix("/static/", http.FileServerFS(static))
	etags := staticETags(static)
	m.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		// A file name is the same for the life of one build, and the page asks for it with ?v=<build>:
		// the browser may keep it for a year. Without ?v= it must ask again, and ETag answers with 304.
		h := w.Header()
		if r.URL.Query().Get("v") != "" {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache")
		}
		if et := etags[strings.TrimPrefix(r.URL.Path, "/static/")]; et != "" {
			h.Set("ETag", et)
			if r.Header.Get("If-None-Match") == et {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		fsrv.ServeHTTP(w, r)
	})
	m.HandleFunc("GET /login", p.loginGet)
	m.HandleFunc("POST /login", p.loginPost)
	p.Page("POST /logout", p.logout)
	p.Page("GET /{$}", p.index)
	// Every path no screen claims lands here: a styled 404 page inside the shell.
	// It sits behind the login like the rest, so an anonymous visitor learns nothing.
	p.Page("/", p.unknownPath)
}

// unknownPath answers a path that no screen serves. Under /projects/<ref>/ the
// page keeps the project shell and links back to the project overview.
func (p *Panel) unknownPath(c *Ctx) {
	if c.R.URL.Path == "/favicon.ico" {
		http.NotFound(c.W, c.R)
		return
	}
	if rest, ok := strings.CutPrefix(c.R.URL.Path, "/projects/"); ok {
		ref, _, _ := strings.Cut(rest, "/")
		if pr, err := p.a.Manager.Get(c.R.Context(), ref); err == nil && ref != "" {
			c.Proj = pr
			c.notFound("There is no page at "+c.R.URL.Path+".", "projects/"+pathEsc(pr.Ref))
			return
		}
	}
	c.notFound("There is no page at "+c.R.URL.Path+".", "projects")
}

// index sends / to the project that was open last, else to the project list.
func (p *Panel) index(c *Ctx) {
	if ck, err := c.R.Cookie("gb_project"); err == nil && ck.Value != "" {
		if _, err := p.a.Manager.Get(c.R.Context(), ck.Value); err == nil {
			http.Redirect(c.W, c.R, "/projects/"+pathEsc(ck.Value), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(c.W, c.R, "/projects", http.StatusSeeOther)
}
