package panel

import (
	"net/http"
	"strconv"
)

type storageSettings struct {
	Ref          string
	Limit, Unit  string
	Current      string // human text of the stored limit
	DefaultLimit string
	Err          string
	Saved        bool
}

func (p *Panel) loadStorageSettings(c *Ctx) (*storageSettings, *Banner) {
	var out struct {
		MaxFileBytes     int64 `json:"max_file_bytes"`
		DefaultFileBytes int64 `json:"default_file_bytes"`
	}
	if bn := c.get(c.api("storage/settings"), &out); bn != nil {
		bn.Title = "Could not load the storage settings."
		return nil, bn
	}
	s := &storageSettings{Ref: c.Proj.Ref, Current: humanBytes(out.MaxFileBytes), DefaultLimit: humanBytes(out.DefaultFileBytes)}
	s.Limit, s.Unit = splitSize(out.MaxFileBytes)
	return s, nil
}

func (p *Panel) storageSettingsPage(c *Ctx) {
	v := c.newView("Storage settings", "storage")
	v.Crumb, v.Section = "Storage settings", "storage"
	s, bn := p.loadStorageSettings(c)
	v.Banner = bn
	v.Data = map[string]any{"S": s, "Tabs": c.storageTabs("settings"), "Ref": c.Proj.Ref}
	c.Render("storage_settings", v)
}

func (p *Panel) storageSettingsSave(c *Ctx) {
	s := &storageSettings{Ref: c.Proj.Ref, Limit: c.F("limit"), Unit: c.F("unit")}
	if _, ok := sizeUnits[s.Unit]; !ok {
		s.Unit = "MB"
	}
	n, err := strconv.ParseFloat(s.Limit, 64)
	if err != nil || n <= 0 {
		s.Err = "Enter a number above zero, for example 50."
	} else {
		res := c.call(http.MethodPut, c.api("storage/settings"), map[string]any{"max_file_bytes": int64(n * sizeUnits[s.Unit])})
		if !res.OK() {
			s.Err = res.Message()
		}
	}
	if s.Err == "" {
		fresh, _ := p.loadStorageSettings(c)
		if fresh != nil {
			s = fresh
		}
		s.Saved = true
		c.Toast("Global file size limit saved.", false)
	} else {
		cur, _ := p.loadStorageSettings(c)
		if cur != nil {
			s.Current, s.DefaultLimit = cur.Current, cur.DefaultLimit
		}
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "storage_settings", "st-limit-card", s)
		return
	}
	c.Frag("storage_settings", "st-limit-card", s)
}
