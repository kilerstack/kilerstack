package panel

// The list of keyboard shortcuts, written on Settings > Instance. The Go-to
// rows come from the module registry, so a new module shows up by itself.

import "strings"

type shortcutRow struct {
	Keys []string
	Sep  string // "then" (a sequence) or "+" (pressed together) or "or"
	What string
}

type shortcutGroup struct {
	Title string
	Rows  []shortcutRow
}

func shortcutGroups() []shortcutGroup {
	general := shortcutGroup{Title: "General", Rows: []shortcutRow{
		{[]string{"Ctrl/Cmd", "K"}, "+", "Open the command menu (pages, tables, projects, actions)"},
		{[]string{"?"}, "", "Show the keyboard shortcut panel"},
		{[]string{"O", "C"}, "then", "Open the Connect panel"},
		{[]string{"/"}, "", "Focus the search field of the page"},
		{[]string{"Esc"}, "", "Close a panel, menu or dialog"},
	}}
	goTo := shortcutGroup{Title: "Go to (press G, then a letter)"}
	for _, m := range sortedModules() {
		if m.Key != "" {
			goTo.Rows = append(goTo.Rows, shortcutRow{[]string{"G", strings.ToUpper(m.Key)}, "then", m.Label})
		}
	}
	goTo.Rows = append(goTo.Rows, shortcutRow{[]string{"G", "P"}, "then", "All projects"})
	menu := shortcutGroup{Title: "Command menu", Rows: []shortcutRow{
		{[]string{"Up", "Down"}, "or", "Move between results"},
		{[]string{"Enter"}, "", "Open the selected result"},
		{[]string{"Esc"}, "", "Close the menu"},
	}}
	return []shortcutGroup{general, goTo, menu}
}
