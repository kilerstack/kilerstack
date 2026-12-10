package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kilerstack/kilerstack/internal/migrate"
	"github.com/kilerstack/kilerstack/internal/names"
)

const dbUsage = `  kilerstack db push <ref> <dir|file>... [--dry-run] [--include-all] [--json]
  kilerstack db migrations <ref>
  kilerstack db import <ref> [<postgres-url>] [--dry-run] [--clean] [--json]`

func init() {
	Register(Command{Name: "db", Usage: dbUsage, Run: runDB})
}

func runDB(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage:\n%s", dbUsage)
	}
	switch args[0] {
	case "push":
		return runPush(args[1:])
	case "migrations":
		return runMigrations(args[1:])
	case "import":
		return runImport(args[1:])
	}
	return fmt.Errorf("unknown db command %q\nusage:\n%s", args[0], dbUsage)
}

// push: kilerstack db push <ref> <dir>   (Supabase layout: <version>_<name>.sql)
//
//	kilerstack db push <ref> a.sql 006_b.sql 007_c.sql   (any layout, order as given)
func runPush(args []string) error {
	fs := newFlagSet("db push")
	dry := fs.Bool("dry-run", false, "run every pending file in a transaction, report all errors, roll back")
	includeAll := fs.Bool("include-all", false, "also apply files older than the newest applied version")
	asJSON := fs.Bool("json", false, "print the JSON result")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return errors.New("usage: kilerstack db push <ref> <dir|file>... [--dry-run] [--include-all]")
	}
	ref, paths := pos[0], pos[1:]
	files, warns, err := migrate.Collect(paths)
	if err != nil {
		return err
	}
	for _, w := range warns {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(30 * time.Minute)
	defer cancel()
	var res migrate.PushResult
	apiErr := c.Do(ctx, "POST", "/projects/"+esc(ref)+"/db/push", map[string]any{"files": files, "dry_run": *dry, "include_all": *includeAll}, &res)
	var ae *Error
	if apiErr != nil && !(errors.As(apiErr, &ae) && ae.Status == 422) {
		return apiErr
	}
	if *asJSON {
		if err := printJSON(res); err != nil {
			return err
		}
	} else {
		printPush(&res)
	}
	if res.Failed > 0 {
		if *dry {
			return fmt.Errorf("dry run found errors in %d file(s)", res.Failed)
		}
		return fmt.Errorf("push stopped at a failing file; %d file(s) were applied before it", res.Applied)
	}
	return nil
}

func printPush(r *migrate.PushResult) {
	title := "push"
	if r.DryRun {
		title = "push (dry run, nothing was changed)"
	}
	fmt.Printf("db %s: %d applied, %d already applied, %d failed\n", title, r.Applied, r.AlreadyApplied, r.Failed)
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, f := range r.Files {
		fmt.Fprintf(tw, "  %s\t%s\t%d stmts\n", f.Status, f.Name, f.Statements)
	}
	_ = tw.Flush()
	for _, f := range r.Files {
		for _, e := range f.Errors {
			fmt.Printf("\nERROR in %s", f.Name)
			if e.Index > 0 {
				fmt.Printf(", statement %d", e.Index)
			}
			fmt.Printf(":\n  %s\n", e.Error)
			if e.Statement != "" {
				fmt.Printf("  %s\n", e.Statement)
			}
		}
	}
	if len(r.Warnings) > 0 {
		fmt.Println("\nwarnings:")
		for _, w := range r.Warnings {
			fmt.Println("  -", w)
		}
	}
}

func runMigrations(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: kilerstack db migrations <ref>")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out struct {
		Migrations []struct {
			Version    string `json:"version"`
			Name       string `json:"name"`
			Statements int    `json:"statements"`
		} `json:"migrations"`
	}
	if err := c.Do(ctx, "GET", "/projects/"+esc(args[0])+"/db/migrations", nil, &out); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tNAME\tSTATEMENTS")
	for _, m := range out.Migrations {
		fmt.Fprintf(tw, "%s\t%s\t%d\n", m.Version, m.Name, m.Statements)
	}
	return tw.Flush()
}

