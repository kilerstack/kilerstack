package mcp

import (
	"net/http"
	"strings"
	"testing"
)

func TestSecretColumn(t *testing.T) {
	for _, n := range []string{"encrypted_password", "token", "secret", "decrypted_secret", "confirmation_token",
		"recovery_token", "api_key", "APIKEY", "private_key", "smtp_pass", "client_secret", "fcm_token"} {
		if !secretColumn(n) {
			t.Errorf("%q should be secret", n)
		}
	}
	for _, n := range []string{"id", "email", "token_type", "secret_id", "password_changed_at", "token_count", "name", "created_at"} {
		if secretColumn(n) {
			t.Errorf("%q should not be secret", n)
		}
	}
}

func TestMaskCell(t *testing.T) {
	hash := "$2a$10$" + strings.Repeat("a", 53)
	if got := maskCell("x " + hash + " y"); got != "x [masked] y" {
		t.Errorf("bcrypt: %q", got)
	}
	got := maskCell(`{"email":"a@b.c","encrypted_password":"zzz","confirmation_token":"t0k"}`)
	if strings.Contains(got, "zzz") || strings.Contains(got, "t0k") || !strings.Contains(got, "a@b.c") {
		t.Errorf("json cell: %q", got)
	}
}

func sqlAnswer(w http.ResponseWriter, _ *http.Request) {
	jsonReply(w, 200, map[string]any{"ok": true, "statements": []any{map[string]any{
		"columns": []any{map[string]any{"name": "email"}, map[string]any{"name": "encrypted_password"},
			map[string]any{"name": "x"}, map[string]any{"name": "token"}},
		"rows": [][]any{
			{"a@example.com", "pw-hash-value-1", "$2a$10$" + strings.Repeat("b", 53), "refresh-tok-1"},
			{"b@example.com", nil, "plain", "refresh-tok-2"},
		},
	}}})
}

func TestRunSQLMasksSecretCells(t *testing.T) {
	rw := start(t, newFake(t, sqlAnswer), nil)
	rw.init()
	text, isErr := rw.call("run_sql", map[string]any{"project": "abcd", "sql": "select * from auth.users"})
	if isErr {
		t.Fatalf("run_sql: %s", text)
	}
	for _, leak := range []string{"pw-hash-value-1", "refresh-tok-1", "refresh-tok-2", strings.Repeat("b", 53)} {
		if strings.Contains(text, leak) {
			t.Errorf("leaked %q: %s", leak, text)
		}
	}
	for _, keep := range []string{"a@example.com", "plain", "null"} {
		if !strings.Contains(text, keep) {
			t.Errorf("lost %q: %s", keep, text)
		}
	}

	// --allow-secrets returns the cells as they are.
	open := start(t, newFake(t, sqlAnswer), func(o *Options) { o.AllowSecrets = true })
	open.init()
	text, _ = open.call("run_sql", map[string]any{"project": "abcd", "sql": "select * from auth.users"})
	if !strings.Contains(text, "pw-hash-value-1") || !strings.Contains(text, "refresh-tok-1") {
		t.Errorf("allow-secrets masked the cells: %s", text)
	}
}
