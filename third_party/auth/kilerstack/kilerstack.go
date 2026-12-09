// Package kilerstack lets a host program run several GoTrue (supabase/auth)
// APIs in one process, one per project.
//
// Added for kilerstack; upstream has no such package. Upstream's serve command
// owns the process: global configuration from the environment, global logger,
// one database. This package builds the same API from a map of GOTRUE_* values
// and a database URL, with its own logger and background worker, and starts
// and stops it on request. It is the only entry point kilerstack uses.
package kilerstack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"

	"github.com/gobuffalo/pop/v6"
	"github.com/gobuffalo/pop/v6/logging"
	"github.com/sirupsen/logrus"
	"github.com/supabase/auth/internal/api"
	"github.com/supabase/auth/internal/api/apilimiter"
	"github.com/supabase/auth/internal/api/apiworker"
	"github.com/supabase/auth/internal/conf"
	"github.com/supabase/auth/internal/conf/confmap"
	"github.com/supabase/auth/internal/mailer/templatemailer"
	"github.com/supabase/auth/internal/storage"
	"github.com/supabase/auth/migrations"
)

// Version is the upstream version this tree was taken from.
const Version = "v2.199.0"

// Options configure one API.
type Options struct {
	// Env holds GOTRUE_* and API_EXTERNAL_URL values (the same keys the
	// container gets). The process environment is not read.
	Env map[string]string
	// Log receives every log line of this API (level is a logrus level name).
	// Nil drops them.
	Log func(level, line string)
}

var quietPop sync.Once

// silencePop turns off the progress output of the pop migrator, which uses a
// process-wide logger.
func silencePop() {
	quietPop.Do(func() {
		pop.Debug = false
		pop.SetLogger(func(logging.Level, string, ...interface{}) {})
	})
}

type sinkHook struct{ fn func(level, line string) }

func (h sinkHook) Levels() []logrus.Level { return logrus.AllLevels }
func (h sinkHook) Fire(e *logrus.Entry) error {
	if h.fn == nil {
		return nil
	}
	line, err := e.String()
	if err != nil {
		return nil
	}
	h.fn(e.Level.String(), line)
	return nil
}

func newLogger(fn func(level, line string)) *logrus.Logger {
	l := logrus.New()
	l.SetOutput(io.Discard)
	l.SetFormatter(&logrus.JSONFormatter{})
	l.SetLevel(logrus.InfoLevel)
	l.AddHook(sinkHook{fn})
	return l
}

// SetGlobalLog routes the process-wide logrus logger (the few log calls of
// GoTrue that carry no project) to fn and silences its default output. Call it
// once at start-up. The level is a logrus level name.
func SetGlobalLog(fn func(level, line string)) {
	std := logrus.StandardLogger()
	std.SetOutput(io.Discard)
	std.SetFormatter(&logrus.JSONFormatter{})
	std.AddHook(sinkHook{fn})
}

// Check loads the configuration and reports the first error. It opens no
// connection.
func Check(env map[string]string) error {
	_, err := confmap.Load(env)
	return err
}

// Migrate applies the GoTrue migrations to the database of env.
func Migrate(ctx context.Context, o Options) error {
	silencePop()
	cfg, err := confmap.Load(o.Env)
	if err != nil {
		return fmt.Errorf("auth config: %w", err)
	}
	u, err := url.Parse(cfg.DB.URL)
	if err != nil {
		return fmt.Errorf("auth db url: %w", err)
	}
	if cfg.DB.Driver == "" && cfg.DB.URL != "" {
		cfg.DB.Driver = u.Scheme
	}
	q := u.Query()
	q.Set("application_name", "auth_migrations")
	u.RawQuery = q.Encode()
	db, err := pop.NewConnection(&pop.ConnectionDetails{
		Dialect: cfg.DB.Driver,
		URL:     u.String(),
		Options: map[string]string{"migration_table_name": "schema_migrations", "Namespace": cfg.DB.Namespace},
	})
	if err != nil {
		return fmt.Errorf("auth migrate: open: %w", err)
	}
	defer db.Close()
	if err := db.Open(); err != nil {
		return fmt.Errorf("auth migrate: connect: %w", err)
	}
	box, err := pop.NewMigrationBox(migrations.FS, db)
	if err != nil {
		return fmt.Errorf("auth migrate: read migrations: %w", err)
	}
	mig := box.Migrator
	mig.SchemaPath = "" // no schema dump
	done := make(chan error, 1)
	go func() { _, err := mig.UpTo(0); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("auth migrate: %w", err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Instance is one running GoTrue API with its database pool and worker.
type Instance struct {
	h      http.Handler
	db     *storage.Connection
	cancel context.CancelFunc
	wg     sync.WaitGroup
	cfg    *conf.GlobalConfiguration
}

// Start builds the API. The database must already be migrated (see Migrate).
func Start(ctx context.Context, o Options) (*Instance, error) {
	silencePop()
	cfg, err := confmap.Load(o.Env)
	if err != nil {
		return nil, fmt.Errorf("auth config: %w", err)
	}
	ictx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	db, err := storage.DialContext(ctx, cfg)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("auth db: %w", err)
	}
	db = db.WithContext(ictx)

	log := newLogger(o.Log)
	cache := templatemailer.NewCache()
	h := api.NewAPIWithVersion(cfg, db, Version,
		api.WithLimiter(apilimiter.New(cfg)),
		api.WithMailer(templatemailer.FromConfig(cfg, cache)),
		api.WithLogger(log),
	)
	i := &Instance{h: h, db: db, cancel: cancel, cfg: cfg}

	wrk := apiworker.New(cfg, cache, db, log.WithField("component", "apiworker"))
	i.wg.Add(1)
	go func() {
		defer i.wg.Done()
		if err := wrk.Work(ictx); err != nil && !errors.Is(err, context.Canceled) {
			log.WithError(err).Error("background apiworker exited")
		}
	}()
	return i, nil
}

// ServeHTTP serves one request. Paths are relative to the API root
// ("/token", not "/auth/v1/token").
func (i *Instance) ServeHTTP(w http.ResponseWriter, r *http.Request) { i.h.ServeHTTP(w, r) }

// Close stops the worker and closes the database pool.
func (i *Instance) Close() {
	i.cancel()
	i.wg.Wait()
	_ = i.db.Close()
}
