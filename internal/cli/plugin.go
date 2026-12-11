package cli

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/plugin"
)

const pluginUsage = `  kilerstack plugin lint <dir|file.tar.gz> [--json]
  kilerstack plugin pack <dir> [-o file.tar.gz]
  kilerstack plugin index <plugins-dir>
  kilerstack plugin install <dir|file.tar.gz> --project <ref> [--dry-run] [--json]
  kilerstack plugin install <id>[@version] --project <ref> [--dry-run] [--json]    (from the catalog)
  kilerstack plugin install --catalog <id>[@version] --project <ref> [--dry-run] [--json]
  kilerstack plugin list --project <ref> [--json]
  kilerstack plugin info <id> --project <ref> [--json]
  kilerstack plugin config <id> --project <ref> [--set key=value]... [--reset key]... [--json]
  kilerstack plugin secret <id> --project <ref> KEY=value... | KEY --from-env VAR | KEY --stdin | --unset KEY
  kilerstack plugin update <dir|file.tar.gz> --project <ref> [--approve] [--dry-run] [--json]
  kilerstack plugin disable|enable|health <id> --project <ref>
  kilerstack plugin uninstall <id> --project <ref> [--keep-data]
  kilerstack plugin new <id> [--dir .]
  kilerstack plugin dev <dir> --project <ref> [--approve] [--reset [--yes]]`

func init() {
	Register(Command{Name: "plugin", Usage: pluginUsage, Run: runPlugin})
}

func runPlugin(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage:\n%s", pluginUsage)
	}
	rest := args[1:]
	switch args[0] {
	case "lint":
		return runPluginLint(rest)
	case "pack":
		return runPluginPack(rest)
	case "index":
		return runPluginIndex(rest)
	case "install":
		return runPluginUpload(rest, false)
	case "update":
		return runPluginUpload(rest, true)
	case "list":
		return runPluginList(rest)
	case "info":
		return runPluginInfo(rest)
	case "config":
		return runPluginConfig(rest)
	case "secret", "secrets":
		return runPluginSecret(rest)
	case "disable", "enable", "health":
		return runPluginAction(args[0], rest)
	case "uninstall":
		return runPluginUninstall(rest)
	case "new":
		return runPluginNew(rest)
	case "dev":
		return runPluginDev(rest)
	}
	return fmt.Errorf("unknown plugin command %q\nusage:\n%s", args[0], pluginUsage)
}

// listFlag collects a flag that may repeat.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// pluginFlags parses the common flags; it returns the positional arguments.
func pluginFlags(name string, args []string, setup func(*flag.FlagSet)) (ref string, asJSON bool, pos []string, err error) {
	fs := newFlagSet("plugin " + name)
	p := fs.String("project", "", "project ref")
	j := fs.Bool("json", false, "print JSON")
	if setup != nil {
		setup(fs)
	}
	pos, err = parseFlags(fs, args)
	return *p, *j, pos, err
}

func needProject(ref string) error {
	if ref == "" {
		return errors.New("--project <ref> is required")
	}
	return nil
}

func runPluginLint(args []string) error {
	_, asJSON, pos, err := pluginFlags("lint", args, nil)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kilerstack plugin lint <dir|file.tar.gz>")
	}
	m, ps, err := plugin.Lint(pos[0])
	if err != nil {
		return err
	}
	if asJSON {
		out := map[string]any{"ok": ps == nil, "problems": ps}
		if m != nil {
			out["manifest"] = m
		}
		if err := printJSON(out); err != nil {
			return err
		}
	} else if ps == nil {
		fmt.Printf("ok: %s %s (%d permissions, %d functions)\n", m.ID, m.Version, len(m.Permissions), len(m.Functions))
		for _, p := range m.Perms() {
			fmt.Println("  permission", p)
		}
		for _, e := range m.Exports {
			fmt.Println("  offers SQL function", e)
		}
	} else {
		for _, p := range ps {
			fmt.Fprintln(os.Stderr, p.String())
		}
	}
	if ps != nil {
		return fmt.Errorf("%d problem(s)", len(ps))
	}
	return nil
}

