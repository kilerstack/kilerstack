package main

import "github.com/kilerstack/kilerstack/internal/cli"

// Sub-commands that register themselves in internal/cli (db, backup, ...).
// main.go asks here before it reports an unknown command.

// runRegistered runs a registered command. The bool is false when the name
// is not registered.
func runRegistered(args []string) (bool, error) {
	c, ok := cli.Lookup(args[0])
	if !ok {
		return false, nil
	}
	return true, c.Run(args[1:])
}

// registeredUsage returns the help lines of the registered commands.
func registeredUsage() string { return cli.Usage() }
