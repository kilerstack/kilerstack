package authbuiltin

import (
	"errors"
	"testing"

	"github.com/kilerstack/kilerstack/internal/project"
)

func TestShouldSweep(t *testing.T) {
	p := func(mode, status string) *project.Project { return &project.Project{AuthMode: mode, Status: status} }
	cases := []struct {
		name string
		p    *project.Project
		err  error
		want bool
	}{
		{"running builtin stays", p(project.AuthBuiltin, project.StatusRunning), nil, false},
		{"a project being created stays", p(project.AuthBuiltin, project.StatusCreating), nil, false},
		{"stopped goes", p(project.AuthBuiltin, project.StatusStopped), nil, true},
		{"switched to container goes", p(project.AuthContainer, project.StatusRunning), nil, true},
		{"deleted goes", nil, project.ErrNotFound, true},
		{"a database error keeps it", nil, errors.New("timeout"), false},
	}
	for _, c := range cases {
		if got := shouldSweep(c.p, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