// packageBody packs a directory or reads a .tar.gz.
func packageBody(src string) (*bytes.Buffer, error) {
	st, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if st.IsDir() {
		if _, ps, err := plugin.Lint(src); err != nil {
			return nil, err
		} else if ps != nil {
			return nil, fmt.Errorf("the package has problems (kilerstack plugin lint):\n%s", ps.Error())
		}
		return &buf, plugin.Pack(src, &buf)
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := io.Copy(&buf, io.LimitReader(f, plugin.MaxPackageBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > plugin.MaxPackageBytes {
		return nil, fmt.Errorf("%s is larger than %d MB", src, plugin.MaxPackageBytes>>20)
	}
	return &buf, nil
}

type pluginResult struct {
	ID             string   `json:"id"`
	Version        string   `json:"version"`
	Status         string   `json:"status"`
	DryRun         bool     `json:"dry_run"`
	Permissions    []string `json:"permissions"`
	NewPermissions []string `json:"new_permissions"`
	Functions      []string `json:"functions"`
	Cron           []string `json:"cron"`
	Triggers       []string `json:"triggers"`
	Exports        []string `json:"exports"`
	Migrations     []string `json:"migrations"`
	MissingSecrets []string `json:"missing_secrets"`
	Notes          []string `json:"notes"`
}

// runPluginUpload: install or update.
func runPluginUpload(args []string, update bool) error {
	verb, done := "install", "installed"
	if update {
		verb, done = "update", "updated"
	}
	var dry, approve *bool
	var fromCatalog *string
	ref, asJSON, pos, err := pluginFlags(verb, args, func(fs *flag.FlagSet) {
		dry = fs.Bool("dry-run", false, "check only, change nothing")
		approve = fs.Bool("approve", false, "approve new permissions (update)")
		fromCatalog = fs.String("catalog", "", "install <id>[@version] from the catalog of the server")
	})
	if err != nil {
		return err
	}
	if *fromCatalog != "" && !update && len(pos) == 0 && needProject(ref) == nil {
		return runPluginCatalogInstall(ref, *fromCatalog, *dry, asJSON)
	}
	// install <id>[@version]: neither a directory nor a file, so the catalog of the server.
	if !update && *fromCatalog == "" && len(pos) == 1 && needProject(ref) == nil && catalogSpec(pos[0]) {
		return runPluginCatalogInstall(ref, pos[0], *dry, asJSON)
	}
	if len(pos) != 1 || needProject(ref) != nil || *fromCatalog != "" {
		if !update {
			return errors.New("usage: kilerstack plugin install <dir|file.tar.gz|catalog id> --project <ref>")
		}
		return fmt.Errorf("usage: kilerstack plugin %s <dir|file.tar.gz> --project <ref>", verb)
	}
	body, err := packageBody(pos[0])
	if err != nil {
		return err
	}
	q := url.Values{}
	if *dry {
		q.Set("dry_run", "true")
	}
	path := "/projects/" + esc(ref) + "/plugins"
	if update {
		m, _, err := lintedManifest(pos[0])
		if err != nil {
			return err
		}
		path += "/" + esc(m) + "/update"
		if *approve {
			q.Set("approve_permissions", "true")
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(10 * time.Minute)
	defer cancel()
	var res pluginResult
	if err := c.PostRaw(ctx, path, "application/gzip", body, &res); err != nil {
		var ae *Error
		if errors.As(err, &ae) && update && strings.Contains(ae.Message, "approve") {
			return fmt.Errorf("%s\nrun again with --approve after you checked the new permissions (--dry-run lists them)", ae.Message)
		}
		return err
	}
	return printPluginResult(res, ref, done, asJSON)
}

// catalogSpec reports whether an install argument names a catalog plugin
// (<id> or <id>@<version>) and no file or directory of that name exists.
func catalogSpec(arg string) bool {
	if _, err := os.Stat(arg); err == nil {
		return false
	}
	id, version, hasVersion := strings.Cut(arg, "@")
	if hasVersion {
		if _, err := plugin.ParseVersion(version); err != nil {
			return false
		}
	}
	return plugin.ValidID(id)
}

// runPluginCatalogInstall installs <id>[@version] from the server's catalog.
func runPluginCatalogInstall(ref, spec string, dry, asJSON bool) error {
	id, version, _ := strings.Cut(spec, "@")
	path := "/projects/" + esc(ref) + "/plugins/install-from-catalog"
	if dry {
		path += "?dry_run=true"
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(10 * time.Minute)
	defer cancel()
	var res pluginResult
	if err := c.Do(ctx, "POST", path, map[string]string{"id": id, "version": version}, &res); err != nil {
		return err
	}
	return printPluginResult(res, ref, "installed", asJSON)
}

func printPluginResult(res pluginResult, ref, done string, asJSON bool) error {
	if asJSON {
		return printJSON(res)
	}
	switch {
	case res.DryRun:
		fmt.Printf("dry run: %s %s can be %s\n", res.ID, res.Version, done)
	default:
		fmt.Printf("%s %s %s: %s\n", done, res.ID, res.Version, res.Status)
	}
	for _, p := range res.Permissions {
		fmt.Println("  permission", p)
	}
	for _, p := range res.NewPermissions {
		fmt.Println("  new permission", p)
	}
	for _, f := range res.Functions {
		fmt.Println("  function", f)
	}
	for _, f := range res.Exports {
		fmt.Println("  offers SQL function", f)
	}
	for _, f := range res.Migrations {
		fmt.Println("  migration", f)
	}
	for _, n := range res.Notes {
		fmt.Println("  note:", n)
	}
	if len(res.MissingSecrets) > 0 {
		fmt.Printf("  missing secrets: %s (kilerstack plugin secret %s --project %s KEY=value)\n",
			strings.Join(res.MissingSecrets, ", "), res.ID, ref)
	}
	return nil
}

// lintedManifest returns the plugin id of a local package.
func lintedManifest(src string) (string, string, error) {
	m, ps, err := plugin.Lint(src)
	if err != nil {
		return "", "", err
	}
	if ps != nil {
		return "", "", fmt.Errorf("the package has problems:\n%s", ps.Error())
	}
	return m.ID, m.Version, nil
}

func runPluginList(args []string) error {
	ref, asJSON, pos, err := pluginFlags("list", args, nil)
	if err != nil {
		return err
	}
	if len(pos) != 0 || needProject(ref) != nil {
		return errors.New("usage: kilerstack plugin list --project <ref>")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out struct {
		Plugins []struct {
			ID             string   `json:"id"`
			Version        string   `json:"version"`
			Status         string   `json:"status"`
			Name           string   `json:"name"`
			MissingSecrets []string `json:"missing_secrets"`
		} `json:"plugins"`
	}
	if err := c.Do(ctx, "GET", "/projects/"+esc(ref)+"/plugins", nil, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	for _, p := range out.Plugins {
		extra := ""
		if len(p.MissingSecrets) > 0 {
			extra = " (missing secrets: " + strings.Join(p.MissingSecrets, ", ") + ")"
		}
		fmt.Printf("%-24s %-10s %-12s %s%s\n", p.ID, p.Version, p.Status, p.Name, extra)
	}
	return nil
}

func runPluginInfo(args []string) error {
	ref, asJSON, pos, err := pluginFlags("info", args, nil)
	if err != nil {
		return err
	}
	if len(pos) != 1 || needProject(ref) != nil {
		return errors.New("usage: kilerstack plugin info <id> --project <ref>")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out map[string]any
	if err := c.Do(ctx, "GET", "/projects/"+esc(ref)+"/plugins/"+esc(pos[0]), nil, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	rec, _ := out["plugin"].(map[string]any)
	fmt.Printf("%s %v: %v (%v)\n", pos[0], rec["version"], rec["status"], out["name"])
	fmt.Printf("  schema %v, login %v\n", out["schema"], out["login"])
	for _, p := range anyList(out["permissions"]) {
		fmt.Println("  permission", p)
	}
	for _, f := range anyList(out["functions"]) {
		if m, ok := f.(map[string]any); ok {
			fmt.Printf("  function %v (verify_jwt=%v)\n", m["name"], m["verify_jwt"])
		}
	}
	for _, s := range anyList(out["settings"]) {
		if m, ok := s.(map[string]any); ok {
			fmt.Printf("  setting %v = %s\n", m["key"], showValue(m["value"]))
		}
	}
	for _, s := range anyList(out["secrets"]) {
		if m, ok := s.(map[string]any); ok {
			state := "not set"
			if m["is_set"] == true {
				state = "set"
			}
			fmt.Printf("  secret %v: %s\n", m["key"], state)
		}
	}
	for _, mg := range anyList(out["migrations"]) {
		if m, ok := mg.(map[string]any); ok {
			fmt.Printf("  migration %v\n", m["file"])
		}
	}
	if rec["health_ok"] != nil {
		fmt.Printf("  health %v %v\n", rec["health_ok"], rec["health_error"])
	}
	return nil
}

func anyList(v any) []any { l, _ := v.([]any); return l }

// showValue prints a setting value: JSON for objects and lists, "-" for none.
func showValue(v any) string {
	switch v.(type) {
	case nil:
		return "-"
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		return string(b)
	}
	return fmt.Sprint(v)
}

func runPluginConfig(args []string) error {
	var set, reset listFlag
	ref, asJSON, pos, err := pluginFlags("config", args, func(fs *flag.FlagSet) {
		fs.Var(&set, "set", "key=value (repeat)")
		fs.Var(&reset, "reset", "key back to its default (repeat)")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 || needProject(ref) != nil {
		return errors.New("usage: kilerstack plugin config <id> --project <ref> [--set key=value]... [--reset key]...")
	}
	if len(set) == 0 && len(reset) == 0 {
		return runPluginInfo(append([]string{pos[0], "--project", ref}, jsonArg(asJSON)...))
	}
	body := map[string]any{}
	for _, kv := range set {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return fmt.Errorf("--set %q: use key=value", kv)
		}
		body[k] = v
	}
	for _, k := range reset {
		body[k] = nil
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out struct {
		Settings map[string]any `json:"settings"`
	}
	if err := c.Do(ctx, "PUT", "/projects/"+esc(ref)+"/plugins/"+esc(pos[0])+"/settings", body, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	keys := make([]string, 0, len(out.Settings))
	for k := range out.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%s = %s\n", k, showValue(out.Settings[k]))
	}
	return nil
}

func jsonArg(on bool) []string {
	if on {
		return []string{"--json"}
	}
	return nil
}

// runPluginSecret sets plugin secrets. Values never appear in the output.
func runPluginSecret(args []string) error {
	var unset listFlag
	var fromEnv *string
	var stdin *bool
	ref, _, pos, err := pluginFlags("secret", args, func(fs *flag.FlagSet) {
		fs.Var(&unset, "unset", "remove a secret (repeat)")
		fromEnv = fs.String("from-env", "", "read the value of the one KEY from this environment variable")
		stdin = fs.Bool("stdin", false, "read the value of the one KEY from standard input")
	})
	if err != nil {
		return err
	}
	const usage = "usage: kilerstack plugin secret <id> --project <ref> KEY=value... | KEY --from-env VAR | KEY --stdin | --unset KEY"
	if len(pos) < 1 || needProject(ref) != nil {
		return errors.New(usage)
	}
	id, rest := pos[0], pos[1:]
	set := map[string]string{}
	switch {
	case *fromEnv != "" || *stdin:
		if len(rest) != 1 || strings.Contains(rest[0], "=") || (*fromEnv != "" && *stdin) {
			return errors.New(usage)
		}
		var v string
		if *fromEnv != "" {
			var ok bool
			if v, ok = os.LookupEnv(*fromEnv); !ok {
				return fmt.Errorf("environment variable %s is not set", *fromEnv)
			}
		} else {
			b, err := io.ReadAll(bufio.NewReader(io.LimitReader(os.Stdin, 64<<10)))
			if err != nil {
				return err
			}
			v = strings.TrimRight(string(b), "\r\n")
		}
		set[rest[0]] = v
	default:
		for _, kv := range rest {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("%q: use KEY=value (or KEY --from-env VAR / --stdin)", strings.SplitN(kv, "=", 2)[0])
			}
			set[k] = v
		}
	}
	if len(set) == 0 && len(unset) == 0 {
		return errors.New(usage)
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out struct {
		Status string `json:"status"`
	}
	if err := c.Do(ctx, "PUT", "/projects/"+esc(ref)+"/plugins/"+esc(id)+"/secrets",
		map[string]any{"set": set, "delete": []string(unset)}, &out); err != nil {
		return err
	}
	fmt.Printf("%d secret(s) set, %d removed; %s is %s\n", len(set), len(unset), id, out.Status)
	return nil
}

func runPluginAction(verb string, args []string) error {
	ref, asJSON, pos, err := pluginFlags(verb, args, nil)
	if err != nil {
		return err
	}
	if len(pos) != 1 || needProject(ref) != nil {
		return fmt.Errorf("usage: kilerstack plugin %s <id> --project <ref>", verb)
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(2 * time.Minute)
	defer cancel()
	var out map[string]any
	if err := c.Do(ctx, "POST", "/projects/"+esc(ref)+"/plugins/"+esc(pos[0])+"/"+verb, nil, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	if verb == "health" {
		if out["healthy"] == true {
			fmt.Printf("%s: healthy\n", pos[0])
			return nil
		}
		return fmt.Errorf("%s: not healthy: %v", pos[0], out["error"])
	}
	fmt.Printf("%s: %v\n", pos[0], out["status"])
	return nil
}

func runPluginUninstall(args []string) error {
	var keep *bool
	ref, asJSON, pos, err := pluginFlags("uninstall", args, func(fs *flag.FlagSet) {
		keep = fs.Bool("keep-data", false, "keep the plugin schema and its data")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 || needProject(ref) != nil {
		return errors.New("usage: kilerstack plugin uninstall <id> --project <ref> [--keep-data]")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(10 * time.Minute)
	defer cancel()
	path := "/projects/" + esc(ref) + "/plugins/" + esc(pos[0])
	if *keep {
		path += "?keep_data=true"
	}
	var out struct {
		ID       string `json:"id"`
		KeptData bool   `json:"kept_data"`
		BackupID int64  `json:"backup_id"`
	}
	if err := c.Do(ctx, "DELETE", path, nil, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	if out.KeptData {
		fmt.Printf("uninstalled %s; its data is kept (backup %d)\n", out.ID, out.BackupID)
	} else {
		fmt.Printf("uninstalled %s and removed its data (backup %d)\n", out.ID, out.BackupID)
	}
	return nil
}

// runPluginPack writes the deterministic .tar.gz of a package directory and
// prints its SHA-256 (the value of index.json).
func runPluginPack(args []string) error {
	fs := newFlagSet("plugin pack")
	out := fs.String("o", "", "output file (default <id>-<version>.tar.gz)")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kilerstack plugin pack <dir> [-o file.tar.gz]")
	}
	if st, err := os.Stat(pos[0]); err != nil || !st.IsDir() {
		return fmt.Errorf("%s: give a plugin directory", pos[0])
	}
	id, version, err := lintedManifest(pos[0])
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := plugin.Pack(pos[0], &buf); err != nil {
		return err
	}
	name := *out
	if name == "" {
		name = id + "-" + version + ".tar.gz"
	}
	if err := os.WriteFile(name, buf.Bytes(), 0o644); err != nil {
		return err
	}
	sum := sha256.Sum256(buf.Bytes())
	fmt.Printf("%s  %s (%d bytes)\n", hex.EncodeToString(sum[:]), name, buf.Len())
	return nil
}

// runPluginIndex writes <plugins-dir>/index.json from the plugin directories.
func runPluginIndex(args []string) error {
	fs := newFlagSet("plugin index")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kilerstack plugin index <plugins-dir>")
	}
	entries, err := plugin.BuildIndex(os.DirFS(pos[0]))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(pos[0], plugin.IndexFile), plugin.MarshalIndex(entries), 0o644); err != nil {
		return err
	}
	for _, e := range entries {
		fmt.Printf("%-24s %-10s %s\n", e.ID, e.Version, e.SHA256)
	}
	fmt.Printf("wrote %s (%d plugins)\n", filepath.Join(pos[0], plugin.IndexFile), len(entries))
	return nil
}
