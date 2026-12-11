package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Part lets another package (internal/plugin) add files to the functions
// archive of a backup and take part in its restore. The package registers it
// from init(); backup cannot import it (that package takes backups itself).
type Part struct {
	// Take returns files for the functions archive (archive name -> content).
	// Names start with a dot so they never look like a function. nil: none.
	Take func(ctx context.Context, a *app.App, ref string) (map[string][]byte, error)
	// LoadDump runs instead of the plain pg_restore when it returns handled.
	LoadDump func(ctx context.Context, a *app.App, rc *RestoreContext) (handled bool, err error)
	// After runs when the dump and the functions archive are in place under
	// the new ref, before the project starts again.
	After func(ctx context.Context, a *app.App, rc *RestoreContext) error
}

var (
	partsMu sync.Mutex
	parts   []Part
)

// RegisterPart adds a Part. Call it from init().
func RegisterPart(p Part) {
	partsMu.Lock()
	defer partsMu.Unlock()
	parts = append(parts, p)
}

func allParts() []Part {
	partsMu.Lock()
	defer partsMu.Unlock()
	return append([]Part(nil), parts...)
}

// RestoreContext describes a restore in progress.
type RestoreContext struct {
	OldRef  string           // ref of the project the backup was taken from
	Project *project.Project // the new project
	// DumpInContainer is the path of the dump inside the Postgres container.
	DumpInContainer string
	archive         string // functions archive on the host ("" when the backup has none)
}

// ReadFile returns one file of the functions archive, or nil when the backup
// has no such file. Files larger than 8 MB are refused.
func (rc *RestoreContext) ReadFile(name string) ([]byte, error) {
	if rc.archive == "" {
		return nil, nil
	}
	return readTarGzFile(rc.archive, name, 8<<20)
}

func readTarGzFile(src, name string, max int64) ([]byte, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if path.Clean(hdr.Name) != name || hdr.Typeflag != tar.TypeReg {
			continue
		}
		if hdr.Size > max {
			return nil, fmt.Errorf("%s in the archive is too large", name)
		}
		return io.ReadAll(io.LimitReader(tr, hdr.Size))
	}
}

// partFiles collects the archive files of every Part.
func partFiles(ctx context.Context, a *app.App, ref string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, p := range allParts() {
		if p.Take == nil {
			continue
		}
		files, err := p.Take(ctx, a, ref)
		if err != nil {
			return nil, err
		}
		for k, v := range files {
			out[k] = v
		}
	}
	return out, nil
}

// PgRestore runs pg_restore inside the Postgres container on db. user ""
// is the superuser over the local socket; another user logs in over TCP
// with its password, so the restore has that login's rights only.
func PgRestore(ctx context.Context, a *app.App, db, user, password string, args ...string) error {
	cmd := []string{"exec"}
	if user != "" {
		// PGOPTIONS of the container sets superuser-only parameters (dev.md, "Postgres container log").
		cmd = append(cmd, "-e", "PGOPTIONS=", "-e", "PGPASSWORD="+password)
	}
	cmd = append(cmd, a.Cfg.DBHost(), "pg_restore", "-d", db)
	if user == "" {
		cmd = append(cmd, "-U", "supabase_admin")
	} else {
		cmd = append(cmd, "-h", "127.0.0.1", "-U", user)
	}
	cmd = append(cmd, args...)
	var errb bytes.Buffer
	rs := exec.CommandContext(ctx, a.Cfg.DockerBin, cmd...)
	rs.Stderr = &errb
	runErr := rs.Run()
	if errs := restoreErrors(errb.String()); len(errs) > 0 {
		return fmt.Errorf("pg_restore: %s", strings.Join(firstN(errs, 5), "; "))
	} else if runErr != nil {
		return fmt.Errorf("pg_restore: %s %w", strings.TrimSpace(errb.String()), runErr)
	}
	return nil
}

// PgRestoreList returns the table of contents of a dump (pg_restore -l).
func PgRestoreList(ctx context.Context, a *app.App, dumpInContainer string) (string, error) {
	var out, errb bytes.Buffer
	c := exec.CommandContext(ctx, a.Cfg.DockerBin, "exec", a.Cfg.DBHost(), "pg_restore", "-l", dumpInContainer)
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("pg_restore -l: %s %w", strings.TrimSpace(errb.String()), err)
	}
	return out.String(), nil
}

// WriteInContainer writes a small file into the Postgres container (for
// pg_restore -L lists). The file is readable by every user of the container.
func WriteInContainer(ctx context.Context, a *app.App, name string, data []byte) (string, func(), error) {
	p := "/tmp/gb-restore-" + name
	c := exec.CommandContext(ctx, a.Cfg.DockerBin, "exec", "-i", a.Cfg.DBHost(), "sh", "-c", "cat > "+p+" && chmod 644 "+p)
	c.Stdin = bytes.NewReader(data)
	var errb bytes.Buffer
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return "", nil, fmt.Errorf("write %s: %s %w", p, strings.TrimSpace(errb.String()), err)
	}
	cleanup := func() {
		_ = exec.CommandContext(context.WithoutCancel(ctx), a.Cfg.DockerBin, "exec", a.Cfg.DBHost(), "rm", "-f", p).Run()
	}
	return p, cleanup, nil
}
