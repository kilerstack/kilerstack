package plugin

// Cron jobs that call a plugin function (manifest cron[].function). The cron
// runner of the project asks jobCall how to run a job; for such a job the
// function gets POST {"cron": "<job name>"} through functions.CallOwned (the
// env, network list and signed headers of the plugin). The gateway answers
// 404 for the function: only kilerstack calls it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/functions"
)

const (
	// cronCallTimeout bounds one call of a cron function.
	cronCallTimeout = 2 * time.Minute
	// cronCallAnswer is how much of the answer is read; the run message keeps the start.
	cronCallAnswer = 64 << 10
)

// cronCalls reports whether a cron job of the manifest calls the function slug.
func (m *Manifest) cronCalls(slug string) bool {
	for _, j := range m.Cron {
		if j.Function == slug {
			return true
		}
	}
	return false
}

// jobCall returns the runner of a job whose username is a plugin login and
// whose command calls a function of that plugin; nil for any other job.
func jobCall(db, username, name, command string) func(ctx context.Context, ref string) (string, string) {
	fn, ok := strings.CutPrefix(command, functionCommand)
	if !ok {
		return nil
	}
	id, ok := idFromLogin(db, username)
	if !ok || !strings.HasPrefix(fn, id+"-") {
		return nil
	}
	return func(ctx context.Context, ref string) (string, string) {
		s := svc
		if s == nil {
			return "failed", "plugins are not ready"
		}
		return s.callCron(ctx, ref, id, fn, name)
	}
}

// callCron calls the function fn of plugin id for the cron job name.
func (s *Service) callCron(ctx context.Context, ref, id, fn, name string) (string, string) {
	p, err := s.m.Get(ctx, ref)
	if err != nil {
		return "failed", err.Error()
	}
	rec, err := s.get(ctx, ref, id)
	if err != nil {
		return "failed", err.Error()
	}
	if rec == nil || rec.Orphaned || rec.Disabled {
		return "failed", fmt.Sprintf("plugin %s is not installed or is disabled", id)
	}
	ok := false
	for _, j := range rec.Manifest.Cron {
		if CronName(id, j.Name) == name && j.Function != "" && FunctionName(id, j.Function) == fn {
			ok = true
		}
	}
	if !ok {
		return "failed", fmt.Sprintf("the manifest of plugin %s has no cron job %s that calls %s", id, name, fn)
	}
	body, _ := json.Marshal(map[string]string{"cron": name})
	cctx, cancel := context.WithTimeout(ctx, cronCallTimeout)
	defer cancel()
	ans, err := functions.CallOwned(cctx, s.m, p, id, fn, body, cronCallAnswer)
	switch {
	case err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded):
		return "failed", fmt.Sprintf("%s did not answer in %s", fn, cronCallTimeout)
	case err != nil:
		return "failed", fmt.Sprintf("%s could not be called: %v", fn, err)
	}
	msg := fmt.Sprintf("%s answered HTTP %d: %s", fn, ans.Status, snippet(ans.Body))
	if ans.Status < http.StatusOK || ans.Status > 299 {
		return "failed", msg
	}
	return "succeeded", msg
}