func runImport(args []string) error {
	fs := newFlagSet("db import")
	dry := fs.Bool("dry-run", false, "read both sides and report; change nothing in the project")
	clean := fs.Bool("clean", false, "replace data that exists in the project (second pass at cutover)")
	asJSON := fs.Bool("json", false, "print the JSON report")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return errors.New("usage: kilerstack db import <ref> [<postgres-url>] [--dry-run] [--clean]  (url may come from KILERSTACK_SOURCE_DB_URL)")
	}
	ref := pos[0]
	src := names.Getenv("KILERSTACK_SOURCE_DB_URL")
	if len(pos) == 2 {
		src = pos[1]
	}
	if src == "" {
		return errors.New("no source URL: pass it as an argument or set KILERSTACK_SOURCE_DB_URL")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(6 * time.Hour)
	defer cancel()
	var out struct {
		Report  migrate.ImportReport `json:"report"`
		Seconds int                  `json:"seconds"`
		Message string               `json:"message"`
	}
	apiErr := c.Do(ctx, "POST", "/projects/"+esc(ref)+"/db/import",
		map[string]any{"source_url": src, "dry_run": *dry, "clean": *clean}, &out)
	var ae *Error
	if apiErr != nil && !(errors.As(apiErr, &ae) && ae.Status == 422) {
		return apiErr
	}
	if *asJSON {
		if err := printJSON(out); err != nil {
			return err
		}
	} else {
		printImport(&out.Report, out.Seconds)
	}
	if apiErr != nil {
		return fmt.Errorf("import failed: %s", out.Message)
	}
	if *dry && len(out.Report.Errors)+len(out.Report.SchemaCheck) > 0 {
		return fmt.Errorf("dry run found %d problem(s)", len(out.Report.Errors)+len(out.Report.SchemaCheck))
	}
	return nil
}

func printImport(r *migrate.ImportReport, seconds int) {
	mode := "import"
	if r.DryRun {
		mode = "import (dry run, nothing was changed in the project)"
	}
	fmt.Printf("db %s from PostgreSQL %s, %d s\n\n", mode, r.SourceVersion, seconds)
	fmt.Printf("schemas moved: %s (public has %d tables)\n", strings.Join(r.Schemas, ", "), r.PublicTables)
	if r.DryRun && r.SchemaChecked {
		if len(r.SchemaCheck) == 0 {
			fmt.Println("  schema check: restores cleanly into a scratch database")
		}
		for _, e := range r.SchemaCheck {
			fmt.Println("  schema check error:", e)
		}
	} else if r.PublicRestored {
		fmt.Println("  restored")
	}
	fmt.Println("\nextensions:")
	for _, e := range r.Extensions {
		fmt.Printf("  %-12s %-22s (schema %s)\n", e.Action, e.Name, e.Schema)
	}
	fmt.Println("\nauth tables (column mapping):")
	for _, t := range r.Auth {
		fmt.Printf("  auth.%-16s source rows %-7d copied %-7d\n", t.Table, t.SourceRows, t.Copied)
		if len(t.SourceOnly) > 0 {
			fmt.Printf("      dropped (project has no such column): %s\n", strings.Join(t.SourceOnly, ", "))
		}
		if len(t.SourceOnlyNN) > 0 {
			fmt.Printf("      !! these dropped columns hold data: %s\n", strings.Join(t.SourceOnlyNN, ", "))
		}
		if len(t.TargetOnly) > 0 {
			fmt.Printf("      project defaults fill: %s\n", strings.Join(t.TargetOnly, ", "))
		}
		for _, d := range t.TypeDiff {
			fmt.Printf("      type differs: %s\n", d)
		}
		for _, p := range t.Problems {
			fmt.Printf("      PROBLEM: %s\n", p)
		}
	}
	if len(r.AuthTriggers) > 0 {
		fmt.Println("\ntriggers on auth tables (recreated after the copy):")
		for _, t := range r.AuthTriggers {
			fmt.Println("  ", t)
		}
	}
	if len(r.Storage) > 0 {
		fmt.Println("\nstorage metadata:")
		for _, t := range r.Storage {
			fmt.Printf("  storage.%-10s source rows %-7d copied %-7d\n", t.Table, t.SourceRows, t.Copied)
		}
		fmt.Printf("  policies: %d\n", r.StoragePolicy)
	}
	if len(r.Realtime) > 0 {
		fmt.Printf("\nrealtime publication: %s\n", strings.Join(r.Realtime, ", "))
	}
	if r.CronJobs > 0 {
		fmt.Printf("\ncron jobs: %d (%s)", r.CronJobs, strings.Join(r.CronJobNames, ", "))
		if r.CronCopied {
			fmt.Println(" copied to the shim")
		} else {
			fmt.Println(" not copied")
		}
	}
	if r.MigrationsRows > 0 {
		fmt.Printf("\nmigration history: %d rows copied\n", r.MigrationsRows)
	}
	if len(r.Warnings) > 0 {
		fmt.Println("\nwarnings:")
		for _, w := range r.Warnings {
			fmt.Println("  -", w)
		}
	}
	if len(r.Errors) > 0 {
		fmt.Println("\nERRORS:")
		for _, e := range r.Errors {
			fmt.Println("  -", e)
		}
	}
}
