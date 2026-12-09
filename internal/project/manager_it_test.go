package project_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

// TestLifecycle needs Docker and a free port range. It runs only with
// KILERSTACK_IT=1 and uses KILERSTACK_INSTANCE / KILERSTACK_PORT_RANGE / KILERSTACK_DATA_DIR
// (see docs/dev.md). It leaves the instance behind: run scripts/instance-clean.sh.
func TestLifecycle(t *testing.T) {
	if os.Getenv("KILERSTACK_IT") == "" {
		t.Skip("set KILERSTACK_IT=1 to run the Docker integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	m := a.Manager

	var created, started, deleted atomic.Int32
	hook := func(n *atomic.Int32) project.Hook {
		return func(_ context.Context, _ *project.Manager, p *project.Project) error {
			if strings.HasPrefix(p.Name, "it ") { // ignore other projects of the instance
				n.Add(1)
			}
			return nil
		}
	}
	project.OnProjectCreate(hook(&created))
	project.OnProjectStart(hook(&started))
	project.OnProjectDelete(hook(&deleted))

	p1, err := m.Create(ctx, project.CreateOptions{Name: "it one"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Delete(context.Background(), p1.Ref)

	// A migration registered after p1 exists must reach p1 and new projects.
	dbschema.Register(dbschema.Migration{ID: "9999_it_probe", Target: dbschema.Template,
		SQL: `create table if not exists public.it_probe (id int primary key)`})
	if err := a.Cluster.Runner.WithLock(ctx, func(ctx context.Context) error {
		if err := a.Cluster.Runner.ApplyTemplate(ctx, "kilerstack_template"); err != nil {
			return err
		}
		return a.Cluster.Runner.ApplyProjects(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	p2, err := m.Create(ctx, project.CreateOptions{Name: "it two"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Delete(context.Background(), p2.Ref)

	for _, p := range []*project.Project{p1, p2} {
		conn, err := m.AdminConn(ctx, p.DBName)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = conn.QueryRow(ctx, `select count(*) from information_schema.tables where table_name='it_probe'`).Scan(&n)
		conn.Close(ctx)
		if err != nil || n != 1 {
			t.Fatalf("%s: it_probe missing (n=%d err=%v)", p.Ref, n, err)
		}
	}

	// Stop, reconcile keeps it stopped, start brings it back.
	if err := m.Stop(ctx, p1.Ref); err != nil {
		t.Fatal(err)
	}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := m.Get(ctx, p1.Ref)
	if got.Status != project.StatusStopped {
		t.Fatalf("status %s", got.Status)
	}
	if err := m.Start(ctx, p1.Ref); err != nil {
		t.Fatal(err)
	}

	// Env change recreates the auth container.
	if err := m.SetEnv(ctx, p1.Ref, project.ScopeAuth, "GOTRUE_MAILER_AUTOCONFIRM", "false"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnv(ctx, p1.Ref, project.ScopeAuth, "GOTRUE_DB_DATABASE_URL", "x"); err == nil {
		t.Fatal("protected key accepted")
	}

	if err := m.Delete(ctx, p2.Ref); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, p2.Ref); err != project.ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	// 2 creates; starts: p1 (create, Start) + p2 (create, Reconcile); 1 delete.
	if created.Load() != 2 || started.Load() != 4 || deleted.Load() != 1 {
		t.Fatalf("hooks: create=%d start=%d delete=%d", created.Load(), started.Load(), deleted.Load())
	}
}
