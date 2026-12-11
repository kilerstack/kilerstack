package backup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kilerstack/kilerstack/internal/project"
)

// RestoreOptions describes the new project that receives a backup.
type RestoreOptions struct {
	Name string `json:"name"`
	// Ref is optional (random when empty).
	Ref string `json:"ref"`
	// JWTSecret is optional. Pass the secret of the original project to keep
	// its API keys and sessions valid. The default is a new secret.
	JWTSecret string `json:"jwt_secret"`
}

// Restore creates a new project and loads a backup into it. The new
// project's database is replaced by the dump (pg_restore --clean), the storage
// and functions archives are unpacked, the function rows and settings are
// recorded, and the containers start again.
//
// The meta settings of the original project (project_env: SMTP, OAuth,
// function secrets) are not part of the dump and are not copied. A function
// that needs a secret works again once the secret is set.
//
// If the dump fails to load, the new project stays so that the error can be
// inspected; the error message names it.
func (s *Service) Restore(ctx context.Context, id int64, o RestoreOptions) (*project.Project, error) {
	b, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.ensureLocal(ctx, b); err != nil {
		return nil, err
	}
	dumpPath, err := s.abs(b.Path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dumpPath); err != nil {
		return nil, fmt.Errorf("backup file is missing: %w", err)
	}
	var tarPath string
	if b.StoragePath != "" {
		if tarPath, err = s.abs(b.StoragePath); err != nil {
			return nil, err
		}
		if _, err := os.Stat(tarPath); err != nil {
			return nil, fmt.Errorf("storage archive is missing: %w", err)
		}
	}
	var fnPath string
	if b.FunctionsPath != "" {
		if fnPath, err = s.abs(b.FunctionsPath); err != nil {
			return nil, err
		}
		if _, err := os.Stat(fnPath); err != nil {
			return nil, fmt.Errorf("functions archive is missing: %w", err)
		}
	}
	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = b.ProjectName + " (restored)"
	}
	m := s.a.Manager
	p, err := m.Create(ctx, project.CreateOptions{Name: name, Ref: o.Ref, JWTSecret: o.JWTSecret})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*project.Project, error) {
		return p, fmt.Errorf("restore into project %s failed (the project was kept): %w", p.Ref, err)
	}

	// Quiet the project while its database is replaced.
	if err := m.Stop(ctx, p.Ref); err != nil {
		return fail(err)
	}
	docker, ctr := s.a.Cfg.DockerBin, s.a.Cfg.DBHost()
	inCtr := "/tmp/gb-restore-" + p.Ref + ".dump"
	bg := context.WithoutCancel(ctx)
	defer func() { _ = exec.CommandContext(bg, docker, "exec", ctr, "rm", "-f", inCtr).Run() }()
	var errb bytes.Buffer
	cp := exec.CommandContext(ctx, docker, "cp", dumpPath, ctr+":"+inCtr)
	cp.Stderr = &errb
	if err := cp.Run(); err != nil {
		return fail(fmt.Errorf("docker cp: %s %w", strings.TrimSpace(errb.String()), err))
	}
	errb.Reset()
	// pg_restore as superuser keeps the owners of the dump (the roles exist in
	// every project DB). --clean replaces the objects that the new project
	// already has from the template.
	rs := exec.CommandContext(ctx, docker, "exec", ctr, "pg_restore", "-U", "supabase_admin", "-d", p.DBName,
		"--clean", "--if-exists", inCtr)
	rs.Stderr = &errb
	runErr := rs.Run()
	if errs := restoreErrors(errb.String()); len(errs) > 0 {
		return fail(fmt.Errorf("pg_restore: %s", strings.Join(firstN(errs, 5), "; ")))
	} else if runErr != nil {
		return fail(fmt.Errorf("pg_restore: %s %w", strings.TrimSpace(errb.String()), runErr))
	}
	if tarPath != "" {
		if err := untarGz(tarPath, filepath.Join(s.a.Cfg.DataDir, "storage", p.Ref)); err != nil {
			return fail(fmt.Errorf("storage archive: %w", err))
		}
	}
	if fnPath != "" {
		secrets, err := s.restoreFunctions(ctx, fnPath, p.Ref)
		if err != nil {
			return fail(fmt.Errorf("functions archive: %w", err))
		}
		if len(secrets) > 0 {
			s.a.Log.Warn("restored functions need their secrets set again", "ref", p.Ref, "secrets", strings.Join(secrets, ","))
		}
	}
	if err := m.Start(ctx, p.Ref); err != nil {
		return fail(err)
	}
	s.a.Log.Info("backup restored", "backup", id, "ref", p.Ref)
	return m.Get(ctx, p.Ref)
}

func restoreErrors(stderr string) []string {
	var out []string
	for _, l := range strings.Split(stderr, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "pg_restore: error:") {
			out = append(out, strings.TrimSpace(strings.TrimPrefix(l, "pg_restore: error:")))
		}
	}
	return out
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
