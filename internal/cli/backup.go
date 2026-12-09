package cli

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/kilerstack/kilerstack/internal/backup"
)

const backupUsage = `  kilerstack backup run <ref> | --all
  kilerstack backup list [<ref>] [--json]
  kilerstack backup restore <id> [--name NAME] [--ref REF] [--jwt-secret SECRET]
  kilerstack backup download <id> <file> [--storage]
  kilerstack backup delete <id>
  kilerstack backup check            try the off-server bucket (write, read, delete a small object)`

func init() {
	Register(Command{Name: "backup", Usage: backupUsage, Run: runBackup})
}

func runBackup(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage:\n%s", backupUsage)
	}
	sub, rest := args[0], args[1:]
	fs := newFlagSet("backup " + sub)
	all := fs.Bool("all", false, "run: back up every project (like the nightly run)")
	asJSON := fs.Bool("json", false, "print JSON")
	name := fs.String("name", "", "restore: name of the new project")
	ref := fs.String("ref", "", "restore: ref of the new project")
	secret := fs.String("jwt-secret", "", "restore: JWT secret of the new project (default: a new one)")
	storage := fs.Bool("storage", false, "download: the storage archive instead of the database dump")
	pos, err := parseFlags(fs, rest)
	if err != nil {
		return err
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(2 * time.Hour)
	defer cancel()

	needID := func(n int, usage string) (int64, error) {
		if len(pos) != n {
			return 0, errors.New("usage: kilerstack backup " + usage)
		}
		return strconv.ParseInt(pos[0], 10, 64)
	}

	switch sub {
	case "check":
		var out struct {
			OK      bool   `json:"ok"`
			Enabled bool   `json:"enabled"`
			Message string `json:"message"`
		}
		if err := c.Do(ctx, "POST", "/backups/check", nil, &out); err != nil {
			return err
		}
		if !out.OK {
			return errors.New(out.Message)
		}
		fmt.Println("off-server bucket works: wrote, read and deleted a test object")
		return nil
	case "run":
		if *all {
			var out struct {
				Results []backup.RunAllResult `json:"results"`
			}
			if err := c.Do(ctx, "POST", "/backups/run-all", nil, &out); err != nil {
				return err
			}
			if *asJSON {
				return printJSON(out)
			}
			failed := 0
			for _, r := range out.Results {
				if r.Error != "" {
					failed++
					fmt.Printf("%s: FAILED: %s\n", r.Ref, r.Error)
					continue
				}
				fmt.Printf("%s: backup %d (%s), pruned %d\n", r.Ref, r.Backup.ID, humanSize(r.Backup.Size), r.Pruned)
			}
			if failed > 0 {
				return fmt.Errorf("%d backup(s) failed", failed)
			}
			return nil
		}
		if len(pos) != 1 {
			return errors.New("usage: kilerstack backup run <ref> | --all")
		}
		var b backup.Backup
		if err := c.Do(ctx, "POST", "/projects/"+esc(pos[0])+"/backups", nil, &b); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(b)
		}
		fmt.Printf("backup %d of %s: %s", b.ID, b.Ref, humanSize(b.Size))
		if b.StoragePath != "" {
			fmt.Printf(" + storage %s", humanSize(b.StorageSize))
		}
		fmt.Println()
		return nil
	case "list":
		if len(pos) > 1 {
			return errors.New("usage: kilerstack backup list [<ref>]")
		}
		path := "/backups"
		if len(pos) == 1 {
			path = "/projects/" + esc(pos[0]) + "/backups"
		}
		var out struct {
			Backups []backup.Backup `json:"backups"`
		}
		if err := c.Do(ctx, "GET", path, nil, &out); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tPROJECT\tKIND\tCREATED (UTC)\tDATABASE\tSTORAGE\tOFF-SITE")
		for _, b := range out.Backups {
			st := "-"
			if b.StoragePath != "" {
				st = humanSize(b.StorageSize)
			}
			off := "-"
			if b.Remote {
				off = "yes"
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", b.ID, b.Ref, b.Kind, b.CreatedAt.UTC().Format("2006-01-02 15:04"), humanSize(b.Size), st, off)
		}
		return tw.Flush()
	case "restore":
		id, err := needID(1, "restore <id> [--name NAME] [--ref REF] [--jwt-secret SECRET]")
		if err != nil {
			return err
		}
		var out map[string]any
		body := map[string]string{"name": *name, "ref": *ref, "jwt_secret": *secret}
		if err := c.Do(ctx, "POST", fmt.Sprintf("/backups/%d/restore", id), body, &out); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out)
		}
		fmt.Printf("restored backup %d into new project %v (%v)\nurl: %v\n", id, out["ref"], out["name"], out["url"])
		return nil
	case "download":
		if len(pos) != 2 {
			return errors.New("usage: kilerstack backup download <id> <file> [--storage]")
		}
		id, err := strconv.ParseInt(pos[0], 10, 64)
		if err != nil {
			return err
		}
		path := fmt.Sprintf("/backups/%d/download", id)
		if *storage {
			path += "?part=storage"
		}
		n, err := c.Download(ctx, path, pos[1])
		if err != nil {
			return err
		}
		fmt.Printf("saved %s (%s)\n", pos[1], humanSize(n))
		return nil
	case "delete":
		id, err := needID(1, "delete <id>")
		if err != nil {
			return err
		}
		if err := c.Do(ctx, "DELETE", fmt.Sprintf("/backups/%d", id), nil, nil); err != nil {
			return err
		}
		fmt.Printf("deleted backup %d\n", id)
		return nil
	}
	return fmt.Errorf("unknown backup command %q\nusage:\n%s", sub, backupUsage)
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
