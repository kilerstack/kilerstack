// Package cron is the kilerstack replacement for the pg_cron extension.
//
// pg_cron cannot be installed in a project database. The template migration
// 0400_cron creates the pg_cron 1.6 tables and functions in schema "cron"
// (cron.job, cron.job_run_details, cron.schedule, cron.unschedule,
// cron.alter_job, cron.schedule_in_database). This package runs the jobs: one
// runner per running project reads cron.job, starts due jobs on a connection
// of the postgres role, and records the result in cron.job_run_details. A job
// whose username is a plugin login (internal/plugin) runs as that login.
//
// Schedules: 5-field cron expressions and "N seconds" (1-59), in UTC. A job
// that is still running when it is due again is skipped. A job may run at
// most KILERSTACK_CRON_JOB_TIMEOUT (default 5m). A start that was missed
// because kilerstack was down is not made up.
//
// The runner starts when `kilerstack serve` builds the admin API, and for every
// project that starts later. The CLI never starts runners.
//
// db push, the SQL editor and db import call SkipExtensionStatements so that
// `create extension pg_cron|pg_net` does not fail.
package cron

import (
	"context"
	_ "embed"
	"net/http"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0400_cron.sql
var cronSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0400_cron", Target: dbschema.Template, SQL: cronSQL})
	project.OnProjectStart(svc.onStart)
	project.OnProjectStop(svc.onStop)
	project.OnProjectDelete(svc.onStop)
	reg := func(pattern string, h http.HandlerFunc) {
		admin.Register(pattern, func(a *app.App) http.Handler {
			svc.activate(a)
			return h
		})
	}
	reg("GET /api/admin/projects/{ref}/cron/jobs", svc.listJobs)
	reg("PUT /api/admin/projects/{ref}/cron/jobs/{id}", svc.setActive)
	reg("GET /api/admin/projects/{ref}/cron/runs", svc.listRuns)
}

// LoginFunc returns the password of a job's username when that username is a
// login with its own password (a plugin login, internal/plugin). ok false:
// the job runs as postgres.
type LoginFunc func(cfg *config.Config, db, username string) (password string, ok bool)

var loginFn LoginFunc

// SetJobLogin installs the LoginFunc. Call it from init().
func SetJobLogin(f LoginFunc) { loginFn = f }

// CallFunc returns how to run a job that is not SQL (a plugin job that calls
// a plugin function, internal/plugin), or nil: the command is SQL. The
// returned func gives the status ("succeeded" or "failed") and the message
// for cron.job_run_details.
type CallFunc func(db, username, name, command string) func(ctx context.Context, ref string) (status, msg string)

var callFn CallFunc

// SetJobCall installs the CallFunc. Call it from init().
func SetJobCall(f CallFunc) { callFn = f }

type service struct {
	mu      sync.Mutex
	app     *app.App
	ctx     context.Context
	timeout time.Duration
	runners map[string]*runner
}

var svc = &service{runners: map[string]*runner{}}

// activate turns the service on (once) and starts a runner for every running
// project. It runs when the admin API is built, which only `serve` does.
func (s *service) activate(a *app.App) {
	s.mu.Lock()
	if s.app != nil {
		s.mu.Unlock()
		return
	}
	s.app = a
	s.ctx = context.Background()
	s.timeout = DefaultJobTimeout
	if d, err := time.ParseDuration(names.Getenv("KILERSTACK_CRON_JOB_TIMEOUT")); err == nil && d >= time.Second {
		s.timeout = d
	}
	s.mu.Unlock()
	go func() {
		ps, err := a.Manager.List(s.ctx)
		if err != nil {
			a.Log.Error("cron: cannot list projects", "err", err)
			return
		}
		for _, p := range ps {
			if p.Status == project.StatusRunning {
				s.ensure(p)
			}
		}
	}()
}

func (s *service) onStart(_ context.Context, _ *project.Manager, p *project.Project) error {
	s.ensure(p)
	return nil
}

// onStop ends the runner of a stopped or deleted project and waits until it
// holds no connection to the project database.
func (s *service) onStop(_ context.Context, _ *project.Manager, p *project.Project) error {
	s.mu.Lock()
	r := s.runners[p.Ref]
	delete(s.runners, p.Ref)
	s.mu.Unlock()
	if r != nil {
		r.stop()
	}
	return nil
}

func (s *service) ensure(p *project.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.app == nil || s.runners[p.Ref] != nil {
		return
	}
	r := newRunner(s.app.Cfg, s.app.Log, p.Ref, p.DBName, s.timeout)
	s.runners[p.Ref] = r
	r.start(s.ctx)
}

func (s *service) runnerFor(ref string) *runner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runners[ref]
}
