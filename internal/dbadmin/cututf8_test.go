package dbadmin

import (
	"testing"
	"unicode/utf8"
)

func TestCutUTF8(t *testing.T) {
	s := "aşb" // ş is 2 bytes
	for n := 0; n <= len(s)+1; n++ {
		if got := cutUTF8(s, n); !utf8.ValidString(got) || len(got) > n && n < len(s) {
			t.Errorf("cutUTF8(%q, %d) = %q", s, n, got)
		}
	}
}
