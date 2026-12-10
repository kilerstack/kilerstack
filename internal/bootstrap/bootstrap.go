// Package bootstrap prepares the instance: Docker network, Postgres container,
// role passwords, the kilerstack meta DB and the kilerstack_template DB.
// Every step is idempotent, so it runs again on each start.
package bootstrap

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
)

// MetaDB and TemplateDB come from package names: "kilerstack" and
// "kilerstack_template", or "growbase" and "growbase_template" with
// KILERSTACK_LEGACY_NAMES=growbase.
var (
	MetaDB     = names.Current().MetaDB
	TemplateDB = names.Current().TemplateDB
)

const sourceDB = "postgres" // the image creates the Supabase base schema here

//go:embed sql/0000_core_meta.sql
var coreMetaSQL string

//go:embed sql/0000_core_template.sql
var coreTemplateSQL string

// imageBaseSQL is the Supabase image's init, rebuilt for the images that do not have it
// (KILERSTACK_POSTGRES_IMAGE). images/postgres/init runs the same file.
//
//go:embed sql/image_base.sql
var imageBaseSQL string

// ImageBaseSQL returns the base layer SQL (roles, schemas, grants, event triggers).
func ImageBaseSQL() string { return imageBaseSQL }

var baseRoles = []string{"anon", "authenticated", "service_role", "authenticator", "supabase_auth_admin", "supabase_storage_admin"}

func init() {
	dbschema.Register(dbschema.Migration{ID: "0000_core_meta", Target: dbschema.Meta, SQL: coreMetaSQL})
	dbschema.Register(dbschema.Migration{ID: "0000_core_template", Target: dbschema.Template, SQL: coreTemplateSQL})
}

// Cluster is a prepared instance.
type Cluster struct {
	Cfg    *config.Config
	Docker *dockerx.Client
	Meta   *pgxpool.Pool
	Runner *dbschema.Runner
	Log    *slog.Logger
}

// Close releases the meta pool. Containers keep running.
func (c *Cluster) Close() {
	if c.Meta != nil {
		c.Meta.Close()
	}
}

// Bootstrap brings the instance up. It is safe to run many times.
func Bootstrap(ctx context.Context, cfg *config.Config, log *slog.Logger) (*Cluster, error) {
	if err := cfg.EnsureSecrets(); err != nil {
		return nil, fmt.Errorf("secrets: %w", err)
	}
	c := &Cluster{Cfg: cfg, Log: log, Docker: dockerx.New(cfg.DockerBin, cfg.Name()+"-")}

	if _, err := c.Docker.Run(ctx, "version", "--format", "{{.Server.Version}}"); err != nil {
		return nil, fmt.Errorf("docker is not reachable: %w", err)
	}
	if err := c.Docker.EnsureNetwork(ctx, cfg.Network()); err != nil {
		return nil, fmt.Errorf("network: %w", err)
	}
	if err := c.ensurePostgres(ctx); err != nil {
		return nil, fmt.Errorf("postgres: %w", err)
	}
	if err := c.waitForCluster(ctx); err != nil {
		return nil, err
	}
	if err := c.setRolePasswords(ctx); err != nil {
		return nil, fmt.Errorf("role passwords: %w", err)
	}
	if err := c.ensureDatabase(ctx, MetaDB); err != nil {
		return nil, fmt.Errorf("meta db: %w", err)
	}
	meta, err := pg.NewPool(ctx, cfg.HostDSN(MetaDB), 6)
	if err != nil {
		return nil, err
	}
	c.Meta = meta
	c.Runner = dbschema.NewRunner(meta, cfg.HostDSN, log)

	err = c.Runner.WithLock(ctx, func(ctx context.Context) error {
		if err := c.Runner.EnsureTracking(ctx); err != nil {
			return fmt.Errorf("tracking tables: %w", err)
		}
		if err := c.Runner.ApplyMeta(ctx); err != nil {
			return err
		}
		created, err := c.ensureTemplate(ctx)
		if err != nil {
			return fmt.Errorf("template: %w", err)
		}
		if created {
			if err := c.Runner.ResetTemplateRecords(ctx); err != nil {
				return err
			}
		}
		if err := c.Runner.ApplyTemplate(ctx, TemplateDB); err != nil {
			return err
		}
		return c.Runner.ApplyProjects(ctx)
	})
	if err != nil {
		meta.Close()
		return nil, err
	}
	return c, nil
}

