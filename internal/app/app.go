// Package app wires the long-lived services (config, cluster, project
// manager). Gateway, admin and feature packages receive an *App.
package app

import (
	"context"
	"log/slog"

	"github.com/kilerstack/kilerstack/internal/bootstrap"
	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/project"
)

// App holds the shared services.
type App struct {
	Cfg     *config.Config
	Cluster *bootstrap.Cluster
	Manager *project.Manager
	Log     *slog.Logger
}

// New bootstraps the instance (idempotent) and builds the manager. It does
// not reconcile containers: serve does that.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger) (*App, error) {
	cl, err := bootstrap.Bootstrap(ctx, cfg, log)
	if err != nil {
		return nil, err
	}
	return &App{Cfg: cfg, Cluster: cl, Manager: project.NewManager(cl), Log: log}, nil
}

// Close releases pools. Containers keep running.
func (a *App) Close() { a.Cluster.Close() }
