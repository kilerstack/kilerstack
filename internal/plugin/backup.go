package plugin

// Plugins in backups. The plugin schema is in the project dump. The package
// of each installed version, the install records, the applied migrations and
// the settings (never secret values) go into the functions archive:
//
//	.kilerstack-plugins.json        snapshot of the records
//	.kilerstack-plugins/<id>/...    the package
//
// A restore loads the dump in two passes, so no SQL that a plugin wrote runs
// as a superuser (a CHECK constraint or a domain of a plugin table calls plugin
// code for every row that COPY loads):
//
//  1. as superuser: everything except the plugin schemas and the plugin
//     triggers (plugin_<_id>__<n>);
//  2. per plugin, as its new login: the objects and rows of its schema
//     (--no-owner --no-privileges).
//
// Then the records come back under the new ref, and grants, triggers and
// cron jobs are made again for the new login. Secrets are not in a backup: a
// plugin with a required secret is needs-setup until it is set again.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/backup"
	"github.com/kilerstack/kilerstack/internal/functions"
	"github.com/kilerstack/kilerstack/internal/pg"
)

const (
	snapFile = ".kilerstack-plugins.json"
	snapDir  = ".kilerstack-plugins"
)

type snapshot struct {
	Ref     string       `json:"ref"`
	DBName  string       `json:"db_name"`
	Plugins []snapPlugin `json:"plugins"`
}

type snapPlugin struct {
	ID         string             `json:"id"`
	Version    string             `json:"version"`
	Disabled   bool               `json:"disabled"`
	Orphaned   bool               `json:"data_orphaned"`
	Manifest   json.RawMessage    `json:"manifest"`
	Migrations []AppliedMigration `json:"migrations"`
	Settings   map[string]any     `json:"settings"`
}

// takePart adds the plugin records and packages of a project to a backup.
func takePart(ctx context.Context, a *app.App, ref string) (map[string][]byte, error) {
	s := shared(a.Manager)
	recs, err := s.records(ctx, ref)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	p, err := a.Manager.Get(ctx, ref)
	if err != nil {
		return nil, err
	}
	snap := snapshot{Ref: ref, DBName: p.DBName}
	files := map[string][]byte{}
	for _, r := range recs {
		raw, err := json.Marshal(r.Manifest)
		if err != nil {
			return nil, err
		}
		sp := snapPlugin{ID: r.ID, Version: r.Version, Disabled: r.Disabled, Orphaned: r.Orphaned, Manifest: raw}
		if sp.Migrations, err = s.migrations(ctx, ref, r.ID); err != nil {
			return nil, err
		}
		if sp.Settings, err = s.storedSettings(ctx, ref, r.ID); err != nil {
			return nil, err
		}
		snap.Plugins = append(snap.Plugins, sp)
		dir := s.packageDir(ref, r.ID)
		list, err := walkPackage(dir)
		if err != nil {
			// The database part is still worth a backup; a restore then marks the plugin as error.
			a.Log.Warn("backup: plugin package is not readable; backing up without it", "ref", ref, "plugin", r.ID, "err", err)
			continue
		}
		for _, rel := range list {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return nil, err
			}
			files[snapDir+"/"+r.ID+"/"+rel] = b
		}
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, err
	}
	files[snapFile] = data
	return files, nil
}

func readSnapshot(rc *backup.RestoreContext) (*snapshot, error) {
	data, err := rc.ReadFile(snapFile)
	if err != nil || data == nil {
		return nil, err
	}
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("plugin snapshot: %w", err)
	}
	for _, sp := range snap.Plugins {
		if !ValidID(sp.ID) {
			return nil, fmt.Errorf("bad plugin id %q in the backup", sp.ID)
		}
	}
	if len(snap.Plugins) == 0 {
		return nil, nil
	}
	return &snap, nil
}

