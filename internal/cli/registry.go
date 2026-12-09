// Package cli holds the kilerstack sub-commands that talk to a running server
// over HTTP with an admin token (KILERSTACK_URL, KILERSTACK_TOKEN): db push,
// db import, backup run|list|restore|download|delete.
//
// A command registers itself from init() and cmd/kilerstack dispatches to it,
// so other packages add commands without editing main.go:
//
//	cli.Register(cli.Command{Name: "functions", Usage: "...", Run: runFunctions})
package cli

import (
	"sort"
	"strings"
	"sync"
)

// Command is one top-level sub-command (kilerstack <Name> ...).
type Command struct {
	Name  string
	Usage string // lines for the help text, each starting with two spaces
	Run   func(args []string) error
}

var (
	mu   sync.Mutex
	cmds = map[string]Command{}
)

// Register adds a command. It panics on a duplicate name.
func Register(c Command) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := cmds[c.Name]; dup {
		panic("cli: duplicate command " + c.Name)
	}
	cmds[c.Name] = c
}

// Lookup finds a registered command.
func Lookup(name string) (Command, bool) {
	mu.Lock()
	defer mu.Unlock()
	c, ok := cmds[name]
	return c, ok
}

// Usage returns the help lines of all registered commands.
func Usage() string {
	mu.Lock()
	defer mu.Unlock()
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		b.WriteString(cmds[n].Usage)
		if !strings.HasSuffix(cmds[n].Usage, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}
