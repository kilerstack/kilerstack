// Package plugin installs kilerstack plugins into a project (docs/plugins.md).
//
// A plugin is a bundle of things kilerstack already runs: SQL migrations, Edge
// Functions, cron jobs, settings, secrets and triggers. It gets its own schema
// (plugin_<_id>) and its own database login (p_<ref>_pl_<_id>). The server
// turns the permission list of the manifest into grants and runtime flags.
package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// ManifestFile is the name of the manifest at the top of a package.
const ManifestFile = "kilerstack-plugin.yaml"

// Manifest is kilerstack-plugin.yaml, schema version 1.
type Manifest struct {
	Schema      int        `yaml:"schema" json:"schema"`
	ID          string     `yaml:"id" json:"id"`
	Name        string     `yaml:"name" json:"name"`
	Version     string     `yaml:"version" json:"version"`
	Summary     string     `yaml:"summary" json:"summary"`
	Kilerstack  string     `yaml:"kilerstack" json:"kilerstack,omitempty"`
	Requires    []Require  `yaml:"requires" json:"requires"`
	Permissions []string   `yaml:"permissions" json:"permissions"`
	Settings    []Field    `yaml:"settings" json:"settings"`
	Secrets     []Field    `yaml:"secrets" json:"secrets"`
	Functions   []Function `yaml:"functions" json:"functions"`
	Cron        []CronJob  `yaml:"cron" json:"cron"`
	Triggers    []Trigger  `yaml:"triggers" json:"triggers"`
	Exports     []string   `yaml:"exports" json:"exports,omitempty"`
	UI          *UI        `yaml:"ui" json:"ui,omitempty"`
	Health      string     `yaml:"health" json:"health,omitempty"`

	perms []Permission // parsed Permissions (Validate fills it)
}

// Require names another plugin that must be installed first. Optional: the
// plugin installs without it and uses it when it is there. Either way the
// plugin login may call the exports of that plugin.
type Require struct {
	ID       string `yaml:"id" json:"id"`
	Version  string `yaml:"version" json:"version"`
	Optional bool   `yaml:"optional" json:"optional,omitempty"`
}

// Field is one setting or secret.
type Field struct {
	Key      string   `yaml:"key" json:"key"`
	Label    string   `yaml:"label" json:"label"`
	Type     string   `yaml:"type" json:"type"`
	Help     string   `yaml:"help" json:"help,omitempty"`
	Default  any      `yaml:"default" json:"default,omitempty"`
	Min      *float64 `yaml:"min" json:"min,omitempty"`
	Max      *float64 `yaml:"max" json:"max,omitempty"`
	Options  []string `yaml:"options" json:"options,omitempty"`
	Required bool     `yaml:"required" json:"required,omitempty"`
}

// Function is one Edge Function of the plugin, deployed as <id>-<slug>.
type Function struct {
	Slug      string `yaml:"slug" json:"slug"`
	VerifyJWT *bool  `yaml:"verify_jwt" json:"verify_jwt"`
	UI        bool   `yaml:"ui" json:"ui,omitempty"`
}

// JWT is verify_jwt with its default (true).
func (f Function) JWT() bool { return f.VerifyJWT == nil || *f.VerifyJWT }

// CronJob is one cron job, registered as plugin:<id>:<name>. It runs SQL as
// the plugin login, or calls a function of the plugin (Function, a slug).
type CronJob struct {
	Name     string `yaml:"name" json:"name"`
	Schedule string `yaml:"schedule" json:"schedule"`
	SQL      string `yaml:"sql" json:"sql,omitempty"`
	Function string `yaml:"function" json:"function,omitempty"`
}

// Trigger is a row trigger kilerstack creates on a table outside the plugin.
type Trigger struct {
	Table  string   `yaml:"table" json:"table"`
	Events []string `yaml:"events" json:"events"`
	Run    string   `yaml:"run" json:"run"`
}

// UI holds the panel pages and the hosts their links may go to.
type UI struct {
	Pages      []Page   `yaml:"pages" json:"pages"`
	AllowLinks []string `yaml:"allow_links" json:"allow_links,omitempty"`
}

// Page is one panel page: a server-driven function or declarative blocks.
type Page struct {
	ID       string  `yaml:"id" json:"id"`
	Title    string  `yaml:"title" json:"title"`
	Function string  `yaml:"function" json:"function,omitempty"`
	Blocks   []Block `yaml:"blocks" json:"blocks,omitempty"`
}

// Block is one declarative block. Which fields apply depends on Type.
type Block struct {
	Type     string     `yaml:"type" json:"type"`
	Items    []StatItem `yaml:"items" json:"items,omitempty"`
	Source   string     `yaml:"source" json:"source,omitempty"`
	Columns  []string   `yaml:"columns" json:"columns,omitempty"`
	PageSize int        `yaml:"page_size" json:"page_size,omitempty"`
	Text     string     `yaml:"text" json:"text,omitempty"`
	Level    string     `yaml:"level" json:"level,omitempty"`
}

// StatItem is one number of a stats block.
type StatItem struct {
	Label string `yaml:"label" json:"label"`
	SQL   string `yaml:"sql" json:"sql"`
}

// uses lists the plugins whose exports this one calls, as uses:<id>[(optional)].
func (m *Manifest) uses() []string {
	out := []string{}
	for _, r := range m.Requires {
		u := "uses:" + r.ID
		if r.Optional {
			u += "(optional)"
		}
		out = append(out, u)
	}
	return out
}

// Perms returns the parsed permissions (after Validate).
func (m *Manifest) Perms() []Permission { return m.perms }

