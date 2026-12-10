// Command kilerstack is a multi-project, supabase-js compatible backend.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/kilerstack/kilerstack/internal/buildinfo"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/config"
	_ "github.com/kilerstack/kilerstack/internal/features"
	"github.com/kilerstack/kilerstack/internal/logbuf"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
	"github.com/kilerstack/kilerstack/internal/server"
)

const usage = `kilerstack: multi-project backend, compatible with supabase-js

Usage:
  kilerstack serve
  kilerstack project create <name> [--ref REF] [--jwt-secret S] [--confirm-email] [--site-url U] [--redirect-url U,U] [--auth-mode builtin|container] [--json]
  kilerstack project auth-mode <ref> builtin|container|default
  kilerstack project list [--json]
  kilerstack project keys <ref> [--secret] [--json]
  kilerstack project start <ref>
  kilerstack project stop <ref>
  kilerstack project delete <ref> --yes
  kilerstack token create <name> [--read-only] [--project REF]...   (scoped: see docs/ops.md)
  kilerstack token list
  kilerstack token revoke <id>
  kilerstack version

Settings come from the environment (KILERSTACK_INSTANCE, KILERSTACK_DATA_DIR,
KILERSTACK_LISTEN, KILERSTACK_BASE_DOMAIN, KILERSTACK_ADMIN_PASSWORD,
KILERSTACK_DB_PASSWORD, KILERSTACK_PORT_RANGE). See docs/dev.md.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("missing command")
	}
	switch args[0] {
	case "serve":
		return cmdServe()
	case "project":
		return cmdProject(args[1:])
	case "token":
		return cmdToken(args[1:])
	case "version":
		fmt.Println("kilerstack " + buildinfo.Version())
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage, registeredUsage())
		return nil
	}
	if ok, err := runRegistered(args); ok {
		return err
	}
	fmt.Fprint(os.Stderr, usage, registeredUsage())
	return fmt.Errorf("unknown command %q", args[0])
}

func logger() *slog.Logger {
	lvl := slog.LevelInfo
	if names.Getenv("KILERSTACK_LOG") == "debug" {
		lvl = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(logbuf.Writer(), &slog.HandlerOptions{Level: lvl}))
}

func openApp(ctx context.Context) (*app.App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	return app.New(ctx, cfg, logger())
}

func cmdServe() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	a.Log.Info("kilerstack started", "instance", a.Cfg.Instance, "listen", a.Cfg.Listen)
	return server.Run(ctx, a)
}

// parseFlags parses flags that may come before or after positional arguments.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

type projectView struct {
	Ref        string `json:"ref"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	URL        string `json:"url"`
	AnonKey    string `json:"anon_key"`
	ServiceKey string `json:"service_role_key"`
	DBName     string `json:"db_name"`
	RestPort   int    `json:"rest_port"`
	AuthPort   int    `json:"auth_port"`
	AuthMode   string `json:"auth_mode"`
	JWTSecret  string `json:"jwt_secret,omitempty"`
}

