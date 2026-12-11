package cli

// kilerstack plugin dev <dir> --project <ref>: lint, install (or update),
// then watch the directory. On a change: lint again, update the plugin (the
// server redeploys the functions and runs new migration files) and print the
// result. A migration file that was applied and then changed is refused;
// --reset uninstalls with data removal and installs again. The function log
// lines of the plugin are printed while it runs. Ctrl-C stops the watch and
// leaves the plugin installed.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/kilerstack/kilerstack/internal/plugin"
)

const devPoll = 500 * time.Millisecond

// fileStamp is what the watch compares: modification time and size.
type fileStamp struct {
	mod  time.Time
	size int64
}

// devSnapshot reads the stamps of the files of a package directory (dot files skipped, like the package).
func devSnapshot(dir string) (map[string]fileStamp, error) {
	out := map[string]fileStamp{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = fileStamp{info.ModTime(), info.Size()}
		return nil
	})
	return out, err
}

// devChanges lists the files that were added, changed or removed between two snapshots.
func devChanges(old, cur map[string]fileStamp) []string {
	var out []string
	for k, v := range cur {
		if o, ok := old[k]; !ok || !o.mod.Equal(v.mod) || o.size != v.size {
			out = append(out, k)
		}
	}
	for k := range old {
		if _, ok := cur[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// changedMigrations lists migration files the server applied whose content changed since.
func changedMigrations(applied []plugin.AppliedMigration, local []plugin.Migration) []string {
	sum := map[string]string{}
	for _, m := range local {
		sum[m.File] = m.Checksum
	}
	var out []string
	for _, a := range applied {
		if c, ok := sum[a.File]; ok && c != a.Checksum {
			out = append(out, a.File)
		}
	}
	return out
}

// newLogLines returns the lines of cur that follow what prev already showed
// (the longest end of prev that starts cur).
func newLogLines(prev, cur []string) []string {
	for k := min(len(prev), len(cur)); k > 0; k-- {
		match := true
		for i := 0; i < k; i++ {
			if prev[len(prev)-k+i] != cur[i] {
				match = false
				break
			}
		}
		if match {
			return cur[k:]
		}
	}
	return cur
}

// pluginLogLines keeps the runtime log lines of the functions of plugin id in project ref.
func pluginLogLines(logs, ref, id string) []string {
	var out []string
	tag := "[" + ref + "/" + id + "-"
	for _, l := range strings.Split(logs, "\n") {
		if strings.Contains(l, tag) {
			out = append(out, l)
		}
	}
	return out
}

type devState struct {
	c       *Client
	dir     string
	ref, id string
	approve bool
	reset   bool
	yes     bool
}

func (d *devState) path(rest string) string {
	return "/projects/" + esc(d.ref) + "/plugins" + rest
}

// installed reports whether the plugin is installed, with its applied migrations.
func (d *devState) installed(ctx context.Context) (bool, []plugin.AppliedMigration, error) {
	var out struct {
		Plugin struct {
			Orphaned bool `json:"data_orphaned"`
		} `json:"plugin"`
		Migrations []plugin.AppliedMigration `json:"migrations"`
	}
	err := d.c.Do(ctx, "GET", d.path("/"+esc(d.id)), nil, &out)
	var ae *Error
	if errors.As(err, &ae) && ae.Status == 404 {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return !out.Plugin.Orphaned, out.Migrations, nil
}

// deploy lints the directory and installs or updates the plugin.
func (d *devState) deploy(ctx context.Context) error {
	pkg, ps := plugin.Load(d.dir)
	if ps != nil {
		return fmt.Errorf("lint:\n%s", ps.Error())
	}
	if pkg.Manifest.ID != d.id {
		return fmt.Errorf("the id changed from %s to %s: stop and start plugin dev again", d.id, pkg.Manifest.ID)
	}
	inst, applied, err := d.installed(ctx)
	if err != nil {
		return err
	}
	if bad := changedMigrations(applied, pkg.Migrations); len(bad) > 0 {
		if !d.reset {
			return fmt.Errorf("migration %s changed after it was applied: a recorded migration never runs again. "+
				"Put the change in a new file, or run plugin dev with --reset to uninstall (removing the plugin's data) and install again",
				strings.Join(bad, ", "))
		}
		if err := d.confirmReset(); err != nil {
			return err
		}
		fmt.Printf("reset: uninstalling %s and removing its data\n", d.id)
		if err := d.c.Do(ctx, "DELETE", d.path("/"+esc(d.id)), nil, nil); err != nil {
			return err
		}
		inst = false
	}
	body, err := packageBody(d.dir)
	if err != nil {
		return err
	}
	var res pluginResult
	path, done := d.path(""), "installed"
	if inst {
		path, done = d.path("/"+esc(d.id)+"/update"), "updated"
		if d.approve {
			path += "?approve_permissions=true"
		}
	}
	if err := d.c.PostRaw(ctx, path, "application/gzip", body, &res); err != nil {
		var ae *Error
		if errors.As(err, &ae) && strings.Contains(ae.Message, "approve") {
			return fmt.Errorf("%s\nrun plugin dev with --approve to accept new permissions while you develop", ae.Message)
		}
		return err
	}
	fmt.Printf("%s %s %s (%d functions", done, res.ID, res.Version, len(res.Functions))
	if len(res.Migrations) > 0 {
		fmt.Printf(", new migrations: %s", strings.Join(res.Migrations, ", "))
	}
	fmt.Println(")")
	for _, n := range res.Notes {
		fmt.Println("  note:", n)
	}
	if len(res.MissingSecrets) > 0 {
		fmt.Printf("  set the secrets %s: kilerstack plugin secret %s --project %s KEY=value\n", strings.Join(res.MissingSecrets, ", "), d.id, d.ref)
	}
	return nil
}

// confirmReset asks for the plugin id unless --yes.
func (d *devState) confirmReset() error {
	if d.yes {
		return nil
	}
	fmt.Printf("--reset removes every row of plugin %s in project %s. Type the plugin id to go on: ", d.id, d.ref)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.TrimSpace(line) != d.id {
		return errors.New("reset cancelled")
	}
	return nil
}

// logs prints new log lines of the plugin's functions.
func (d *devState) logs(ctx context.Context, prev []string) []string {
	var out struct {
		Logs string `json:"logs"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.c.Do(cctx, "GET", "/projects/"+esc(d.ref)+"/functions/logs?tail=500", nil, &out); err != nil {
		return prev
	}
	cur := pluginLogLines(out.Logs, d.ref, d.id)
	if prev != nil {
		for _, l := range newLogLines(prev, cur) {
			fmt.Println("  log", l)
		}
	}
	if cur == nil {
		cur = []string{}
	}
	return cur
}

func runPluginDev(args []string) error {
	var approve, reset, yes *bool
	ref, _, pos, err := pluginFlags("dev", args, func(fs *flag.FlagSet) {
		approve = fs.Bool("approve", false, "accept new permissions on update")
		reset = fs.Bool("reset", false, "when an applied migration changed: uninstall with data removal and install again")
		yes = fs.Bool("yes", false, "do not ask before --reset")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 || needProject(ref) != nil {
		return errors.New("usage: kilerstack plugin dev <dir> --project <ref> [--approve] [--reset [--yes]]")
	}
	dir := pos[0]
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a plugin directory", dir)
	}
	id, _, err := lintedManifest(dir)
	if err != nil {
		return err
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	d := &devState{c: c, dir: dir, ref: ref, id: id, approve: *approve, reset: *reset, yes: *yes}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := d.deploy(ctx); err != nil {
		return err
	}
	snap, err := devSnapshot(dir)
	if err != nil {
		return err
	}
	fmt.Printf("watching %s (Ctrl-C stops; the plugin stays installed)\n", dir)
	logs := d.logs(ctx, nil)
	tick := time.NewTicker(devPoll)
	defer tick.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			fmt.Printf("\nstopped; %s stays installed in %s\n", d.id, d.ref)
			return nil
		case <-tick.C:
		}
		if n++; n%2 == 0 {
			logs = d.logs(ctx, logs)
		}
		cur, err := devSnapshot(dir)
		if err != nil {
			fmt.Println("watch:", err)
			continue
		}
		changed := devChanges(snap, cur)
		if len(changed) == 0 {
			continue
		}
		// Wait until the files stop changing (an editor writes in steps).
		time.Sleep(devPoll)
		if again, err := devSnapshot(dir); err == nil && len(devChanges(cur, again)) > 0 {
			continue
		}
		snap = cur
		fmt.Printf("changed: %s\n", strings.Join(changed, ", "))
		if err := d.deploy(ctx); err != nil {
			if ctx.Err() != nil {
				continue
			}
			fmt.Println("not deployed:", err)
		}
	}
}
