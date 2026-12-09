package dbschema

import "testing"

func TestRegisterSorted(t *testing.T) {
	Register(Migration{ID: "0200_b", Target: Template, SQL: "select 1"})
	Register(Migration{ID: "0100_a", Target: Template, SQL: "select 1"})
	Register(Migration{ID: "0100_m", Target: Meta, SQL: "select 1"})
	l := List(Template)
	if len(l) != 2 || l[0].ID != "0100_a" {
		t.Fatalf("%v", l)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate accepted")
		}
	}()
	Register(Migration{ID: "0100_a", Target: Template, SQL: "select 1"})
}
