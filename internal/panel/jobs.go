package panel

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Step is one line of a step list (panel design notes).
type Step struct {
	Name  string
	State string // todo, cur, done, bad
	Note  string
}

// Job is a long task that runs in the background while the page polls it.
type Job struct {
	mu       sync.Mutex
	Kind     string
	Ref      string
	Title    string
	Steps    []Step
	Done     bool
	Err      string
	Out      map[string]string // results, such as the ref of a restored project
	Started  time.Time
	Finished time.Time
}

type jobStore struct {
	mu sync.Mutex
	m  map[string]*Job
}

func newJobStore() *jobStore { return &jobStore{m: map[string]*Job{}} }

func (s *jobStore) key(kind, ref string) string { return kind + ":" + ref }

// start registers a new job and returns it. A running job of the same kind and
// ref blocks a second one (nil).
func (s *jobStore) start(kind, ref, title string, steps ...string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, j := range s.m {
		if j.Done && time.Since(j.Finished) > time.Hour {
			delete(s.m, k)
		}
	}
	if old := s.m[s.key(kind, ref)]; old != nil && !old.Done {
		return nil
	}
	j := &Job{Kind: kind, Ref: ref, Title: title, Started: time.Now(), Out: map[string]string{}}
	for _, n := range steps {
		j.Steps = append(j.Steps, Step{Name: n, State: "todo"})
	}
	if len(j.Steps) > 0 {
		j.Steps[0].State = "cur"
	}
	s.m[s.key(kind, ref)] = j
	return j
}

func (s *jobStore) get(kind, ref string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[s.key(kind, ref)]
}

func (s *jobStore) drop(kind, ref string) {
	s.mu.Lock()
	delete(s.m, s.key(kind, ref))
	s.mu.Unlock()
}

// Advance marks step i done and the next one current.
func (j *Job) Advance(i int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if i < len(j.Steps) {
		j.Steps[i].State = "done"
	}
	if i+1 < len(j.Steps) {
		j.Steps[i+1].State = "cur"
	}
}

// SetOut stores a result value of the job.
func (j *Job) SetOut(k, v string) {
	j.mu.Lock()
	j.Out[k] = v
	j.mu.Unlock()
}

// Finish ends the job. A non-empty err marks the current step as failed.
func (j *Job) Finish(err string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Done, j.Err, j.Finished = true, err, time.Now()
	if err != "" {
		for i := range j.Steps {
			if j.Steps[i].State == "cur" {
				j.Steps[i].State, j.Steps[i].Note = "bad", err
				return
			}
		}
	} else {
		for i := range j.Steps {
			j.Steps[i].State = "done"
		}
	}
}

// Snapshot copies the job for a template.
func (j *Job) Snapshot() JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := JobView{Kind: j.Kind, Ref: j.Ref, Title: j.Title, Done: j.Done, Err: j.Err, Steps: append([]Step(nil), j.Steps...), Out: map[string]string{}}
	for k, s := range j.Out {
		v.Out[k] = s
	}
	if !j.Done {
		v.Elapsed = int(time.Since(j.Started).Seconds())
	}
	return v
}

// JobView is what templates read.
type JobView struct {
	Kind, Ref, Title string
	Done             bool
	Err              string
	Steps            []Step
	Out              map[string]string
	Elapsed          int
}

// LastLines returns the last n lines of the error text.
func (v JobView) LastLines(n int) string {
	lines := splitLines(v.Err)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
		} else {
			cur += string(r)
		}
	}
	return append(out, cur)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