func view(a *app.App, p *project.Project, secret bool) projectView {
	v := projectView{Ref: p.Ref, Name: p.Name, Status: p.Status, URL: a.Manager.ProjectURL(p.Ref),
		AnonKey: p.AnonKey, ServiceKey: p.ServiceKey, DBName: p.DBName, RestPort: p.RestPort, AuthPort: p.AuthPort, AuthMode: p.AuthMode}
	if secret {
		v.JWTSecret = p.JWTSecret
	}
	return v
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmdProject(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("missing project command")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("project "+sub, flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	ref := fs.String("ref", "", "ref for create (default: random)")
	secretFlag := fs.String("jwt-secret", "", "create with an existing JWT secret (or env KILERSTACK_JWT_SECRET)")
	confirm := fs.Bool("confirm-email", false, "create: require email confirmation (needs SMTP)")
	siteURL := fs.String("site-url", "", "create: GOTRUE_SITE_URL, where e-mail links send users")
	redirectURL := fs.String("redirect-url", "", "create: allowed redirect URLs, comma separated (mobile deep links like myapp://**)")
	authMode := fs.String("auth-mode", "", "create: builtin (GoTrue in this process) or container; default follows KILERSTACK_AUTH")
	showSecret := fs.Bool("secret", false, "keys: also print the JWT secret")
	yes := fs.Bool("yes", false, "delete: confirm")
	pos, err := parseFlags(fs, rest)
	if err != nil {
		return err
	}
	need := func(n int, what string) error {
		if len(pos) != n {
			return fmt.Errorf("usage: kilerstack project %s %s", sub, what)
		}
		return nil
	}
	switch sub {
	case "create":
		if err := need(1, "<name> [flags]"); err != nil {
			return err
		}
	case "list":
		if err := need(0, "[--json]"); err != nil {
			return err
		}
	case "keys", "start", "stop", "delete":
		if err := need(1, "<ref>"); err != nil {
			return err
		}
	case "auth-mode":
		if err := need(2, "<ref> builtin|container|default"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown project command %q", sub)
	}
	if sub == "delete" && !*yes {
		return fmt.Errorf("delete removes the database and all data of %q; add --yes to confirm", pos[0])
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()

	switch sub {
	case "create":
		secret := *secretFlag
		if secret == "" {
			secret = names.Getenv("KILERSTACK_JWT_SECRET")
		}
		p, err := a.Manager.Create(ctx, project.CreateOptions{Name: pos[0], Ref: *ref, JWTSecret: secret, ConfirmEmail: *confirm,
			SiteURL: *siteURL, RedirectURLs: *redirectURL, AuthMode: *authMode})
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(view(a, p, false))
		}
		fmt.Printf("created project %s (%s)\n", p.Ref, p.Name)
		fmt.Println("note: no SMTP yet, so password reset and invite mails are not sent. Set SMTP in the panel (Auth > SMTP).")
		printKeys(a, p, false)
	case "list":
		ps, err := a.Manager.List(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			out := make([]projectView, 0, len(ps))
			for _, p := range ps {
				out = append(out, view(a, p, false))
			}
			return printJSON(out)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "REF\tNAME\tSTATUS\tURL")
		for _, p := range ps {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Ref, p.Name, p.Status, a.Manager.ProjectURL(p.Ref))
		}
		return tw.Flush()
	case "keys":
		p, err := a.Manager.Get(ctx, pos[0])
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(view(a, p, *showSecret))
		}
		printKeys(a, p, *showSecret)
	case "auth-mode":
		p, err := a.Manager.SetAuthMode(ctx, pos[0], pos[1])
		if err != nil {
			return err
		}
		fmt.Printf("project %s: auth mode %s\n", p.Ref, p.AuthMode)
	case "start":
		return a.Manager.Start(ctx, pos[0])
	case "stop":
		return a.Manager.Stop(ctx, pos[0])
	case "delete":
		if err := a.Manager.Delete(ctx, pos[0]); err != nil {
			return err
		}
		fmt.Printf("deleted project %s\n", pos[0])
	}
	return nil
}

func printKeys(a *app.App, p *project.Project, secret bool) {
	fmt.Printf("url:              %s\n", a.Manager.ProjectURL(p.Ref))
	fmt.Printf("anon key:         %s\n", p.AnonKey)
	fmt.Printf("service_role key: %s\n", p.ServiceKey)
	if secret {
		fmt.Printf("jwt secret:       %s\n", p.JWTSecret)
	}
	fmt.Println(strings.Repeat("-", 8), "direct container ports (127.0.0.1):",
		fmt.Sprintf("auth=%d rest=%d", p.AuthPort, p.RestPort))
}

// cmdToken manages admin API tokens (the CLI and scripts use them with
// Authorization: Bearer). It works in-process on the meta DB.
func cmdToken(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("missing token command")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	meta := a.Manager.Meta
	switch args[0] {
	case "create":
		const createUsage = "usage: kilerstack token create <name> [--read-only] [--project REF]..."
		var name string
		var scope admin.TokenScope
		for i := 1; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--read-only":
				scope.ReadOnly = true
			case a == "--project" && i+1 < len(args):
				i++
				scope.Projects = append(scope.Projects, args[i])
			case strings.HasPrefix(a, "--project="):
				scope.Projects = append(scope.Projects, strings.TrimPrefix(a, "--project="))
			case !strings.HasPrefix(a, "-") && name == "":
				name = a
			default:
				return fmt.Errorf("%s", createUsage)
			}
		}
		if name == "" {
			return fmt.Errorf("%s", createUsage)
		}
		for _, ref := range scope.Projects {
			if _, err := a.Manager.Get(ctx, ref); err != nil {
				return fmt.Errorf("project %s: %w", ref, err)
			}
		}
		raw, t, err := admin.CreateToken(ctx, meta, name, scope)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "token %d (%s, %s) created. It is shown once.\n", t.ID, t.Name, scopeText(t.ReadOnly, t.Projects))
		fmt.Println(raw)
	case "list":
		ts, err := admin.ListTokens(ctx, meta)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tSCOPE\tCREATED\tLAST USED")
		for _, t := range ts {
			last := "never"
			if t.LastUsedAt != nil {
				last = t.LastUsedAt.Format(time.RFC3339)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", t.ID, t.Name, scopeText(t.ReadOnly, t.Projects), t.CreatedAt.Format(time.RFC3339), last)
		}
		return tw.Flush()
	case "revoke":
		if len(args) != 2 {
			return fmt.Errorf("usage: kilerstack token revoke <id>")
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return fmt.Errorf("bad id %q", args[1])
		}
		ok, err := admin.RevokeToken(ctx, meta, id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("token %d not found", id)
		}
		fmt.Printf("revoked token %d\n", id)
	default:
		return fmt.Errorf("unknown token command %q", args[0])
	}
	return nil
}

// scopeText describes a token scope for the CLI.
func scopeText(readOnly bool, projects []string) string {
	s := "full"
	if readOnly {
		s = "read-only"
	}
	if len(projects) > 0 {
		s += ", projects " + strings.Join(projects, ",")
	}
	return s
}
