// Package dockerx wraps the docker CLI. There is no Docker SDK dependency.
package dockerx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// Client runs docker commands. Destructive calls refuse any resource whose
// name does not start with the instance prefix ("ks-<instance>-").
type Client struct {
	Bin    string
	Prefix string
}

// New returns a client bound to an instance prefix such as "ks-core-".
func New(bin, prefix string) *Client { return &Client{Bin: bin, Prefix: prefix} }

// Error is a failed docker call.
type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	return fmt.Sprintf("docker %s: %v: %s", strings.Join(e.Args[:min(len(e.Args), 2)], " "), e.Err, strings.TrimSpace(e.Stderr))
}
func (e *Error) Unwrap() error { return e.Err }

// Run executes docker and returns trimmed stdout.
func (c *Client) Run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", &Error{Args: args, Stderr: errb.String(), Err: err}
	}
	return strings.TrimSpace(out.String()), nil
}

func (c *Client) guard(name string) error {
	if !strings.HasPrefix(name, c.Prefix) {
		return fmt.Errorf("refusing to touch %q: outside prefix %q", name, c.Prefix)
	}
	return nil
}

// Spec describes a container for RunContainer.
type Spec struct {
	Name    string
	Image   string
	Network string
	Env     map[string]string
	Labels  map[string]string
	Ports   []string // "127.0.0.1:30010:3000"
	Volumes []string // "ks-core-pgdata:/var/lib/postgresql/data"
	Args    []string // command args after the image
	Extra   []string // extra docker run flags
}

// RunContainer creates and starts a detached container with log rotation and
// a restart policy.
func (c *Client) RunContainer(ctx context.Context, s Spec) error {
	if err := c.guard(s.Name); err != nil {
		return err
	}
	a := []string{"run", "-d", "--name", s.Name,
		"--restart", "unless-stopped",
		"--log-opt", "max-size=10m", "--log-opt", "max-file=3"}
	if s.Network != "" {
		a = append(a, "--network", s.Network)
	}
	for _, k := range sortedKeys(s.Labels) {
		a = append(a, "--label", k+"="+s.Labels[k])
	}
	for _, k := range sortedKeys(s.Env) {
		a = append(a, "-e", k+"="+s.Env[k])
	}
	for _, p := range s.Ports {
		a = append(a, "-p", p)
	}
	for _, v := range s.Volumes {
		a = append(a, "-v", v)
	}
	a = append(a, s.Extra...)
	a = append(a, s.Image)
	a = append(a, s.Args...)
	_, err := c.Run(ctx, a...)
	return err
}

// Info is the subset of `docker inspect` kilerstack needs.
type Info struct {
	Name    string
	Running bool
	Status  string
	Labels  map[string]string
}

// Inspect returns nil, nil when the container does not exist.
func (c *Client) Inspect(ctx context.Context, name string) (*Info, error) {
	out, err := c.Run(ctx, "inspect", "--type", "container", name)
	if err != nil {
		var de *Error
		if errors.As(err, &de) && strings.Contains(de.Stderr, "No such") {
			return nil, nil
		}
		return nil, err
	}
	var arr []struct {
		Name  string
		State struct {
			Running bool
			Status  string
		}
		Config struct{ Labels map[string]string }
	}
	if err := json.Unmarshal([]byte(out), &arr); err != nil || len(arr) == 0 {
		return nil, fmt.Errorf("inspect %s: bad output", name)
	}
	r := arr[0]
	return &Info{Name: strings.TrimPrefix(r.Name, "/"), Running: r.State.Running, Status: r.State.Status, Labels: r.Config.Labels}, nil
}

// Start starts an existing container.
func (c *Client) Start(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "start", name)
	return err
}

// Stop stops a container. A missing container is not an error.
func (c *Client) Stop(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "stop", "-t", "20", name)
	return ignoreMissing(err)
}

// Remove force-removes a container. A missing container is not an error.
func (c *Client) Remove(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "rm", "-f", name)
	return ignoreMissing(err)
}

// Logs returns the last n log lines (stdout and stderr merged).
func (c *Client) Logs(ctx context.Context, name string, n int) (string, error) {
	if err := c.guard(name); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, c.Bin, "logs", "--tail", fmt.Sprint(n), name)
	b, err := cmd.CombinedOutput()
	if err != nil {
		return "", &Error{Args: []string{"logs", name}, Stderr: string(b), Err: err}
	}
	return string(b), nil
}

// ListByLabel lists container names (running or not) that carry label k=v.
func (c *Client) ListByLabel(ctx context.Context, k, v string) ([]string, error) {
	out, err := c.Run(ctx, "ps", "-a", "--filter", "label="+k+"="+v, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" && strings.HasPrefix(l, c.Prefix) {
			names = append(names, l)
		}
	}
	return names, nil
}

// EnsureNetwork creates a bridge network when it does not exist.
func (c *Client) EnsureNetwork(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	if _, err := c.Run(ctx, "network", "inspect", name); err == nil {
		return nil
	}
	_, err := c.Run(ctx, "network", "create", name)
	return err
}

// NetworkGateway returns the bridge gateway IP of a network.
func (c *Client) NetworkGateway(ctx context.Context, name string) (string, error) {
	out, err := c.Run(ctx, "network", "inspect", name, "--format", "{{range .IPAM.Config}}{{.Gateway}} {{end}}")
	if err != nil {
		return "", err
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return "", nil
	}
	return f[0], nil
}

// RemoveNetwork deletes a network. A missing network is not an error.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "network", "rm", name)
	return ignoreMissing(err)
}

// EnsureVolume creates a named volume when it does not exist.
func (c *Client) EnsureVolume(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "volume", "create", name)
	return err
}

// RemoveVolume deletes a volume. A missing volume is not an error.
func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	if err := c.guard(name); err != nil {
		return err
	}
	_, err := c.Run(ctx, "volume", "rm", "-f", name)
	return ignoreMissing(err)
}

func ignoreMissing(err error) error {
	var de *Error
	if errors.As(err, &de) && strings.Contains(de.Stderr, "No such") {
		return nil
	}
	return err
}

func sortedKeys(m map[string]string) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}
