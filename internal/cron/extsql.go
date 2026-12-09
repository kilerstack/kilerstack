package cron

import (
	"fmt"
	"strings"
)

// ShimExtensions are the extensions kilerstack replaces with its own shim in
// every project database. CREATE EXTENSION for them cannot work there.
var ShimExtensions = []string{"pg_cron", "pg_net"}

// SkippedStatement is a statement that SkipExtensionStatements removed.
type SkippedStatement struct {
	Line      int    // 1-based line where the statement starts
	Extension string // pg_cron or pg_net
	Text      string // the statement as written (first 200 chars)
}

// Warning is the text to show to the user.
func (s SkippedStatement) Warning() string {
	return fmt.Sprintf("line %d: skipped %q: kilerstack provides %s in every project", s.Line, s.Text, s.Extension)
}

// SkipExtensionStatements removes `create extension`, `alter extension`,
// `comment on extension` and `drop extension` statements that name pg_cron or
// pg_net, and returns the cleaned SQL plus what it removed. A removed
// statement becomes a one-line comment and keeps its line breaks, so line
// numbers in later error messages stay correct. Other statements, quoted
// text, comments and dollar-quoted bodies are not touched.
//
// Use it for `db push`, the SQL editor and `db import`: pg_cron cannot be
// created in a project database, and pg_net would clash with the "net" schema
// that kilerstack already provides. Show the returned warnings to the user.
func SkipExtensionStatements(sql string) (string, []SkippedStatement) {
	var out strings.Builder
	var skipped []SkippedStatement
	pos := 0
	for pos < len(sql) {
		end := statementEnd(sql, pos)
		stmt := sql[pos:end]
		body := skipTrivia(stmt, 0)
		if ext, ok := extensionStatement(stmt[body:]); ok {
			text := strings.Join(strings.Fields(stmt[body:]), " ")
			text = strings.TrimSuffix(text, ";")
			if len(text) > 200 {
				text = text[:200]
			}
			skipped = append(skipped, SkippedStatement{Line: 1 + strings.Count(sql[:pos+body], "\n"), Extension: ext, Text: text})
			out.WriteString(stmt[:body])
			out.WriteString("-- kilerstack: skipped " + ext + " extension statement")
			out.WriteString(strings.Repeat("\n", strings.Count(stmt[body:], "\n")))
			pos = end
			continue
		}
		out.WriteString(stmt)
		pos = end
	}
	return out.String(), skipped
}

// extensionStatement reports whether stmt is one of the statements above for
// a shim extension. stmt starts at its first keyword.
func extensionStatement(stmt string) (string, bool) {
	words := leadingWords(stmt, 6)
	lower := make([]string, len(words))
	for i, w := range words {
		lower[i] = strings.ToLower(w)
	}
	var idx int // index of the extension name
	switch {
	case len(lower) >= 3 && lower[0] == "create" && lower[1] == "extension":
		idx = 2
		if len(lower) >= 5 && lower[2] == "if" && lower[3] == "not" && lower[4] == "exists" {
			idx = 5
		}
	case len(lower) >= 3 && lower[0] == "alter" && lower[1] == "extension":
		idx = 2
	case len(lower) >= 4 && lower[0] == "comment" && lower[1] == "on" && lower[2] == "extension":
		idx = 3
	case len(lower) >= 3 && lower[0] == "drop" && lower[1] == "extension":
		idx = 2
		if len(lower) >= 4 && lower[2] == "if" && lower[3] == "exists" {
			idx = 4
		}
	default:
		return "", false
	}
	if idx >= len(words) {
		return "", false
	}
	name := strings.ToLower(strings.Trim(strings.TrimSuffix(words[idx], ";"), `"`))
	if strings.HasSuffix(words[idx], ",") { // drop extension a, b: leave mixed lists alone
		return "", false
	}
	for _, e := range ShimExtensions {
		if name == e {
			return e, true
		}
	}
	return "", false
}

