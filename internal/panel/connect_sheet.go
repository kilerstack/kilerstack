package panel

// The Connect sheet (top bar button, ?sheet=connect). Tabs: Framework (URL,
// anon key, .env, supabase-js), Direct (psql string without a password), cURL.
// The partial "connect-sheet" lives in templates/shared_connect.html. Owner
// prefix: connect_*. The sheet never shows the service_role key or the
// database password.

import (
	"fmt"
	"net/url"
)

func init() {
	RegisterSheet("connect", func(c *Ctx) *SheetView {
		pr := c.shellProject()
		if pr == nil {
			return nil
		}
		return &SheetView{
			Title: "Connect to your project", Desc: "Use these values in your app.", NeedProject: true, Wide: true,
			Template: "connect-sheet", Data: c.P.connectData(c, pr.Ref),
		}
	})
}

type connBlock struct {
	ID, Label, Text string
}

type connStep struct {
	N            int
	Title, Desc  string
	Blocks       []connBlock
	HasBlockTabs bool
}

type connTab struct {
	Key, Label, Desc, Icon, Href string
	Active                       bool
}

type connFW struct {
	Key, Label, Href string
	Active           bool
}

type connectView struct {
	Ref, Name, URL, AnonKey string
	Running                 bool
	Tab                     string
	Tabs                    []connTab
	FWs                     []connFW
	Steps                   []connStep
	Direct                  *connDirect
	Close                   string
}

type connDirect struct {
	String, Host, Port, DB, User, PSQL, Tunnel string
	Production                                 bool
}

var connFrameworks = []struct{ Key, Label string }{
	{"next", "Next.js"}, {"vite", "Vite"}, {"expo", "Expo"}, {"node", "Node.js"},
}

func (p *Panel) connectData(c *Ctx, ref string) *connectView {
	pr, err := p.a.Manager.Get(c.R.Context(), ref)
	if err != nil {
		return &connectView{Ref: ref}
	}
	cur := c.R.URL.RequestURI()
	tab := c.Q("ctab")
	if tab != "direct" && tab != "curl" {
		tab = "framework"
	}
	fw := c.Q("fw")
	ok := false
	for _, f := range connFrameworks {
		ok = ok || f.Key == fw
	}
	if !ok {
		fw = "next"
	}
	v := &connectView{Ref: ref, Name: pr.Name, URL: p.a.Manager.ProjectURL(ref), AnonKey: pr.AnonKey, Running: pr.Status == "running", Tab: tab}
	for _, t := range []connTab{
		{Key: "framework", Label: "Framework", Desc: "Use a client library", Icon: "cube"},
		{Key: "direct", Label: "Direct", Desc: "Connection string", Icon: "database"},
		{Key: "curl", Label: "cURL", Desc: "Call the REST API", Icon: "terminal"},
	} {
		t.Active = t.Key == tab
		t.Href = urlSet(cur, "ctab", t.Key)
		v.Tabs = append(v.Tabs, t)
	}
	switch tab {
	case "framework":
		for _, f := range connFrameworks {
			v.FWs = append(v.FWs, connFW{Key: f.Key, Label: f.Label, Active: f.Key == fw, Href: urlSet(cur, "fw", f.Key)})
		}
		v.Steps = frameworkSteps(fw, v.URL, pr.AnonKey)
	case "direct":
		v.Direct = p.connectDirect(pr.DBName)
	case "curl":
		v.Steps = curlSteps(v.URL, pr.AnonKey)
	}
	v.Close = urlClose(cur)
	return v
}

func (p *Panel) connectDirect(db string) *connDirect {
	cfg := p.a.Cfg
	port := fmt.Sprint(cfg.DBPort())
	d := &connDirect{Host: "127.0.0.1", Port: port, DB: db, User: "supabase_admin", Production: p.envKind() == "production"}
	d.String = "postgresql://supabase_admin:[YOUR-DB-PASSWORD]@127.0.0.1:" + port + "/" + db
	d.PSQL = `psql "` + d.String + `"`
	host := "your-server"
	if u, err := url.Parse(cfg.PublicURL); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	d.Tunnel = "ssh -N -L " + port + ":127.0.0.1:" + port + " user@" + host
	return d
}

func frameworkSteps(fw, projectURL, anon string) []connStep {
	envFile, urlVar, keyVar, ref := ".env.local", "NEXT_PUBLIC_SUPABASE_URL", "NEXT_PUBLIC_SUPABASE_ANON_KEY", "process.env."
	install := "npm install @supabase/supabase-js"
	file := "lib/supabase.js"
	switch fw {
	case "vite":
		envFile, urlVar, keyVar, ref, file = ".env", "VITE_SUPABASE_URL", "VITE_SUPABASE_ANON_KEY", "import.meta.env.", "src/supabase.js"
	case "expo":
		envFile, urlVar, keyVar, ref, file = ".env", "EXPO_PUBLIC_SUPABASE_URL", "EXPO_PUBLIC_SUPABASE_ANON_KEY", "process.env.", "lib/supabase.js"
		install = "npx expo install @supabase/supabase-js @react-native-async-storage/async-storage react-native-url-polyfill"
	case "node":
		envFile, urlVar, keyVar, ref, file = ".env", "SUPABASE_URL", "SUPABASE_ANON_KEY", "process.env.", "supabase.js"
	}
	env := urlVar + "=" + projectURL + "\n" + keyVar + "=" + anon + "\n"
	var code string
	switch fw {
	case "expo":
		code = "import 'react-native-url-polyfill/auto'\nimport AsyncStorage from '@react-native-async-storage/async-storage'\nimport { createClient } from '@supabase/supabase-js'\n\n" +
			"export const supabase = createClient(\n  " + ref + urlVar + ",\n  " + ref + keyVar + ",\n" +
			"  { auth: { storage: AsyncStorage, autoRefreshToken: true, persistSession: true, detectSessionInUrl: false } }\n)\n"
	default:
		code = "import { createClient } from '@supabase/supabase-js'\n\n" +
			"export const supabase = createClient(\n  " + ref + urlVar + ",\n  " + ref + keyVar + "\n)\n"
	}
	query := "const { data, error } = await supabase.from('todos').select('*')\n"
	return []connStep{
		{N: 1, Title: "Install the client library", Desc: "Run this command in your project.", Blocks: []connBlock{{ID: "cb-install", Text: install}}},
		{N: 2, Title: "Add your environment variables", Desc: "Save this as " + envFile + ". The anon key is public: it ships inside your app.", Blocks: []connBlock{{ID: "cb-env", Label: envFile, Text: env}}},
		{N: 3, Title: "Create the client", Desc: "Save this as " + file + ", then import it where you need data.", Blocks: []connBlock{{ID: "cb-client", Label: file, Text: code}, {ID: "cb-query", Label: "Example", Text: query}}},
	}
}

func curlSteps(projectURL, anon string) []connStep {
	rest := "curl '" + projectURL + "/rest/v1/' \\\n  -H 'apikey: " + anon + "' \\\n  -H 'Authorization: Bearer " + anon + "'\n"
	auth := "curl '" + projectURL + "/auth/v1/health' \\\n  -H 'apikey: " + anon + "'\n"
	return []connStep{
		{N: 1, Title: "Check the REST API", Desc: "PostgREST answers with the schema of the exposed tables.", Blocks: []connBlock{{ID: "cb-rest", Text: rest}}},
		{N: 2, Title: "Check Auth", Desc: "GoTrue answers with its version.", Blocks: []connBlock{{ID: "cb-auth", Text: auth}}},
	}
}
