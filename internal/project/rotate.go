package project

import (
	"context"
	"fmt"
	"time"
)

// RotateKeys replaces the JWT secret of a project and signs new anon and
// service_role keys with it. The old keys stop working. GoTrue and PostgREST
// restart with the new secret, the realtime tenant is updated (start hooks)
// and every user session is deleted, so all users sign in again.
func (m *Manager) RotateKeys(ctx context.Context, ref string) (*Project, error) {
	secret, err := NewJWTSecret()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	p, err := m.Get(ctx, ref)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	anon, err := SignKey(secret, ref, "anon")
	if err == nil {
		var service string
		if service, err = SignKey(secret, ref, "service_role"); err == nil {
			p.JWTSecret, p.AnonKey, p.ServiceKey = secret, anon, service
		}
	}
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if _, err := m.Meta.Exec(ctx, `update projects set jwt_secret=$2, anon_key=$3, service_key=$4 where ref=$1`,
		ref, p.JWTSecret, p.AnonKey, p.ServiceKey); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if p.Status == StatusRunning {
		if err = m.ensureContainers(ctx, p); err == nil {
			err = m.waitHealthy(ctx, p, 2*time.Minute)
		}
	}
	m.mu.Unlock()
	if err != nil {
		return p, fmt.Errorf("keys changed, but the containers did not restart: %w", err)
	}
	if p.Status == StatusRunning {
		// Old refresh tokens would still work with the new secret. Drop them.
		if conn, cerr := m.AdminConn(ctx, p.DBName); cerr == nil {
			_, _ = conn.Exec(ctx, `delete from auth.sessions`)
			_, _ = conn.Exec(ctx, `delete from auth.refresh_tokens`)
			conn.Close(context.WithoutCancel(ctx))
		}
		_ = m.runHooks(ctx, "start", snapshot(&startHooks), p, false)
	}
	m.Log.Info("project keys rotated", "ref", ref)
	return p, nil
}
