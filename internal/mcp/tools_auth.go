package mcp

import (
	"context"
	"encoding/json"
)

func userIDProp() P {
	return P{"type": "string", "pattern": `^[0-9a-fA-F-]{36}$`, "description": "User id (UUID) from list_users."}
}

func authTools() []*Tool {
	return []*Tool{
		{
			Name: "list_users", Title: "List Auth users", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "List and search the Auth users of a project: id, e-mail, phone, providers, confirmed flag, last sign-in, ban state.",
			Schema: schema(proj(P{
				"q":        str("Search text."),
				"field":    enumStr("Which field q searches. Default unified.", "unified", "email", "id", "phone"),
				"sort":     enumStr("Sort column.", "created_at", "last_sign_in_at", "email", "id"),
				"dir":      enumStr("Sort direction.", "asc", "desc"),
				"page":     integer("Page, from 1.", 1, 1_000_000),
				"per_page": integer("Rows per page, default 50.", 1, 200),
			}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/auth/users", query(a, "q", "field", "sort", "dir", "page", "per_page"), &out)
			},
		},
		{
			Name: "get_user", Title: "Get an Auth user", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "Show one user with identities and sessions.",
			Schema:      schema(proj(P{"user_id": userIDProp()}), "project", "user_id"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/auth/users/"+esc(a.Str("user_id")), nil, &out)
			},
		},
		{
			Name: "create_user", Title: "Create an Auth user",
			Description: "Create a user with e-mail and password. auto_confirm (default true) marks the e-mail as confirmed, so the user can sign in at once. The password is never returned.",
			Schema: schema(proj(P{
				"email":        str("E-mail address."),
				"password":     P{"type": "string", "minLength": 6, "description": "Password, at least 6 characters."},
				"auto_confirm": boolean("Confirm the e-mail now. Default true."),
			}), "project", "email", "password"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				e.Mask.Add(a.Str("password"))
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/auth/users", pick(a, "email", "password", "auto_confirm"), &out)
			},
		},
		{
			Name: "invite_user", Title: "Invite a user by e-mail",
			Description: "Send an invitation mail. Needs SMTP configured for the project (or the server default).",
			Schema:      schema(proj(P{"email": str("E-mail address.")}), "project", "email"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/auth/invite", pick(a, "email"), &out)
			},
		},
		{
			Name: "delete_user", Title: "Delete an Auth user", Destructive: true,
			Description: "Delete a user and the rows that depend on it. Needs confirm=true and confirm_ref equal to the project ref.",
			Schema:      schema(proj(with(confirmProps("the project ref"), P{"user_id": userIDProp()})), "project", "user_id", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "delete_user"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/projects/"+esc(ref)+"/auth/users/"+esc(a.Str("user_id")), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": a.Str("user_id")}, nil
			},
		},
		{
			Name: "ban_user", Title: "Ban or unban a user", Idempotent: true,
			Description: "Block a user from signing in for a number of hours, or lift the ban with duration=none.",
			Schema: schema(proj(P{
				"user_id":  userIDProp(),
				"duration": P{"type": "string", "pattern": `^(none|[0-9]{1,6}h)$`, "description": `"none" to unban, or hours such as "720h".`},
			}), "project", "user_id", "duration"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/auth/users/"+esc(a.Str("user_id"))+"/ban", map[string]any{"duration": a.Str("duration")}, &out)
			},
		},
		{
			Name: "send_recovery_email", Title: "Send a password reset mail",
			Description: "Send the password reset mail to a user. Needs SMTP.",
			Schema:      schema(proj(P{"user_id": userIDProp()}), "project", "user_id"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/auth/users/"+esc(a.Str("user_id"))+"/recover", nil, &out)
			},
		},
		{
			Name: "sign_out_user", Title: "End all sessions of a user", Idempotent: true,
			Description: "End every session of a user. The user must sign in again once the access token expires.",
			Schema:      schema(proj(P{"user_id": userIDProp()}), "project", "user_id"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+"/auth/users/"+esc(a.Str("user_id"))+"/signout", nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"signed_out": a.Str("user_id")}, nil
			},
		},
		{
			Name: "auth_audit_logs", Title: "Auth audit log", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "List the Auth audit log entries (sign-ins, sign-ups, token refreshes, admin actions).",
			Schema:      schema(proj(P{"page": integer("Page, from 1.", 1, 1_000_000), "per_page": integer("Rows per page.", 1, 200)}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/auth/audit-logs", query(a, "page", "per_page"), &out)
			},
		},
		{
			Name: "generate_link", Title: "Generate an Auth link", Destructive: true,
			Description: "Create a one-time Auth link for a user (magic link, password recovery, sign-up or invite) WITHOUT sending a mail. Whoever opens a magic link or recovery link signs in as that user, so the call needs confirm=true and confirm_ref equal to the project ref. The server uses the project's service_role key internally; the key is never shown.",
			Schema: schema(proj(with(confirmProps("the project ref"), P{
				"type":        enumStr("Link type.", "magiclink", "recovery", "signup", "invite"),
				"email":       str("E-mail of the user."),
				"password":    P{"type": "string", "minLength": 6, "description": "Only for type=signup: the new user's password."},
				"redirect_to": str("URL the link ends on. It must be in the project's redirect allow-list."),
			})), "project", "type", "email", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "generate_link"); err != nil {
					return nil, err
				}
				if a.Str("type") == "signup" && a.Str("password") == "" {
					return nil, errf("type=signup needs a password")
				}
				if pw := a.Str("password"); pw != "" {
					e.Mask.Add(pw)
				}
				// The admin API has no route for this: call the project's GoTrue
				// through the gateway with the service_role key.
				var k map[string]any
				if err := e.get(ctx, "/projects/"+esc(ref)+"/keys", nil, &k); err != nil {
					return nil, err
				}
				rememberKeys(e, k)
				svc, _ := k["service_role_key"].(string)
				if svc == "" {
					return nil, errf("the server did not return a service_role key for this project")
				}
				body, _ := json.Marshal(pick(a, "type", "email", "password", "redirect_to"))
				resp, err := e.API.Do(ctx, Request{
					Method: "POST", Path: "/p/" + esc(ref) + "/auth/v1/admin/generate_link",
					Header: map[string]string{"Content-Type": "application/json", "apikey": svc, "Authorization": "Bearer " + svc},
					Body:   body,
				})
				if err != nil {
					return nil, err
				}
				if resp.Status >= 400 {
					return nil, apiError(resp)
				}
				var out map[string]any
				if err := json.Unmarshal(resp.Body, &out); err != nil {
					return nil, errf("the server sent an answer that is not JSON")
				}
				// Whitelist: the link and the codes are the point, nothing else.
				res := pick(out, "action_link", "email_otp", "hashed_token", "verification_type", "redirect_to")
				if id, ok := out["id"]; ok {
					res["user_id"] = id
				}
				return &Output{Value: res, Relaxed: true}, nil
			},
		},
	}
}
