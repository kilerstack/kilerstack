package migrate

import (
	"strings"
	"unicode"
)

// Split cuts a SQL script into statements. It understands what a plain
// "split on ;" gets wrong:
//
//   - '...' strings, E'...' strings (backslash escapes), "..." identifiers
//   - $$...$$ and $tag$...$tag$ dollar quoting (function bodies)
//   - -- line comments and nested /* */ block comments
//   - BEGIN ATOMIC ... END function bodies (PostgreSQL 14+)
//
// Each result is trimmed and has no trailing semicolon. Statements that hold
// only comments are dropped. psql meta commands (\connect ...) are not
// supported.
func Split(sql string) []string {
	var out []string
	s := &splitter{src: sql}
	start := 0
	flush := func(end int) {
		text := strings.TrimSpace(sql[start:end])
		if hasCode(text) {
			out = append(out, text)
		}
		start = end
	}
	for s.pos < len(sql) {
		c := sql[s.pos]
		switch {
		case c == '\'':
			s.skipString(isEString(sql, s.pos))
		case c == '"':
			s.skipQuoted('"')
		case c == '-' && s.peek(1) == '-':
			s.skipLine()
		case c == '/' && s.peek(1) == '*':
			s.skipBlockComment()
		case c == '$':
			if tag, ok := dollarTag(sql, s.pos); ok {
				s.skipDollar(tag)
			} else {
				s.pos++
			}
		case c == ';':
			if s.atomic > 0 {
				s.pos++
				continue
			}
			flush(s.pos)
			s.pos++
			start = s.pos
			s.words = s.words[:0]
		case isWordStart(c):
			w := s.word()
			s.trackWord(w)
		default:
			s.pos++
		}
	}
	flush(len(sql))
	return out
}

type splitter struct {
	src    string
	pos    int
	words  []string // first words of the current statement (lower case)
	atomic int      // inside BEGIN ATOMIC ... END
	cases  int      // open CASE blocks inside an atomic body
}

func (s *splitter) peek(n int) byte {
	if s.pos+n < len(s.src) {
		return s.src[s.pos+n]
	}
	return 0
}

func (s *splitter) skipString(escapes bool) {
	s.pos++ // opening quote
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		if escapes && c == '\\' {
			s.pos += 2
			continue
		}
		if c == '\'' {
			if s.peek(1) == '\'' {
				s.pos += 2
				continue
			}
			s.pos++
			return
		}
		s.pos++
	}
}

func (s *splitter) skipQuoted(q byte) {
	s.pos++
	for s.pos < len(s.src) {
		if s.src[s.pos] == q {
			if s.peek(1) == q {
				s.pos += 2
				continue
			}
			s.pos++
			return
		}
		s.pos++
	}
}

func (s *splitter) skipLine() {
	for s.pos < len(s.src) && s.src[s.pos] != '\n' {
		s.pos++
	}
}

func (s *splitter) skipBlockComment() {
	depth := 0
	for s.pos < len(s.src) {
		switch {
		case s.src[s.pos] == '/' && s.peek(1) == '*':
			depth++
			s.pos += 2
		case s.src[s.pos] == '*' && s.peek(1) == '/':
			depth--
			s.pos += 2
			if depth == 0 {
				return
			}
		default:
			s.pos++
		}
	}
}

func (s *splitter) skipDollar(tag string) {
	s.pos += len(tag)
	if i := strings.Index(s.src[s.pos:], tag); i >= 0 {
		s.pos += i + len(tag)
		return
	}
	s.pos = len(s.src)
}

// word reads an identifier or keyword and returns it in lower case.
func (s *splitter) word() string {
	start := s.pos
	for s.pos < len(s.src) && isWordPart(s.src[s.pos]) {
		s.pos++
	}
	return strings.ToLower(s.src[start:s.pos])
}

// trackWord follows BEGIN ATOMIC ... END so that the semicolons inside a
// SQL-standard function body do not end the statement.
func (s *splitter) trackWord(w string) {
	if len(s.words) < 64 {
		s.words = append(s.words, w)
	}
	if s.atomic == 0 {
		n := len(s.words)
		if n >= 2 && s.words[n-2] == "begin" && w == "atomic" && s.words[0] == "create" {
			s.atomic = 1
			s.cases = 0
		}
		return
	}
	switch w {
	case "case":
		s.cases++
	case "end":
		if s.cases > 0 {
			s.cases--
		} else {
			s.atomic = 0
		}
	}
}

func isEString(sql string, pos int) bool {
	if pos == 0 {
		return false
	}
	p := sql[pos-1]
	if p != 'e' && p != 'E' {
		return false
	}
	// The E must start a token: "e'" inside an identifier is not an E-string.
	return pos < 2 || !isWordPart(sql[pos-2])
}

func dollarTag(sql string, pos int) (string, bool) {
	// $$ or $tag$ where tag is an identifier that does not start with a digit.
	if pos > 0 && isWordPart(sql[pos-1]) {
		return "", false // $1 style parameter after a word, or a$b identifier
	}
	i := pos + 1
	for i < len(sql) && (isWordPart(sql[i]) && sql[i] != '$') {
		i++
	}
	if i >= len(sql) || sql[i] != '$' {
		return "", false
	}
	tag := sql[pos : i+1]
	if len(tag) > 2 && unicode.IsDigit(rune(tag[1])) {
		return "", false
	}
	return tag, true
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordPart(c byte) bool {
	return isWordStart(c) || (c >= '0' && c <= '9') || c == '$'
}

// hasCode reports whether text holds more than whitespace and comments.
func hasCode(text string) bool {
	return strings.TrimSpace(stripLeadingComments(text)) != ""
}

// stripLeadingComments removes whitespace, -- comments and /* */ comments
// from the start of text.
func stripLeadingComments(text string) string {
	for {
		text = strings.TrimLeftFunc(text, unicode.IsSpace)
		switch {
		case strings.HasPrefix(text, "--"):
			i := strings.IndexByte(text, '\n')
			if i < 0 {
				return ""
			}
			text = text[i+1:]
		case strings.HasPrefix(text, "/*"):
			depth, i := 0, 0
			for i < len(text) {
				if strings.HasPrefix(text[i:], "/*") {
					depth++
					i += 2
				} else if strings.HasPrefix(text[i:], "*/") {
					depth--
					i += 2
					if depth == 0 {
						break
					}
				} else {
					i++
				}
			}
			if depth != 0 {
				return ""
			}
			text = text[i:]
		default:
			return text
		}
	}
}
