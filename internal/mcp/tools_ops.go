package mcp

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

func backupTools() []*Tool {
	return []*Tool{
		{
			Name: "list_backups", Title: "List backups", ReadOnly: true, Idempotent: true,
			Description: "List backups (id, project ref, size, kind manual/nightly/pre-delete, time, whether a copy is in the off-server bucket). Pass project to list one project.",
			Schema:      schema(P{"project": refProp()}),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				q := url.Values{}
				if p := a.Str("project"); p != "" {
					if _, err := a.Project(); err != nil {
						return nil, err
					}
					q.Set("ref", p)
				}
				var out any
				return out, e.get(ctx, "/backups", q, &out)
			},
		},
		{
			Name: "create_backup", Title: "Create a backup", Timeout: 15 * time.Minute,
			Description: "Back up one project now (database dump and Storage files). It uploads a copy to the off-server bucket when that is configured.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/backups", nil, &out)
			},
		},
		{
			Name: "run_all_backups", Title: "Back up all projects", Timeout: 30 * time.Minute,
			Description: "Run the nightly job now: back up every project, then prune old backups by the retention rules.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out any
				return out, e.admin(ctx, "POST", "/backups/run-all", nil, &out)
			},
		},
		{
			Name: "restore_backup", Title: "Restore a backup into a new project", Timeout: 15 * time.Minute,
			Description: "Create a NEW project from a backup. The source project is not touched. name is the new project's name; ref and jwt_secret are optional (keep the secret of the original to keep its keys and sessions valid). Needs confirm=true and confirm_ref equal to the ref of the project the backup came from.",
			Schema: schema(P{
				"backup_id":   integer("Backup id from list_backups.", 1, 1<<53),
				"name":        strMax("Name of the new project.", 64),
				"ref":         P{"type": "string", "pattern": refPattern, "description": "Ref of the new project. Default: random."},
				"jwt_secret":  P{"type": "string", "minLength": 32, "description": "JWT secret for the new project."},
				"confirm":     boolean("Must be true."),
				"confirm_ref": str("Repeat the ref of the source project of the backup."),
			}, "backup_id", "name", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				src, err := backupRef(ctx, e, a.Int("backup_id", 0))
				if err != nil {
					return nil, err
				}
				if err := confirm(a, src, "restore_backup"); err != nil {
					return nil, err
				}
				if s := a.Str("jwt_secret"); s != "" {
					e.Mask.Add(s)
				}
				var out any
				return out, e.admin(ctx, "POST", "/backups/"+strconv.Itoa(a.Int("backup_id", 0))+"/restore", pick(a, "name", "ref", "jwt_secret"), &out)
			},
		},
		{
			Name: "delete_backup", Title: "Delete a backup", Destructive: true,
			Description: "Delete a backup (local files and the off-server copy). Needs confirm=true and confirm_ref equal to the ref of the project the backup came from.",
			Schema: schema(P{
				"backup_id":   integer("Backup id from list_backups.", 1, 1<<53),
				"confirm":     boolean("Must be true."),
				"confirm_ref": str("Repeat the ref of the source project of the backup."),
			}, "backup_id", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				src, err := backupRef(ctx, e, a.Int("backup_id", 0))
				if err != nil {
					return nil, err
				}
				if err := confirm(a, src, "delete_backup"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/backups/"+strconv.Itoa(a.Int("backup_id", 0)), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": a.Int("backup_id", 0)}, nil
			},
		},
		{
			Name: "check_offsite_backup", Title: "Check the off-server backup bucket", Idempotent: true, Timeout: 2 * time.Minute,
			Description: "Test the S3-compatible bucket for off-server backups: it writes, reads and deletes a small object. Reports enabled=false when no bucket is configured.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out map[string]any
				if err := e.admin(ctx, "POST", "/backups/check", nil, &out); err != nil {
					return nil, err
				}
				ok, _ := out["ok"].(bool)
				on, _ := out["enabled"].(bool)
				// No bucket configured is a state, not a failure.
				return &Output{Value: out, IsError: !ok && on}, nil
			},
		},
	}
}

// backupRef finds the project ref of a backup.
func backupRef(ctx context.Context, e *Env, id int) (string, error) {
	var out struct {
		Backups []struct {
			ID  int    `json:"id"`
			Ref string `json:"ref"`
		} `json:"backups"`
	}
	if err := e.get(ctx, "/backups", nil, &out); err != nil {
		return "", err
	}
	for _, b := range out.Backups {
		if b.ID == id {
			return b.Ref, nil
		}
	}
	return "", errf("backup %d not found", id)
}

