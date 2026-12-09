package functions

// Admin routes that the panel screens use (Overview, Code, Test, Secrets).
//
//	GET  /api/admin/projects/{ref}/functions/{slug}/metrics        ?range=15m|1h|3h|1d
//	GET  /api/admin/projects/{ref}/functions/{slug}/files          source tree of one function (read only)
//	GET  /api/admin/projects/{ref}/functions/{slug}/file           ?path=<slug>/index.ts
//	GET  /api/admin/projects/{ref}/functions/{slug}/download       ?format=tar.gz|zip
//	POST /api/admin/projects/{ref}/functions/{slug}/invoke         {method, path, query, headers, body, auth, user_id}
//	GET  /api/admin/projects/{ref}/functions/secrets/meta          name, SHA-256 digest (12 hex), update time; never the value
func init() {
	route("GET /api/admin/projects/{ref}/functions/{slug}/metrics", (*Service).apiMetrics)
	route("GET /api/admin/projects/{ref}/functions/{slug}/invocations", (*Service).apiInvocations)
	route("GET /api/admin/projects/{ref}/functions/{slug}/files", (*Service).apiFiles)
	route("GET /api/admin/projects/{ref}/functions/{slug}/file", (*Service).apiFile)
	route("GET /api/admin/projects/{ref}/functions/{slug}/download", (*Service).apiDownload)
	route("POST /api/admin/projects/{ref}/functions/{slug}/invoke", (*Service).apiInvoke)
	route("GET /api/admin/projects/{ref}/functions/secrets/meta", (*Service).apiSecretsMeta)
}
