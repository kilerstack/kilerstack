package realtime

import (
	"context"
	_ "embed"
	"net/http"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/gateway"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0200_realtime.sql
var realtimeSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0200_realtime", Target: dbschema.Template, SQL: realtimeSQL})

	gateway.Register(gatewayPrefix, func(a *app.App) (gateway.Handler, error) {
		return newHandler(a)
	})
	admin.Register("GET /api/admin/realtime", func(a *app.App) http.Handler { return statusHandler{a} })

	// Start covers create, start and the kilerstack boot (reconcile). A failure
	// is logged and healed on the first realtime request, so Realtime never
	// blocks project creation.
	project.OnProjectStart(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return svc.ensureTenant(ctx, m, p)
	})
	// A stopped project must not keep a replication slot: nobody would read it
	// and WAL would pile up.
	project.OnProjectStop(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return svc.dropTenant(ctx, m, p, false)
	})
	// Runs before the project DB is dropped. An active slot would block DROP DATABASE.
	project.OnProjectDelete(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return svc.dropTenant(ctx, m, p, true)
	})
}
