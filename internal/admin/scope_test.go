package admin

import (
	"net/http/httptest"
	"testing"
)

func TestAllowedByScope(t *testing.T) {
	full := &Principal{Kind: "token"}
	ro := &Principal{Kind: "token", ReadOnly: true}
	one := &Principal{Kind: "token", Projects: []string{"aaaa"}}
	roOne := &Principal{Kind: "token", ReadOnly: true, Projects: []string{"aaaa"}}
	session := &Principal{Kind: "session"}

	cases := []struct {
		p            *Principal
		method, path string
		want         bool
	}{
		{full, "DELETE", "/api/admin/projects/aaaa", true},
		{full, "POST", "/api/admin/tokens", true},
		{session, "POST", "/api/admin/tokens", true},

		{ro, "GET", "/api/admin/projects", true},
		{ro, "GET", "/api/admin/projects/aaaa/functions", true},
		{ro, "POST", "/api/admin/projects/aaaa/sql/exec", true},
		{ro, "POST", "/api/admin/projects/aaaa/sql/run", false},
		{ro, "POST", "/api/admin/projects/aaaa/db/push", false},
		{ro, "DELETE", "/api/admin/projects/aaaa", false},
		{ro, "PUT", "/api/admin/projects/aaaa/env/auth", false},
		{ro, "GET", "/api/admin/projects/aaaa/keys", false},
		{ro, "GET", "/api/admin/projects/aaaa/env/functions", false},
		{ro, "GET", "/api/admin/projects/aaaa/auth-env", false},
		{ro, "GET", "/api/admin/projects/aaaa/functions/secrets", false},
		{ro, "GET", "/api/admin/projects/aaaa/functions/secrets/meta", true},
		{ro, "GET", "/api/admin/projects/aaaa/db/vault", false},
		{ro, "GET", "/api/admin/backups/3/download", false},
		{ro, "GET", "/api/admin/tokens", false},
		{ro, "POST", "/api/admin/tokens", false},
		{ro, "POST", "/api/admin/logout", true},
		{ro, "GET", "/api/admin/projects/aaaa/plugins", true},
		{ro, "GET", "/api/admin/projects/aaaa/plugins/fcm-push", true},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/health", true},
		{ro, "POST", "/api/admin/projects/aaaa/plugins", false},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/update", false},
		{ro, "PUT", "/api/admin/projects/aaaa/plugins/fcm-push/secrets", false},
		{ro, "GET", "/api/admin/projects/aaaa/plugins/fcm-push/secrets", false},
		{ro, "PUT", "/api/admin/projects/aaaa/plugins/fcm-push/settings", false},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/disable", false},
		{ro, "DELETE", "/api/admin/projects/aaaa/plugins/fcm-push", false},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/x/health/extra", false},

		{one, "GET", "/api/admin/projects", true},
		{one, "GET", "/api/admin/projects/aaaa", true},
		{one, "POST", "/api/admin/projects/aaaa/db/push", true},
		{one, "GET", "/api/admin/projects/aaaa/keys", true},
		{one, "GET", "/api/admin/projects/bbbb", false},
		{one, "POST", "/api/admin/projects/bbbb/sql/exec", false},
		{one, "POST", "/api/admin/projects", false},
		{one, "GET", "/api/admin/backups", false},
		{one, "POST", "/api/admin/backups/run-all", false},
		{one, "GET", "/api/admin/tokens", false},
		{one, "POST", "/api/admin/tokens", false},
		{one, "GET", "/api/admin/logs", false},
		{one, "GET", "/api/admin/session", true},
		{one, "POST", "/api/admin/projects/aaaa/plugins", true},
		{one, "PUT", "/api/admin/projects/aaaa/plugins/fcm-push/secrets", true},
		{one, "DELETE", "/api/admin/projects/aaaa/plugins/fcm-push", true},
		{one, "POST", "/api/admin/projects/bbbb/plugins", false},
		{one, "GET", "/api/admin/projects/bbbb/plugins", false},

		{roOne, "POST", "/api/admin/projects/aaaa/sql/exec", true},
		{roOne, "POST", "/api/admin/projects/bbbb/sql/exec", false},
		{roOne, "GET", "/api/admin/projects/aaaa/keys", false},
		{roOne, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/health", true},
		{roOne, "POST", "/api/admin/projects/bbbb/plugins/fcm-push/health", false},

		// Catalog (Phase 1b): reading it is a read; installing or updating from it is a write.
		{ro, "GET", "/api/admin/plugins/catalog", true},
		{ro, "GET", "/api/admin/plugins/catalog?ref=aaaa", true},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/install-from-catalog", false},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/update-from-catalog", false},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/pages/overview", true},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/pages/overview/x", false},
		{roOne, "POST", "/api/admin/projects/aaaa/plugins/x/pages/p", true},
		{roOne, "POST", "/api/admin/projects/bbbb/plugins/x/pages/p", false},
		{one, "GET", "/api/admin/plugins/catalog", true},
		{one, "GET", "/api/admin/plugins/catalog?ref=aaaa", true},
		{one, "GET", "/api/admin/plugins/catalog?ref=bbbb", false},
		{one, "POST", "/api/admin/plugins/catalog", false},
		{one, "POST", "/api/admin/projects/aaaa/plugins/install-from-catalog", true},
		{one, "POST", "/api/admin/projects/bbbb/plugins/install-from-catalog", false},
		{roOne, "GET", "/api/admin/plugins/catalog?ref=aaaa", true},

		// Server-driven pages (Phase 2): a read-only token may POST to view; the handler refuses an action.
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/ui/send", true},
		{ro, "POST", "/api/admin/projects/aaaa/plugins/fcm-push/ui/send/x", false},
		{ro, "PUT", "/api/admin/projects/aaaa/plugins/fcm-push/ui/send", false},
		{ro, "GET", "/api/admin/projects/aaaa/plugins/fcm-push/users", true},
		{roOne, "POST", "/api/admin/projects/aaaa/plugins/x/ui/p", true},
		{roOne, "POST", "/api/admin/projects/bbbb/plugins/x/ui/p", false},
		{one, "POST", "/api/admin/projects/aaaa/plugins/x/ui/p", true},
		{one, "POST", "/api/admin/projects/bbbb/plugins/x/ui/p", false},
		{one, "GET", "/api/admin/projects/bbbb/plugins/x/users", false},
		{roOne, "POST", "/api/admin/projects/aaaa/plugins/install-from-catalog", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		got, why := allowedByScope(c.p, r)
		if got != c.want {
			t.Errorf("%+v %s %s: got %v (%s), want %v", *c.p, c.method, c.path, got, why, c.want)
		}
	}
	if !full.Full() || ro.Full() || one.Full() || !one.CanSeeProject("aaaa") || one.CanSeeProject("bbbb") || !ro.CanSeeProject("x") {
		t.Fatal("Full / CanSeeProject")
	}
}
