package panel

// Module Authentication. Owner prefix: auth_* and policies_*.

func init() {
	RegisterModule(Module{
		ID: "auth", Label: "Authentication", Icon: "users", Order: 120, Key: "a", Path: "/projects/{ref}/auth/users",
		Sidebar: []Group{
			{Title: "Manage", Items: []Item{{Label: "Users", Path: "/projects/{ref}/auth/users"}}},
			{Title: "Notifications", Items: []Item{{Label: "Emails", Path: "/projects/{ref}/auth/templates"}}},
			{Title: "Configuration", Items: []Item{
				{Label: "Policies", Path: "/projects/{ref}/auth/policies"},
				{Label: "Sign In / Providers", Path: "/projects/{ref}/auth/providers"},
				{Label: "Sessions", Path: "/projects/{ref}/auth/sessions"},
				{Label: "Rate Limits", Path: "/projects/{ref}/auth/rate-limits"},
				{Label: "Multi-Factor", Path: "/projects/{ref}/auth/mfa"},
				{Label: "URL Configuration", Path: "/projects/{ref}/auth/url-configuration"},
				{Label: "Attack Protection", Path: "/projects/{ref}/auth/protection"},
				{Label: "Auth Hooks", Path: "/projects/{ref}/auth/hooks", Badge: "Beta"},
				{Label: "Audit Logs", Path: "/projects/{ref}/auth/audit-logs"},
			}},
		},
	})
	RegisterRoutes(func(r *Router) {
		p := r.P
		const b = "/projects/{ref}/auth"
		r.Proj("GET "+b, p.authIndex)
		// users
		r.Proj("GET "+b+"/users", p.authUsers)
		r.Proj("GET "+b+"/_add", p.userAddDialog)
		r.Proj("POST "+b+"/users", p.userCreate)
		r.Proj("POST "+b+"/invite", p.userInvite)
		r.Proj("GET "+b+"/users/{id}/_delete", p.userDeleteDialog)
		r.Proj("POST "+b+"/users/{id}/delete", p.userDelete)
		r.Proj("POST "+b+"/users/{id}/signout", p.userSignout)
		r.Proj("GET "+b+"/users/{id}/_ban", p.userBanDialog)
		r.Proj("POST "+b+"/users/{id}/ban", p.userBan)
		r.Proj("GET "+b+"/users/{id}/_recover", p.userRecoverDialog)
		r.Proj("POST "+b+"/users/{id}/recover", p.userRecover)
		// emails and SMTP
		r.Proj("GET "+b+"/templates", p.authTemplatesPage)
		r.Proj("GET "+b+"/templates/{slug}", p.authTemplateEdit)
		r.Proj("POST "+b+"/templates/{slug}", p.authTemplateSave)
		r.Proj("GET "+b+"/templates/{slug}/_reset", p.authTemplateResetDialog)
		r.Proj("POST "+b+"/templates/{slug}/reset", p.authTemplateReset)
		r.Proj("POST "+b+"/templates/{slug}/draft", p.authTemplateDraft)
		r.Proj("GET "+b+"/templates/{slug}/preview", p.authTemplatePreview)
		r.Proj("GET "+b+"/smtp", p.authSMTPPage)
		r.Proj("POST "+b+"/smtp", p.authSMTPSave)
		r.Proj("POST "+b+"/smtp/test", p.authSMTPTest)
		// providers
		r.Proj("GET "+b+"/providers", p.authProvidersPage)
		r.Proj("POST "+b+"/providers/{key}", p.authProviderSave)
		// settings pages and their cards
		r.Proj("POST "+b+"/config/{card}", p.authCardSave)
		r.Proj("GET "+b+"/sessions", p.authCardsPage("sessions", "Sessions", "Control how long people stay signed in.", cSessUser, cSessAccess, cSessRefresh))
		r.Proj("GET "+b+"/rate-limits", p.authCardsPage("rate-limits", "Rate Limits", "Safeguard against bursts of incoming traffic to prevent abuse and maximize stability.", cRates, cIPFwd))
		r.Proj("GET "+b+"/mfa", p.authCardsPage("mfa", "Multi-Factor", "Add a second step to sign-in with an authenticator app.", cMFA))
		r.Proj("GET "+b+"/url-configuration", p.authCardsPage("url-configuration", "URL Configuration", "Configure site URL and redirect URLs for authentication.", cSite))
		r.Proj("GET "+b+"/settings", p.authCardsPage("url-configuration", "URL Configuration", "Configure site URL and redirect URLs for authentication.", cSite)) // old address
		r.Proj("GET "+b+"/protection", p.authCardsPage("protection", "Attack Protection", "Configure security settings to protect your project from attacks.", cCaptcha))
		r.Proj("GET "+b+"/audit-logs", p.authCardsPage("audit-logs", "Audit Logs", "Record what happens in auth, and read the latest entries.", cAudit))
		r.Proj("GET "+b+"/_redirect", p.authRedirectDialog)
		r.Proj("POST "+b+"/redirect-urls/add", p.authRedirectAdd)
		r.Proj("POST "+b+"/redirect-urls/delete", p.authRedirectDelete)
		r.Proj("GET "+b+"/hooks", p.authHooksPage)
		r.Proj("POST "+b+"/hooks/_secret", p.authHookSecret)
		r.Proj("POST "+b+"/hooks/{key}", p.authHookSave)
		// policies
		r.Proj("GET "+b+"/policies", p.authPolicies)
	})
	RegisterCommand(Command{ID: "auth:create-user", Label: "Create user", Group: "Authentication", Path: "/projects/{ref}/auth/users?add=create", Project: true})
	RegisterCommand(Command{ID: "auth:invite-user", Label: "Invite user", Group: "Authentication", Path: "/projects/{ref}/auth/users?add=invite", Project: true})
	RegisterCommand(Command{ID: "auth:new-policy", Label: "Create policy", Group: "Authentication", Path: "/projects/{ref}/auth/policies?new=1", Project: true})
	RegisterCommand(Command{ID: "auth:smtp", Label: "Set up SMTP", Group: "Authentication", Path: "/projects/{ref}/auth/templates?tab=smtp", Project: true})
	RegisterIcon("phone", `<rect x="7" y="2.5" width="10" height="19" rx="2"/><path d="M11 18.5h2"/>`)
	RegisterIcon("globe", `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3z"/>`)
	RegisterIcon("ban", `<circle cx="12" cy="12" r="9"/><path d="M5.6 5.6l12.8 12.8"/>`)
	RegisterIcon("bell", `<path d="M6 16.5V11a6 6 0 0112 0v5.5l1.5 2h-15l1.5-2z"/><path d="M10 21h4"/>`)
	RegisterIcon("table-sm", `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 9.5h18"/>`)
}
