package cli

// kilerstack plugin new <id> [--dir .]: a plugin that passes plugin lint and
// installs: manifest, a migration, a normal function, a ui function with the
// SDK (plugins/sdk/ui.ts, embedded in the binary), README, CHANGELOG and a
// health check.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kilerstack/kilerstack/internal/plugin"
	"github.com/kilerstack/kilerstack/plugins"
)

// SDKFile is the path of the UI SDK in the embedded catalog.
const SDKFile = "sdk/ui.ts"

// scaffold returns the files of a new plugin, by relative path.
func scaffold(id string) (map[string]string, error) {
	if !plugin.ValidID(id) {
		return nil, fmt.Errorf("%q is not a plugin id: 2-24 characters, [a-z][a-z0-9-], starts with a letter, no double or trailing -", id)
	}
	sdk, err := fs.ReadFile(plugins.FS, SDKFile)
	if err != nil {
		return nil, fmt.Errorf("the UI SDK is not in this binary: %w", err)
	}
	schema := plugin.SchemaName(id)
	name := strings.ToUpper(id[:1]) + strings.ReplaceAll(id[1:], "-", " ")
	r := strings.NewReplacer("{{id}}", id, "{{schema}}", schema, "{{name}}", name)
	files := map[string]string{
		plugin.ManifestFile: `# Made by kilerstack plugin new. The standard: docs/plugins.md.
schema: 1
id: {{id}}
name: {{name}}
version: 0.1.0
summary: A new plugin. Say in one line what it does.

permissions: []

settings:
  - { key: greeting, label: Greeting, type: text, default: Hello }

functions:
  - { slug: hello, verify_jwt: true }
  - { slug: ui, verify_jwt: false, ui: true }

ui:
  pages:
    - { id: items, title: Items, function: ui }

health: test/health.sql
`,
		"sql/001_init.sql": `-- The first migration. It runs as the plugin login, in the plugin schema.
create table if not exists {{schema}}.items (
  id bigint generated always as identity primary key,
  title text not null check (length(title) between 1 and 200),
  created_at timestamptz not null default now()
);
`,
		"test/health.sql": "select count(*) >= 0 from {{schema}}.items\n",
		"functions/hello/index.ts": `// The client API of the plugin: GET /functions/v1/{{id}}-hello with a user JWT.
import postgres from 'npm:postgres@3.4.5'

const sql = postgres(Deno.env.get('SUPABASE_DB_URL')!, { max: 2, prepare: false, idle_timeout: 20 })
const greeting = Deno.env.get('PLUGIN_{{env}}_SETTING_GREETING') ?? 'Hello'

Deno.serve(async () => {
  const [{ count }] = await sql` + "`select count(*)::int as count from {{schema}}.items`" + `
  return Response.json({ message: greeting, items: count })
})
`,
		"functions/ui/index.ts": `// The page "Items" in the panel. It answers blocks; the panel draws them (docs/plugins.md, "UI").
import { answer, button, empty, field, form, handler, page, stats, table, toast, type Sql } from './ui.ts'

handler(async ({ action, values, db }) => {
  let note
  if (action === 'add') {
    const title = String(values.title ?? '').trim()
    if (!title || title.length > 200) {
      return answer(await draw(db), { errors: { title: 'Enter 1 to 200 characters.' } })
    }
    await db` + "`insert into {{schema}}.items (title) values (${title})`" + `
    note = toast(` + "`Added ${title}`" + `)
  } else if (action === 'delete') {
    await db` + "`delete from {{schema}}.items where id = ${Number(values.id)}`" + `
    note = toast('Deleted')
  }
  return answer(await draw(db), note ? { toast: note } : {})
})

async function draw(db: Sql) {
  const rows = await db` + "`select id, title, created_at from {{schema}}.items order by id desc limit 100`" + `
  return [
    page('Items', [
      stats([{ label: 'Items', value: rows.length }]),
      rows.length
        ? table([{ key: 'title', label: 'Title' }, { key: 'created_at', label: 'Added', type: 'date' }], rows, {
          id: 'items', row_actions: [{ label: 'Delete', action: 'delete', tone: 'danger', confirm: 'Delete this item?' }],
        })
        : empty('No items yet', { text: 'Add the first one below.' }),
      form('new', 'add', [field.text('title', 'Title', { required: true, max_length: 200 })], { submit: 'Add item' }),
    ], { actions: [button('Reload', 'reload')] }),
  ]
}
`,
		"functions/ui/ui.ts": string(sdk),
		"README.md": `# {{name}}

What the plugin does, in a few sentences.

## Client API

` + "`GET /functions/v1/{{id}}-hello`" + ` with a user JWT answers ` + "`{message, items}`" + `.

## Panel

The page **Items** (a ui function, ` + "`functions/ui`" + `) lists, adds and deletes items.

## Permissions

None beyond its own schema ` + "`{{schema}}`" + `.

## Develop

    kilerstack plugin dev . --project <ref>
`,
		"CHANGELOG.md": "# Changelog\n\n## 0.1.0\n\n- First version.\n",
	}
	out := map[string]string{}
	env := strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
	for k, v := range files {
		if k == "functions/ui/ui.ts" {
			out[k] = v
			continue
		}
		out[k] = strings.ReplaceAll(r.Replace(v), "{{env}}", env)
	}
	return out, nil
}

func runPluginNew(args []string) error {
	fs := newFlagSet("plugin new")
	dir := fs.String("dir", ".", "the directory that gets the new plugin directory <id>")
	pos, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: kilerstack plugin new <id> [--dir .]")
	}
	files, err := scaffold(pos[0])
	if err != nil {
		return err
	}
	root := filepath.Join(*dir, pos[0])
	if _, err := os.Stat(root); err == nil {
		return fmt.Errorf("%s exists: pick another id or directory", root)
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	if _, ps, err := plugin.Lint(root); err != nil {
		return err
	} else if ps != nil {
		return fmt.Errorf("the new plugin does not pass lint (a bug in kilerstack):\n%s", ps.Error())
	}
	fmt.Printf("made %s\n  next: kilerstack plugin dev %s --project <ref>\n", root, root)
	return nil
}
