package dbadmin

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// PolicySpec describes one row level security policy. The panel form fills it,
// PolicySQL turns it into a CREATE POLICY statement, and the same statement is
// what the API runs. Names are quoted; USING and WITH CHECK are SQL fragments
// that PolicySQL checks (see checkExpr).
type PolicySpec struct {
	Schema     string   `json:"schema"`
	Table      string   `json:"table"`
	Name       string   `json:"name"`
	Command    string   `json:"command"`  // ALL, SELECT, INSERT, UPDATE, DELETE
	Behavior   string   `json:"behavior"` // permissive (default) or restrictive
	Roles      []string `json:"roles"`    // empty = public
	Using      string   `json:"using"`
	Check      string   `json:"check"`
	OriginalID string   `json:"-"`
}

// PolicyCommands lists the commands in form order.
var PolicyCommands = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "ALL"}

// UsesUsing says whether a command takes a USING expression.
func UsesUsing(cmd string) bool { return cmd != "INSERT" }

// UsesCheck says whether a command takes a WITH CHECK expression.
func UsesCheck(cmd string) bool { return cmd == "INSERT" || cmd == "UPDATE" || cmd == "ALL" }

var (
	nameRe       = regexp.MustCompile(`^[^\x00-\x1f"]{1,63}$`)
	plainRoleRe  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	reservedRole = map[string]bool{"user": true, "current_user": true, "session_user": true, "current_role": true, "none": true}
)

// Normalize fills defaults (command, behavior) and trims fields.
func (s *PolicySpec) Normalize() {
	s.Schema, s.Table, s.Name = strings.TrimSpace(s.Schema), strings.TrimSpace(s.Table), strings.TrimSpace(s.Name)
	s.Command = strings.ToUpper(strings.TrimSpace(s.Command))
	if s.Command == "" {
		s.Command = "SELECT"
	}
	s.Behavior = strings.ToLower(strings.TrimSpace(s.Behavior))
	if s.Behavior != "restrictive" {
		s.Behavior = "permissive"
	}
	var roles []string
	seen := map[string]bool{}
	for _, r := range s.Roles {
		if r = strings.TrimSpace(r); r != "" && !seen[r] {
			seen[r] = true
			roles = append(roles, r)
		}
	}
	s.Roles = roles
	s.Using, s.Check = strings.TrimSpace(s.Using), strings.TrimSpace(s.Check)
	if !UsesUsing(s.Command) {
		s.Using = ""
	}
	if !UsesCheck(s.Command) {
		s.Check = ""
	}
}

// FieldErrors maps a form field to a message. It implements error.
type FieldErrors map[string]string

func (f FieldErrors) Error() string {
	for _, k := range []string{"name", "table", "command", "roles", "using", "check"} {
		if m, ok := f[k]; ok {
			return m
		}
	}
	return "invalid policy"
}

// Validate checks the spec. It returns FieldErrors (never nil on failure).
func (s *PolicySpec) Validate() error {
	s.Normalize()
	errs := FieldErrors{}
	if s.Schema == "" || s.Table == "" {
		errs["table"] = "Choose a table."
	} else if strings.ContainsAny(s.Schema+s.Table, "\"\x00") {
		errs["table"] = "The table name has characters that are not allowed."
	}
	switch {
	case s.Name == "":
		errs["name"] = "Enter a name for the policy."
	case !nameRe.MatchString(s.Name):
		errs["name"] = "Use up to 63 characters, with no quotes or control characters."
	}
	found := false
	for _, c := range PolicyCommands {
		if c == s.Command {
			found = true
		}
	}
	if !found {
		errs["command"] = "Choose SELECT, INSERT, UPDATE, DELETE or ALL."
	}
	for _, r := range s.Roles {
		if r != "public" && !nameRe.MatchString(r) {
			errs["roles"] = "Role \"" + r + "\" is not a valid role name."
		}
	}
	if e := checkExpr(s.Using); e != nil {
		errs["using"] = e.Error()
	}
	if e := checkExpr(s.Check); e != nil {
		errs["check"] = e.Error()
	}
	if len(errs) == 0 {
		switch s.Command {
		case "SELECT", "DELETE":
			if s.Using == "" {
				errs["using"] = "Enter the USING expression. Use true to allow every row."
			}
		case "INSERT":
			if s.Check == "" {
				errs["check"] = "Enter the WITH CHECK expression. Use true to allow every row."
			}
		default:
			if s.Using == "" && s.Check == "" {
				errs["using"] = "Enter a USING or a WITH CHECK expression."
			}
		}
	}
	if len(errs) > 0 {
		return errs
	}
	return nil
}

