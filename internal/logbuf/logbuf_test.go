package logbuf

import "testing"

func TestTail(t *testing.T) {
	b := &Buffer{}
	_, _ = b.Write([]byte("a\nb\nc"))
	_, _ = b.Write([]byte("d\ne\n"))
	got := b.Tail(2)
	if len(got) != 2 || got[0] != "cd" || got[1] != "e" {
		t.Fatalf("%v", got)
	}
	if all := b.Tail(0); len(all) != 4 || all[0] != "a" {
		t.Fatalf("%v", all)
	}
}
