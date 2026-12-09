package dbadmin

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeQ struct{ calls []string }

func (f *fakeQ) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	f.calls = append(f.calls, sql)
	return pgconn.CommandTag{}, nil
}

func (f *fakeQ) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	panic("no user lookup expected")
}

func TestImpersonate(t *testing.T) {
	ctx := context.Background()
	for _, role := range []string{"anon", "authenticated", "service_role"} {
		f := &fakeQ{}
		if err := Impersonate(ctx, f, role, ""); err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		last := f.calls[len(f.calls)-1]
		if last != `set local role "`+role+`"` {
			t.Errorf("%s: last statement %q", role, last)
		}
		if !strings.Contains(strings.Join(f.calls, ";"), "set_config") {
			t.Errorf("%s: claims not set", role)
		}
	}
	f := &fakeQ{}
	if err := Impersonate(ctx, f, "postgres", ""); err != nil || strings.Contains(strings.Join(f.calls, ";"), "set_config") {
		t.Errorf("postgres must switch role without claims: %v %v", err, f.calls)
	}
	if err := Impersonate(ctx, &fakeQ{}, "supabase_admin", ""); err == nil {
		t.Error("unknown role must fail")
	}
	if err := Impersonate(ctx, &fakeQ{}, "authenticated", "not-a-uuid"); err == nil {
		t.Error("bad user id must fail")
	}
}
