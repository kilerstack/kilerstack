package mcp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

var slugRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)

const slugPattern = `^[A-Za-z][A-Za-z0-9_-]{0,62}$`

func slugProp() P {
	return P{"type": "string", "pattern": slugPattern, "description": "Function slug (letters, digits, - and _; starts with a letter)."}
}

func fileList(desc string) P {
	return P{"type": "array", "description": desc, "maxItems": 200, "items": objectOf("One source file.", P{
		"path":    strMax("Path inside the folder, for example index.ts or lib/util.ts. No leading slash, no '..'.", 200),
		"content": strMax("File text.", 2_000_000),
	}, "path", "content")}
}

func functionTools() []*Tool {
	return []*Tool{
		{
			Name: "list_functions", Title: "List Edge Functions", ReadOnly: true, Idempotent: true,
			Description: "List the Edge Functions of a project: slug, version, verify_jwt, deploy time and URL.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions", nil, &out)
			},
		},
		{
			Name: "deploy_function", Title: "Deploy an Edge Function", Idempotent: true, Destructive: true, Timeout: 3 * time.Minute,
			Description: "Deploy one Edge Function (Deno, TypeScript or JavaScript) from source text. 'files' must contain index.ts (or index.js). Use Deno.serve(handler) and read keys from Deno.env (SUPABASE_URL, SUPABASE_ANON_KEY, SUPABASE_SERVICE_ROLE_KEY). 'shared_files' go to the project-wide _shared folder. A deploy replaces the earlier version of the same slug. verify_jwt (default true) makes the gateway reject calls without a valid JWT.",
			Schema: schema(proj(P{
				"slug":         slugProp(),
				"files":        fileList("Files of the function; one must be index.ts, index.tsx, index.js, index.jsx or index.mjs."),
				"shared_files": fileList("Optional files for the shared _shared folder (imports like ../_shared/cors.ts). They replace the files already there."),
				"verify_jwt":   boolean("Require a valid JWT on calls. Default true."),
			}), "project", "slug", "files"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				slug := a.Str("slug")
				if !slugRe.MatchString(slug) {
					return nil, errf("slug %q is not valid", slug)
				}
				archive, err := buildFunctionArchive(slug, a.List("files"), a.List("shared_files"))
				if err != nil {
					return nil, err
				}
				q := url.Values{"only": {slug}}
				if !a.BoolOr("verify_jwt", true) {
					q.Set("no_verify_jwt", slug)
				}
				var out any
				err = e.send(ctx, Request{
					Method: "POST", Path: adminPrefix + "/projects/" + esc(ref) + "/functions?" + q.Encode(),
					Header: map[string]string{"Content-Type": "application/gzip"}, Body: archive,
				}, &out)
				return out, err
			},
		},
		{
			Name: "set_function_verify_jwt", Title: "Set verify_jwt of a function", Idempotent: true,
			Description: "Turn JWT verification on or off for a deployed function, without a new deploy.",
			Schema:      schema(proj(P{"slug": slugProp(), "verify_jwt": boolean("true: calls need a valid JWT.")}), "project", "slug", "verify_jwt"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "PATCH", "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug")), map[string]any{"verify_jwt": a.Bool("verify_jwt")}, &out)
			},
		},
		{
			Name: "delete_function", Title: "Delete an Edge Function", Destructive: true,
			Description: "Delete a deployed function and its files. Needs confirm=true.",
			Schema:      schema(proj(P{"slug": slugProp(), "confirm": boolean("Must be true.")}), "project", "slug", "confirm"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirmOnly(a, "delete_function"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug")), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": a.Str("slug")}, nil
			},
		},
		{
			Name: "invoke_function", Title: "Invoke an Edge Function", Untrusted: true, Destructive: true, OpenWorld: true, Timeout: 2 * time.Minute,
			Description: "Call a deployed function through the project's gateway and return status, time, headers and body (body capped at 512 KB). The server adds the credentials: auth=anon (default), service (service_role), user (needs user_id) or none. The function may have side effects.",
			Schema: schema(proj(P{
				"slug":    slugProp(),
				"method":  enumStr("HTTP method. Default POST.", "GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"),
				"path":    str("Path after the function name, for example /items/1."),
				"query":   str("Raw query string without '?'."),
				"body":    strMax("Request body text (JSON as text).", 1<<20),
				"headers": P{"type": "array", "description": "Extra request headers.", "maxItems": 30, "items": objectOf("Header.", P{"name": str("Header name."), "value": str("Header value.")}, "name", "value")},
				"auth":    enumStr("Which credentials the call carries.", "anon", "service", "user", "none"),
				"user_id": str("UUID of the user, with auth=user."),
			}), "project", "slug"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				body := pick(a, "method", "path", "query", "body", "headers", "auth", "user_id")
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug"))+"/invoke", body, &out)
			},
		},
		{
			Name: "function_logs", Title: "Edge Function logs", ReadOnly: true, Untrusted: true,
			Description: "Last lines of the Edge Functions runtime log. The runtime is shared, so lines of all projects are mixed.",
			Schema:      schema(proj(P{"tail": integer("Number of lines, default 200, max 2000.", 1, 2000)}), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions/logs", query(a, "tail"), &out)
			},
		},
		{
			Name: "function_metrics", Title: "Edge Function metrics", ReadOnly: true, Idempotent: true,
			Description: "Calls, errors and latency of one function over a time range.",
			Schema:      schema(proj(P{"slug": slugProp(), "range": str("Range name: 1h (default), 3h, 24h, 7d.")}), "project", "slug"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug"))+"/metrics", query(a, "range"), &out)
			},
		},
		{
			Name: "list_function_files", Title: "List source files of a function", ReadOnly: true, Idempotent: true,
			Description: "List the stored source files of a deployed function.",
			Schema:      schema(proj(P{"slug": slugProp()}), "project", "slug"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug"))+"/files", nil, &out)
			},
		},
		{
			Name: "read_function_file", Title: "Read a function source file", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "Read the text of one source file of a deployed function (up to 512 KB). Take the path from list_function_files, for example hello/index.ts.",
			Schema:      schema(proj(P{"slug": slugProp(), "path": str("File path as list_function_files shows it.")}), "project", "slug", "path"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions/"+esc(a.Str("slug"))+"/file", url.Values{"path": {a.Str("path")}}, &out)
			},
		},
		{
			Name: "set_function_secrets", Title: "Set Edge Function secrets", Idempotent: true,
			Description: "Set and delete secrets (environment variables) of a project's Edge Functions. Names starting with SUPABASE_ are reserved. Values are never returned. Functions pick the change up on the next call.",
			Schema: schema(proj(P{
				"set":    stringMap("Secrets to set, NAME to value. Values must not be empty."),
				"delete": strList("Names to delete."),
				"functions": strList("Optional: only these functions see the secrets in set. " +
					"Without it a new secret reaches every function that is not isolated, and an existing one keeps its list."),
			}), "project"),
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
				if err := e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/functions/secrets", pick(a, "set", "delete", "functions"), nil); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "set": len(a.Map("set")), "deleted": len(a.List("delete"))}, nil
			},
		},
		{
			Name: "list_function_secrets", Title: "List Edge Function secrets", ReadOnly: true, Idempotent: true,
			Description: "List the NAMES of the secrets of a project's Edge Functions. Values are never returned.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/functions/secrets", nil, &out)
			},
		},
	}
}

