package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
)

// source runs read-only commands against the cloud database from inside the
// Postgres container of the instance (docker exec). The URL must therefore be
// reachable from that container. It reaches the process only through the
// environment (-e GB_SRC_URL without a value), never through argv.
type source struct {
	docker    string // docker binary
	container string // Postgres container of the instance
	url       string
}

const srcEnv = "GB_SRC_URL"

// mask hides the source URL (and its password) in text that may reach logs
// or HTTP responses.
func (s *source) mask(text string) string {
	text = strings.ReplaceAll(text, s.url, "<source-url>")
	if u, err := url.Parse(s.url); err == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" {
			text = strings.ReplaceAll(text, pw, "***")
		}
	}
	return text
}

func (s *source) cmd(ctx context.Context, stdin io.Reader, args ...string) *exec.Cmd {
	a := append([]string{"exec", "-i", "-e", srcEnv, "-e", "PGCONNECT_TIMEOUT=20", s.container}, args...)
	c := exec.CommandContext(ctx, s.docker, a...)
	c.Env = append(c.Environ(), srcEnv+"="+s.url)
	c.Stdin = stdin
	return c
}

// psqlArgs builds the psql command; the SQL is positional argument $1 of the
// shell so that it needs no quoting.
func psqlArgs(sql string) []string {
	script := `exec psql -X -At -v ON_ERROR_STOP=1 "$GB_SRC_URL" -c "$1"`
	return []string{"sh", "-c", script, "sh", sql}
}

// query runs a statement and returns its trimmed output.
func (s *source) query(ctx context.Context, sql string) (string, error) {
	var out, errb bytes.Buffer
	c := s.cmd(ctx, nil, psqlArgs(sql)...)
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("source query failed: %s", s.mask(strings.TrimSpace(errb.String()+" "+err.Error())))
	}
	return strings.TrimSpace(out.String()), nil
}

// queryJSON runs a statement that returns one JSON value.
func (s *source) queryJSON(ctx context.Context, sql string, v any) error {
	out, err := s.query(ctx, sql)
	if err != nil {
		return err
	}
	if out == "" || out == "null" {
		out = "null"
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("source returned invalid JSON for %q: %w", oneLine(sql, 60), err)
	}
	return nil
}

// copyOut starts `copy (<select>) to stdout` and returns the process and its
// stdout. The caller reads stdout to EOF, then calls wait.
func (s *source) copyOut(ctx context.Context, selectSQL string) (io.ReadCloser, func() error, error) {
	var errb bytes.Buffer
	c := s.cmd(ctx, nil, psqlArgs("copy ("+selectSQL+") to stdout")...)
	c.Stderr = &errb
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := c.Start(); err != nil {
		return nil, nil, err
	}
	wait := func() error {
		if err := c.Wait(); err != nil {
			return fmt.Errorf("source copy failed: %s", s.mask(strings.TrimSpace(errb.String()+" "+err.Error())))
		}
		return nil
	}
	return stdout, wait, nil
}

// dump writes a custom-format pg_dump of the given schemas to a file inside
// the container.
func (s *source) dump(ctx context.Context, file string, schemaOnly bool, schemas ...string) error {
	args := []string{"-Fc", "--no-owner", "-f", file}
	if schemaOnly {
		args = append(args, "--schema-only")
	}
	for _, sc := range schemas {
		args = append(args, "-n", sc)
	}
	script := `exec pg_dump "$@" "$GB_SRC_URL"`
	var errb bytes.Buffer
	c := s.cmd(ctx, nil, append([]string{"sh", "-c", script, "sh"}, args...)...)
	c.Stderr = &errb
	if err := c.Run(); err != nil {
		return fmt.Errorf("pg_dump failed: %s", s.mask(strings.TrimSpace(errb.String()+" "+err.Error())))
	}
	return nil
}

// containerExec runs a command in the container without the source URL.
func containerExec(ctx context.Context, docker, container string, args ...string) (stdout, stderr string, err error) {
	var out, errb bytes.Buffer
	c := exec.CommandContext(ctx, docker, append([]string{"exec", container}, args...)...)
	c.Stdout, c.Stderr = &out, &errb
	err = c.Run()
	return out.String(), errb.String(), err
}
