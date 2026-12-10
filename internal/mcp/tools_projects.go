package mcp

import (
	"context"
	"net/url"
	"time"
)

func allTools() []*Tool {
	var all []*Tool
	for _, g := range [][]*Tool{
		projectTools(), databaseTools(), functionTools(), storageTools(),
		authTools(), backupTools(), opsTools(),
	} {
		all = append(all, g...)
	}
	return all
}

func projectTools() []*Tool {
	return []*Tool{
		{
			Name: "list_projects", Title: "List projects", ReadOnly: true, Idempotent: true,
			Description: "List all projects on the server with ref, name, status, URL and auth mode. Start here: the other tools need a project ref.",
			Schema:      schema(nil),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				var out any
				return out, e.get(ctx, "/projects", nil, &out)
			},
		},
		{
			Name: "get_project", Title: "Get a project", ReadOnly: true, Idempotent: true,
			Description: "Show one project: status, URL, database name, containers and auth mode.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref), nil, &out)
			},
		},
		{
			Name: "create_project", Title: "Create a project", Timeout: 8 * time.Minute,
			Description: "Create a Supabase-compatible project (Postgres database, Auth, REST, Storage, Realtime, Functions). It waits until the project is ready, usually 30 seconds. Use get_project_keys afterwards for the API keys.",
			Schema: schema(P{
				"name":          strMax("Display name, 1 to 64 characters.", 64),
				"ref":           P{"type": "string", "pattern": refPattern, "description": "Optional ref. Default: a random one."},
				"jwt_secret":    P{"type": "string", "minLength": 32, "description": "Optional JWT secret (32+ characters). Set it to keep the keys of a project you move from Supabase cloud."},
				"confirm_email": boolean("Require e-mail confirmation at sign-up. Needs SMTP. Default false."),
				"site_url":      str("Auth site URL."),
				"redirect_urls": str("Comma-separated list of allowed redirect URLs (mobile deep links go here)."),
				"auth_mode":     enumStr("Where Auth runs. Default: the server default.", "builtin", "container"),
			}, "name"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				body := pick(a, "name", "ref", "jwt_secret", "confirm_email", "site_url", "redirect_urls", "auth_mode")
				if s := a.Str("jwt_secret"); s != "" {
					e.Mask.Add(s)
				}
				var out any
				if err := e.admin(ctx, "POST", "/projects?wait=true", body, &out); err != nil {
					return nil, err
				}
				return out, nil
			},
		},
		{
			Name: "rename_project", Title: "Rename a project", Idempotent: true,
			Description: "Change the display name of a project. The ref and URL stay the same.",
			Schema:      schema(proj(P{"name": strMax("New name, 1 to 64 characters.", 64)}), "project", "name"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "PATCH", "/projects/"+esc(ref), map[string]any{"name": a.Str("name")}, &out)
			},
		},
		{
			Name: "start_project", Title: "Start a project", Idempotent: true, Timeout: 3 * time.Minute,
			Description: "Start the containers of a stopped project.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				return simplePost(ctx, e, a, "/start", "started")
			},
		},
		{
			Name: "stop_project", Title: "Stop a project", Idempotent: true, Timeout: 3 * time.Minute,
			Description: "Stop the containers of a project. Its apps get errors until start_project runs. Data stays.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				return simplePost(ctx, e, a, "/stop", "stopped")
			},
		},
		{
			Name: "delete_project", Title: "Delete a project", Destructive: true, Timeout: 10 * time.Minute,
			Description: "Delete a project: its database, files and containers. A backup is taken first (backup_first, default true) and kept. Needs confirm=true and confirm_ref equal to the project ref.",
			Schema: schema(proj(with(confirmProps("the project ref"), P{
				"backup_first": boolean("Take a backup before the delete. Default true."),
			})), "project", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "delete_project"); err != nil {
					return nil, err
				}
				res := map[string]any{"ref": ref}
				if a.BoolOr("backup_first", true) {
					var b map[string]any
					if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+"/backups?kind=pre-delete", nil, &b); err != nil {
						return nil, errf("the backup before the delete failed, so nothing was deleted: %v", err)
					}
					res["backup"] = pick(b, "id", "size", "created_at")
				}
				if err := e.admin(ctx, "DELETE", "/projects/"+esc(ref)+"?confirm="+esc(ref), nil, nil); err != nil {
					return nil, err
				}
				res["deleted"] = true
				return res, nil
			},
		},
		{
			Name: "get_project_keys", Title: "Get project API keys", ReadOnly: true, Idempotent: true,
			Description: "Return the project URL and the anon (public) key, which an app needs. include_secret=true also returns service_role_key and jwt_secret, but only when the server runs with KILERSTACK_MCP_ALLOW_SECRETS=1; otherwise the call explains that they stay hidden.",
			Schema:      schema(proj(P{"include_secret": boolean("Also return service_role_key and jwt_secret (needs KILERSTACK_MCP_ALLOW_SECRETS=1).")}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				want := a.Bool("include_secret")
				if want && !e.AllowSecrets {
					return nil, errf("service_role_key and jwt_secret stay hidden. Start the MCP server with KILERSTACK_MCP_ALLOW_SECRETS=1 to return them. The anon key does not need it: call again without include_secret.")
				}
				q := url.Values{}
				if want {
					q.Set("secret", "true")
				}
				var k map[string]any
				if err := e.get(ctx, "/projects/"+esc(ref)+"/keys", q, &k); err != nil {
					return nil, err
				}
				rememberKeys(e, k)
				if !want {
					return pick(k, "ref", "url", "anon_key"), nil
				}
				return &Output{Value: pick(k, "ref", "url", "anon_key", "service_role_key", "jwt_secret"), NoMask: true}, nil
			},
		},
		{
			Name: "rotate_keys", Title: "Rotate project keys", Destructive: true,
			Description: "Make a new JWT secret and new API keys. Every user session ends and every app that holds the old keys stops working. Returns the new anon key only. Needs confirm=true and confirm_ref equal to the project ref.",
			Schema:      schema(proj(confirmProps("the project ref")), "project", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "rotate_keys"); err != nil {
					return nil, err
				}
				var k map[string]any
				if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+"/rotate-keys", nil, &k); err != nil {
					return nil, err
				}
				rememberKeys(e, k)
				out := pick(k, "ref", "anon_key")
				out["note"] = "The service_role key changed too and stays hidden. Update every app that uses the old keys."
				return out, nil
			},
		},
		{
			Name: "set_auth_mode", Title: "Set the Auth mode", Idempotent: true, Timeout: 3 * time.Minute,
			Description: "Choose where Auth (GoTrue) runs for a project: 'builtin' (inside the kilerstack process, less memory) or 'container' (one Docker container). 'default' follows the server setting. Users and sessions stay.",
			Schema:      schema(proj(P{"mode": enumStr("Auth mode.", "builtin", "container", "default")}), "project", "mode"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/auth-mode", map[string]any{"mode": a.Str("mode")}, &out)
			},
		},
		{
			Name: "project_health", Title: "Project health", ReadOnly: true, Idempotent: true,
			Description: "Show the health of a project's services (status, memory per service).",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/health", nil, &out)
			},
		},
		{
			Name: "get_project_env", Title: "Get Auth or REST settings", ReadOnly: true, Idempotent: true,
			Description: "List the environment settings of a project's Auth (GoTrue) or REST (PostgREST) service. Secret values are never returned. For Edge Function secrets use list_function_secrets.",
			Schema:      schema(proj(P{"scope": enumStr("Which service.", "auth", "rest")}), "project", "scope"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/env/"+esc(a.Str("scope")), nil, &out)
			},
		},
		{
			Name: "set_project_env", Title: "Change Auth or REST settings", Idempotent: true, Timeout: 3 * time.Minute,
			Description: "Set and delete environment settings of a project's Auth (GoTrue, GOTRUE_*) or REST (PostgREST, PGRST_*) service. The service restarts once. Values are written as given and are not echoed back.",
			Schema: schema(proj(P{
				"scope":  enumStr("Which service.", "auth", "rest"),
				"set":    stringMap("Settings to set, name to value."),
				"delete": strList("Names to delete."),
			}), "project", "scope"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				for _, v := range a.Map("set") {
					if s, ok := v.(string); ok {
						e.Mask.Add(s)
					}
				}
				body := pick(a, "set", "delete")
				if err := e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/env/"+esc(a.Str("scope")), body, nil); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "scope": a.Str("scope")}, nil
			},
		},
	}
}

// simplePost calls POST /projects/{ref}<suffix> and reports a status word.
func simplePost(ctx context.Context, e *Env, a Args, suffix, word string) (any, error) {
	ref, err := a.Project()
	if err != nil {
		return nil, err
	}
	if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+suffix, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"ref": ref, "status": word}, nil
}

// rememberKeys teaches the masker the secrets of a keys answer.
func rememberKeys(e *Env, k map[string]any) {
	for _, f := range []string{"service_role_key", "jwt_secret"} {
		if s, ok := k[f].(string); ok {
			e.Mask.Add(s)
		}
	}
}
