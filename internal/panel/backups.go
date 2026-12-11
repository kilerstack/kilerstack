package panel

// Backups screen (prefix backups_*): list, back up now, download, restore into a new project.

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

type backupRow struct {
	ID          int64  `json:"id"`
	Ref         string `json:"ref"`
	ProjectName string `json:"project_name"`
	Size        int64  `json:"size"`
	StorageSize int64  `json:"storage_size"`
	// FunctionsSize is the Edge Functions archive (files, rows and settings).
	FunctionsSize int64     `json:"functions_size"`
	Kind          string    `json:"kind"`
	Remote        bool      `json:"remote"`
	CreatedAt     time.Time `json:"created_at"`
}

// ---- backups ----

func (p *Panel) loadBackups(c *Ctx) ([]backupRow, *Banner) {
	var out struct {
		Backups []backupRow `json:"backups"`
	}
	if bn := c.get(c.api("backups"), &out); bn != nil {
		bn.Title = "Could not load the backups."
		return nil, bn
	}
	return out.Backups, nil
}

type backupsData struct {
	Ref, Tab string
	Backups  []backupRow
	Running  *JobView
	KeepDays int
}

func (p *Panel) loadBackupsData(c *Ctx) (*backupsData, *Banner) {
	d := &backupsData{Ref: c.Proj.Ref, Tab: "scheduled", KeepDays: 7}
	if c.Q("tab") == "restore" {
		d.Tab = "restore"
	}
	var bn *Banner
	d.Backups, bn = p.loadBackups(c)
	if j := p.jobs.get("backup", c.Proj.Ref); j != nil {
		jv := j.Snapshot()
		d.Running = &jv
	}
	return d, bn
}

func (p *Panel) backupsPage(c *Ctx) {
	v := c.newView("Backups", "database")
	v.Crumb, v.Section = "Backups", "database/backups"
	d, bn := p.loadBackupsData(c)
	v.Banner, v.Data = bn, d
	c.Render("backups_page", v)
}

func (p *Panel) backupList(c *Ctx) {
	d, bn := p.loadBackupsData(c)
	c.Frag("backups_page", "backup-list", map[string]any{"D": d, "Banner": bn})
}

func (p *Panel) backupNow(c *Ctx) {
	ref := c.Proj.Ref
	j := p.jobs.start("backup", ref, "Backup", "Back up")
	if j != nil {
		go func() {
			res := admin.Call(context.Background(), http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/backups", nil, "")
			if !res.OK() {
				j.Finish(res.Message())
				return
			}
			j.Finish("")
		}()
	}
	p.backupList(c)
}

// ownsBackup checks that a backup id belongs to the current project.
func (p *Panel) ownsBackup(c *Ctx, id int64) (*backupRow, bool) {
	bs, _ := p.loadBackups(c)
	for i := range bs {
		if bs[i].ID == id {
			return &bs[i], true
		}
	}
	return nil, false
}

func (p *Panel) backupDownload(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	if _, ok := p.ownsBackup(c, id); !ok {
		c.notFound("This backup does not belong to this project.", "projects/"+c.Proj.Ref+"/database/backups")
		return
	}
	target := "/api/admin/backups/" + strconv.FormatInt(id, 10) + "/download"
	if part := c.Q("part"); part == "storage" || part == "functions" {
		target += "?part=" + part
	}
	p.passthrough(c, http.MethodGet, target)
}

func (p *Panel) restoreDialog(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	b, ok := p.ownsBackup(c, id)
	if !ok {
		c.notFound("This backup does not belong to this project.", "projects/"+c.Proj.Ref+"/database/backups")
		return
	}
	c.Frag("backups_page", "restore-dialog", map[string]any{"B": b, "Ref": c.Proj.Ref, "Name": c.Proj.Name + "-restore-" + b.CreatedAt.Local().Format("0102"), "Err": ""})
}

func (p *Panel) restoreRun(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	b, ok := p.ownsBackup(c, id)
	if !ok {
		c.notFound("This backup does not belong to this project.", "projects/"+c.Proj.Ref+"/database/backups")
		return
	}
	name := c.F("name")
	fail := func(msg string) {
		c.FragStatus(http.StatusUnprocessableEntity, "#restore-form", "outerHTML", "backups_page", "restore-form", map[string]any{"B": b, "Ref": c.Proj.Ref, "Name": name, "Err": msg})
	}
	if name == "" || len(name) > 64 {
		fail("Enter a name for the new project (max 64 characters).")
		return
	}
	for _, x := range p.projectItems(c) {
		if strings.EqualFold(x.Name, name) {
			fail("A project named " + name + " exists. Choose another name.")
			return
		}
	}
	newRef := slugRef(name)
	if len(newRef) < 4 {
		newRef = "restore" + newRef
	}
	for i := 2; ; i++ {
		if _, err := p.a.Manager.Get(c.R.Context(), newRef); err != nil {
			break
		}
		base := slugRef(name)
		if len(base) > 26 {
			base = base[:26]
		}
		newRef = base + strconv.Itoa(i)
	}
	j := p.jobs.start("restore", c.Proj.Ref, name, "Restore the backup into a new project")
	if j == nil {
		fail("A restore is already running.")
		return
	}
	j.SetOut("ref", newRef)
	go func() {
		res := admin.CallJSON(context.Background(), http.MethodPost, "/api/admin/backups/"+strconv.FormatInt(id, 10)+"/restore", map[string]any{"name": name, "ref": newRef})
		if !res.OK() {
			j.Finish(res.Message())
			return
		}
		j.Finish("")
	}()
	c.Trigger("closeModal", "")
	c.W.Header().Set("HX-Retarget", "#restore-steps")
	c.W.Header().Set("HX-Reswap", "outerHTML")
	c.Frag("backups_page", "restore-steps", j.Snapshot())
}

func (p *Panel) restoreStatus(c *Ctx) {
	j := p.jobs.get("restore", c.Proj.Ref)
	if j == nil {
		c.Frag("backups_page", "restore-steps-empty", nil)
		return
	}
	c.Frag("backups_page", "restore-steps", j.Snapshot())
}