func quoteRole(r string) string {
	if r == "public" || (plainRoleRe.MatchString(r) && !reservedRole[r]) {
		return r
	}
	return pgx.Identifier{r}.Sanitize()
}

func quoteLit(s string) string { return pgx.Identifier{s}.Sanitize() }

// PolicySQL builds the CREATE POLICY statement for a spec. It validates first.
func PolicySQL(s PolicySpec) (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("create policy " + quoteLit(s.Name) + "\n")
	b.WriteString("on " + pgx.Identifier{s.Schema, s.Table}.Sanitize() + "\n")
	b.WriteString("as " + s.Behavior + "\n")
	b.WriteString("for " + strings.ToLower(s.Command) + "\n")
	roles := make([]string, 0, len(s.Roles))
	for _, r := range s.Roles {
		roles = append(roles, quoteRole(r))
	}
	if len(roles) == 0 {
		roles = []string{"public"}
	}
	b.WriteString("to " + strings.Join(roles, ", "))
	if s.Using != "" {
		b.WriteString("\nusing (\n  " + indent(s.Using) + "\n)")
	}
	if s.Check != "" {
		b.WriteString("\nwith check (\n  " + indent(s.Check) + "\n)")
	}
	b.WriteString(";")
	return b.String(), nil
}

// DropPolicySQL builds the DROP POLICY statement.
func DropPolicySQL(schema, table, name string) (string, error) {
	if strings.ContainsAny(schema+table, "\"\x00") || schema == "" || table == "" || !nameRe.MatchString(name) {
		return "", errors.New("bad policy name")
	}
	return "drop policy " + quoteLit(name) + " on " + pgx.Identifier{schema, table}.Sanitize() + ";", nil
}

func indent(s string) string { return strings.ReplaceAll(s, "\n", "\n  ") }

// checkExpr rejects an expression that could end the statement or hide the
// closing parenthesis: a semicolon, a comment or dollar quoting outside a
// string, E'...' strings, an unbalanced parenthesis. A policy has no use for
// those. The statement also runs through the extended protocol, which refuses
// more than one command.
func checkExpr(e string) error {
	if e == "" {
		return nil
	}
	if len(e) > 8000 {
		return errors.New("The expression is longer than 8000 characters.")
	}
	depth := 0
	rs := []rune(e)
	for i := 0; i < len(rs); i++ {
		ch := rs[i]
		switch {
		case ch == 0:
			return errors.New("The expression has a NUL character.")
		case ch == '\'':
			if i > 0 && (rs[i-1] == 'e' || rs[i-1] == 'E') && (i < 2 || !isIdent(rs[i-2])) {
				return errors.New("Escape strings (E'...') are not supported here. Use a plain string.")
			}
			j := i + 1
			for ; j < len(rs); j++ {
				if rs[j] == '\'' {
					if j+1 < len(rs) && rs[j+1] == '\'' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(rs) {
				return errors.New("A string is not closed. Add the closing quote.")
			}
			i = j
		case ch == '"':
			j := i + 1
			for ; j < len(rs); j++ {
				if rs[j] == '"' {
					if j+1 < len(rs) && rs[j+1] == '"' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(rs) {
				return errors.New("A quoted name is not closed. Add the closing double quote.")
			}
			i = j
		case ch == ';':
			return errors.New("Remove the semicolon. A policy holds one expression.")
		case ch == '-' && i+1 < len(rs) && rs[i+1] == '-', ch == '/' && i+1 < len(rs) && rs[i+1] == '*':
			return errors.New("Remove the comment. Comments are not allowed in the expression.")
		case ch == '$' && i+1 < len(rs) && (rs[i+1] == '$' || isIdentStart(rs[i+1])) && (i == 0 || !isIdent(rs[i-1])):
			return errors.New("Dollar quoting is not allowed in the expression.")
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth < 0 {
				return errors.New("There is a closing parenthesis without an opening one.")
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("%d opening parenthesis is not closed.", depth)
	}
	return nil
}

func isIdentStart(r rune) bool { return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }
func isIdent(r rune) bool      { return isIdentStart(r) || (r >= '0' && r <= '9') || r == '$' }