// buildFunctionArchive packs the files of one function (and the shared
// files) into the tar.gz layout the deploy route reads:
// <slug>/<path> and _shared/<path>.
func buildFunctionArchive(slug string, files, shared []any) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	seen := map[string]bool{}
	total := 0
	add := func(prefix string, list []any) error {
		for _, f := range list {
			m, _ := f.(map[string]any)
			p, _ := m["path"].(string)
			c, _ := m["content"].(string)
			clean := path.Clean(strings.ReplaceAll(p, "\\", "/"))
			if p == "" || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") || clean == "." || strings.ContainsRune(p, 0) {
				return errf("file path %q is not valid: use a relative path without '..'", p)
			}
			name := prefix + "/" + clean
			if seen[name] {
				return errf("file %q is listed twice", p)
			}
			seen[name] = true
			total += len(c)
			if total > 8<<20 {
				return errf("the files are larger than 8 MB in total")
			}
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}); err != nil {
				return err
			}
			if _, err := tw.Write([]byte(c)); err != nil {
				return err
			}
		}
		return nil
	}
	hasEntry := false
	for _, f := range files {
		m, _ := f.(map[string]any)
		switch m["path"] {
		case "index.ts", "index.tsx", "index.js", "index.jsx", "index.mjs":
			hasEntry = true
		}
	}
	if !hasEntry {
		return nil, errf("files must contain index.ts (or index.tsx, index.js, index.jsx, index.mjs)")
	}
	if err := add(slug, files); err != nil {
		return nil, err
	}
	if err := add("_shared", shared); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
