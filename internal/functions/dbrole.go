package functions

// The database login of a project's functions (SUPABASE_DB_URL).
//
// Supabase gives functions the postgres role. On kilerstack all projects share
// one Postgres cluster, and postgres may connect to every project database
// (and administers authenticator). That login would let a function of one
// project, or a package it imports, read every other project. So each project
// gets its own login role instead:
//
//	<db>_fn        LOGIN BYPASSRLS, CONNECT on its own database only
//	               password: HMAC of the cluster DB password (nothing stored,
//	               and a function cannot work back to the cluster password)
//	               member of service_role and functions_db (table rights)
//
// functions_db (no login, no CONNECT) holds the extra grants on the auth schema
// (template migration 0360). Grants inside a database go to functions_db and
// never to <db>_fn, so a backup restores into another project without
// "role does not exist" errors.
//
// Difference to Supabase: the login has the table rights of service_role plus
// the auth schema. It cannot run DDL or change objects that only postgres may
// change. Use migrations (db push) for schema changes.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0360_functions_db_role.sql
var dbRoleSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0360_functions_db_role", Target: dbschema.Template, SQL: dbRoleSQL})
}

// fnGroupRole is the shared group of every functions login (see the SQL file).
const fnGroupRole = "functions_db"

// deriveSecret returns hex(HMAC-SHA256(cluster, label)). Each label gives an
// independent secret; none of them reveals the cluster password.
func deriveSecret(cluster, label string) string {
	mac := hmac.New(sha256.New, []byte(cluster))
	mac.Write([]byte(label))
	return hex.EncodeToString(mac.Sum(nil))
}

// dbRoleName is the functions login of a project database.
func dbRoleName(dbName string) string { return dbName + "_fn" }

func (s *Service) dbRolePassword(dbName string) string {
	return deriveSecret(s.m.Cfg.DBPassword, "kilerstack/functions-db-login/v1\x00"+dbName)
}

// dbURL is SUPABASE_DB_URL of a project.
func (s *Service) dbURL(p *project.Project) string {
	dsn := s.m.Cfg.ContainerDSNWithPassword(dbRoleName(p.DBName), s.dbRolePassword(p.DBName), p.DBName)
	return strings.Replace(dsn, "postgres://", "postgresql://", 1)
}

// dbRoleTTL is how long a checked login is trusted. The CLI can delete and
// recreate a project (same ref) in another process; the server then repairs
// the login within this time.
const dbRoleTTL = 5 * time.Minute

func (s *Service) dbRoleFresh(ref string) bool {
	t, ok := s.dbRoles.Load(ref)
	return ok && time.Since(t.(time.Time)) < dbRoleTTL
}

// ensureDBRole creates or repairs the functions login of a project. It runs on
// the first request of a project and again after dbRoleTTL, so a changed
// cluster password or a lost grant repairs itself.
func (s *Service) ensureDBRole(ctx context.Context, p *project.Project) error {
	if s.dbRoleFresh(p.Ref) {
		return nil
	}
	s.roleMu.Lock()
	defer s.roleMu.Unlock()
	if s.dbRoleFresh(p.Ref) {
		return nil
	}
	name := dbRoleName(p.DBName)
	if len(name) > 63 {
		return fmt.Errorf("role name %q is too long", name)
	}
	conn, err := s.m.AdminConn(ctx, "template1")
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
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, name).Scan(&exists); err != nil {
		return err
	}
	role, db := pg.QuoteIdent(name), pg.QuoteIdent(p.DBName)
	if !exists {
		if _, err := conn.Exec(ctx, "create role "+role); err != nil && !isDuplicate(err) {
			return fmt.Errorf("create role: %w", err)
		}
	}
	for _, q := range []string{
		// Attributes are set every time: a role made by hand or by an older version is corrected.
		"alter role " + role + " with login inherit bypassrls nosuperuser nocreatedb nocreaterole noreplication password " +
			pg.QuoteLiteral(s.dbRolePassword(p.DBName)),
		"grant service_role, " + pg.QuoteIdent(fnGroupRole) + " to " + role,
		"grant connect on database " + db + " to " + role,
		`alter role ` + role + ` set search_path to "$user", public, extensions`,
	} {
		if _, err := conn.Exec(ctx, q); err != nil {
			return err
		}
	}
	s.dbRoles.Store(p.Ref, time.Now())
	return nil
}

// dropDBRole removes the functions login of a project that is being deleted.
// The project database still exists (OnProjectDelete runs first).
func (s *Service) dropDBRole(ctx context.Context, p *project.Project) error {
	s.dbRoles.Delete(p.Ref)
	name := dbRoleName(p.DBName)
	conn, err := s.m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var exists bool
	if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, name).Scan(&exists); err != nil || !exists {
		return err
	}
	role := pg.QuoteIdent(name)
	// DROP OWNED revokes the CONNECT grant and anything the role owns or was
	// granted in the project database.
	if dbc, err := s.m.AdminConn(ctx, p.DBName); err == nil {
		_, err = dbc.Exec(ctx, "drop owned by "+role)
		dbc.Close(context.WithoutCancel(ctx))
		if err != nil {
			return fmt.Errorf("drop owned by %s: %w", name, err)
		}
	}
	if _, err := conn.Exec(ctx, "revoke connect on database "+pg.QuoteIdent(p.DBName)+" from "+role); err != nil {
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "3D000" { // invalid_catalog_name: the DB is already gone
			return err
		}
	}
	_, err = conn.Exec(ctx, "drop role if exists "+role)
	return err
}

func isDuplicate(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "42710" // duplicate_object
}
