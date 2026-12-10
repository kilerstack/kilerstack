package mcp

import (
	"errors"
	"strings"
)

// checkReadOnlySQL decides whether a script is safe to run in read-only mode.
// It is conservative: when it cannot be sure, it refuses.
//
// Allowed statements: SELECT, WITH (without data-changing parts), VALUES,
// TABLE, SHOW and EXPLAIN (without ANALYZE). Refused anywhere in a statement:
// data-changing keywords, SELECT INTO, row locks, and functions that write or
// reach outside the database (nextval, set_config, pg_terminate_backend,
// lo_*, dblink, ...).
//
// This check is the first of two layers: the server also asks sql/exec to roll
// the whole script back.
func checkReadOnlySQL(sql string) error {
	stmts, err := splitSQL(sql)
	if err != nil {
		return err
	}
	if len(stmts) == 0 {
		return errors.New("the script has no statement")
	}
	for _, toks := range stmts {
		if err := checkStatement(toks); err != nil {
			return err
		}
	}
	return nil
}

var readOnlyStart = map[string]bool{"select": true, "with": true, "values": true, "table": true, "show": true, "explain": true}

// Words refused anywhere in a statement. Statement kinds (CREATE, DROP, SET, ...)
// are already refused by the first-word list, so only parts that can hide
// inside a SELECT or WITH are listed here.
var deniedWords = map[string]bool{
	"insert": true, "update": true, "delete": true, "merge": true, "into": true,
	"nextval": true, "setval": true, "set_config": true, "dblink": true, "pg_notify": true,
	"lo_import": true, "lo_export": true, "lo_create": true, "lo_unlink": true, "lo_put": true, "lo_from_bytea": true,
}

// Function families that change state or read the server file system.
var deniedPrefixes = []string{
	"pg_terminate", "pg_cancel", "pg_reload", "pg_rotate", "pg_switch", "pg_create_", "pg_drop_", "pg_promote",
	"pg_logical", "pg_replication", "pg_advisory", "pg_read_", "pg_ls_", "pg_stat_reset", "pg_wal_replay", "pg_import",
	"pg_file_", "pg_backup", "pg_start_backup", "pg_stop_backup", "dblink_", "lo_", "txid_", "pg_export_snapshot",
}

func checkStatement(toks []string) error {
	if len(toks) == 0 {
		return nil
	}
	if !readOnlyStart[toks[0]] {
		return errors.New("read-only mode: only SELECT, WITH, VALUES, TABLE, SHOW and EXPLAIN are allowed, not " + strings.ToUpper(toks[0]))
	}
	if toks[0] == "explain" {
		for _, t := range toks {
			if t == "analyze" || t == "analyse" {
				return errors.New("read-only mode: EXPLAIN ANALYZE runs the statement and is not allowed")
			}
		}
	}
	for i, t := range toks {
		if deniedWords[t] {
			return errors.New("read-only mode: the word " + strings.ToUpper(t) + " is not allowed")
		}
		for _, p := range deniedPrefixes {
			if strings.HasPrefix(t, p) {
				return errors.New("read-only mode: the function " + t + " is not allowed")
			}
		}
		// FOR UPDATE / FOR SHARE / FOR NO KEY UPDATE / FOR KEY SHARE lock rows.
		if t == "for" && i+1 < len(toks) {
			switch toks[i+1] {
			case "update", "share", "no", "key":
				return errors.New("read-only mode: row locks (FOR UPDATE/SHARE) are not allowed")
			}
		}
	}
	return nil
}

// splitSQL cuts a script into statements and each statement into lower-case
// word tokens. Strings and comments are dropped; quoted identifiers keep
// their text (so "nextval"(...) is still seen). It returns an error when a
// comment or string is not closed, or when it meets syntax it does not parse
// (U&"..." escapes).
func splitSQL(src string) ([][]string, error) {
	var stmts [][]string
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			stmts = append(stmts, cur)
			cur = nil
		}
	}
	i, n := 0, len(src)
	for i < n {
		c := src[i]
		switch {
		case c == ';':
			flush()
			i++
		case c == '-' && i+1 < n && src[i+1] == '-':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				switch {
				case src[i] == '/' && i+1 < n && src[i+1] == '*':
					depth++
					i += 2
				case src[i] == '*' && i+1 < n && src[i+1] == '/':
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth > 0 {
				return nil, errors.New("read-only mode: a comment is not closed")
			}
		case c == '\'':
			// 'text' with '' as an escaped quote. E'..' strings also use \' : treat a
			// backslash before a quote as an escape when the string began with E.
			esc := i > 0 && (src[i-1] == 'e' || src[i-1] == 'E') && (i < 2 || !isWordByte(src[i-2]))
			i++
			closed := false
			for i < n {
				if esc && src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("read-only mode: a string is not closed")
			}
		case c == '"':
			start := i + 1
			i++
			closed := false
			for i < n {
				if src[i] == '"' {
					if i+1 < n && src[i+1] == '"' {
						i += 2
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("read-only mode: a quoted name is not closed")
			}
			cur = append(cur, strings.ToLower(src[start:i]))
			i++
		case c == '$':
			// Dollar quote: $tag$ ... $tag$. A lone $1 parameter is not a quote.
			j := i + 1
			for j < n && (isWordByte(src[j]) && !(src[j] >= '0' && src[j] <= '9' && j == i+1)) {
				j++
			}
			if j < n && src[j] == '$' {
				tag := src[i : j+1]
				end := strings.Index(src[j+1:], tag)
				if end < 0 {
					return nil, errors.New("read-only mode: a $$ string is not closed")
				}
				i = j + 1 + end + len(tag)
			} else {
				i++
			}
		case isWordByte(c):
			start := i
			for i < n && (isWordByte(src[i]) || src[i] == '$') { // $ is legal inside a name
				i++
			}
			w := strings.ToLower(src[start:i])
			if w == "u" && i < n && src[i] == '&' {
				return nil, errors.New("read-only mode: unicode escapes (U&) are not supported")
			}
			cur = append(cur, w)
		default:
			i++
		}
	}
	flush()
	return stmts, nil
}

func isWordByte(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c >= 0x80
}
