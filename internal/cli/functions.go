package cli

import (
	"bytes"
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

	"github.com/kilerstack/kilerstack/internal/functions"
)

const functionsUsage = `  kilerstack functions deploy <ref> <dir> [--only a,b] [--no-verify-jwt a,b] [--prune] [--json]
  kilerstack functions list <ref> [--json]
  kilerstack functions config <ref> <slug> [--isolated[=false]] [--net host,host|none|any] [--json]
  kilerstack functions secrets list <ref> [--json]
  kilerstack functions secrets set <ref> NAME=value... [--functions a,b|all]
  kilerstack functions secrets unset <ref> NAME...`

func init() {
	Register(Command{Name: "functions", Usage: functionsUsage, Run: runFunctions})
}

func runFunctions(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage:\n%s", functionsUsage)
	}
	switch args[0] {
	case "deploy":
		return runDeploy(args[1:])
	case "list":
		return runFnList(args[1:])
	case "config":
		return runFnConfig(args[1:])
	case "secrets":
		return runFnSecrets(args[1:])
	}
	return fmt.Errorf("unknown functions command %q\nusage:\n%s", args[0], functionsUsage)
}

type fnView struct {
	Slug      string   `json:"slug"`
	VerifyJWT bool     `json:"verify_jwt"`
	Version   int      `json:"version"`
	URL       string   `json:"url"`
	Isolated  bool     `json:"isolated"`
	NetAllow  []string `json:"net_allow"`
}

// settings is the short form of the isolation settings of a function.
func (f fnView) settings() string {
	out := ""
	if f.Isolated {
		out = " isolated"
	}
	switch {
	case f.NetAllow == nil:
	case len(f.NetAllow) == 0:
		out += " net=none"
	default:
		out += " net=" + strings.Join(f.NetAllow, ",")
	}
	return out
}

type deployResult struct {
	Deployed  []fnView `json:"deployed"`
	Functions []fnView `json:"functions"`
}

// runDeploy: kilerstack functions deploy <ref> <dir>
//
// <dir> is a supabase/functions tree: one directory per function with an
// index.ts. A plain file <slug>.ts at the top is accepted too and deployed as
// <slug>/index.ts.
func runDeploy(args []string) error {
	fs := newFlagSet("functions deploy")
	only := fs.String("only", "", "deploy only these functions (comma separated)")
	noJWT := fs.String("no-verify-jwt", "", "turn verify_jwt off for these functions (comma separated)")
	prune := fs.Bool("prune", false, "remove deployed functions that are not in <dir>")
	asJSON := fs.Bool("json", false, "print the JSON result")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: kilerstack functions deploy <ref> <dir> [--only a,b] [--no-verify-jwt a,b] [--prune]")
	}
	ref, dir := pos[0], pos[1]
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	src, cleanup, err := withSingleFiles(dir)
	if err != nil {
		return err
	}
	defer cleanup()
	var buf bytes.Buffer
	if err := functions.PackDir(src, &buf); err != nil {
		return err
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(10 * time.Minute)
	defer cancel()
	q := url.Values{}
	if *only != "" {
		q.Set("only", *only)
	}
	if *noJWT != "" {
		q.Set("no_verify_jwt", *noJWT)
	}
	if *prune {
		q.Set("prune", "true")
	}
	path := "/projects/" + esc(ref) + "/functions"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var res deployResult
	if err := c.PostRaw(ctx, path, "application/gzip", &buf, &res); err != nil {
		var ae *Error
		if errors.As(err, &ae) && strings.Contains(ae.Message, "no function found") {
			return fmt.Errorf("%s\nlayout: <dir>/<name>/index.ts, one directory per function (a file <name>.ts also works)", ae.Message)
		}
		return err
	}
	if *asJSON {
		return printJSON(res)
	}
	for _, f := range res.Deployed {
		jwt := "verify_jwt"
		if !f.VerifyJWT {
			jwt = "no verify_jwt"
		}
		fmt.Printf("deployed %s (v%d, %s)\n", f.Slug, f.Version, jwt)
	}
	fmt.Printf("%d deployed, %d in the project\n", len(res.Deployed), len(res.Functions))
	return nil
}

func runFnList(args []string) error {
	fs := newFlagSet("functions list")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kilerstack functions list <ref> [--json]")
	}
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var out struct {
		Functions []fnView `json:"functions"`
	}
	if err := c.Do(ctx, "GET", "/projects/"+esc(pos[0])+"/functions", nil, &out); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(out)
	}
	for _, f := range out.Functions {
		fmt.Printf("%-24s v%-3d verify_jwt=%v%s\n", f.Slug, f.Version, f.VerifyJWT, f.settings())
	}
	return nil
}

