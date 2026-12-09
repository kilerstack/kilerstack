package panel

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

// ---- projects list ----

type projRow struct {
	Name, Ref, Status, Error string
	Created                  time.Time
	HasRow                   bool
	DBBytes                  int64
	Conns                    int
	RAM                      int64
}

type projectsData struct {
	Rows       []projRow
	Opts       listOpts
	All        int // projects before the search and status filter
	DockerDown string
	TotalRAM   int64
	ConnUsed   int
	ConnMax    int
	ConnWarn   bool
	OpenNew    bool
}

// ramCache keeps the last memory numbers, so a list refresh does not blank
// the RAM column while docker stats runs (it takes about a second).
type ramCache struct {
	mu    sync.Mutex
	proj  map[string]int64
	total int64
}

var ram = &ramCache{proj: map[string]int64{}}

func (r *ramCache) get(ref string) int64 { r.mu.Lock(); defer r.mu.Unlock(); return r.proj[ref] }
func (r *ramCache) all() (map[string]int64, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := map[string]int64{}
	for k, v := range r.proj {
		m[k] = v
	}
	return m, r.total
}
func (r *ramCache) set(m map[string]int64, total int64) {
	r.mu.Lock()
	r.proj, r.total = m, total
	r.mu.Unlock()
}

type statsReply struct {
	Docker struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"docker"`
	Projects map[string]struct {
		DBBytes     int64             `json:"db_bytes"`
		Connections int               `json:"connections"`
		Containers  map[string]string `json:"containers"`
	} `json:"projects"`
	Connections struct {
		Used int `json:"used"`
		Max  int `json:"max"`
	} `json:"connections"`
}

type apiProject struct {
	Ref       string     `json:"ref"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	Error     string     `json:"error"`
	CreatedAt *time.Time `json:"created_at"`
}

func (c *Ctx) loadProjects() (*projectsData, *Banner) {
	var list struct {
		Projects []apiProject `json:"projects"`
	}
	if b := c.get("/api/admin/projects", &list); b != nil {
		b.Title = "Could not load projects."
		b.Retry, b.Target = "/projects", "#project-list"
		return nil, b
	}
	var st statsReply
	d := &projectsData{Opts: c.listOpts()}
	if res := c.call(http.MethodGet, "/api/admin/stats", nil); res.OK() {
		_ = res.JSON(&st)
	}
	if !st.Docker.OK {
		d.DockerDown = "Docker is not reachable. Project status is unknown."
		if st.Docker.Error != "" {
			d.DockerDown += " " + cut(st.Docker.Error, 200)
		}
	}
	rams, total := ram.all()
	d.TotalRAM, d.ConnUsed, d.ConnMax = total, st.Connections.Used, st.Connections.Max
	d.ConnWarn = d.ConnMax > 0 && d.ConnUsed*100 >= d.ConnMax*80
	for _, ap := range list.Projects {
		row := projRow{Name: ap.Name, Ref: ap.Ref, Status: ap.Status, Error: ap.Error, RAM: rams[ap.Ref]}
		if ap.Name == "" {
			row.Name = ap.Ref
		}
		if ap.CreatedAt != nil {
			row.Created, row.HasRow = *ap.CreatedAt, true
		}
		if s, ok := st.Projects[ap.Ref]; ok {
			row.DBBytes, row.Conns = s.DBBytes, s.Connections
			row.HasRow = true
			switch {
			case !st.Docker.OK:
				row.Status = "unknown"
			case ap.Status == "running":
				for _, cs := range s.Containers {
					if cs != "running" {
						row.Status = "degraded"
					}
				}
			case ap.Status == "creating":
				row.Status = "starting"
			}
		} else if ap.Status == "creating" {
			row.Status = "starting"
		}
		if j := c.P.jobs.get("delete", ap.Ref); j != nil && !j.Snapshot().Done {
			row.Status = "deleting"
		}
		d.Rows = append(d.Rows, row)
	}
	d.All = len(d.Rows)
	d.Rows = d.Opts.apply(d.Rows)
	return d, nil
}

