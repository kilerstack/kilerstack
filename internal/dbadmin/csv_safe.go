package dbadmin

import "regexp"

// A spreadsheet runs a cell that starts with = + - @ (or a TAB or CR) as a formula. End-user data can
// land in a table, and an admin opens the export in Excel. CSVSafe puts a single quote in front of such
// a cell, the way OWASP advises. A plain number such as -5 or +1.5e3 is left alone.

var plainNumberRe = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$`)

// CSVSafe returns the cell text that is safe to write into a CSV file.
func CSVSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		if plainNumberRe.MatchString(s) {
			return s
		}
		return "'" + s
	}
	return s
}