// runFnConfig: kilerstack functions config <ref> <slug> [--isolated[=false]] [--net ...]
// Without a flag it prints the current settings.
func runFnConfig(args []string) error {
	fs := newFlagSet("functions config")
	isolated := fs.Bool("isolated", false, "the function gets only SUPABASE_URL, the anon key and the secrets that name it")
	netList := fs.String("net", "", "hosts the function may connect to (host or host:port, comma separated); none: no network; any: no limit (builtin runtime)")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("usage: kilerstack functions config <ref> <slug> [--isolated[=false]] [--net host,host|none|any]")
	}
	body := map[string]any{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "isolated":
			body["isolated"] = *isolated
		case "net":
			switch v := strings.TrimSpace(*netList); v {
			case "any":
				body["net_allow"] = nil
			case "none", "":
				body["net_allow"] = []string{}
			default:
				body["net_allow"] = splitComma(v)
			}
		}
	})
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	var f fnView
	if len(body) == 0 {
		var out struct {
			Functions []fnView `json:"functions"`
		}
		if err := c.Do(ctx, "GET", "/projects/"+esc(pos[0])+"/functions", nil, &out); err != nil {
			return err
		}
		found := false
		for _, x := range out.Functions {
			if x.Slug == pos[1] {
				f, found = x, true
			}
		}
		if !found {
			return fmt.Errorf("function %s not found", pos[1])
		}
	} else if err := c.Do(ctx, "PATCH", "/projects/"+esc(pos[0])+"/functions/"+esc(pos[1]), body, &f); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(f)
	}
	net := "any host"
	if f.NetAllow != nil {
		net = strings.Join(f.NetAllow, ",")
		if net == "" {
			net = "none"
		}
	}
	fmt.Printf("%s: isolated=%v net=%s verify_jwt=%v\n", f.Slug, f.Isolated, net, f.VerifyJWT)
	return nil
}

// runFnSecrets: kilerstack functions secrets list|set|unset <ref> ...
func runFnSecrets(args []string) error {
	const usage = "usage: kilerstack functions secrets list <ref> | set <ref> NAME=value... [--functions a,b|all] | unset <ref> NAME..."
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := newFlagSet("functions secrets")
	targets := fs.String("functions", "", "only these functions see the secrets (comma separated); all: every function that is not isolated")
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return errors.New(usage)
	}
	ref := pos[0]
	c, err := NewClient()
	if err != nil {
		return err
	}
	ctx, cancel := newCtx(time.Minute)
	defer cancel()
	path := "/projects/" + esc(ref) + "/functions/secrets"
	switch args[0] {
	case "list":
		var out struct {
			Secrets []string            `json:"secrets"`
			Scoped  map[string][]string `json:"scoped"`
		}
		if err := c.Do(ctx, "GET", path, nil, &out); err != nil {
			return err
		}
		if *asJSON {
			return printJSON(out)
		}
		for _, n := range out.Secrets {
			if fns, ok := out.Scoped[n]; ok {
				fmt.Printf("%s (only %s)\n", n, strings.Join(fns, ","))
			} else {
				fmt.Println(n)
			}
		}
		return nil
	case "set":
		if len(pos) < 2 {
			return errors.New(usage)
		}
		set := map[string]string{}
		for _, kv := range pos[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("%q: use NAME=value", kv)
			}
			set[k] = v
		}
		body := map[string]any{"set": set}
		switch t := strings.TrimSpace(*targets); t {
		case "":
		case "all":
			body["functions"] = nil
		default:
			body["functions"] = splitComma(t)
		}
		if err := c.Do(ctx, "PUT", path, body, nil); err != nil {
			return err
		}
		fmt.Printf("%d secret(s) set\n", len(set))
		return nil
	case "unset":
		if len(pos) < 2 {
			return errors.New(usage)
		}
		if err := c.Do(ctx, "PUT", path, map[string]any{"delete": pos[1:]}, nil); err != nil {
			return err
		}
		fmt.Printf("%d secret(s) removed\n", len(pos)-1)
		return nil
	}
	return errors.New(usage)
}

func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var singleExt = []string{".ts", ".tsx", ".js", ".jsx", ".mjs"}

// withSingleFiles returns dir itself when it already has the function layout.
// Otherwise top-level <slug>.ts files are copied into a temp tree as
// <slug>/index.ts. The returned func removes the temp tree.
func withSingleFiles(dir string) (string, func(), error) {
	noop := func() {}
	if l, err := functions.Scan(dir); err == nil && len(l.Functions) > 0 {
		return dir, noop, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", noop, err
	}
	type one struct{ slug, file string }
	var files []one
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		ext := filepath.Ext(e.Name())
		slug := strings.TrimSuffix(e.Name(), ext)
		ok := false
		for _, x := range singleExt {
			ok = ok || ext == x
		}
		if ok && slug != "index" && !strings.HasSuffix(slug, ".d") && functions.ValidSlug(slug) {
			files = append(files, one{slug, e.Name()})
		}
	}
	if len(files) == 0 {
		return dir, noop, nil // the server explains what is wrong
	}
	sort.Slice(files, func(i, j int) bool { return files[i].slug < files[j].slug })
	tmp, err := os.MkdirTemp("", "gb-fn-")
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	for _, f := range files {
		if err := os.MkdirAll(filepath.Join(tmp, f.slug), 0o755); err != nil {
			cleanup()
			return "", noop, err
		}
		in, err := os.Open(filepath.Join(dir, f.file))
		if err != nil {
			cleanup()
			return "", noop, err
		}
		out, err := os.Create(filepath.Join(tmp, f.slug, "index"+filepath.Ext(f.file)))
		if err == nil {
			_, err = io.Copy(out, in)
			out.Close()
		}
		in.Close()
		if err != nil {
			cleanup()
			return "", noop, err
		}
	}
	// Shared directories (_shared) and import maps next to the files travel along.
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue
		}
		if (e.IsDir() && strings.HasPrefix(n, "_")) || n == "deno.json" || n == "deno.jsonc" || n == "import_map.json" {
			if err := copyTree(filepath.Join(dir, n), filepath.Join(tmp, n)); err != nil {
				cleanup()
				return "", noop, err
			}
		}
	}
	return tmp, cleanup, nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(t)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