// Problem is one lint finding: the file, the key path and what is wrong.
type Problem struct {
	File string `json:"file"`
	Key  string `json:"key,omitempty"`
	Line int    `json:"line,omitempty"`
	Msg  string `json:"message"`
}

func (p Problem) String() string {
	var b strings.Builder
	b.WriteString(p.File)
	if p.Line > 0 {
		fmt.Fprintf(&b, ":%d", p.Line)
	}
	if p.Key != "" {
		b.WriteString(": " + p.Key)
	}
	b.WriteString(": " + p.Msg)
	return b.String()
}

// Problems is a list of findings; as an error it prints one per line.
type Problems []Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// ParseManifest reads a manifest. Unknown keys are problems. The result is
// not validated yet: call Validate.
func ParseManifest(data []byte) (*Manifest, Problems) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, Problems{{File: ManifestFile, Msg: "not valid YAML: " + yamlMsg(err)}}
	}
	if len(root.Content) == 0 {
		return nil, Problems{{File: ManifestFile, Msg: "the manifest is empty"}}
	}
	var ps Problems
	checkKeys(root.Content[0], manifestShape, "", &ps)
	if len(ps) > 0 {
		return nil, ps
	}
	var m Manifest
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil && !errors.Is(err, io.EOF) {
		return nil, Problems{{File: ManifestFile, Msg: yamlMsg(err)}}
	}
	return &m, nil
}

func yamlMsg(err error) string {
	s := strings.TrimPrefix(err.Error(), "yaml: ")
	s = strings.ReplaceAll(s, "unmarshal errors:\n  ", "")
	return strings.ReplaceAll(s, "\n  ", "; ")
}

// shape describes the keys a YAML mapping may have. A list of mappings uses
// elem; a mapping with a "type" key may add keys per type (byType).
type shape struct {
	keys   map[string]*shape
	elem   *shape
	byType map[string]map[string]*shape
}

var (
	leaf      = &shape{}
	fieldKeys = &shape{keys: map[string]*shape{"key": leaf, "label": leaf, "type": leaf, "help": leaf, "default": leaf,
		"min": leaf, "max": leaf, "options": leaf, "required": leaf}}
	blockShape = &shape{keys: map[string]*shape{"type": leaf}, byType: map[string]map[string]*shape{
		"stats":    {"items": {elem: &shape{keys: map[string]*shape{"label": leaf, "sql": leaf}}}},
		"table":    {"source": leaf, "columns": leaf, "page_size": leaf},
		"markdown": {"text": leaf},
		"alert":    {"text": leaf, "level": leaf},
	}}
	manifestShape = &shape{keys: map[string]*shape{
		"schema": leaf, "id": leaf, "name": leaf, "version": leaf, "summary": leaf, "kilerstack": leaf,
		"requires":    {elem: &shape{keys: map[string]*shape{"id": leaf, "version": leaf, "optional": leaf}}},
		"permissions": leaf,
		"settings":    {elem: fieldKeys},
		"secrets":     {elem: fieldKeys},
		"functions":   {elem: &shape{keys: map[string]*shape{"slug": leaf, "verify_jwt": leaf, "ui": leaf}}},
		"cron":        {elem: &shape{keys: map[string]*shape{"name": leaf, "schedule": leaf, "sql": leaf, "function": leaf}}},
		"triggers":    {elem: &shape{keys: map[string]*shape{"table": leaf, "events": leaf, "run": leaf}}},
		"exports":     leaf,
		"ui": {keys: map[string]*shape{"pages": {elem: &shape{keys: map[string]*shape{
			"id": leaf, "title": leaf, "function": leaf, "blocks": {elem: blockShape}}}}, "allow_links": leaf}},
		"health": leaf,
	}}
)

// checkKeys reports keys that the shape does not know, with their path.
func checkKeys(n *yaml.Node, s *shape, path string, ps *Problems) {
	if s == nil || s == leaf || n == nil {
		return
	}
	switch {
	case s.elem != nil:
		if n.Kind != yaml.SequenceNode {
			if n.Kind != yaml.ScalarNode || n.Tag != "!!null" {
				*ps = append(*ps, Problem{File: ManifestFile, Key: path, Line: n.Line, Msg: "must be a list"})
			}
			return
		}
		for i, c := range n.Content {
			checkKeys(c, s.elem, fmt.Sprintf("%s[%d]", path, i), ps)
		}
	case s.keys != nil:
		if n.Kind != yaml.MappingNode {
			*ps = append(*ps, Problem{File: ManifestFile, Key: path, Line: n.Line, Msg: "must be a mapping (key: value)"})
			return
		}
		extra, anyKey := map[string]*shape{}, false
		if s.byType != nil {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "type" {
					// An unknown type is reported by Validate; its keys are not checked here.
					extra, anyKey = s.byType[n.Content[i+1].Value], s.byType[n.Content[i+1].Value] == nil
				}
			}
		}
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			key := k
			if path != "" {
				key = path + "." + k
			}
			if seen[k] {
				*ps = append(*ps, Problem{File: ManifestFile, Key: key, Line: n.Content[i].Line, Msg: "duplicate key"})
				continue
			}
			seen[k] = true
			sub, ok := s.keys[k]
			if !ok {
				sub, ok = extra[k]
			}
			if !ok && !anyKey {
				*ps = append(*ps, Problem{File: ManifestFile, Key: key, Line: n.Content[i].Line, Msg: "unknown key"})
				continue
			}
			checkKeys(n.Content[i+1], sub, key, ps)
		}
	}
}
