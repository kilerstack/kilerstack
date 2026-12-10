package functions

import (
	"net/url"
	"strings"
	"testing"

	"github.com/kilerstack/kilerstack/internal/config"
	"github.com/kilerstack/kilerstack/internal/project"
)

func TestDBURLUsesProjectLogin(t *testing.T) {
	cfg := &config.Config{Instance: "tst", DBPassword: "cluster-secret"}
	s := &Service{m: &project.Manager{Cfg: cfg}}
	p := &project.Project{Ref: "abcd", DBName: "p_abcd"}

	u, err := url.Parse(s.dbURL(p))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.Scheme != "postgresql" || u.User.Username() != "p_abcd_fn" || u.Path != "/p_abcd" {
		t.Fatalf("url %s", u.Redacted())
	}
	if pw == "" || strings.Contains(pw, "cluster-secret") || pw == cfg.DBPassword {
		t.Fatal("the cluster password must not reach a function")
	}
	// stable across restarts, different per project
	if pw != s.dbRolePassword("p_abcd") || pw == s.dbRolePassword("p_efgh") {
		t.Fatal("password must be stable per database and differ between databases")
	}
	if deriveSecret("x", "a") == deriveSecret("x", "b") || deriveSecret("x", "a") == deriveSecret("y", "a") {
		t.Fatal("derived secrets must depend on label and cluster password")
	}
}