// tocTypes are the entry types of pg_restore -l, longest first.
var tocTypes = func() []string {
	t := []string{"MATERIALIZED VIEW DATA", "PUBLICATION TABLES IN SCHEMA", "TEXT SEARCH CONFIGURATION", "TEXT SEARCH DICTIONARY",
		"TEXT SEARCH TEMPLATE", "TEXT SEARCH PARSER", "FOREIGN DATA WRAPPER", "PROCEDURAL LANGUAGE", "SEQUENCE OWNED BY",
		"MATERIALIZED VIEW", "PUBLICATION TABLE", "DATABASE PROPERTIES", "CHECK CONSTRAINT", "OPERATOR FAMILY", "OPERATOR CLASS",
		"ACCESS METHOD", "EVENT TRIGGER", "FK CONSTRAINT", "FOREIGN TABLE", "LARGE OBJECT", "SEQUENCE SET", "USER MAPPING",
		"INDEX ATTACH", "ROW SECURITY", "DEFAULT ACL", "SHELL TYPE", "TABLE DATA", "BLOB", "BLOBS", "ACL", "AGGREGATE", "CAST",
		"COLLATION", "COMMENT", "CONSTRAINT", "CONVERSION", "DATABASE", "DEFAULT", "DOMAIN", "ENCODING", "EXTENSION", "FUNCTION",
		"INDEX", "OPERATOR", "POLICY", "PROCEDURE", "PUBLICATION", "RULE", "SCHEMA", "SEARCHPATH", "SEQUENCE", "SERVER",
		"STATISTICS", "STDSTRINGS", "SUBSCRIPTION", "TABLE", "TRANSFORM", "TRIGGER", "TYPE", "VIEW"}
	sort.SliceStable(t, func(i, j int) bool { return len(t[i]) > len(t[j]) })
	return t
}()

var tocLineRe = regexp.MustCompile(`^\d+; \d+ \d+ (.*)$`)

// tocEntry splits the description of a TOC line into type, schema and the rest.
func tocEntry(line string) (typ, schema, rest string, ok bool) {
	m := tocLineRe.FindStringSubmatch(line)
	if m == nil {
		return "", "", "", false
	}
	for _, t := range tocTypes {
		if after, found := strings.CutPrefix(m[1], t+" "); found {
			schema, rest, _ = strings.Cut(after, " ")
			return t, schema, rest, true
		}
	}
	return "", "", "", false
}

// splitTOC sorts the lines of pg_restore -l: lines of a plugin schema (or of
// the schema itself) go to that plugin, plugin triggers are dropped (they are
// made again), the rest is the superuser pass. Row policies outside the plugin
// schemas (and their comments) go to a last superuser pass (late): a policy
// of the app can call an exported plugin function, which exists only after
// the plugin passes.
func splitTOC(toc string, ids []string) (rest, late string, perPlugin map[string]string) {
	perPlugin = map[string]string{}
	schemas := map[string]string{}
	trig := map[string]*regexp.Regexp{}
	for _, id := range ids {
		schemas[SchemaName(id)] = id
		trig[id] = regexp.MustCompile(`(^| )` + regexp.QuoteMeta("plugin_"+underscored(id)) + `__[0-9]+( |$)`)
	}
	var b, l strings.Builder
	parts := map[string]*strings.Builder{}
	sc := bufio.NewScanner(strings.NewReader(toc))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		typ, schema, rest, ok := tocEntry(line)
		owner := ""
		if ok {
			if id, hit := schemas[schema]; hit {
				owner = id
			} else if schema == "-" {
				name := strings.TrimPrefix(rest, "SCHEMA ")
				name, _, _ = strings.Cut(name, " ")
				if id, hit := schemas[name]; hit {
					owner = "skip:" + id // the schema itself, its ACL and comment: kilerstack makes the schema
				}
			}
			if owner == "" && (typ == "TRIGGER" || typ == "COMMENT") {
				for id, re := range trig {
					if re.MatchString(rest) {
						owner = "skip:" + id
					}
				}
			}
		}
		switch {
		case strings.HasPrefix(owner, "skip:"):
		case owner == "" && ok && (typ == "POLICY" || (typ == "COMMENT" && strings.HasPrefix(rest, "POLICY "))):
			l.WriteString(line + "\n")
		case owner != "":
			if parts[owner] == nil {
				parts[owner] = &strings.Builder{}
			}
			parts[owner].WriteString(line + "\n")
		default:
			b.WriteString(line + "\n")
		}
	}
	for id, sb := range parts {
		perPlugin[id] = sb.String()
	}
	return b.String(), l.String(), perPlugin
}