// leadingWords returns up to n words (letters, digits, '_', or a "quoted
// identifier") from the start of s, skipping white space and comments.
func leadingWords(s string, n int) []string {
	var out []string
	i := 0
	for len(out) < n {
		i = skipTrivia(s, i)
		if i >= len(s) {
			break
		}
		start := i
		if s[i] == '"' {
			i++
			for i < len(s) && s[i] != '"' {
				i++
			}
			if i < len(s) {
				i++
			}
		} else {
			for i < len(s) && !isSpace(s[i]) && s[i] != ';' && s[i] != '(' && s[i] != '\'' {
				i++
			}
			if i == start { // ';', '(' or a quote: stop reading words
				break
			}
		}
		out = append(out, s[start:i])
	}
	return out
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// skipTrivia returns the index of the first byte at or after i that is not
// white space or a comment.
func skipTrivia(s string, i int) int {
	for i < len(s) {
		switch {
		case isSpace(s[i]):
			i++
		case s[i] == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			i = skipBlockComment(s, i)
		default:
			return i
		}
	}
	return i
}

// skipBlockComment returns the index after a (nested) block comment at i.
func skipBlockComment(s string, i int) int {
	depth := 0
	for i < len(s) {
		switch {
		case s[i] == '/' && i+1 < len(s) && s[i+1] == '*':
			depth++
			i += 2
		case s[i] == '*' && i+1 < len(s) && s[i+1] == '/':
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

// statementEnd returns the index just after the ';' that ends the statement
// starting at pos, or len(s). It skips quoted text, comments and dollar quotes.
func statementEnd(s string, pos int) int {
	i := pos
	for i < len(s) {
		c := s[i]
		switch {
		case c == ';':
			return i + 1
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			i = skipBlockComment(s, i)
		case c == '\'':
			escapes := i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !isIdentByte(s[i-2]))
			i = skipQuoted(s, i, '\'', escapes)
		case c == '"':
			i = skipQuoted(s, i, '"', false)
		case c == '$':
			if tag, ok := dollarTag(s, i); ok {
				if j := strings.Index(s[i+len(tag):], tag); j >= 0 {
					i += len(tag) + j + len(tag)
				} else {
					i = len(s)
				}
			} else {
				i++
			}
		default:
			i++
		}
	}
	return len(s)
}

func isIdentByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// skipQuoted returns the index after the quoted text that starts at i.
func skipQuoted(s string, i int, q byte, backslash bool) int {
	i++
	for i < len(s) {
		switch {
		case backslash && s[i] == '\\':
			i += 2
		case s[i] == q:
			if i+1 < len(s) && s[i+1] == q { // doubled quote
				i += 2
				continue
			}
			return i + 1
		default:
			i++
		}
	}
	return i
}

// dollarTag returns "$tag$" when a dollar quote opens at i. A "$" that
// follows an identifier character (such as a$1) or a parameter ($1) is no quote.
func dollarTag(s string, i int) (string, bool) {
	if i > 0 && isIdentByte(s[i-1]) {
		return "", false
	}
	j := i + 1
	for j < len(s) && (s[j] == '_' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= 0x80 ||
		j > i+1 && s[j] >= '0' && s[j] <= '9') {
		j++
	}
	if j < len(s) && s[j] == '$' {
		return s[i : j+1], true
	}
	return "", false
}

// RewriteAlterDatabase turns `ALTER DATABASE postgres ...` into a statement
// for the database it runs in. On Supabase cloud a project database is named
// "postgres"; kilerstack names it p_<ref>, so the literal statement would change
// the template database instead (guides use it for app.settings.* values).
// The result is a DO block that builds the statement with current_database().
// ok is false when stmt is anything else.
func RewriteAlterDatabase(stmt string) (out string, ok bool) {
	body := skipTrivia(stmt, 0)
	words := leadingWords(stmt[body:], 3)
	if len(words) < 3 || !strings.EqualFold(words[0], "alter") || !strings.EqualFold(words[1], "database") ||
		!strings.EqualFold(strings.Trim(words[2], `"`), "postgres") {
		return stmt, false
	}
	// Cut the text up to the end of the database name.
	rest := stmt[body:]
	i := 0
	for n := 0; n < 3; n++ {
		i = skipTrivia(rest, i)
		start := i
		if rest[i] == '"' {
			i++
			for i < len(rest) && rest[i] != '"' {
				i++
			}
			i++
		} else {
			for i < len(rest) && !isSpace(rest[i]) && rest[i] != ';' {
				i++
			}
		}
		if i == start {
			return stmt, false
		}
	}
	tail := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest[i:]), ";"))
	if tail == "" {
		return stmt, false
	}
	return "do $gbad$ begin execute 'alter database ' || quote_ident(current_database()) || $gbq$ " + tail + " $gbq$; end $gbad$;", true
}
