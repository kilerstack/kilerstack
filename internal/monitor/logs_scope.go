package monitor

import "regexp"

// Postgres and the kilerstack process write one log for every project. When a
// log request names a project (ref=), a line that belongs to another project
// is dropped: a statement, an error value or a ref of project A must not show
// in the Logs screen of project B.

var (
	// the "user@db " part of the Postgres line prefix
	pgSessionRe = regexp.MustCompile(`\[\d+\] (\S+)@(\S+) (?:LOG|ERROR|WARNING|FATAL|PANIC|NOTICE|INFO|DEBUG\d?|STATEMENT|DETAIL|HINT|CONTEXT):`)
	// a project ref (20 letters) after ref=, p_, /p/ or in a container name
	refMentionRe = regexp.MustCompile(`(?:\bref=|\bp_|/p/|\b(?:ks|gb)-[a-z0-9]{1,16}-)([a-z]{20})\b`)
)

// scoper decides, line by line in time order, whether a line may be shown for ref.
type scoper struct {
	service string
	ref     string
	owned   bool // Postgres continuation lines (no prefix) follow the line before
}

// newScoper returns nil when the request is not project scoped.
func newScoper(service, ref string) *scoper {
	if ref == "" || (service != "db" && service != "kilerstack") {
		return nil
	}
	return &scoper{service: service, ref: ref, owned: true}
}

func (s *scoper) keep(line string) bool {
	if s == nil {
		return true
	}
	if s.service == "kilerstack" {
		for _, m := range refMentionRe.FindAllStringSubmatch(line, -1) {
			if m[1] != s.ref {
				return false
			}
		}
		return true
	}
	if m := pgSessionRe.FindStringSubmatch(line); m != nil {
		// A line of a session shows only for the database of this project.
		s.owned = m[2] == "p_"+s.ref
		return s.owned
	}
	if pgPrefixRe.MatchString(line) {
		// A prefix without user@db is an instance line (checkpoint, startup, autovacuum).
		s.owned = true
		return refMentionOK(line, s.ref)
	}
	return s.owned
}

func refMentionOK(line, ref string) bool {
	for _, m := range refMentionRe.FindAllStringSubmatch(line, -1) {
		if m[1] != ref {
			return false
		}
	}
	return true
}