// loadDump loads a dump that holds plugin schemas (see the top of the file).
func loadDump(ctx context.Context, a *app.App, rc *backup.RestoreContext) (bool, error) {
	snap, err := readSnapshot(rc)
	if err != nil || snap == nil {
		return false, err
	}
	s := shared(a.Manager)
	p := rc.Project
	ids := make([]string, 0, len(snap.Plugins))
	for _, sp := range snap.Plugins {
		ids = append(ids, sp.ID)
	}
	// The new logins first: the ACLs of the dump may name the old ones.
	for _, id := range ids {
		if err := ensureLogin(ctx, s.m, p, id, true); err != nil {
			return true, err
		}
	}
	// Old logins that no longer exist get a NOLOGIN stand-in for the restore.
	var temp, old []string
	if err := withTemplate(ctx, s, func(conn *pgx.Conn) error {
		for _, id := range ids {
			name := LoginName(snap.DBName, id)
			if name == LoginName(p.DBName, id) {
				continue
			}
			old = append(old, name)
			var exists bool
			if err := conn.QueryRow(ctx, `select exists(select from pg_roles where rolname = $1)`, name).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				if _, err := conn.Exec(ctx, "create role "+pg.QuoteIdent(name)+" nologin"); err != nil {
					return err
				}
				temp = append(temp, name)
			}
		}
		return nil
	}); err != nil {
		return true, err
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		_ = withTemplate(bg, s, func(conn *pgx.Conn) error {
			for _, name := range temp {
				if _, err := conn.Exec(bg, "drop role if exists "+pg.QuoteIdent(name)); err != nil {
					s.m.Log.Warn("plugin restore: drop stand-in role", "role", name, "err", err)
				}
			}
			return nil
		})
	}()

	toc, err := backup.PgRestoreList(ctx, a, rc.DumpInContainer)
	if err != nil {
		return true, err
	}
	rest, late, per := splitTOC(toc, ids)
	list, cleanup, err := backup.WriteInContainer(ctx, a, p.Ref+".main.list", []byte(rest))
	if err != nil {
		return true, err
	}
	defer cleanup()
	if err := backup.PgRestore(ctx, a, p.DBName, "", "", "--clean", "--if-exists", "-L", list, rc.DumpInContainer); err != nil {
		return true, err
	}
	for _, id := range ids {
		if err := s.withAdmin(ctx, p, func(tx pgx.Tx) error { return ensureSchema(ctx, tx.Conn(), p, id) }); err != nil {
			return true, err
		}
		if per[id] == "" {
			continue
		}
		l, clean, err := backup.WriteInContainer(ctx, a, p.Ref+"."+id+".list", []byte(per[id]))
		if err != nil {
			return true, err
		}
		err = backup.PgRestore(ctx, a, p.DBName, LoginName(p.DBName, id), loginPassword(a.Cfg, p.DBName, id),
			"--no-owner", "--no-privileges", "--single-transaction", "-L", l, rc.DumpInContainer)
		clean()
		if err != nil {
			return true, fmt.Errorf("plugin %s data: %w", id, err)
		}
	}
	// Row policies of the app last: they can call exported plugin functions.
	if strings.TrimSpace(late) != "" {
		l, clean, err := backup.WriteInContainer(ctx, a, p.Ref+".late.list", []byte(late))
		if err != nil {
			return true, err
		}
		err = backup.PgRestore(ctx, a, p.DBName, "", "", "--clean", "--if-exists", "-L", l, rc.DumpInContainer)
		clean()
		if err != nil {
			return true, fmt.Errorf("row policies: %w", err)
		}
	}
	// What the dump granted to the old logins in this database goes.
	if len(old) > 0 {
		err := s.withAdmin(ctx, p, func(tx pgx.Tx) error {
			for _, name := range old {
				if _, err := tx.Exec(ctx, "drop owned by "+pg.QuoteIdent(name)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return true, err
		}
	}
	return true, nil
}

func withTemplate(ctx context.Context, s *Service, f func(*pgx.Conn) error) error {
	conn, err := s.m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return f(conn)
}

// afterRestore brings the records and packages back under the new ref and
// makes grants, triggers and cron jobs again for the new logins.
func afterRestore(ctx context.Context, a *app.App, rc *backup.RestoreContext) error {
	snap, err := readSnapshot(rc)
	if err != nil || snap == nil {
		return err
	}
	s := shared(a.Manager)
	p := rc.Project
	fnDir := filepath.Join(a.Cfg.DataDir, "functions", p.Ref)
	defer os.RemoveAll(filepath.Join(fnDir, snapDir))
	defer os.Remove(filepath.Join(fnDir, snapFile))
	var errs []error
	for _, sp := range snap.Plugins {
		if err := s.restoreOne(ctx, p.Ref, fnDir, sp); err != nil {
			s.m.Log.Error("plugin restore", "ref", p.Ref, "plugin", sp.ID, "err", err)
			_, _ = s.m.Meta.Exec(ctx, `update plugins set status = $3, error = $4 where ref = $1 and id = $2`,
				p.Ref, sp.ID, StatusError, "restore: "+err.Error())
			errs = append(errs, fmt.Errorf("plugin %s: %w", sp.ID, err))
		}
	}
	if len(errs) > 0 {
		a.Log.Warn("restored plugins have errors; see their status", "ref", p.Ref, "err", errors.Join(errs...))
	}
	return nil
}

func (s *Service) restoreOne(ctx context.Context, ref, fnDir string, sp snapPlugin) error {
	p, err := s.m.Get(ctx, ref)
	if err != nil {
		return err
	}
	m, ps := ParseManifestJSON(sp.Manifest)
	if ps != nil {
		return ps
	}
	src := filepath.Join(fnDir, snapDir, sp.ID)
	if err := s.storePackage(ref, sp.ID, src); err != nil {
		return fmt.Errorf("package: %w", err)
	}
	status := StatusInstalled
	if sp.Orphaned {
		status = StatusOrphaned
	}
	err = pgx.BeginFunc(ctx, s.m.Meta, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into plugins (ref, id, version, status, disabled, data_orphaned, manifest)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (ref, id) do update set version = excluded.version, status = excluded.status, disabled = excluded.disabled,
			  data_orphaned = excluded.data_orphaned, manifest = excluded.manifest, error = '', updated_at = now()`,
			ref, sp.ID, sp.Version, status, sp.Disabled, sp.Orphaned, []byte(sp.Manifest)); err != nil {
			return err
		}
		for _, mg := range sp.Migrations {
			if _, err := tx.Exec(ctx, `insert into plugin_migrations (ref, id, file, checksum, applied_at) values ($1, $2, $3, $4, $5)
				on conflict do nothing`, ref, sp.ID, mg.File, mg.Checksum, mg.AppliedAt); err != nil {
				return err
			}
		}
		for k, v := range sp.Settings {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into plugin_settings (ref, id, key, value) values ($1, $2, $3, $4)
				on conflict do nothing`, ref, sp.ID, k, raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if sp.Orphaned {
		return ensureLogin(ctx, s.m, p, sp.ID, false)
	}
	if err := s.withLogin(ctx, p, sp.ID, migrationTimeout, func(conn *pgx.Conn) error {
		return syncSettings(ctx, conn, sp.ID, EffectiveSettings(m, sp.Settings))
	}); err != nil {
		return err
	}
	if err := s.applyDB(ctx, p, LoginName(p.DBName, sp.ID), m, !sp.Disabled); err != nil {
		return err
	}
	if err := functions.SetOwnedDisabled(ctx, s.m, ref, sp.ID, sp.Disabled); err != nil {
		return err
	}
	_, err = s.refreshStatus(ctx, ref, sp.ID)
	return err
}

// ParseManifestJSON reads a stored manifest (JSON) and validates it.
func ParseManifestJSON(raw []byte) (*Manifest, Problems) {
	m := &Manifest{}
	if err := json.Unmarshal(raw, m); err != nil {
		return nil, Problems{{File: ManifestFile, Msg: "stored manifest: " + err.Error()}}
	}
	if ps := m.Validate(); ps != nil {
		return nil, ps
	}
	return m, nil
}
