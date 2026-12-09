package panel

import (
	"fmt"
	"strings"

	"github.com/kilerstack/kilerstack/internal/config"
)

type dbRoleRow struct {
	OID         int64  `json:"oid"`
	Name        string `json:"name"`
	CanLogin    bool   `json:"can_login"`
	CreateRole  bool   `json:"create_role"`
	CreateDB    bool   `json:"create_db"`
	BypassRLS   bool   `json:"bypass_rls"`
	Superuser   bool   `json:"superuser"`
	Replication bool   `json:"replication"`
	ConnLimit   int    `json:"conn_limit"`
	Connections int    `json:"connections"`
}

type dbRolesData struct {
	Ref         string
	Q, Show     string // Show: all or active
	Managed     []dbRoleRow
	Custom      []dbRoleRow
	Total       int
	Active      int // connections of the whole instance
	Max         int
	ActivePct   int
	ProjectConn int
}

func (p *Panel) dbRolesPage(c *Ctx) {
	v := c.dbView("Roles", "Database Roles", "roles")
	d := &dbRolesData{Ref: c.Proj.Ref, Q: strings.TrimSpace(c.Q("q")), Show: "all"}
	if c.Q("show") == "active" {
		d.Show = "active"
	}
	var out struct {
		Items  []dbRoleRow `json:"items"`
		Max    int         `json:"max_connections"`
		Active int         `json:"active_connections"`
	}
	if bn := c.get(c.api("db/catalog/roles"), &out); bn != nil {
		bn.Title = "Could not load the roles."
		v.Banner = bn
	}
	d.Total, d.Max, d.Active = len(out.Items), out.Max, out.Active
	if d.Max > 0 {
		d.ActivePct = min(100, d.Active*100/d.Max)
	}
	managed := map[string]bool{}
	for _, n := range []string{"postgres", "anon", "authenticated", "service_role", "authenticator", "supabase_admin", "supabase_auth_admin", "supabase_storage_admin",
		"supabase_realtime_admin", "supabase_replication_admin", "supabase_read_only_user", "dashboard_user", "pgbouncer", "supabase_functions_admin", "supabase_etl_admin",
		"pgsodium_keyholder", "pgsodium_keyiduser", "pgsodium_keymaker", "pgtle_admin"} {
		managed[n] = true
	}
	for _, r := range out.Items {
		d.ProjectConn += r.Connections
		if d.Show == "active" && r.Connections == 0 {
			continue
		}
		if !dbContainsFold(r.Name, d.Q) {
			continue
		}
		if managed[r.Name] || strings.HasPrefix(r.Name, "supabase_") {
			d.Managed = append(d.Managed, r)
		} else {
			d.Custom = append(d.Custom, r)
		}
	}
	v.Data = d
	c.Render("database_roles", v)
}

// ---- settings ----

type dbSetting struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Unit  string `json:"unit"`
}

type dbSettingsData struct {
	Ref        string
	Version    string
	Database   string
	SizeBytes  int64
	Settings   []dbSetting
	Host       string
	Port       int
	URI        string
	Max        int
	Active     int
	PoolRest   int
	PoolAuth   int
	SSL        string
	Statement  string
	SharedLibs string
}

func (p *Panel) dbSettingsPage(c *Ctx) {
	v := c.dbView("Database Settings", "Database Settings", "settings")
	d := &dbSettingsData{Ref: c.Proj.Ref, PoolRest: config.PostgRESTPool, PoolAuth: config.GoTruePool}
	var out struct {
		Version   string      `json:"version"`
		Database  string      `json:"database"`
		SizeBytes int64       `json:"size_bytes"`
		Settings  []dbSetting `json:"settings"`
	}
	if bn := c.get(c.api("db/catalog/settings"), &out); bn != nil {
		bn.Title = "Could not load the database settings."
		v.Banner = bn
	}
	d.Version, d.Database, d.SizeBytes = out.Version, out.Database, out.SizeBytes
	if d.Database == "" {
		d.Database = c.Proj.DBName
	}
	for _, s := range out.Settings {
		switch s.Name {
		case "max_connections":
			fmt.Sscan(s.Value, &d.Max)
		case "ssl":
			d.SSL = s.Value
		case "statement_timeout":
			d.Statement = s.Value
		case "shared_preload_libraries":
			d.SharedLibs = s.Value
			continue
		}
		d.Settings = append(d.Settings, s)
	}
	cfg := p.a.Cfg
	d.Host, d.Port = "127.0.0.1", cfg.PortStart+1
	d.URI = fmt.Sprintf("postgresql://postgres:[YOUR-PASSWORD]@%s:%d/%s", d.Host, d.Port, d.Database)
	v.Data = d
	c.Render("database_settings", v)
}
