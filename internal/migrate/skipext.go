package migrate

import (
	"regexp"
	"strings"

	"github.com/kilerstack/kilerstack/internal/cron"
)

// SkipStatement reports whether a statement must not run, and why.
// pg_cron cannot be installed in a project database and pg_net
// would never send a request. kilerstack ships its own cron and net schemas
// (the shim), so these statements are skipped with a warning instead of
// failing the migration. The rule lives in cron.SkipExtensionStatements.
func SkipStatement(stmt string) (bool, string) {
	if _, skipped := cron.SkipExtensionStatements(stmt); len(skipped) > 0 {
		return true, "extension " + skipped[0].Extension + " is provided by the kilerstack shim"
	}
	return false, ""
}

var txControlRe = regexp.MustCompile(`(?is)^(begin|start\s+transaction|commit|end)(\s+(work|transaction))?(\s+(isolation|read|not|deferrable)\b.*)?$`)

// isTxControl reports whether a statement opens or closes a transaction.
// kilerstack wraps every file in its own transaction, so these are dropped.
func isTxControl(stmt string) bool {
	return txControlRe.MatchString(strings.TrimSpace(stripLeadingComments(stmt)))
}

var concurrentlyRe = regexp.MustCompile(`(?is)^(create\s+(unique\s+)?index\s+)concurrently(\s+)`)

// rewriteStatement changes a statement that cannot run inside a transaction.
// It returns the new text and a note ("" when unchanged).
func rewriteStatement(stmt string) (string, string) {
	if out, ok := cron.RewriteAlterDatabase(stmt); ok {
		return out, "ALTER DATABASE postgres runs on this project's database (it is named p_<ref> here)"
	}
	body := stripLeadingComments(stmt)
	if concurrentlyRe.MatchString(body) {
		return concurrentlyRe.ReplaceAllString(body, "${1}"), "CREATE INDEX CONCURRENTLY runs as a plain CREATE INDEX (needs a transaction)"
	}
	return stmt, ""
}
