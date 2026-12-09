package dbadmin

import "testing"

func TestCSVSafe(t *testing.T) {
	for in, want := range map[string]string{
		`=HYPERLINK("http://evil.example","x")`: `'=HYPERLINK("http://evil.example","x")`,
		"+1+1":                                  "'+1+1",
		"-2+3":                                  "'-2+3",
		"@SUM(1+1)":                             "'@SUM(1+1)",
		"\t=1":                                  "'\t=1",
		"-5":                                    "-5",
		"+1.5e3":                                "+1.5e3",
		"-.5":                                   "-.5",
		"plain":                                 "plain",
		"":                                      "",
		"a=b":                                   "a=b",
	} {
		if got := CSVSafe(in); got != want {
			t.Errorf("CSVSafe(%q) = %q, want %q", in, got, want)
		}
	}
}
