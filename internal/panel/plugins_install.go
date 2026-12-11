package panel

import (
	"crypto/rand"
	"encoding/hex"
	"html/template"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

// maxUpload is the largest package the panel takes (the API limit is 5 MB).
const maxUpload = 5<<20 + 1

// uploads keeps an uploaded package between the review and the confirm
// step, so the user does not pick the file twice. In memory, 30 minutes.
var uploads = &uploadStore{m: map[string]*upload{}}

type upload struct {
	Ref, ID string
	Body    []byte
	At      time.Time
}

type uploadStore struct {
	mu sync.Mutex
	m  map[string]*upload
}

const (
	uploadTTL = 30 * time.Minute
	uploadMax = 20
)

func (s *uploadStore) put(u *upload) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.m {
		if now.Sub(v.At) > uploadTTL {
			delete(s.m, k)
		}
	}
	for len(s.m) >= uploadMax {
		oldest := ""
		for k, v := range s.m {
			if oldest == "" || v.At.Before(s.m[oldest].At) {
				oldest = k
			}
		}
		delete(s.m, oldest)
	}
	u.At = now
	s.m[tok] = u
	return tok
}

// get returns an upload of project ref; take removes it.
func (s *uploadStore) get(tok, ref string, take bool) *upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.m[tok]
	if u == nil || u.Ref != ref || time.Since(u.At) > uploadTTL {
		return nil
	}
	if take {
		delete(s.m, tok)
	}
	return u
}

// plReview is the install (or update) review: what the package does.
type plReview struct {
	Ref       string
	Res       *plResult
	Perms     []permLabel
	NewPerms  []permLabel
	Readme    template.HTML
	Source    string // catalog or upload
	Version   string // catalog version to confirm
	Token     string // upload token to confirm
	SHA256    string
	Err       *Banner
	Update    bool   // an update review (Danger zone)
	From      string // installed version (update)
	Action    string // where the confirm form posts
	Installed bool   // the plugin is already installed (install refused)
}

func newReview(ref string, res *plResult) *plReview {
	r := &plReview{Ref: ref, Res: res, Perms: manifestLabels(res.Permissions, res.Exports, res.Uses), NewPerms: permissionLabels(res.NewPermissions)}
	if res.Readme != "" {
		r.Readme = renderMarkdown(res.Readme)
	}
	return r
}

// Settings and Secrets of the manifest under review.
func (r *plReview) Settings() []plField {
	if r.Res == nil || r.Res.Manifest == nil {
		return nil
	}
	return r.Res.Manifest.Settings
}

func (r *plReview) Secrets() []plField {
	if r.Res == nil || r.Res.Manifest == nil {
		return nil
	}
	return r.Res.Manifest.Secrets
}

// pluginsInstallReview: GET /plugins/_catalog/install?id=<id>[&version=] runs a dry run of
// the catalog install and shows everything the plugin will get.
func (p *Panel) pluginsInstallReview(c *Ctx) {
	id, version := c.Q("id"), c.Q("version")
	v := p.plView(c, "Install "+id+" - Plugins", "Install "+id)
	rv := &plReview{Ref: c.Proj.Ref, Source: "catalog", Version: version, Action: "/projects/" + pathEsc(c.Proj.Ref) + "/plugins/_install"}
	if cat, bn := c.loadCatalog(); bn == nil {
		for _, e := range cat.Plugins {
			if e.ID == id {
				rv.SHA256 = e.SHA256
				if rv.Version == "" {
					rv.Version = e.Version
				}
				rv.Installed = e.Installed != ""
			}
		}
	}
	res := c.call(http.MethodPost, c.plAPI("install-from-catalog?dry_run=true"), map[string]string{"id": id, "version": version})
	var out plResult
	if !res.OK() {
		rv.Err = apiError("This plugin cannot be installed.", res)
	} else if err := res.JSON(&out); err != nil {
		rv.Err = &Banner{Kind: "error", Title: "Could not read the answer.", Detail: err.Error()}
	} else {
		x := newReview(c.Proj.Ref, &out)
		x.Source, x.Version, x.SHA256, x.Action = rv.Source, out.Version, rv.SHA256, rv.Action
		rv = x
	}
	v.Data = rv
	c.Render("plugins_install", v)
}