// GatewayIP returns the Docker bridge gateway of the instance network.
func (c *Cluster) GatewayIP(ctx context.Context) string {
	ip, _ := c.Docker.NetworkGateway(ctx, c.Cfg.Network())
	return ip
}

// ---- Postgres container ----

func (c *Cluster) postgresSpec() dockerx.Spec {
	cfg := c.Cfg
	args := []string{
		"postgres", "-D", "/etc/postgresql",
		"-c", fmt.Sprintf("max_connections=%d", config.MaxConns),
		"-c", "shared_buffers=" + cfg.SharedBuffers,
		"-c", "max_slot_wal_keep_size=2GB",
		// Realtime keeps one logical replication slot per project DB (default is 5).
		"-c", "max_replication_slots=32",
	}
	ports := []string{fmt.Sprintf("127.0.0.1:%d:5432", cfg.DBPort())}
	extra := []string{"--shm-size=256m"}
	h := sha256.Sum256([]byte(strings.Join(append(append(append([]string{cfg.PostgresImage}, args...), ports...), extra...), "\x00")))
	return dockerx.Spec{
		Name:    cfg.DBHost(),
		Image:   cfg.PostgresImage,
		Network: cfg.Network(),
		// PGOPTIONS reaches the psql calls of the image init scripts. They run
		// ALTER USER ... PASSWORD, and the server must not log that statement.
		Env: map[string]string{"POSTGRES_PASSWORD": cfg.DBPassword, "PGOPTIONS": "-c log_statement=none -c log_min_error_statement=panic"},
		Labels: map[string]string{
			names.Current().Label("instance"): cfg.Instance,
			names.Current().Label("role"):     "db",
			names.Current().Label("cfg"):      hex.EncodeToString(h[:8]),
		},
		Ports:   ports,
		Volumes: []string{cfg.Name("pgdata") + ":/var/lib/postgresql/data"},
		Args:    args,
		Extra:   extra,
	}
}

func (c *Cluster) ensurePostgres(ctx context.Context) error {
	spec := c.postgresSpec()
	info, err := c.Docker.Inspect(ctx, spec.Name)
	if err != nil {
		return err
	}
	if info != nil && info.Labels[names.Current().Label("cfg")] != spec.Labels[names.Current().Label("cfg")] {
		c.Log.Info("postgres settings changed; recreating container (data is kept)")
		if err := c.Docker.Remove(ctx, spec.Name); err != nil {
			return err
		}
		info = nil
	}
	if info == nil {
		if err := c.Docker.EnsureVolume(ctx, c.Cfg.Name("pgdata")); err != nil {
			return err
		}
		c.Log.Info("starting postgres container", "name", spec.Name)
		return c.Docker.RunContainer(ctx, spec)
	}
	if !info.Running {
		return c.Docker.Start(ctx, spec.Name)
	}
	return nil
}

