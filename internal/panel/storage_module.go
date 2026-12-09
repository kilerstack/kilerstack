package panel

// Module Storage. Owner prefix: storage_*.
//
//	storage_files.go     bucket list, file explorer, preview sheet
//	storage_buckets.go   bucket dialogs (create, edit, empty, delete)
//	storage_ops.go       upload, download, folder, move, delete, signed URL
//	storage_settings.go  global file size limit
//	storage_policies.go  policies on storage.objects and storage.buckets
//	templates/storage_*.html, templates/shared_storage.html, static/storage.css, static/storage.js

func init() {
	RegisterIcon("image", `<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="9" cy="10" r="1.6"/><path d="M21 16l-5-5-8 8"/>`)
	RegisterIcon("film", `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M8 4v16M16 4v16M3 9h5M3 15h5M16 9h5M16 15h5"/>`)
	RegisterIcon("music", `<path d="M9 18V6l11-2v12"/><circle cx="6.5" cy="18" r="2.5"/><circle cx="17.5" cy="16" r="2.5"/>`)
	RegisterIcon("code", `<path d="M8 7l-5 5 5 5M16 7l5 5-5 5M14 4l-4 16"/>`)
	RegisterIcon("move", `<path d="M12 3v18M3 12h18M8 7l4-4 4 4M8 17l4 4 4-4M7 8l-4 4 4 4M17 8l4 4-4 4"/>`)
	RegisterIcon("link", `<path d="M10 14a4 4 0 005.7 0l3-3a4 4 0 00-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 00-5.7 0l-3 3a4 4 0 005.7 5.7l1-1"/>`)
	RegisterIcon("globe", `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.7 3.8 5.7 3.8 9s-1.3 6.3-3.8 9c-2.5-2.7-3.8-5.7-3.8-9S9.5 5.7 12 3z"/>`)
	RegisterScript("storage.js")

	RegisterModule(Module{
		ID: "storage", Label: "Storage", Icon: "storage", Order: 130, Key: "s", Path: "/projects/{ref}/storage",
		Sidebar: []Group{
			{Title: "Manage", Items: []Item{{Label: "Buckets", Path: "/projects/{ref}/storage"}}},
			{Title: "Configuration", Items: []Item{
				{Label: "Policies", Path: "/projects/{ref}/storage/policies"},
				{Label: "Settings", Path: "/projects/{ref}/storage/settings"},
			}},
		},
	})
	RegisterCommand(Command{ID: "storage:new-bucket", Label: "Storage: New bucket", Group: "Actions", Path: "/projects/{ref}/storage?newbucket=1", Project: true})
	RegisterRoutes(func(r *Router) {
		p := r.P
		const s = "/projects/{ref}/storage"
		r.Proj("GET "+s, p.storagePage)
		r.Proj("GET "+s+"/buckets/{bucket}", p.storagePage)
		r.Proj("GET "+s+"/settings", p.storageSettingsPage)
		r.Proj("POST "+s+"/settings", p.storageSettingsSave)
		r.Proj("GET "+s+"/policies", p.storagePoliciesPage)
		r.Proj("POST "+s+"/policies", p.storagePolicyCreate)
		r.Proj("GET "+s+"/policies/_apply", p.storagePolicyApplyDialog)
		r.Proj("GET "+s+"/policies/_drop", p.storagePolicyDropDialog)
		r.Proj("POST "+s+"/policies/drop", p.storagePolicyDrop)
		r.Proj("GET "+s+"/_bucket", p.bucketDialog)
		r.Proj("POST "+s+"/_bucket", p.bucketSave)
		r.Proj("GET "+s+"/buckets/{bucket}/_edit", p.bucketDialog)
		r.Proj("GET "+s+"/buckets/{bucket}/_danger", p.bucketDangerDialog)
		r.Proj("POST "+s+"/buckets/{bucket}/danger", p.bucketDanger)
		r.Proj("GET "+s+"/buckets/{bucket}/_delete", p.fileDeleteDialog)
		r.Proj("POST "+s+"/buckets/{bucket}/delete", p.fileDelete)
		r.Proj("GET "+s+"/buckets/{bucket}/_bulk-delete", p.bulkDeleteDialog)
		r.Proj("POST "+s+"/buckets/{bucket}/bulk-delete", p.bulkDelete)
		r.Proj("GET "+s+"/buckets/{bucket}/_dl", p.fileDownload)
		r.Proj("POST "+s+"/buckets/{bucket}/upload", p.fileUpload)
		r.Proj("GET "+s+"/buckets/{bucket}/_folder", p.folderDialog)
		r.Proj("POST "+s+"/buckets/{bucket}/folder", p.folderOpen)
		r.Proj("GET "+s+"/buckets/{bucket}/_move", p.moveDialog)
		r.Proj("POST "+s+"/buckets/{bucket}/move", p.moveSave)
		r.Proj("GET "+s+"/buckets/{bucket}/_sign", p.signDialog)
		r.Proj("GET "+s+"/buckets/{bucket}/_url", p.fileURL)
	})
}
