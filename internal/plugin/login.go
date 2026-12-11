package plugin

// The database login of a plugin in one project: p_<ref>_pl_<_id>.
//
//	LOGIN NOINHERIT, no superuser, createrole, createdb, replication, bypassrls
//	CONNECT on its own project database only, member of no role
//	owner of schema plugin_<_id>; other rights only through manifest grants
//	password: HMAC of the cluster DB password with its own label (never stored)
//
// Like the functions login (internal/functions/dbrole.go) it is created when
// needed and repaired at every project start.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// connLimit caps the connections of one plugin login (functions, cron, health).
const connLimit = 20

// loginPassword derives the password of a plugin login.
func loginPassword(cfg *config.Config, dbName, id string) string {
	mac := hmac.New(sha256.New, []byte(cfg.DBPassword))
	mac.Write([]byte("kilerstack/plugin-db-login/v1\x00" + dbName + "\x00" + id))
	return hex.EncodeToString(mac.Sum(nil))
}

// idFromLogin returns the plugin id of a login name of dbName, if it is one.
// The id is checked: only names this package makes are accepted.
func idFromLogin(dbName, login string) (string, bool) {
	prefix := dbName + "_pl_"
	if len(login) <= len(prefix) || login[:len(prefix)] != prefix {
		return "", false
	}
	rest := login[len(prefix):]
	b := []byte(rest)
	for i, c := range b {
		if c == '_' {
			b[i] = '-'
		}
	}
	id := string(b)
	if !ValidID(id) || LoginName(dbName, id) != login {
		return "", false
	}
	return id, true
}

// ensureLogin creates or repairs the login of a plugin. canLogin false makes
// it a NOLOGIN owner role (an orphaned plugin whose data was kept).
func ensureLogin(ctx context.Context, m *project.Manager, p *project.Project, id string, canLogin bool) error {
	name := LoginName(p.DBName, id)
	if len(name) > 63 {
		return fmt.Errorf("login name %q is longer than 63 characters", name)
	}
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	// The password must not reach the server log.
	for _, q := range []string{"set log_statement = 'none'", "set log_min_error_statement = 'panic'"} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return err
		}
	}
	role, db := pg.QuoteIdent(name), pg.QuoteIdent(p.DBName)
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if _, err := conn.Exec(ctx, "create role "+role); err != nil && !isDuplicate(err) {
			return fmt.Errorf("create login: %w", err)
		}
	}
	login := "nologin"
	if canLogin {
		login = "login"
	}
	qs := []string{
		// Attributes are set every time: a role changed by hand is corrected.
		"alter role " + role + " with " + login + " noinherit nosuperuser nocreatedb nocreaterole noreplication nobypassrls" +
			" connection limit " + strconv.Itoa(connLimit) + " password " + pg.QuoteLiteral(loginPassword(m.Cfg, p.DBName, id)),
		"alter role " + role + " set search_path to " + pg.QuoteIdent(SchemaName(id)),
	}
	if canLogin {
		qs = append(qs, "grant connect on database "+db+" to "+role)
	} else {
		qs = append(qs, "revoke connect on database "+db+" from "+role)
	}
	for _, q := range qs {
		if _, err := conn.Exec(ctx, q); err != nil {
			return err
		}
	}
	// A plugin login is a member of no role. Remove any membership.
	rows, err := conn.Query(ctx, `select r.rolname from pg_auth_members am join pg_roles r on r.oid = am.roleid
		join pg_roles u on u.oid = am.member where u.rolname = $1`, name)
	if err != nil {
		return err
	}
	groups, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, g := range groups {
		if _, err := conn.Exec(ctx, "revoke "+pg.QuoteIdent(g)+" from "+role); err != nil {
			return err
		}
	}
	return nil
}

// ensureSchema creates the plugin schema owned by its login, or gives an
// existing one back to the login.
func ensureSchema(ctx context.Context, conn *pgx.Conn, p *project.Project, id string) error {
	schema, role := pg.QuoteIdent(SchemaName(id)), pg.QuoteIdent(LoginName(p.DBName, id))
	for _, q := range []string{
		"create schema if not exists " + schema + " authorization " + role,
		"alter schema " + schema + " owner to " + role,
		"revoke all on schema " + schema + " from public",
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// dropLogin removes a plugin login: what it owns or was granted in the
// project database, its CONNECT right and the role.
func dropLogin(ctx context.Context, m *project.Manager, p *project.Project, id string) error {
	name := LoginName(p.DBName, id)
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, name).Scan(&exists); err != nil || !exists {
		return err
	}
	role := pg.QuoteIdent(name)
	if dbc, err := m.AdminConn(ctx, p.DBName); err == nil {
		_, err = dbc.Exec(ctx, "drop owned by "+role)
		dbc.Close(context.WithoutCancel(ctx))
		if err != nil {
			return fmt.Errorf("drop owned by %s: %w", name, err)
		}
	}
	if _, err := conn.Exec(ctx, "revoke connect on database "+pg.QuoteIdent(p.DBName)+" from "+role); err != nil {
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "3D000" {
			return err
		}
	}
	_, err = conn.Exec(ctx, "drop role if exists "+role)
	return err
}

// loginDSN is the URL of a plugin login from the host (published port).
func loginDSN(cfg *config.Config, p *project.Project, id string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(LoginName(p.DBName, id), loginPassword(cfg, p.DBName, id)),
		Host:     net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.DBPort())),
		Path:     "/" + p.DBName,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

// functionDBURL is SUPABASE_DB_URL of a plugin function (inside the Docker network).
func functionDBURL(cfg *config.Config, p *project.Project, id string) string {
	dsn := cfg.ContainerDSNWithPassword(LoginName(p.DBName, id), loginPassword(cfg, p.DBName, id), p.DBName)
	return "postgresql" + dsn[len("postgres"):]
}

// connectAs opens a connection as the plugin login. Everything a plugin
// wrote (migrations, uninstall.sql, health, settings sync) runs on such a
// connection, never on a superuser one.
func connectAs(ctx context.Context, cfg *config.Config, p *project.Project, id string, timeout time.Duration) (*pgx.Conn, error) {
	cc, err := pgx.ParseConfig(loginDSN(cfg, p, id))
	if err != nil {
		return nil, err
	}
	cc.ConnectTimeout = 10 * time.Second
	cc.RuntimeParams["search_path"] = SchemaName(id)
	cc.RuntimeParams["application_name"] = names.Current().AppName + "-plugin"
	cc.RuntimeParams["statement_timeout"] = strconv.FormatInt(timeout.Milliseconds(), 10)
	return pgx.ConnectConfig(ctx, cc)
}

func isDuplicate(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42710"
}