func opsTools() []*Tool {
	return []*Tool{
		{
			Name: "instance_info", Title: "Server info", ReadOnly: true, Idempotent: true,
			Description: "Show the kilerstack server: version, instance name, URL mode (path or host), base domain, and instance details (containers, ports, data directory).",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var info, inst any
				if err := e.get(ctx, "/info", nil, &info); err != nil {
					return nil, err
				}
				if err := e.get(ctx, "/instance", nil, &inst); err != nil {
					return nil, err
				}
				return map[string]any{"info": info, "instance": inst}, nil
			},
		},
		{
			Name: "instance_stats", Title: "Server statistics", ReadOnly: true, Idempotent: true,
			Description: "Show server statistics: counts, container states and memory use (RAM) per service.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var stats, ram any
				if err := e.get(ctx, "/stats", nil, &stats); err != nil {
					return nil, err
				}
				if err := e.get(ctx, "/stats/ram", nil, &ram); err != nil {
					return nil, err
				}
				return map[string]any{"stats": stats, "ram": ram}, nil
			},
		},
		{
			Name: "resources", Title: "Host resources", ReadOnly: true, Idempotent: true,
			Description: "Show CPU, memory and disk of the host and the share each service uses.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out any
				return out, e.get(ctx, "/resources", nil, &out)
			},
		},
		{
			Name: "gateway_stats", Title: "Request statistics of a project", ReadOnly: true, Idempotent: true,
			Description: "Requests and errors per minute and per service (auth, rest, storage, functions, realtime) for a project.",
			Schema:      schema(proj(P{"minutes": integer("Window in minutes, default 60.", 1, 1440)}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/gateway-stats", query(a, "minutes"), &out)
			},
		},
		{
			Name: "logs", Title: "Service logs", ReadOnly: true, Untrusted: true,
			Description: "Read logs of a service. service=auth or rest needs 'project'. db, functions, realtime and kilerstack are instance-wide. Without since/until/level you get the last 'tail' lines. With a time range or level you get parsed entries (time, level, message). Secrets are masked.",
			Schema: schema(P{
				"service": enumStr("Which service.", "auth", "rest", "db", "functions", "realtime", "kilerstack"),
				"project": refProp(),
				"tail":    integer("Last lines, default 200, max 2000 (when no time range is given).", 1, 2000),
				"q":       str("Only lines that contain this text (case-insensitive)."),
				"since":   str("Start of the time range: RFC 3339 time or a duration such as 15m, 2h, 1d."),
				"until":   str("End of the time range (same formats). Default now."),
				"level":   str("Comma list: error, warn, info, debug."),
				"limit":   integer("Entries with a time range, default 200, max 2000.", 1, 2000),
			}, "service"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				if s := a.Str("service"); (s == "auth" || s == "rest") && a.Str("project") == "" {
					return nil, errf("service=%s needs 'project'", s)
				}
				q := url.Values{"service": {a.Str("service")}}
				if p := a.Str("project"); p != "" {
					if _, err := a.Project(); err != nil {
						return nil, err
					}
					q.Set("ref", p)
				}
				var out any
				if a.Has("since") || a.Has("until") || a.Has("level") {
					for _, k := range []string{"since", "until", "level", "q", "limit"} {
						if v := query(a, k).Get(k); v != "" {
							q.Set(k, v)
						}
					}
					return out, e.get(ctx, "/logs/entries", q, &out)
				}
				for _, k := range []string{"tail", "q"} {
					if v := query(a, k).Get(k); v != "" {
						q.Set(k, v)
					}
				}
				return out, e.get(ctx, "/logs", q, &out)
			},
		},
		{
			Name: "get_realtime_settings", Title: "Get Realtime settings", ReadOnly: true, Idempotent: true,
			Description: "Show the Realtime limits and flags of a project (max concurrent users, events and joins per second, channels per client, private-only, presence) with defaults and overrides.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/realtime/settings", nil, &out)
			},
		},
		{
			Name: "set_realtime_settings", Title: "Change Realtime settings", Idempotent: true, Timeout: 2 * time.Minute,
			Description: "Change Realtime settings of a project. Send only the keys to change; a null value removes the override. Keys: max_concurrent_users, max_events_per_second, max_joins_per_second, max_channels_per_client (integers), private_only, presence_enabled (booleans).",
			Schema: schema(proj(P{"settings": P{"type": "object", "description": "Setting name to new value (or null).", "additionalProperties": P{"type": []any{"integer", "boolean", "null"}}}}),
				"project", "settings"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/realtime/settings", a.Map("settings"), &out)
			},
		},
		{
			Name: "list_tokens", Title: "List admin tokens", ReadOnly: true, Idempotent: true,
			Description: "List the admin tokens: id, name, creation time, last use. Token values are never shown after creation.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out any
				return out, e.get(ctx, "/tokens", nil, &out)
			},
		},
		{
			Name: "create_token", Title: "Create an admin token",
			Description: "Create a new admin token. The secret appears once in this result; store it safely. A token has full admin rights: create one only when the user asks.",
			Schema:      schema(P{"name": strMax("A name that says what the token is for.", 64)}, "name"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out any
				if err := e.admin(ctx, "POST", "/tokens", pick(a, "name"), &out); err != nil {
					return nil, err
				}
				return &Output{Value: out, NoMask: true}, nil
			},
		},
		{
			Name: "revoke_token", Title: "Revoke an admin token", Destructive: true,
			Description: "Revoke an admin token. Whoever holds it loses access at once; the token that runs this MCP server may be the one. Needs confirm=true.",
			Schema:      schema(P{"token_id": integer("Token id from list_tokens.", 1, 1<<53), "confirm": boolean("Must be true.")}, "token_id", "confirm"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				if err := confirmOnly(a, "revoke_token"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/tokens/"+strconv.Itoa(a.Int("token_id", 0)), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"revoked": a.Int("token_id", 0)}, nil
			},
		},
	}
}