func (p *Panel) projectsPage(c *Ctx) {
	v := c.newView("Projects", "projects")
	v.Crumb = "Projects"
	data, bn := c.loadProjects()
	if data == nil {
		data = &projectsData{Opts: c.listOpts()}
	}
	v.Banner = bn
	data.OpenNew = c.Q("new") == "1"
	if vw := c.Q("view"); (vw == "list" || vw == "grid") && c.R.Method == http.MethodGet {
		http.SetCookie(c.W, &http.Cookie{Name: "gb_pview", Value: vw, Path: "/", MaxAge: 86400 * 365, SameSite: http.SameSiteLaxMode, Secure: admin.IsSecure(c.R)})
	}
	v.Data = data
	c.Render("projects", v)
}

// projectsStats answers the RAM poll with out-of-band spans.
func (p *Panel) projectsStats(c *Ctx) {
	res := c.call(http.MethodGet, "/api/admin/stats/ram", nil)
	var out struct {
		Projects map[string]int64 `json:"projects"`
		Total    int64            `json:"total"`
	}
	if !res.OK() || res.JSON(&out) != nil {
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	ram.set(out.Projects, out.Total)
	c.Frag("projects", "ram-oob", map[string]any{"RAM": out.Projects, "Total": out.Total})
}

// ---- new project ----

type newProjectForm struct {
	Name, Ref, JWT string
	Errors         map[string]string
	Open           bool
}

func (p *Panel) newProjectDialog(c *Ctx) {
	c.Frag("projects", "new-dialog", &newProjectForm{Name: c.Q("name"), Ref: c.Q("ref"), Errors: map[string]string{}})
}

var refInputRe = regexp.MustCompile(`^[a-z][a-z0-9]{3,29}$`)

func (p *Panel) createProject(c *Ctx) {
	f := &newProjectForm{Name: c.F("name"), Ref: strings.ToLower(c.F("ref")), JWT: c.Raw("jwt_secret"), Errors: map[string]string{}}
	if f.Ref == "" {
		f.Ref = slugRef(f.Name)
	}
	if f.Name == "" {
		f.Errors["name"] = "Enter a name."
	} else if len(f.Name) > 64 {
		f.Errors["name"] = "Use at most 64 characters."
	}
	if f.Ref == "" {
		f.Errors["ref"] = "Enter a ref (4-30 chars)."
	} else if !refInputRe.MatchString(f.Ref) {
		f.Errors["ref"] = "Use 4-30 chars: a-z and 0-9, start with a letter."
	} else if _, err := c.P.a.Manager.Get(c.R.Context(), f.Ref); err == nil {
		f.Errors["ref"] = fmt.Sprintf("Ref %q is taken.", f.Ref)
	}
	if f.JWT != "" && len(f.JWT) < 32 {
		f.Errors["jwt"] = "A JWT secret needs at least 32 characters."
	}
	if len(f.Errors) == 0 {
		body := map[string]any{"name": f.Name, "ref": f.Ref}
		if f.JWT != "" {
			body["jwt_secret"] = f.JWT
		}
		res := c.call(http.MethodPost, "/api/admin/projects", body)
		if res.Status != http.StatusAccepted && !res.OK() {
			msg := res.Message()
			switch {
			case strings.Contains(msg, "already exists"), strings.Contains(msg, "being created"):
				f.Errors["ref"] = fmt.Sprintf("Ref %q is taken.", f.Ref)
			case strings.Contains(msg, "ref:"):
				f.Errors["ref"] = msg
			case strings.Contains(msg, "jwt"):
				f.Errors["jwt"] = msg
			default:
				f.Errors["name"] = msg
			}
		}
	}
	if len(f.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#new-project-form", "outerHTML", "projects", "new-form", f)
		return
	}
	c.Trigger("closeModal", "")
	c.W.Header().Set("HX-Retarget", "#job-steps")
	c.W.Header().Set("HX-Reswap", "outerHTML")
	c.Frag("projects", "create-steps", c.P.createView(c, f.Ref, f.Name))
}

// slugRef turns a name into a ref candidate.
func slugRef(name string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			sb.WriteRune(r)
		}
	}
	s := strings.TrimLeft(sb.String(), "0123456789")
	if len(s) > 30 {
		s = s[:30]
	}
	return s
}