// waitForCluster waits until Postgres accepts TCP logins and the image init
// scripts have created the Supabase roles (first start takes up to a minute).
func (c *Cluster) waitForCluster(ctx context.Context) error {
	dsn := c.Cfg.HostDSN("template1")
	if err := pg.WaitReady(ctx, dsn, 3*time.Minute); err != nil {
		logs, _ := c.Docker.Logs(ctx, c.Cfg.DBHost(), 20)
		return fmt.Errorf("%w\n--- last postgres log lines ---\n%s", err, logs)
	}
	if err := c.ensureBaseLayer(ctx); err != nil {
		return fmt.Errorf("base layer: %w", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		conn, err := pg.Connect(ctx, dsn)
		if err == nil {
			var n int
			err = conn.QueryRow(ctx, rolesQuery).Scan(&n)
			conn.Close(ctx)
			if err == nil && n == len(baseRoles) {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("postgres is up but the Supabase roles are missing")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

const rolesQuery = `select count(*) from pg_roles where rolname in
	('anon','authenticated','service_role','authenticator','supabase_auth_admin','supabase_storage_admin')`

// ensureBaseLayer creates the roles and schemas that the Supabase image makes at init, when
// the image is not the default one and its own init did not do it (a plain Postgres with
// extensions, for example). The kilerstack image runs the same SQL at init, so for it this
// finds the roles and does nothing. With the default image it never runs.
func (c *Cluster) ensureBaseLayer(ctx context.Context) error {
	if c.Cfg.PostgresImage == config.ImagePostgres {
		return nil
	}
	conn, err := pg.Connect(ctx, c.Cfg.HostDSN("postgres"))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, rolesQuery).Scan(&n); err != nil {
		return err
	}
	if n == len(baseRoles) {
		return nil
	}
	c.Log.Info("applying the kilerstack base layer (roles, schemas, grants)", "image", c.Cfg.PostgresImage)
	// Keep role statements out of the server log, and serialise parallel bootstraps.
	if _, err := conn.Exec(ctx, "set log_statement = 'none'"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "select pg_advisory_xact_lock(727274)\n;\n"+imageBaseSQL)
	return err
}

func (c *Cluster) setRolePasswords(ctx context.Context) error {
	conn, err := pg.Connect(ctx, c.Cfg.HostDSN("template1"))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	// Keep the passwords out of the server log (statement logging and error statements).
	for _, set := range []string{"set log_statement = 'none'", "set log_min_error_statement = 'panic'"} {
		if _, err := conn.Exec(ctx, set); err != nil {
			return err
		}
	}
	// PGOPTIONS (see postgresSpec) reaches every psql started inside the container, also as role postgres
	// (docker exec ... psql -U postgres). A non-superuser may only set these two parameters when it is granted them.
	for _, g := range []string{"grant set on parameter log_statement to postgres", "grant set on parameter log_min_error_statement to postgres"} {
		if _, err := conn.Exec(ctx, g); err != nil {
			return err
		}
	}
	// supabase_read_only_user: the login of read-only admin tokens (dbadmin/sql_readonly.go).
	for _, role := range []string{"authenticator", "supabase_auth_admin", "supabase_storage_admin", "supabase_read_only_user"} {
		if _, err := conn.Exec(ctx, fmt.Sprintf("alter role %s with password %s", pg.QuoteIdent(role), pg.QuoteLiteral(c.Cfg.DBPassword))); err != nil {
			return fmt.Errorf("%s: %w", role, err)
		}
	}
	return nil
}

func (c *Cluster) ensureDatabase(ctx context.Context, name string) error {
	conn, err := pg.Connect(ctx, c.Cfg.HostDSN("template1"))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select 1 from pg_database where datname=$1)`, name).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := conn.Exec(ctx, "create database "+pg.QuoteIdent(name)); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "revoke connect on database "+pg.QuoteIdent(name)+" from public")
	return err
}

// ensureTemplate creates kilerstack_template from the image's postgres DB when
// it does not exist. Call it inside Runner.WithLock. The template connection
// is never kept open: CREATE DATABASE ... TEMPLATE needs a quiet source.
func (c *Cluster) ensureTemplate(ctx context.Context) (created bool, err error) {
	conn, err := pg.Connect(ctx, c.Cfg.HostDSN("template1"))
	if err != nil {
		return false, err
	}
	defer conn.Close(ctx)
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select 1 from pg_database where datname=$1)`, TemplateDB).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	c.Log.Info("creating template database", "name", TemplateDB)
	if err := CreateFromTemplate(ctx, conn, TemplateDB, sourceDB); err != nil {
		return false, err
	}
	_, err = conn.Exec(ctx, "revoke connect on database "+pg.QuoteIdent(TemplateDB)+" from public")
	return err == nil, err
}

// CreateFromTemplate runs CREATE DATABASE <name> TEMPLATE <src>. conn must be
// connected to a DB other than src (use template1). It ends other sessions on
// src and retries while Postgres still reports the source as busy.
func CreateFromTemplate(ctx context.Context, conn *pgx.Conn, name, src string) error {
	var last error
	for attempt := 0; attempt < 10; attempt++ {
		if _, err := conn.Exec(ctx, `select pg_terminate_backend(pid) from pg_stat_activity
			where datname = $1 and pid <> pg_backend_pid()`, src); err != nil {
			return err
		}
		_, err := conn.Exec(ctx, "create database "+pg.QuoteIdent(name)+" template "+pg.QuoteIdent(src))
		if err == nil {
			return nil
		}
		last = err
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "55006" { // object_in_use
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("template %s stayed busy: %w", src, last)
}
