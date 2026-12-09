package monitor

import "testing"

func TestMemBytes(t *testing.T) {
	for in, want := range map[string]int64{"12.5MiB / 7.6GiB": 13107200, "512kB / 1GiB": 512000, "3GiB / 4GiB": 3 << 30, "bad": 0} {
		if got := memBytes(in); got != want {
			t.Errorf("memBytes(%q) = %d, want %d", in, got, want)
		}
	}
}
