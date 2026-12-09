package panel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/project"
)

type dbData struct {
	Tab        string
	Ref        string
	Migrations []struct {
		Version    string `json:"version"`
		Name       string `json:"name"`
		Statements int    `json:"statements"`
	}
	PushCmd string
	Import  *importView
}

func (p *Panel) dbView(c *Ctx, tab string) (*View, *dbData) {
	v := c.newView("Migrations & backups", "database")
	v.Crumb, v.Section = "Migrations & backups", "database/migrations"
	return v, &dbData{Tab: tab, Ref: c.Proj.Ref, PushCmd: "kilerstack db push " + c.Proj.Ref + " ./supabase/migrations"}
}

func (p *Panel) dbIndex(c *Ctx) {
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/database/schemas")
}

func (p *Panel) migrationsPage(c *Ctx) {
	v, d := p.dbView(c, "migrations")
	var out struct {
		Migrations []struct {
			Version    string `json:"version"`
			Name       string `json:"name"`
			Statements int    `json:"statements"`
		} `json:"migrations"`
	}
	if bn := c.get(c.api("db/migrations"), &out); bn != nil {
		bn.Title = "Could not load the migrations."
		v.Banner = bn
	}
	d.Migrations = out.Migrations
	v.Data = d
	c.Render("database", v)
}

// ---- import ----

type importDraft struct {
	ref, url string
	at       time.Time
}

var (
	importMu     sync.Mutex
	importDrafts = map[string]*importDraft{}
)

func putDraft(ref, u string) string {
	importMu.Lock()
	defer importMu.Unlock()
	for k, d := range importDrafts {
		if time.Since(d.at) > 30*time.Minute {
			delete(importDrafts, k)
		}
	}
	tok := randHex(12)
	importDrafts[tok] = &importDraft{ref: ref, url: u, at: time.Now()}
	return tok
}

func getDraft(tok, ref string, remove bool) *importDraft {
	importMu.Lock()
	defer importMu.Unlock()
	d := importDrafts[tok]
	if d == nil || d.ref != ref || time.Since(d.at) > 30*time.Minute {
		return nil
	}
	if remove {
		delete(importDrafts, tok)
	}
	return d
}

type importView struct {
	Step    int // 1 source, 2 dry run, 3 import, 4 verify
	Ref     string
	Err     string
	Errors  map[string]string
	Source  string
	Anon    string
	KeyNote string
	KeyOK   bool
	Draft   string
	Report  *migrate.ImportReport
	Lines   []string // column mapping lines
	Skipped []string
	Seconds int
	Failed  string
	Job     *JobView
	Counts  []importCount
}

type importCount struct {
	Table          string
	Source, Copied int64
	Diff           bool
}

func (p *Panel) importPage(c *Ctx) {
	v, d := p.dbView(c, "import")
	iv := &importView{Step: 1, Ref: c.Proj.Ref, Errors: map[string]string{}}
	if j := p.jobs.get("import", c.Proj.Ref); j != nil {
		jv := j.Snapshot()
		iv = p.importFromJob(c, jv)
	}
	d.Import = iv
	v.Data = d
	c.Render("database", v)
}

func (p *Panel) importFromJob(c *Ctx, jv JobView) *importView {
	iv := &importView{Step: 3, Ref: c.Proj.Ref, Job: &jv, Errors: map[string]string{}}
	if jv.Done {
		iv.Step = 4
		iv.Seconds = 0
		if rep := jv.Out["report"]; rep != "" {
			var r migrate.ImportReport
			if json.Unmarshal([]byte(rep), &r) == nil {
				iv.Report = &r
				fillReportView(iv)
			}
		}
		iv.Failed = jv.Err
	}
	return iv
}

func fillReportView(iv *importView) {
	r := iv.Report
	for _, t := range r.Auth {
		iv.Counts = append(iv.Counts, importCount{Table: "auth." + t.Table, Source: t.SourceRows, Copied: t.Copied, Diff: !r.DryRun && t.SourceRows != t.Copied})
	}
	for _, t := range r.Storage {
		iv.Counts = append(iv.Counts, importCount{Table: "storage." + t.Table, Source: t.SourceRows, Copied: t.Copied, Diff: !r.DryRun && t.SourceRows != t.Copied})
	}
	line := func(schema string, t migrate.TableReport) {
		n := schema + "." + t.Table
		if len(t.SourceOnly) > 0 {
			iv.Lines = append(iv.Lines, n+": "+strconv.Itoa(len(t.SourceOnly))+" columns not in target (ignored): "+strings.Join(t.SourceOnly, ", "))
		}
		if len(t.SourceOnlyNN) > 0 {
			iv.Lines = append(iv.Lines, n+": columns with data that will be lost: "+strings.Join(t.SourceOnlyNN, ", "))
		}
		if len(t.TargetOnly) > 0 {
			iv.Lines = append(iv.Lines, n+": "+strconv.Itoa(len(t.TargetOnly))+" columns only in target: "+strings.Join(t.TargetOnly, ", "))
		}
		for _, x := range t.TypeDiff {
			iv.Lines = append(iv.Lines, n+": type difference "+x)
		}
		for _, x := range t.Problems {
			iv.Lines = append(iv.Lines, n+": "+x)
		}
	}
	for _, t := range r.Auth {
		line("auth", t)
	}
	for _, t := range r.Storage {
		line("storage", t)
	}
	for _, e := range r.Extensions {
		if e.Action == "shim" {
			iv.Skipped = append(iv.Skipped, "create extension "+e.Name+"  (provided by kilerstack)")
		}
	}
}