// createView builds the step list of a project that is being created.
func (p *Panel) createView(c *Ctx, ref, name string) map[string]any {
	steps := []Step{{Name: "Create database"}, {Name: "Start auth"}, {Name: "Start REST"}, {Name: "Verify keys"}}
	res := c.call(http.MethodGet, "/api/admin/projects/"+pathEsc(ref), nil)
	var pr struct {
		Name       string            `json:"name"`
		Status     string            `json:"status"`
		Error      string            `json:"error"`
		Containers map[string]string `json:"containers"`
		CreatedAt  *time.Time        `json:"created_at"`
	}
	view := map[string]any{"Ref": ref, "Name": name, "Done": false, "Err": "", "Steps": steps}
	if !res.OK() {
		// Missing: a restart of kilerstack removed the half-created project.
		steps[0].State = "bad"
		view["Done"], view["Err"] = true, "The project does not exist (anymore). "+res.Message()
		return view
	}
	_ = res.JSON(&pr)
	if pr.Name != "" {
		view["Name"] = pr.Name
	}
	switch {
	case pr.Status == "error":
		view["Done"], view["Err"] = true, pr.Error
		steps[0].State = "done"
		steps[1].State = "bad"
		steps[1].Note = ""
	case pr.Status == "running":
		for i := range steps {
			steps[i].State = "done"
		}
		view["Done"], view["Ready"] = true, true
	default:
		steps[0].State = "done"
		if pr.CreatedAt == nil {
			steps[0].State = "cur"
			break
		}
		switch {
		case pr.Containers["auth"] != "running":
			steps[1].State = "cur"
		case pr.Containers["rest"] != "running":
			steps[1].State = "done"
			steps[2].State = "cur"
		default:
			steps[1].State, steps[2].State, steps[3].State = "done", "done", "cur"
		}
	}
	for i := range steps {
		if steps[i].State == "" {
			steps[i].State = "todo"
		}
	}
	return view
}

func (p *Panel) jobStatus(c *Ctx) {
	kind, ref := c.R.PathValue("kind"), c.R.PathValue("ref")
	switch kind {
	case "create":
		name := c.Q("name")
		view := p.createView(c, ref, name)
		if c.Q("modal") == "1" {
			c.Frag("projects", "error-dialog", view)
			return
		}
		c.Frag("projects", "create-steps", view)
	case "delete":
		j := p.jobs.get("delete", ref)
		if j == nil {
			c.W.Header().Set("HX-Redirect", "/projects")
			c.W.WriteHeader(http.StatusNoContent)
			return
		}
		jv := j.Snapshot()
		if jv.Done && jv.Err == "" {
			c.Flash("Project " + jv.Title + " deleted." + map[bool]string{true: " Backup kept.", false: ""}[jv.Out["backup"] == "1"])
			p.jobs.drop("delete", ref)
			c.W.Header().Set("HX-Redirect", "/projects")
			c.W.WriteHeader(http.StatusNoContent)
			return
		}
		c.Frag("projects", "delete-steps", jv)
	case "backup":
		c.Redirect("/projects/" + pathEsc(ref) + "/database/backups")
	default:
		http.NotFound(c.W, c.R)
	}
}

func (p *Panel) dismissJob(c *Ctx) {
	ref := c.R.PathValue("ref")
	c.call(http.MethodDelete, "/api/admin/projects/"+pathEsc(ref)+"?confirm="+url.QueryEscape(ref), nil)
	p.jobs.drop("delete", ref)
	c.Trigger("closeModal", "")
	c.W.Header().Set("HX-Retarget", "#job-steps")
	c.W.Header().Set("HX-Reswap", "outerHTML")
	c.Frag("projects", "empty-steps", nil)
}

// ---- restart ----

