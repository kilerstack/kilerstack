package realtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/dockerx"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// containerSpec describes the shared Realtime container.
func containerSpec(cfg *config.Config) dockerx.Spec {
	env := map[string]string{
		"PORT":                   strconv.Itoa(containerPort),
		"APP_NAME":               "realtime",
		"DB_HOST":                cfg.DBHost(),
		"DB_PORT":                "5432",
		"DB_USER":                "supabase_admin",
		"DB_PASSWORD":            cfg.DBPassword,
		"DB_NAME":                MetaDB,
		"DB_AFTER_CONNECT_QUERY": "SET search_path TO _realtime",
		// Small pool: the meta DB only holds the tenant list.
		"DB_POOL_SIZE":       "3",
		"DB_ENC_KEY":         encKey(cfg),
		"API_JWT_SECRET":     apiSecret(cfg),
		"SECRET_KEY_BASE":    derive(cfg, "secret_key_base"),
		"METRICS_JWT_SECRET": derive(cfg, "metrics_jwt_secret"),
		"RUN_JANITOR":        "true",
		"DNS_NODES":          "''",
		"ECTO_IPV6":          "false",
		// Two schedulers and no busy-waiting: the VM starts one scheduler per CPU
		// core by default, and each one holds memory. Measured on a 16-core Mac:
		// 219 MB idle with the default, 135-150 MB with these flags.
		"ERL_AFLAGS":        "-proto_dist inet_tcp +S 2:2 +A 8 +sbwt none +sbwtdcpu none +sbwtdio none",
		"MAX_HEADER_LENGTH": "8192", // long JWTs travel in the query and headers
	}
	ports := []string{fmt.Sprintf("127.0.0.1:%d:%d", hostPort(cfg), containerPort)}

	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(Image + "\x00" + strings.Join(ports, ",")))
	for _, k := range keys {
		h.Write([]byte("\x00" + k + "=" + env[k]))
	}
	return dockerx.Spec{
		Name:    containerName(cfg),
		Image:   Image,
		Network: cfg.Network(),
		Env:     env,
		Ports:   ports,
		Labels: map[string]string{
			names.Current().Label("instance"): cfg.Instance,
			names.Current().Label("role"):     "realtime",
			names.Current().Label("cfg"):      hex.EncodeToString(h.Sum(nil)[:8]),
		},
	}
}

// ensureRuntime makes sure the meta DB exists and the container runs and
// answers. It is idempotent and cheap when everything is up. The caller holds
// s.mu.
func (s *service) ensureRuntime(ctx context.Context, m *project.Manager) error {
	if err := s.ensureMetaDB(ctx, m); err != nil {
		return fmt.Errorf("realtime meta db: %w", err)
	}
	spec := containerSpec(m.Cfg)
	info, err := m.Docker.Inspect(ctx, spec.Name)
	if err != nil {
		return err
	}
	if info != nil && info.Labels[names.Current().Label("cfg")] != spec.Labels[names.Current().Label("cfg")] {
		m.Log.Info("realtime settings changed; recreating container")
		if err := m.Docker.Remove(ctx, spec.Name); err != nil {
			return err
		}
		info = nil
	}
	switch {
	case info == nil:
		m.Log.Info("starting realtime container", "name", spec.Name, "image", Image)
		if err := m.Docker.RunContainer(ctx, spec); err != nil {
			return err
		}
	case !info.Running:
		if err := m.Docker.Start(ctx, spec.Name); err != nil {
			return err
		}
	}
	return s.waitReady(ctx, m, 2*time.Minute)
}

// ensureMetaDB creates the Realtime database and its _realtime schema.
func (s *service) ensureMetaDB(ctx context.Context, m *project.Manager) error {
	conn, err := m.AdminConn(ctx, "template1")
	if err != nil {
		return err
	}
	var exists bool
	err = conn.QueryRow(ctx, `select exists(select 1 from pg_database where datname = $1)`, MetaDB).Scan(&exists)
	if err == nil && !exists {
		if _, err = conn.Exec(ctx, "create database "+pg.QuoteIdent(MetaDB)); err == nil {
			_, err = conn.Exec(ctx, "revoke connect on database "+pg.QuoteIdent(MetaDB)+" from public")
		}
	}
	conn.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	conn, err = m.AdminConn(ctx, MetaDB)
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	_, err = conn.Exec(ctx, "create schema if not exists _realtime")
	return err
}

// waitReady polls the tenant API until it answers 200.
func (s *service) waitReady(ctx context.Context, m *project.Manager, timeout time.Duration) error {
	name := containerName(m.Cfg)
	deadline := time.Now().Add(timeout)
	for {
		status, err := s.call(ctx, m.Cfg, http.MethodGet, "/api/tenants", nil, nil)
		if err == nil && status == http.StatusOK {
			return nil
		}
		info, ierr := m.Docker.Inspect(ctx, name)
		if ierr == nil && (info == nil || (!info.Running && info.Status == "exited")) {
			logs, _ := m.Docker.Logs(ctx, name, 20)
			return fmt.Errorf("%s exited during start:\n%s", name, logs)
		}
		if time.Now().After(deadline) {
			logs, _ := m.Docker.Logs(ctx, name, 20)
			return fmt.Errorf("%s not ready after %s:\n%s", name, timeout, logs)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
	}
}