func (p *Panel) pluginsUploadPage(c *Ctx) {
	v := p.plView(c, "Upload a package - Plugins", "Upload a package")
	v.Data = map[string]any{"Ref": c.Proj.Ref, "Action": "/projects/" + pathEsc(c.Proj.Ref) + "/plugins/_upload"}
	c.Render("plugins_upload", v)
}

// readUpload reads the "package" file of a multipart form.
func readUpload(c *Ctx) ([]byte, *Banner) {
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, maxUpload+1<<20)
	if err := c.R.ParseMultipartForm(maxUpload + 1<<20); err != nil {
		return nil, &Banner{Kind: "error", Title: "The upload failed.", Detail: "Pick a .tar.gz package of at most 5 MB."}
	}
	f, _, err := c.R.FormFile("package")
	if err != nil {
		return nil, &Banner{Kind: "error", Title: "No file.", Detail: "Pick the .tar.gz of a plugin package."}
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxUpload+1))
	if err != nil || len(body) > maxUpload {
		return nil, &Banner{Kind: "error", Title: "The package is too large.", Detail: "A plugin package is at most 5 MB."}
	}
	if len(body) == 0 {
		return nil, &Banner{Kind: "error", Title: "The file is empty.", Detail: "Pick the .tar.gz of a plugin package."}
	}
	return body, nil
}

// pluginsUploadReview takes an uploaded package, runs a dry-run install and
// shows the review. The package waits in memory for the confirm step.
func (p *Panel) pluginsUploadReview(c *Ctx) {
	rv := &plReview{Ref: c.Proj.Ref, Source: "upload", Action: "/projects/" + pathEsc(c.Proj.Ref) + "/plugins/_install"}
	body, bn := readUpload(c)
	if bn == nil {
		res := admin.Call(c.R.Context(), http.MethodPost, c.plAPI("?dry_run=true"), body, "application/gzip")
		var out plResult
		switch {
		case !res.OK():
			bn = apiError("This package cannot be installed.", res)
		case res.JSON(&out) != nil:
			bn = &Banner{Kind: "error", Title: "Could not read the answer."}
		default:
			x := newReview(c.Proj.Ref, &out)
			x.Source, x.Action = rv.Source, rv.Action
			x.Token = uploads.put(&upload{Ref: c.Proj.Ref, ID: out.ID, Body: body})
			rv = x
		}
	}
	rv.Err = bn
	status := http.StatusOK
	if bn != nil {
		status = http.StatusUnprocessableEntity
	}
	c.FragStatus(status, "", "", "plugins_install", "pl-review", rv)
}

// pluginsInstall installs from the catalog (id, version) or a kept upload
// (token). The page goes to the new plugin; an error stays in the form.
func (p *Panel) pluginsInstall(c *Ctx) {
	id, version, tok := c.F("id"), c.F("version"), c.F("token")
	var res *admin.Result
	if tok != "" {
		u := uploads.get(tok, c.Proj.Ref, false)
		if u == nil {
			p.installFailed(c, &Banner{Kind: "error", Title: "The upload has expired.", Detail: "Upload the package again."})
			return
		}
		id = u.ID
		res = admin.Call(c.R.Context(), http.MethodPost, c.plAPI(""), u.Body, "application/gzip")
		if res.OK() {
			uploads.get(tok, c.Proj.Ref, true)
		}
	} else {
		res = c.call(http.MethodPost, c.plAPI("install-from-catalog"), map[string]string{"id": id, "version": version})
	}
	if !res.OK() {
		p.installFailed(c, apiError("The plugin was not installed.", res))
		return
	}
	var out plResult
	_ = res.JSON(&out)
	msg := "Installed " + out.ID + " " + out.Version + "."
	if len(out.MissingSecrets) > 0 {
		msg += " Set its secrets to finish the setup."
	}
	c.Flash(msg)
	to := "/projects/" + pathEsc(c.Proj.Ref) + "/plugins/" + pathEsc(id)
	if len(out.MissingSecrets) > 0 {
		to += "/secrets"
	}
	c.Redirect(to)
}

func (p *Panel) installFailed(c *Ctx, bn *Banner) {
	c.FragStatus(http.StatusUnprocessableEntity, "#pl-confirm-err", "innerHTML", "plugins_install", "pl-confirm-err", bn)
}
