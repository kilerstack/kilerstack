package plugin

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/backup"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/cron"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0700_plugins_guard.sql
var guardSQL string

//go:embed sql/0710_plugins_meta.sql
var metaSQL string

//go:embed sql/0720_plugins_exports.sql
var exportsSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0700_plugins_guard", Target: dbschema.Template, SQL: guardSQL})
	dbschema.Register(dbschema.Migration{ID: "0710_plugins_meta", Target: dbschema.Meta, SQL: metaSQL})
	dbschema.Register(dbschema.Migration{ID: "0720_plugins_exports", Target: dbschema.Template, SQL: exportsSQL})
	functions.SetOwnerEnv(ownerEnv)
	cron.SetJobLogin(jobLogin)
	cron.SetJobCall(jobCall)
	project.OnProjectStart(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return shared(m).onStart(ctx, p)
	})
	project.OnProjectDelete(func(ctx context.Context, m *project.Manager, p *project.Project) error {
		return shared(m).onDelete(ctx, p)
	})
	backup.RegisterPart(backup.Part{Take: takePart, LoadDump: loadDump, After: afterRestore})
}

// Service runs plugin operations of one kilerstack process.
type Service struct {
	m   *project.Manager
	dir string // <data dir>/plugins
	app atomic.Pointer[app.App]

	mu     sync.Mutex
	locks  map[string]*sync.Mutex // one plugin operation per project at a time
	logins sync.Map               // "<ref>/<id>" -> time the login was last checked
	ui     uiLimiter              // rate limit of the UI route (ui.go)
}

var (
	svcOnce sync.Once
	svc     *Service
)

func shared(m *project.Manager) *Service {
	svcOnce.Do(func() {
		svc = &Service{m: m, dir: filepath.Join(m.Cfg.DataDir, "plugins"), locks: map[string]*sync.Mutex{}}
	})
	return svc
}

// forApp returns the service and remembers the app (for backups).
func forApp(a *app.App) *Service {
	s := shared(a.Manager)
	s.app.Store(a)
	return s
}

func (s *Service) lock(ref string) func() {
	s.mu.Lock()
	l := s.locks[ref]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[ref] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// packageDir is where the package of the installed version lives.
func (s *Service) packageDir(ref, id string) string { return filepath.Join(s.dir, ref, id) }

// userError is a refusal with an HTTP status and optional extra fields.
type userError struct {
	status int
	msg    string
	extra  map[string]any
}

func (e *userError) Error() string { return e.msg }

func refuse(status int, format string, a ...any) error {
	return &userError{status: status, msg: fmt.Sprintf(format, a...)}
}

// installed returns the record of a plugin that is installed (not orphaned).
func (s *Service) installed(ctx context.Context, ref, id string) (*Record, error) {
	r, err := s.get(ctx, ref, id)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Orphaned {
		return nil, refuse(404, "plugin %s is not installed in project %s", id, ref)
	}
	return r, nil
}

// loadInstalledPackage reads the package of the installed version.
func (s *Service) loadInstalledPackage(ref, id string) (*Package, error) {
	pkg, ps := Load(s.packageDir(ref, id))
	if ps != nil {
		return nil, fmt.Errorf("the installed package of %s is not readable: %v", id, ps)
	}
	return pkg, nil
}

// ---- hooks for other packages ----

// loginTTL is how long a checked plugin login is trusted (like functions/dbrole.go).
const loginTTL = 5 * time.Minute

// ensureLoginFresh repairs the login of a plugin at most once per loginTTL.
func (s *Service) ensureLoginFresh(ctx context.Context, p *project.Project, id string) error {
	key := p.Ref + "/" + id
	if t, ok := s.logins.Load(key); ok && time.Since(t.(time.Time)) < loginTTL {
		return nil
	}
	if err := ensureLogin(ctx, s.m, p, id, true); err != nil {
		return err
	}
	s.logins.Store(key, time.Now())
	return nil
}

// ownerEnv gives the functions of a plugin their SUPABASE_DB_URL (the plugin
// login), their settings and the database host for their network list.
func ownerEnv(ctx context.Context, m *project.Manager, p *project.Project, owner string) (*functions.OwnerEnv, error) {
	s := shared(m)
	r, err := s.get(ctx, p.Ref, owner)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Orphaned {
		return nil, fmt.Errorf("plugin %s is not installed", owner)
	}
	if err := s.ensureLoginFresh(ctx, p, owner); err != nil {
		return nil, fmt.Errorf("plugin login: %w", err)
	}
	stored, err := s.storedSettings(ctx, p.Ref, owner)
	if err != nil {
		return nil, err
	}
	env := map[string]string{"SUPABASE_DB_URL": functionDBURL(m.Cfg, p, owner)}
	for k, v := range EffectiveSettings(r.Manifest, stored) {
		env[SettingEnv(owner, k)] = ValueText(v)
	}
	// ui functions and the functions cron jobs call: only kilerstack calls them.
	var ui []string
	for _, f := range r.Manifest.Functions {
		if f.UI || r.Manifest.cronCalls(f.Slug) {
			ui = append(ui, FunctionName(owner, f.Slug))
		}
	}
	return &functions.OwnerEnv{Env: env, Net: []string{m.Cfg.DBHost() + ":5432"}, SecretPrefix: SecretPrefix(owner), UIOnly: ui}, nil
}

// jobLogin lets internal/cron run a plugin job as the plugin login.
func jobLogin(cfg *config.Config, db, username string) (string, bool) {
	id, ok := idFromLogin(db, username)
	if !ok {
		return "", false
	}
	return loginPassword(cfg, db, id), true
}

// onStart repairs the logins of the plugins of a project (also after a
// restore and at kilerstack start).
func (s *Service) onStart(ctx context.Context, p *project.Project) error {
	recs, err := s.records(ctx, p.Ref)
	if err != nil {
		return err
	}
	for _, r := range recs {
		s.logins.Delete(p.Ref + "/" + r.ID)
		if err := ensureLogin(ctx, s.m, p, r.ID, !r.Orphaned); err != nil {
			s.m.Log.Warn("plugin: repair login", "ref", p.Ref, "plugin", r.ID, "err", err)
		}
	}
	return nil
}

// onDelete drops the plugin logins of a project that is being deleted (the
// roles are cluster-wide) and its package directories.
func (s *Service) onDelete(ctx context.Context, p *project.Project) error {
	conn, err := s.m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `select rolname from pg_roles where starts_with(rolname, $1)`, p.DBName+"_pl_")
	var logins []string
	if err == nil {
		logins, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	conn.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range logins {
		if id, ok := idFromLogin(p.DBName, l); ok {
			s.logins.Delete(p.Ref + "/" + id)
			errs = append(errs, dropLogin(ctx, s.m, p, id))
		}
	}
	errs = append(errs, os.RemoveAll(filepath.Join(s.dir, p.Ref)))
	return errors.Join(errs...)
}

// quoteSchema is the quoted plugin schema name.
func quoteSchema(id string) string { return pg.QuoteIdent(SchemaName(id)) }

var quoteIdent = pg.QuoteIdent
