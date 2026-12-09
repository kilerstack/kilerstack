package monitor

import "regexp"

// Log lines can carry secrets: Postgres logs the text of a statement such as
// ALTER ROLE ... PASSWORD '...' (the image init script does), and a failing
// statement is logged with its values. Every log route runs each line through
// RedactLine before it leaves the process.

var redactPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// PASSWORD 'x', PASSWORD E'x', PASSWORD $$x$$, "password = 'x'"
	{regexp.MustCompile(`(?i)(password\s*(?:=|to)?\s*)(?:[eE]?'(?:[^']|'')*'?|\$([A-Za-z_]*)\$.*?(?:\$[A-Za-z_]*\$|$))`), `${1}'***'`},
	// password hashes
	{regexp.MustCompile(`SCRAM-SHA-256\$[^\s'"]+`), `SCRAM-SHA-256$***`},
	{regexp.MustCompile(`\bmd5[0-9a-f]{32}\b`), `md5***`},
	// user:password@host in a connection string
	{regexp.MustCompile(`(?i)\b((?:postgres(?:ql)?|https?|redis|amqp)://[^\s:/@'"]+:)[^\s@'"/]+@`), `${1}***@`},
}

// RedactLine hides passwords, password hashes and URL credentials in one log line.
func RedactLine(line string) string {
	for _, p := range redactPatterns {
		line = p.re.ReplaceAllString(line, p.repl)
	}
	return line
}
