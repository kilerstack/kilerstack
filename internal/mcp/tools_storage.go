package mcp

import (
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

func bucketProp() P {
	return P{"type": "string", "minLength": 1, "maxLength": 100, "description": "Bucket id (list with list_buckets)."}
}

var sizeLimitProp = P{"type": []any{"integer", "string"}, "description": "Largest file in bytes, or text like \"50MB\". null/omitted: the server limit."}

func storageTools() []*Tool {
	return []*Tool{
		{
			Name: "list_buckets", Title: "List Storage buckets", ReadOnly: true, Idempotent: true,
			Description: "List the Storage buckets of a project with public flag, size limit, allowed types, object count and size.",
			Schema:      schema(proj(nil), "project"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/storage/buckets", nil, &out)
			},
		},
		{
			Name: "create_bucket", Title: "Create a bucket",
			Description: "Create a Storage bucket. public=true lets anyone read objects by URL. Access for other users is set with RLS policies on storage.objects (see run_sql).",
			Schema: schema(proj(P{
				"id":                 P{"type": "string", "minLength": 1, "maxLength": 100, "description": "Bucket id (also its name)."},
				"public":             boolean("Public bucket. Default false."),
				"file_size_limit":    sizeLimitProp,
				"allowed_mime_types": strList("Allowed content types, for example [\"image/png\"]. Empty: all."),
			}), "project", "id"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.admin(ctx, "POST", "/projects/"+esc(ref)+"/storage/buckets", pick(a, "id", "public", "file_size_limit", "allowed_mime_types"), &out)
			},
		},
		{
			Name: "update_bucket", Title: "Update a bucket", Idempotent: true,
			Description: "Change the public flag, size limit or allowed types of a bucket. Only the fields you send change.",
			Schema: schema(proj(P{
				"bucket":             bucketProp(),
				"public":             boolean("Public bucket."),
				"file_size_limit":    sizeLimitProp,
				"allowed_mime_types": strList("Allowed content types."),
			}), "project", "bucket"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "PUT", "/projects/"+esc(ref)+"/storage/buckets/"+esc(a.Str("bucket")),
					pick(a, "public", "file_size_limit", "allowed_mime_types"), nil); err != nil {
					return nil, err
				}
				return map[string]any{"updated": a.Str("bucket")}, nil
			},
		},
		{
			Name: "empty_bucket", Title: "Empty a bucket", Destructive: true, Idempotent: true, Timeout: 5 * time.Minute,
			Description: "Delete every object in a bucket. The bucket stays. Needs confirm=true and confirm_ref equal to the project ref.",
			Schema:      schema(proj(with(confirmProps("the project ref"), P{"bucket": bucketProp()})), "project", "bucket", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "empty_bucket"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "POST", "/projects/"+esc(ref)+"/storage/buckets/"+esc(a.Str("bucket"))+"/empty", nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"emptied": a.Str("bucket")}, nil
			},
		},
		{
			Name: "delete_bucket", Title: "Delete a bucket", Destructive: true,
			Description: "Delete a bucket. It must be empty (use empty_bucket first). Needs confirm=true and confirm_ref equal to the project ref.",
			Schema:      schema(proj(with(confirmProps("the project ref"), P{"bucket": bucketProp()})), "project", "bucket", "confirm", "confirm_ref"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirm(a, ref, "delete_bucket"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/projects/"+esc(ref)+"/storage/buckets/"+esc(a.Str("bucket")), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": a.Str("bucket")}, nil
			},
		},
		{
			Name: "list_objects", Title: "List objects", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "List the files and folders under a prefix in a bucket (names, sizes, content types, times).",
			Schema: schema(proj(P{
				"bucket": bucketProp(),
				"prefix": str("Folder prefix, for example avatars/. Default: the root."),
				"limit":  integer("Entries, default 100.", 1, 1000),
				"offset": integer("Skip this many entries.", 0, 1_000_000),
				"search": str("Only names that contain this text."),
				"sort":   enumStr("Sort column.", "name", "created_at", "updated_at", "last_accessed_at"),
				"order":  enumStr("Sort order.", "asc", "desc"),
			}), "project", "bucket"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				var out any
				return out, e.get(ctx, "/projects/"+esc(ref)+"/storage/buckets/"+esc(a.Str("bucket"))+"/objects",
					query(a, "prefix", "limit", "offset", "search", "sort", "order"), &out)
			},
		},
		{
			Name: "get_object", Title: "Read an object", ReadOnly: true, Idempotent: true, Untrusted: true,
			Description: "Read a file from a bucket. Text files return their text (first 256 KB). Binary files return only size and content type.",
			Schema:      schema(proj(P{"bucket": bucketProp(), "path": str("Object path inside the bucket, for example avatars/me.png.")}), "project", "bucket", "path"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				const maxRead = 256 << 10
				resp, err := e.API.Do(ctx, Request{
					Method: "GET",
					Path: adminPrefix + "/projects/" + esc(ref) + "/storage/buckets/" + esc(a.Str("bucket")) + "/object?" +
						url.Values{"path": {a.Str("path")}}.Encode(),
					Header: map[string]string{"Range": "bytes=0-" + itoa(maxRead-1)},
				})
				if err != nil {
					return nil, err
				}
				if resp.Status >= 400 {
					return nil, apiError(resp)
				}
				body := resp.Body
				out := map[string]any{"path": a.Str("path"), "content_type": resp.ContentType}
				truncated := len(body) > maxRead
				if truncated {
					body = body[:maxRead]
				}
				for len(body) > 0 && !utf8.Valid(body) && truncated {
					body = body[:len(body)-1]
				}
				if utf8.Valid(body) && !strings.ContainsRune(string(body), 0) {
					out["text"] = string(body)
					out["truncated"] = truncated
				} else {
					out["binary"] = true
					out["bytes_read"] = len(body)
					out["note"] = "binary content is not returned as text"
				}
				return out, nil
			},
		},
		{
			Name: "upload_object", Title: "Upload an object", Idempotent: true, Destructive: true, Timeout: 2 * time.Minute,
			Description: "Upload a file to a bucket. Send text in 'content' or binary data as base64 in 'content_base64' (up to 5 MB). upsert=true replaces an existing object; the default fails if the path exists.",
			Schema: schema(proj(P{
				"bucket":         bucketProp(),
				"path":           str("Object path inside the bucket."),
				"content":        strMax("File text.", 5<<20),
				"content_base64": strMax("File bytes, base64.", 7<<20),
				"content_type":   str("Content type, for example image/png. Default: from the file name."),
				"upsert":         boolean("Replace an existing object."),
			}), "project", "bucket", "path"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if a.Has("content") == a.Has("content_base64") {
					return nil, errf("send exactly one of content and content_base64")
				}
				data := []byte(a.Str("content"))
				if a.Has("content_base64") {
					data, err = base64.StdEncoding.DecodeString(a.Str("content_base64"))
					if err != nil {
						return nil, errf("content_base64 is not valid base64")
					}
				}
				if len(data) > 5<<20 {
					return nil, errf("the file is larger than 5 MB")
				}
				q := url.Values{"path": {a.Str("path")}}
				if a.Bool("upsert") {
					q.Set("upsert", "true")
				}
				h := map[string]string{}
				if ct := a.Str("content_type"); ct != "" {
					h["Content-Type"] = ct
				}
				var out any
				err = e.send(ctx, Request{
					Method: "POST", Path: adminPrefix + "/projects/" + esc(ref) + "/storage/buckets/" + esc(a.Str("bucket")) + "/objects?" + q.Encode(),
					Header: h, Body: data,
				}, &out)
				return out, err
			},
		},
		{
			Name: "delete_object", Title: "Delete an object", Destructive: true,
			Description: "Delete one object from a bucket. Needs confirm=true.",
			Schema:      schema(proj(P{"bucket": bucketProp(), "path": str("Object path."), "confirm": boolean("Must be true.")}), "project", "bucket", "path", "confirm"),
			Handler: func(ctx context.Context, e *Env, a Args) (any, error) {
				ref, err := a.Project()
				if err != nil {
					return nil, err
				}
				if err := confirmOnly(a, "delete_object"); err != nil {
					return nil, err
				}
				if err := e.admin(ctx, "DELETE", "/projects/"+esc(ref)+"/storage/buckets/"+esc(a.Str("bucket"))+"/object?"+url.Values{"path": {a.Str("path")}}.Encode(), nil, nil); err != nil {
					return nil, err
				}
				return map[string]any{"deleted": a.Str("path")}, nil
			},
		},
	}
}
