package admin

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// Token scopes, checked on the server for every request of a token (a session
// of the panel and the panel's in-process calls always have full rights):
//
//   - read_only: GET and HEAD only, minus the routes that hand out secrets
//     (keys, env, function and plugin secrets, vault, auth env, backup files,
//     tokens). These POST routes are allowed: .../sql/exec, which then runs in
//     a read-only transaction as a non-superuser login (dbadmin,
//     execReadOnly), and .../plugins/<id>/health, which runs the plugin's
//     check read-only as the plugin login, .../plugins/<id>/pages/<page>,
//     which runs the SQL of a declarative page the same way, and
//     .../plugins/<id>/ui/<page> without an action (viewing a server-driven
//     page; the handler refuses an action for a read-only token). Plugin install
//     (file or catalog), update, settings, secrets, disable, enable and
//     uninstall are writes.
//   - projects: only /api/admin/projects/<ref>/... of the listed refs, and the
//     project list (filtered), and the plugin catalog (GET, with no ref or one
//     of its refs). Other global routes (create project, backups by id,
//     tokens, instance logs) are refused.
//
// A scoped token can never manage tokens, so it cannot make itself a full one.

// Full reports whether the principal has every right.
func (p *Principal) Full() bool { return p == nil || (!p.ReadOnly && len(p.Projects) == 0) }

// CanSeeProject reports whether the principal may reach the project ref.
func (p *Principal) CanSeeProject(ref string) bool {
	return p == nil || len(p.Projects) == 0 || slices.Contains(p.Projects, ref)
}

var (
	projectPathRe = regexp.MustCompile(`^/api/admin/projects/([^/]+)(/.*)?$`)
	// GET routes whose answer is a secret, or a file that holds secrets.
	secretGetRe = regexp.MustCompile(`^/api/admin/(?:tokens(?:/.*)?|backups/[^/]+/download|projects/[^/]+/(?:keys|auth-env|env/[^/]+|functions/secrets|db/vault|plugins/[^/]+/secrets))$`)
	// POST routes a read-only token may call: they change nothing.
	readOnlyPostRe = regexp.MustCompile(`^/api/admin/projects/[^/]+/(?:sql/exec|plugins/[^/]+/(?:health|pages/[^/]+|ui/[^/]+))$`)
	// Routes open to every authenticated caller.
	alwaysOpen = map[string]bool{"GET /api/admin/session": true, "POST /api/admin/logout": true, "GET /api/admin/info": true}
)

// allowedByScope says whether a token principal may make this request. The
// second result is the reason when it may not.
func allowedByScope(p *Principal, r *http.Request) (bool, string) {
	if p == nil || p.Kind != "token" || p.Full() {
		return true, ""
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if alwaysOpen[r.Method+" "+path] {
		return true, ""
	}
	if p.ReadOnly {
		switch {
		case r.Method == http.MethodPost && readOnlyPostRe.MatchString(path):
			// runs read-only on the server
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			return false, "this token is read-only"
		case secretGetRe.MatchString(path):
			return false, "this token is read-only: it cannot read keys or secrets"
		}
	}
	if len(p.Projects) > 0 {
		if r.Method == http.MethodGet && path == "/api/admin/projects" {
			return true, "" // the handler lists only the token's projects
		}
		if r.Method == http.MethodGet && path == "/api/admin/plugins/catalog" {
			if ref := r.URL.Query().Get("ref"); ref != "" && !p.CanSeeProject(ref) {
				return false, "this token cannot reach project " + ref
			}
			return true, "" // the catalog itself is not secret
		}
		m := projectPathRe.FindStringSubmatch(path)
		if m == nil {
			return false, "this token is limited to some projects and cannot use instance-wide routes"
		}
		if !p.CanSeeProject(m[1]) {
			return false, "this token cannot reach project " + m[1]
		}
	}
	return true, ""
}
