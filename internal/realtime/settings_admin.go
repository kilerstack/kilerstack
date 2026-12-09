package realtime

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Tenant settings that the panel (Realtime > Settings) can change.
//
//	GET /api/admin/projects/{ref}/realtime/settings   effective values, defaults, which keys are overridden
//	PUT /api/admin/projects/{ref}/realtime/settings   {key: value, ...}; null removes an override
//
// An override lives in the meta table realtime_settings. register applies it
// on top of tenantBody, so it survives a restart of kilerstack and of Realtime.

//go:embed sql/0210_realtime_settings.sql
var settingsSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0210_realtime_settings", Target: dbschema.Meta, SQL: settingsSQL})
	admin.Register("GET /api/admin/projects/{ref}/realtime/settings", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { getSettings(a, w, r) })
	})
	admin.Register("PUT /api/admin/projects/{ref}/realtime/settings", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { putSettings(a, w, r) })
	})
}

// settingSpec describes one setting: its kind and range.
type settingSpec struct {
	Key      string `json:"key"`
	Kind     string `json:"kind"` // int or bool
	Min, Max int    `json:"-"`
}

var settingSpecs = []settingSpec{
	{Key: "max_concurrent_users", Kind: "int", Min: 1, Max: 100000},
	{Key: "max_events_per_second", Kind: "int", Min: 1, Max: 100000},
	{Key: "max_joins_per_second", Kind: "int", Min: 1, Max: 100000},
	{Key: "max_channels_per_client", Kind: "int", Min: 1, Max: 10000},
	{Key: "private_only", Kind: "bool"},
	{Key: "presence_enabled", Kind: "bool"},
}

func specOf(key string) *settingSpec {
	for i := range settingSpecs {
		if settingSpecs[i].Key == key {
			return &settingSpecs[i]
		}
	}
	return nil
}

// loadOverrides reads the overrides of one project from the meta DB.
func loadOverrides(ctx context.Context, m *project.Manager, ref string) map[string]any {
	out := map[string]any{}
	rows, err := m.Meta.Query(ctx, `select key, value from realtime_settings where ref = $1`, ref)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var raw []byte
		if rows.Scan(&k, &raw) != nil || specOf(k) == nil {
			continue
		}
		var v any
		if json.Unmarshal(raw, &v) == nil {
			out[k] = v
		}
	}
	return out
}

// applyOverrides puts the saved overrides into the tenant body that register sends.
func applyOverrides(ctx context.Context, m *project.Manager, p *project.Project, body map[string]any) map[string]any {
	t, _ := body["tenant"].(map[string]any)
	if t == nil {
		return body
	}
	for k, v := range loadOverrides(ctx, m, p.Ref) {
		t[k] = v
	}
	return body
}

func getSettings(a *app.App, w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	m := a.Manager
	p, err := m.Get(ctx, r.PathValue("ref"))
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
		} else {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	defaults := map[string]any{}
	if t, ok := tenantBody(m.Cfg, p)["tenant"].(map[string]any); ok {
		for _, s := range settingSpecs {
			if v, ok := t[s.Key]; ok {
				defaults[s.Key] = v
			}
		}
	}
	defaults["private_only"], defaults["presence_enabled"] = false, false
	over := loadOverrides(ctx, m, p.Ref)
	out := map[string]any{"defaults": defaults, "overrides": over, "running": false, "settings": map[string]any{}}
	eff := map[string]any{}
	for k, v := range defaults {
		eff[k] = v
	}
	if m.Cfg.RealtimeBuiltin() {
		// Defaults plus overrides are exactly what builtinConfig hands to the server.
		for k, v := range over {
			eff[k] = v
		}
		out["running"] = true
		out["registered"] = builtinEngine(m).Tenant(p.Ref) != nil
	} else {
		var live struct {
			Data map[string]any `json:"data"`
		}
		if info, err := m.Docker.Inspect(ctx, containerName(m.Cfg)); err == nil && info != nil && info.Running {
			out["running"] = true
			if _, err := svc.call(ctx, m.Cfg, http.MethodGet, "/api/tenants/"+p.Ref, nil, &live); err == nil && live.Data != nil {
				for _, s := range settingSpecs {
					if v, ok := live.Data[s.Key]; ok && v != nil {
						eff[s.Key] = v
					}
				}
				out["registered"] = true
			}
		}
	}
	out["settings"] = eff
	admin.WriteJSON(w, http.StatusOK, out)
}

func putSettings(a *app.App, w http.ResponseWriter, r *http.Request) {
	var in map[string]any
	if !admin.ReadJSON(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	m := a.Manager
	p, err := m.Get(ctx, r.PathValue("ref"))
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			admin.WriteError(w, http.StatusNotFound, "project not found")
		} else {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	type change struct {
		key string
		val any
		del bool
	}
	var changes []change
	for k, v := range in {
		s := specOf(k)
		if s == nil {
			admin.WriteError(w, http.StatusBadRequest, "unknown setting "+k)
			return
		}
		if v == nil {
			changes = append(changes, change{key: k, del: true})
			continue
		}
		switch s.Kind {
		case "bool":
			b, ok := v.(bool)
			if !ok {
				admin.WriteError(w, http.StatusBadRequest, k+" must be true or false")
				return
			}
			changes = append(changes, change{key: k, val: b})
		default:
			f, ok := v.(float64)
			if !ok || f != float64(int(f)) || int(f) < s.Min || int(f) > s.Max {
				admin.WriteError(w, http.StatusBadRequest, k+" must be a whole number between "+itoa(s.Min)+" and "+itoa(s.Max))
				return
			}
			changes = append(changes, change{key: k, val: int(f)})
		}
	}
	for _, c := range changes {
		if c.del {
			_, err = m.Meta.Exec(ctx, `delete from realtime_settings where ref = $1 and key = $2`, p.Ref, c.key)
		} else {
			b, _ := json.Marshal(c.val)
			_, err = m.Meta.Exec(ctx, `insert into realtime_settings (ref, key, value) values ($1, $2, $3)
				on conflict (ref, key) do update set value = excluded.value, updated_at = now()`, p.Ref, c.key, b)
		}
		if err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	// A running project gets the new values at once. A stopped one gets them at its next start.
	if p.Status == project.StatusRunning {
		if err := svc.register(ctx, m, p, false); err != nil {
			admin.WriteError(w, http.StatusBadGateway, "saved, but Realtime did not accept the change: "+err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
