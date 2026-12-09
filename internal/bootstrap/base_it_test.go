package bootstrap

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/pg"
)

// TestBaseLayerOnPlainCluster starts the kilerstack image with its own init script switched
// off (a cluster without the roles, like a plain Postgres) and checks that Bootstrap's
// fallback builds the same roles and schemas, and that a second run changes nothing.
//
// Needs Docker and a built image: KILERSTACK_IT=1 KILERSTACK_POSTGRES_IMAGE=<image>
// KILERSTACK_INSTANCE=<yours> KILERSTACK_PORT_RANGE=<yours>. It uses the container
// ks-<instance>-plainpg and the host port <first port>+801, and removes the container.
func TestBaseLayerOnPlainCluster(t *testing.T) {
	if os.Getenv("KILERSTACK_IT") == "" {
		t.Skip("set KILERSTACK_IT=1 to run the Docker integration test")
	}
	if os.Getenv("KILERSTACK_POSTGRES_IMAGE") == "" {
		t.Skip("set KILERSTACK_POSTGRES_IMAGE to the kilerstack Postgres image")
	}
	t.Setenv("KILERSTACK_DATA_DIR", t.TempDir())
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PostgresImage == config.ImagePostgres {
		t.Skip("the default Supabase image does not use the base layer")
	}
	cfg.DBPassword = "plain-test-password"
	// Cluster.Cfg.DBPort() is PortStart+1: point it at a private port of this instance.
	cfg.PortStart += 800
	name := cfg.Name("plainpg")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	dc := dockerx.New(cfg.DockerBin, cfg.Name()+"-")
	_ = dc.Remove(ctx, name)
	t.Cleanup(func() { _ = dc.Remove(context.Background(), name) })

	// An empty file over the init script: docker-entrypoint ignores a script that is not executable.
	empty := t.TempDir() + "/none.sh"
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "-d", "--name", name, "-e", "POSTGRES_PASSWORD=" + cfg.DBPassword,
		"-p", "127.0.0.1:" + itoa(cfg.DBPort()) + ":5432",
		"-v", empty + ":/docker-entrypoint-initdb.d/10-kilerstack-base.sh:ro",
		cfg.PostgresImage, "postgres", "-D", "/etc/postgresql"}
	if out, err := exec.CommandContext(ctx, cfg.DockerBin, args...).CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	c := &Cluster{Cfg: cfg, Docker: dc, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := pg.WaitReady(ctx, cfg.HostDSN("postgres"), 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	conn, err := pg.Connect(ctx, cfg.HostDSN("postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, rolesQuery).Scan(&n); err != nil || n != 0 {
		t.Fatalf("plain cluster already has %d base roles (err %v)", n, err)
	}

	if err := c.ensureBaseLayer(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.ensureBaseLayer(ctx); err != nil { // no-op now
		t.Fatal(err)
	}
	// Running the SQL itself again must also succeed (it is idempotent).
	if _, err := conn.Exec(ctx, imageBaseSQL); err != nil {
		t.Fatalf("second run of image_base.sql: %v", err)
	}
	if err := conn.QueryRow(ctx, rolesQuery).Scan(&n); err != nil || n != len(baseRoles) {
		t.Fatalf("base roles = %d, want %d (err %v)", n, len(baseRoles), err)
	}
	var facts string
	err = conn.QueryRow(ctx, `select concat_ws(',',
		(select rolsuper::text from pg_roles where rolname = 'postgres'),
		(select rolbypassrls::text from pg_roles where rolname = 'service_role'),
		(select string_agg(extname, ' ' order by extname) from pg_extension where extname in ('pgcrypto','uuid-ossp','pg_stat_statements')),
		(select count(*)::text from pg_namespace where nspname in ('auth','storage','extensions','realtime','graphql_public')),
		(select count(*)::text from pg_event_trigger where evtname in ('pgrst_ddl_watch','pgrst_drop_watch')),
		(select count(*)::text from pg_publication where pubname = 'supabase_realtime'),
		(select count(*)::text from auth.schema_migrations))`).Scan(&facts)
	if err != nil {
		t.Fatal(err)
	}
	if want := "false,true,pg_stat_statements pgcrypto uuid-ossp,5,2,1,7"; !strings.EqualFold(facts, want) {
		t.Fatalf("facts = %q, want %q", facts, want)
	}
}

func itoa(n int) string {
	var b [20]byte
	i := len(b)
	for n > 0 || i == len(b) {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
