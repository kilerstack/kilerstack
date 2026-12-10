# internal/storage

Supabase Storage API subset, written in Go. Served at `/storage/v1/*` through the gateway.

## Request flow

1. The gateway resolves the project and checks the apikey. Public objects and signed URLs skip the apikey.
2. The handler reads `Authorization`, verifies it with the project JWT secret (HS256, exp required)
   and picks the role: `anon`, `authenticated` or `service_role`. Any other role is refused.
3. One transaction per call: `set_config('role', ...)`, `request.jwt.claims`, `request.jwt.claim.sub`.
   RLS policies on `storage.objects` and `storage.buckets` decide, as on Supabase.
4. The pool connects as `supabase_storage_admin` (owner of the tables, no RLS). Lookups that kilerstack itself must
   make (bucket limits, public flag, signed URLs) use that connection without a role.

## Endpoints

| Route | Notes |
|---|---|
| `GET/POST /bucket`, `GET/PUT/DELETE /bucket/{id}`, `POST /bucket/{id}/empty` | RLS on `storage.buckets` |
| `POST/PUT /object/{bucket}/{path}` | multipart (Blob) or raw body; `x-upsert: true`; PUT always replaces |
| `GET/HEAD /object/{bucket}/{path}`, `/object/authenticated/...` | RLS select; Range, ETag, `?download=` |
| `GET/HEAD /object/public/...` | public bucket, no credentials |
| `GET /object/info/...` | metadata |
| `DELETE /object/{bucket}` `{prefixes}`, `DELETE /object/{bucket}/{path}` | RLS delete |
| `POST /object/list/{bucket}` | folders first, then files; prefix, search, sortBy, limit, offset |
| `POST /object/move`, `POST /object/copy` | `bucketId`, `sourceKey`, `destinationKey`, `destinationBucket` |
| `POST /object/sign/{bucket}/{path}`, `POST /object/sign/{bucket}`, `GET /object/sign/...?token=` | token signed with the project JWT secret |
| `POST /object/upload/sign/...`, `PUT /object/upload/sign/...?token=` | signed upload |
| `GET /render/image/public/...`, `/render/image/authenticated/...`, `/render/image/sign/...?token=` | image transform (`width`, `height`, `resize` cover/contain/fill, `quality`); see `transform.go` |
| `POST /object/sign/{bucket}/{path}` with `transform` | signed URL for a transformed image; the options are in the token |
| `OPTIONS/POST /upload/resumable`, `HEAD/PATCH/DELETE /upload/resumable/<id>` | TUS 1.0.0 resumable uploads (`tus.go`); RLS is checked at creation and at the last chunk; chunks wait in `<storage>/<ref>/.tus`, 24 h |
| `/s3/*` | 501 |

Signed-URL tokens carry `url`, `kind` (download or upload) and `exp`, and no `role`. The gateway never accepts them as an API key.

## Files on disk

`$KILERSTACK_DATA_DIR/storage/<ref>/<bucket>/<version>`. `<version>` is a random UUID kept in `storage.objects.version`.
Object names live only in the database, so a name cannot touch the file system (no traversal, no `a` vs `a/b` clash,
no case-folding clash on macOS). Uploads stream into `<ref>/.tmp/`, then rename into place. An upsert writes a new
version and deletes the old file after the commit. A copy is a hard link (files never change after the write).
Deleting a project removes `storage/<ref>`.

## Limits

- Global file size: `KILERSTACK_STORAGE_FILE_SIZE_LIMIT` (default 50MB). A bucket `file_size_limit` may be lower, not higher.
- Project quota: `KILERSTACK_STORAGE_QUOTA_MB` (default none), or `STORAGE_QUOTA_MB` per project. See `docs/ops.md`.
- Bucket `allowed_mime_types` accepts `type/subtype` and `type/*`.
- Bucket id: 1-100 chars, `A-Za-z0-9_ .-`, first char not `.` or `-`. Object name: 1-1024 bytes, no empty, `.` or `..` segments.
- HTML, SVG and XML downloads carry `Content-Security-Policy: sandbox`. All downloads carry `nosniff`.

## Panel API (`internal/admin/storage.go`)

All under `/api/admin/projects/{ref}/storage/buckets`, run as `service_role`:
`GET` (list with object count and bytes), `POST`, `PUT /{bucket}`, `DELETE /{bucket}`, `POST /{bucket}/empty`,
`GET /{bucket}/objects?prefix=`, `POST /{bucket}/objects?path=` (raw body), `GET|DELETE /{bucket}/object?path=`.

More panel routes (`internal/admin/storage_panel.go`; the logic is in `internal/storage/admin_panel_*.go`):

| Route | What |
|---|---|
| `GET\|PUT /storage/settings` | Global file size limit (`max_file_bytes`, 1 KB to 5 GB). The stored value wins over `KILERSTACK_STORAGE_FILE_SIZE_LIMIT` and applies at once. Table `storage_settings` in the meta DB. |
| `POST /storage/buckets/{bucket}/sign` `{path, expires_in}` | Signed download URL for an object (also private buckets). |
| `POST /storage/buckets/{bucket}/move` `{from, to, to_bucket, folder}` | Rename or move one object, or a whole folder (max 5000 objects). Works across buckets. |
| `POST /storage/buckets/{bucket}/remove` `{paths, folders}` | Delete objects and folders in one call (max 1000 items). |
| `GET /storage/buckets/{bucket}/object-head?path=&max=` | Metadata and the first bytes as text (binary files give no text). |
| `GET\|POST\|DELETE /storage/policies` | Policies on `storage.objects` and `storage.buckets`. POST takes `{template, bucket}` or `{table, name, behavior, command, roles, using, check}`; `?dry=true` returns the SQL without running it. Expressions cannot hold `;` or comments. |
