package migrate

import (
	"reflect"
	"strings"
	"testing"
)

func TestCheckOrder(t *testing.T) {
	applied := map[string]bool{"20240101000000": true, "20240301000000": true, "complete_scheme": true, "20240401000000": true}
	local := []string{"20240101000000", "20240201000000", "20240301000000", "20240501000000", "complete_scheme", "extra"}
	older, newest, remote := checkOrder(applied, local)
	if newest != "20240401000000" {
		t.Fatalf("newest = %q", newest)
	}
	if !reflect.DeepEqual(older, []string{"20240201000000"}) {
		t.Fatalf("older = %v", older)
	}
	if !reflect.DeepEqual(remote, []string{"20240401000000"}) {
		t.Fatalf("remote only = %v", remote)
	}
}

func TestCheckOrderNumeric(t *testing.T) {
	// 9 < 10 by number, not by text; leading zeros do not count.
	older, newest, _ := checkOrder(map[string]bool{"10": true}, []string{"009", "10", "11"})
	if newest != "10" || !reflect.DeepEqual(older, []string{"009"}) {
		t.Fatalf("older = %v, newest = %q", older, newest)
	}
}

func TestCheckOrderEmptyAndNamed(t *testing.T) {
	older, newest, remote := checkOrder(map[string]bool{}, []string{"1", "2"})
	if older != nil || newest != "" || remote != nil {
		t.Fatalf("fresh database: %v %q %v", older, newest, remote)
	}
	// Only non-digit versions applied: no timeline, nothing is out of order.
	older, _, remote = checkOrder(map[string]bool{"b_named": true, "a_named": true}, []string{"1"})
	if older != nil || !reflect.DeepEqual(remote, []string{"a_named", "b_named"}) {
		t.Fatalf("named: %v %v", older, remote)
	}
}

func TestOutOfOrderErrorText(t *testing.T) {
	e := &OutOfOrderError{Files: []string{"2_b.sql"}, Newest: "3"}
	if !strings.Contains(e.Error(), "--include-all") || !strings.Contains(e.Error(), "2_b.sql") {
		t.Fatal(e.Error())
	}
}
