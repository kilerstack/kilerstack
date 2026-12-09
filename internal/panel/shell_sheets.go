package panel

import "strings"

// Sheets of the shell itself (they open on any page with ?sheet=<name>).

func init() {
	RegisterSheet("shortcuts", func(c *Ctx) *SheetView {
		type mod struct{ Label, Key string }
		var mods []mod
		for _, m := range sortedModules() {
			if m.Key != "" {
				mods = append(mods, mod{Label: m.Label, Key: strings.ToUpper(m.Key)})
			}
		}
		return &SheetView{Title: "Keyboard shortcuts", Desc: "Move around without the mouse.", Template: "shortcuts-sheet", Data: map[string]any{"Mods": mods}}
	})
}
