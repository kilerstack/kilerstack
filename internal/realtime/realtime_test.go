package realtime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/project"
)

func TestMapPath(t *testing.T) {
	ok := map[string]string{
		"/realtime/v1/websocket":     "/socket/websocket",
		"/realtime/v1/longpoll":      "/socket/longpoll",
		"/realtime/v1/api/broadcast": "/api/broadcast",
	}
	for in, want := range ok {
		got, found := mapPath(in)
		if !found || got != want {
			t.Errorf("mapPath(%q) = %q, %v; want %q", in, got, found, want)
		}
	}
	// The tenant admin API and everything unknown must stay unreachable.
	for _, in := range []string{
		"/realtime/v1", "/realtime/v1/", "/realtime/v1/api/tenants", "/realtime/v1/api/tenants/abc",
		"/realtime/v1/api/ping", "/realtime/v1/api/broadcast/x", "/realtime/v1/websocket/x",
		"/realtime/v1/../api/tenants", "/rest/v1/websocket", "/realtime/v2/websocket",
	} {
		if got, found := mapPath(in); found {
			t.Errorf("mapPath(%q) = %q; want refusal", in, got)
		}
	}
}

func testConfig() *config.Config {
	return &config.Config{Instance: "t1", PortStart: 34000, PortEnd: 34999, DBPassword: "pw-for-tests"}
}

func TestSecretsAreStableAndSized(t *testing.T) {
	c := testConfig()
	if got := encKey(c); len(got) != 16 {
		t.Fatalf("encKey has %d bytes, Realtime needs 16", len(got))
	}
	if encKey(c) != encKey(c) || apiSecret(c) != apiSecret(c) {
		t.Fatal("derived secrets must be stable")
	}
	if derive(c, "a") == derive(c, "b") {
		t.Fatal("labels must give different secrets")
	}
	c2 := testConfig()
	c2.DBPassword = "other"
	if apiSecret(c) == apiSecret(c2) {
		t.Fatal("secret must depend on the cluster password")
	}
	if len(derive(c, "secret_key_base")) < 64 {
		t.Fatal("SECRET_KEY_BASE needs at least 64 chars")
	}
}

func TestSlotNameFitsPostgres(t *testing.T) {
	ref := strings.Repeat("a", 30) // longest ref
	// Realtime appends "_" + SLOT_NAME_SUFFIX (empty), so one more char.
	if n := len(slotName(ref)) + 1; n > 63 {
		t.Fatalf("slot name has %d chars; Postgres allows 63", n)
	}
}

func TestTenantBody(t *testing.T) {
	c := testConfig()
	p := &project.Project{Ref: "abcd1234", DBName: "p_abcd1234", JWTSecret: "s3cret-s3cret-s3cret-s3cret-s3cret"}
	b, err := json.Marshal(tenantBody(c, p))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Tenant struct {
			ExternalID string `json:"external_id"`
			JWTSecret  string `json:"jwt_secret"`
			Extensions []struct {
				Type     string         `json:"type"`
				Settings map[string]any `json:"settings"`
			} `json:"extensions"`
		} `json:"tenant"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	tn := got.Tenant
	if tn.ExternalID != "abcd1234" || tn.JWTSecret != p.JWTSecret {
		t.Fatalf("tenant identity wrong: %+v", tn)
	}
	if len(tn.Extensions) != 1 || tn.Extensions[0].Type != "postgres_cdc_rls" {
		t.Fatalf("extensions: %+v", tn.Extensions)
	}
	s := tn.Extensions[0].Settings
	if s["db_name"] != "p_abcd1234" || s["db_host"] != "ks-t1-db" || s["slot_name"] != "gb_rt_abcd1234" {
		t.Fatalf("settings: %+v", s)
	}
	if s["db_user"] != "supabase_admin" {
		t.Fatalf("db_user = %v", s["db_user"])
	}
}

func TestContainerSpecPinsImageAndRotatesLogs(t *testing.T) {
	c := testConfig()
	s := containerSpec(c)
	if s.Image != Image || !strings.Contains(Image, ":v") {
		t.Fatalf("image must be pinned, got %q", s.Image)
	}
	if s.Name != "ks-t1-realtime" || s.Network != "ks-t1-net" {
		t.Fatalf("name/network: %s %s", s.Name, s.Network)
	}
	if len(s.Ports) != 1 || s.Ports[0] != "127.0.0.1:34004:4000" {
		t.Fatalf("ports: %v", s.Ports)
	}
	// A changed setting must change the hash, so the container is recreated.
	c2 := testConfig()
	c2.DBPassword = "changed"
	if containerSpec(c2).Labels["kilerstack.cfg"] == s.Labels["kilerstack.cfg"] {
		t.Fatal("config hash must follow the env")
	}
}

func TestTenantHost(t *testing.T) {
	h := tenantHost("abcd1234")
	if first, _, _ := strings.Cut(h, "."); first != "abcd1234" {
		t.Fatalf("first label must be the ref, got %q", h)
	}
}

func TestBuiltinSlotNameMatchesContainerPattern(t *testing.T) {
	ref := strings.Repeat("a", 30)
	// The e2e tests and the panel look for gb_rt_<ref>*, in both modes.
	if got := slotNameBuiltin(ref); !strings.HasPrefix(got, "gb_rt_"+ref) || len(got) > 63 {
		t.Fatalf("slot name %q (%d chars)", got, len(got))
	}
}