func (p *Panel) importDry(c *Ctx) {
	ref := c.Proj.Ref
	src, anon := c.Raw("source"), strings.TrimSpace(c.Raw("anon"))
	iv := &importView{Step: 1, Ref: ref, Source: "", Anon: anon, Errors: map[string]string{}}
	src = strings.TrimSpace(src)
	if !strings.HasPrefix(src, "postgres://") && !strings.HasPrefix(src, "postgresql://") {
		iv.Errors["source"] = "Enter a postgresql:// URL."
	}
	if len(iv.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#import-step", "outerHTML", "database", "import-step", iv)
		return
	}
	if anon != "" {
		if role, err := project.VerifyKey(c.Proj.JWTSecret, anon); err == nil && role == "anon" {
			iv.KeyOK, iv.KeyNote = true, "Keys match: users keep their sessions."
		} else {
			iv.KeyNote = "Keys differ: sessions will be invalidated. Create the project with the cloud JWT secret."
		}
	}
	res := c.call(http.MethodPost, c.api("db/import"), map[string]any{"source_url": src, "dry_run": true})
	var out struct {
		Report  *migrate.ImportReport `json:"report"`
		Seconds int                   `json:"seconds"`
		Message string                `json:"message"`
	}
	_ = res.JSON(&out)
	if out.Report == nil || (out.Message != "" && out.Report.SourceVersion == "") {
		// The source could not be read: stay on step 1 and show the server text.
		iv.Errors["source"] = firstNonEmpty(out.Message, res.Message())
		c.FragStatus(http.StatusUnprocessableEntity, "#import-step", "outerHTML", "database", "import-step", iv)
		return
	}
	iv.Step, iv.Report, iv.Seconds = 2, out.Report, out.Seconds
	iv.Err = out.Message
	iv.Draft = putDraft(ref, src)
	fillReportView(iv)
	c.Frag("database", "import-step", iv)
}

func (p *Panel) importStart(c *Ctx) {
	ref := c.Proj.Ref
	if c.Raw("clean") != "" {
		if got := strings.TrimSpace(c.F("clean_confirm")); got != c.Proj.Name && got != c.Proj.Ref {
			c.W.Header().Set("HX-Retarget", "#im-clean-err")
			c.W.Header().Set("HX-Reswap", "innerHTML")
			c.Text(http.StatusUnprocessableEntity, "Type the project name to replace existing data.")
			return
		}
	}
	d := getDraft(c.F("draft"), ref, true)
	if d == nil {
		c.Frag("database", "import-step", &importView{Step: 1, Ref: ref, Errors: map[string]string{"source": "The dry run expired. Run it again."}})
		return
	}
	clean := c.Raw("clean") != ""
	j := p.jobs.start("import", ref, "Import", "Copy data from the source database")
	if j == nil {
		c.Frag("database", "import-step", &importView{Step: 1, Ref: ref, Errors: map[string]string{"source": "An import is already running."}})
		return
	}
	go func() {
		res := admin.CallJSON(context.Background(), http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/db/import", map[string]any{"source_url": d.url, "dry_run": false, "clean": clean})
		var out struct {
			Report  json.RawMessage `json:"report"`
			Message string          `json:"message"`
		}
		_ = res.JSON(&out)
		if len(out.Report) > 0 {
			j.SetOut("report", string(out.Report))
		}
		msg := out.Message
		if !res.OK() && msg == "" {
			msg = res.Message()
		}
		if !res.OK() {
			// A failed import names the step in the report.
			j.Finish("Import failed: " + msg)
			return
		}
		j.Finish("")
	}()
	jv := j.Snapshot()
	c.Frag("database", "import-step", p.importFromJob(c, jv))
}

func (p *Panel) importStatus(c *Ctx) {
	j := p.jobs.get("import", c.Proj.Ref)
	if j == nil {
		c.Frag("database", "import-step", &importView{Step: 1, Ref: c.Proj.Ref, Errors: map[string]string{}})
		return
	}
	c.Frag("database", "import-step", p.importFromJob(c, j.Snapshot()))
}

func (p *Panel) importReset(c *Ctx) {
	p.jobs.drop("import", c.Proj.Ref)
	c.Frag("database", "import-step", &importView{Step: 1, Ref: c.Proj.Ref, Errors: map[string]string{}})
}

var _ = url.QueryEscape