func (p *Panel) restartProject(c *Ctx) {
	ref := c.Ref()
	res := c.call(http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/stop", nil)
	if res.OK() {
		res = c.call(http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/start", nil)
	}
	if !res.OK() {
		c.Toast("Restart failed: "+res.Message(), true)
	} else {
		c.Toast("Project "+c.Proj.Name+" restarted.", false)
	}
	c.W.Header().Set("HX-Retarget", "#project-list")
	c.W.Header().Set("HX-Reswap", "innerHTML")
	data, bn := c.loadProjects()
	if data == nil {
		data = &projectsData{Opts: c.listOpts()}
	}
	c.Frag("projects", "project-list", &View{Data: data, Banner: bn})
}

// ---- delete ----

type impact struct {
	Name, Ref string
	DB        string
	Tables    int
	Users     int
	Files     string
	Buckets   int
	Functions int
	Err       string
	Status    string
}

func (p *Panel) loadImpact(c *Ctx) *impact {
	im := &impact{Name: c.Proj.Name, Ref: c.Proj.Ref, Status: c.Proj.Status}
	var st statsReply
	if res := c.call(http.MethodGet, "/api/admin/stats", nil); res.OK() {
		_ = res.JSON(&st)
		im.DB = humanBytes(st.Projects[c.Proj.Ref].DBBytes)
	}
	var tb struct {
		Tables []struct{} `json:"tables"`
	}
	if res := c.call(http.MethodGet, c.api("db/tables?schema=public"), nil); res.OK() {
		_ = res.JSON(&tb)
		im.Tables = len(tb.Tables)
	}
	var us struct {
		Total int `json:"total"`
	}
	if res := c.call(http.MethodGet, c.api("auth/users?per_page=1"), nil); res.OK() {
		_ = res.JSON(&us)
		im.Users = us.Total
	}
	var bk struct {
		Buckets []struct {
			Bytes int64 `json:"bytes"`
		} `json:"buckets"`
	}
	if res := c.call(http.MethodGet, c.api("storage/buckets"), nil); res.OK() {
		_ = res.JSON(&bk)
		var tot int64
		for _, b := range bk.Buckets {
			tot += b.Bytes
		}
		im.Buckets, im.Files = len(bk.Buckets), humanBytes(tot)
	}
	var fn struct {
		Functions []struct{} `json:"functions"`
	}
	if res := c.call(http.MethodGet, c.api("functions"), nil); res.OK() {
		_ = res.JSON(&fn)
		im.Functions = len(fn.Functions)
	}
	return im
}

func (p *Panel) deleteDialog(c *Ctx) {
	c.Frag("projects", "delete-dialog", map[string]any{"Im": p.loadImpact(c), "Err": ""})
}

func (p *Panel) deleteProject(c *Ctx) {
	pr := c.Proj
	if c.Raw("confirm") != pr.Name {
		c.FragStatus(http.StatusUnprocessableEntity, "#delete-form", "outerHTML", "projects", "delete-form",
			map[string]any{"Im": p.loadImpact(c), "Err": "The name does not match. Type " + pr.Name + " exactly.", "Backup": c.Raw("backup") != ""})
		return
	}
	withBackup := c.Raw("backup") != ""
	steps := []string{"Delete project"}
	if withBackup {
		steps = []string{"Back up first", "Delete project"}
	}
	j := p.jobs.start("delete", pr.Ref, pr.Name, steps...)
	if j == nil {
		c.Toast("This project is already being deleted.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	go func() {
		ctx := context.Background()
		i := 0
		if withBackup {
			if res := admin.Call(ctx, http.MethodPost, "/api/admin/projects/"+pathEsc(pr.Ref)+"/backups?kind=pre-delete", nil, ""); !res.OK() {
				j.Finish("Backup failed, nothing was deleted: " + res.Message())
				return
			}
			j.SetOut("backup", "1")
			j.Advance(0)
			i = 1
		}
		_ = i
		res := admin.Call(ctx, http.MethodDelete, "/api/admin/projects/"+pathEsc(pr.Ref)+"?confirm="+url.QueryEscape(pr.Ref), nil, "")
		if !res.OK() {
			j.Finish(res.Message())
			return
		}
		j.Finish("")
	}()
	c.Trigger("closeModal", "")
	c.W.Header().Set("HX-Retarget", "#job-steps")
	c.W.Header().Set("HX-Reswap", "outerHTML")
	c.Frag("projects", "delete-steps", j.Snapshot())
}
