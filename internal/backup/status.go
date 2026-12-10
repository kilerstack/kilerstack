package backup

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Limits of one backup (KILERSTACK_BACKUP_TIMEOUT_MIN, KILERSTACK_BACKUP_UPLOAD_TIMEOUT_MIN)
// and the age at which a backup counts as late (KILERSTACK_BACKUP_MAX_AGE_HOURS).
// A stuck pg_dump or upload used to hold the nightly loop forever.
func dumpTimeout() time.Duration   { return envMinutes("KILERSTACK_BACKUP_TIMEOUT_MIN", 120) }
func uploadTimeout() time.Duration { return envMinutes("KILERSTACK_BACKUP_UPLOAD_TIMEOUT_MIN", 60) }

func maxAge() time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(names.Getenv("KILERSTACK_BACKUP_MAX_AGE_HOURS"))); err == nil && n > 0 {
		return time.Duration(n) * time.Hour
	}
	return 26 * time.Hour // a nightly run plus slack
}

func envMinutes(k string, def int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(names.Getenv(k))); err == nil && n > 0 {
		return time.Duration(n) * time.Minute
	}
	return time.Duration(def) * time.Minute
}

// Status says whether the backups are current.
type Status struct {
	OK       bool      `json:"ok"`
	Problems []string  `json:"problems"`
	Checked  time.Time `json:"checked_at"`
	MaxAgeH  int       `json:"max_age_hours"`
	Remote   bool      `json:"remote"`
	Alerts   bool      `json:"alerts"`
}

// Status checks every running project, and the meta DB, for a backup younger
// than maxAge, and for an off-server copy when a bucket is set. With the
// nightly backup off it reports OK: nothing is expected.
func (s *Service) Status(ctx context.Context) (*Status, error) {
	now := time.Now()
	st := &Status{OK: true, Problems: []string{}, Checked: now.UTC(), MaxAgeH: int(maxAge() / time.Hour), Remote: remoteOn(), Alerts: AlertsOn()}
	if _, on := Hour(); !on {
		return st, nil
	}
	limit := now.Add(-maxAge())
	ps, err := s.a.Manager.List(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.a.Manager.Meta.Query(ctx, `select ref, max(created_at), max(case when remote_at is not null then created_at end)
		from backups group by ref`)
	if err != nil {
		return nil, err
	}
	type last struct{ local, remote *time.Time }
	newest := map[string]last{}
	for rows.Next() {
		var ref string
		var l last
		if err := rows.Scan(&ref, &l.local, &l.remote); err != nil {
			rows.Close()
			return nil, err
		}
		newest[ref] = l
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.Status != project.StatusRunning || p.CreatedAt.After(limit) {
			continue // new projects get their first backup at the next nightly run
		}
		l := newest[p.Ref]
		switch {
		case l.local == nil || l.local.Before(limit):
			st.Problems = append(st.Problems, fmt.Sprintf("%s (%s): no backup in the last %d hours", p.Ref, p.Name, st.MaxAgeH))
		case st.Remote && (l.remote == nil || l.remote.Before(limit)):
			st.Problems = append(st.Problems, fmt.Sprintf("%s (%s): no off-server copy in the last %d hours", p.Ref, p.Name, st.MaxAgeH))
		}
	}
	if len(ps) > 0 {
		local, remote := s.newestMeta()
		switch {
		case local.Before(limit):
			st.Problems = append(st.Problems, fmt.Sprintf("meta DB: no backup in the last %d hours", st.MaxAgeH))
		case st.Remote && encryptionKey() == "":
			st.Problems = append(st.Problems, "meta DB: not sent off the server (KILERSTACK_BACKUP_ENCRYPTION_KEY is not set)")
		case st.Remote && remote.Before(limit):
			st.Problems = append(st.Problems, fmt.Sprintf("meta DB: no off-server copy in the last %d hours", st.MaxAgeH))
		}
	}
	st.OK = len(st.Problems) == 0
	return st, nil
}

// lastNightly returns the time of the newest nightly project backup (zero when none).
func (s *Service) lastNightly(ctx context.Context) time.Time {
	var t *time.Time
	_ = s.a.Manager.Meta.QueryRow(ctx, `select max(created_at) from backups where kind = $1`, KindNightly).Scan(&t)
	if t == nil {
		return time.Time{}
	}
	return *t
}

// reportRun sends an alert when a nightly run had a problem.
func (s *Service) reportRun(ctx context.Context, res []RunAllResult, runErr error) {
	var lines []string
	if runErr != nil {
		lines = append(lines, "run failed: "+runErr.Error())
	}
	remote := remoteOn()
	for _, r := range res {
		switch {
		case r.Error != "":
			lines = append(lines, r.Ref+": "+r.Error)
		case r.Meta != nil && r.Meta.Warning != "":
			lines = append(lines, r.Ref+": "+r.Meta.Warning)
		case remote && r.Backup != nil && r.Meta == nil && !r.Backup.Remote:
			lines = append(lines, r.Ref+": backup taken, but the upload to the bucket failed (see the log)")
		}
	}
	if len(lines) == 0 {
		return
	}
	s.alert(ctx, fmt.Sprintf("nightly backup: %d problem(s)", len(lines)), lines)
}
