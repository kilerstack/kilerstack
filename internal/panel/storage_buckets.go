package panel

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
)

type bucketForm struct {
	Ref, Name    string
	Public       bool
	RestrictSize bool
	Limit        string // number, in Unit
	Unit         string // KB, MB or GB
	RestrictMime bool
	Mime         string
	Edit         bool
	GlobalLimit  string // text, for the hint
	Errors       map[string]string
}

var sizeUnits = map[string]float64{"KB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30}

// splitSize turns bytes into a number and the largest unit that shows it without a long fraction.
func splitSize(n int64) (string, string) {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return strconv.FormatInt(n>>30, 10), "GB"
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', -1, 64), "MB"
	default:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', -1, 64), "KB"
	}
}

func (p *Panel) bucketDialog(c *Ctx) {
	f := &bucketForm{Ref: c.Proj.Ref, Unit: "MB", Errors: map[string]string{}}
	buckets, maxb, _ := p.loadBuckets(c)
	f.GlobalLimit = humanBytes(maxb)
	if b := c.R.PathValue("bucket"); b != "" {
		for _, x := range buckets {
			if x.ID == b {
				f.Edit, f.Name, f.Public = true, x.ID, x.Public
				if x.FileSizeLimit != nil && *x.FileSizeLimit > 0 {
					f.RestrictSize = true
					f.Limit, f.Unit = splitSize(*x.FileSizeLimit)
				}
				if len(x.AllowedMimeTypes) > 0 {
					f.RestrictMime, f.Mime = true, strings.Join(x.AllowedMimeTypes, ", ")
				}
			}
		}
	}
	c.Frag("storage_files", "st-bucket-dialog", f)
}

func (p *Panel) bucketSave(c *Ctx) {
	f := &bucketForm{Ref: c.Proj.Ref, Name: c.F("name"), Public: c.Raw("public") != "", RestrictSize: c.Raw("restrict_size") != "",
		Limit: c.F("limit"), Unit: c.F("unit"), RestrictMime: c.Raw("restrict_mime") != "", Mime: c.F("mime"), Edit: c.F("edit") == "1", Errors: map[string]string{}}
	if _, ok := sizeUnits[f.Unit]; !ok {
		f.Unit = "MB"
	}
	_, maxb, _ := p.loadBuckets(c)
	f.GlobalLimit = humanBytes(maxb)
	var limit any
	if f.RestrictSize {
		n, err := strconv.ParseFloat(f.Limit, 64)
		if err != nil || n <= 0 {
			f.Errors["limit"] = "Enter a number above zero, for example 5."
		} else {
			limit = int64(n * sizeUnits[f.Unit])
		}
	}
	mimes := []string{}
	if f.RestrictMime {
		mimes = splitCSV(f.Mime)
		if len(mimes) == 0 {
			f.Errors["mime"] = "Enter at least one type, for example image/png, or turn the restriction off."
		}
		if mimes == nil {
			mimes = []string{}
		}
	}
	if f.Name == "" {
		f.Errors["name"] = "Enter a bucket name."
	}
	if len(f.Errors) == 0 {
		var res *admin.Result
		if f.Edit {
			res = c.call(http.MethodPut, c.api("storage/buckets/"+pathEsc(f.Name)), map[string]any{"public": f.Public, "file_size_limit": limit, "allowed_mime_types": mimes})
		} else {
			res = c.call(http.MethodPost, c.api("storage/buckets"), map[string]any{"id": f.Name, "name": f.Name, "public": f.Public, "file_size_limit": limit, "allowed_mime_types": mimes})
		}
		if !res.OK() {
			key := "name"
			if m := strings.ToLower(res.Message()); strings.Contains(m, "size") || strings.Contains(m, "limit") {
				key = "limit"
			} else if strings.Contains(m, "mime") {
				key = "mime"
			}
			f.Errors[key] = res.Message()
		}
	}
	if len(f.Errors) > 0 {
		c.FragStatus(http.StatusUnprocessableEntity, "#bucket-form", "outerHTML", "storage_files", "st-bucket-form", f)
		return
	}
	c.Flash("Bucket " + f.Name + " saved.")
	c.Redirect(bucketURL(c.Proj.Ref, f.Name))
}

func (p *Panel) bucketDangerDialog(c *Ctx) {
	b := c.R.PathValue("bucket")
	action := c.Q("action") // empty or delete
	n := int64(0)
	buckets, _, _ := p.loadBuckets(c)
	for _, x := range buckets {
		if x.ID == b {
			n = x.Objects
		}
	}
	c.Frag("storage_files", "st-bucket-danger-dialog", map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Action": action, "Files": n, "Err": ""})
}

func (p *Panel) bucketDanger(c *Ctx) {
	b := c.R.PathValue("bucket")
	action := c.F("action")
	if c.Raw("confirm") != b {
		c.FragStatus(http.StatusUnprocessableEntity, "#bucket-danger-form", "outerHTML", "storage_files", "st-bucket-danger-form",
			map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Action": action, "Err": "The name does not match. Type " + b + " exactly."})
		return
	}
	var res *admin.Result
	if action == "delete" {
		res = c.call(http.MethodDelete, c.api("storage/buckets/"+pathEsc(b)), nil)
	} else {
		res = c.call(http.MethodPost, c.api("storage/buckets/"+pathEsc(b)+"/empty"), nil)
	}
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#bucket-danger-form", "outerHTML", "storage_files", "st-bucket-danger-form",
			map[string]any{"Ref": c.Proj.Ref, "Bucket": b, "Action": action, "Err": res.Message()})
		return
	}
	if action == "delete" {
		c.Flash("Bucket " + b + " deleted.")
		c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/storage")
		return
	}
	c.Flash("Bucket " + b + " emptied.")
	c.Redirect(bucketURL(c.Proj.Ref, b))
}
