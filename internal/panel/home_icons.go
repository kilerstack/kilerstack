package panel

// Icons for Home, Connect, Settings and Projects (same 24x24 stroke style as icons.go).

func init() {
	for name, inner := range map[string]string{
		"cpu":       `<rect x="6" y="6" width="12" height="12" rx="2"/><rect x="9.5" y="9.5" width="5" height="5" rx="1"/><path d="M9 2.5v3M15 2.5v3M9 18.5v3M15 18.5v3M2.5 9h3M2.5 15h3M18.5 9h3M18.5 15h3"/>`,
		"disk":      `<rect x="3" y="13" width="18" height="7" rx="2"/><path d="M3 13l2.5-8h13L21 13"/><path d="M7 16.5h.01M10.5 16.5h.01"/>`,
		"archive":   `<rect x="3" y="4" width="18" height="5" rx="1.5"/><path d="M5 9v9.5A1.5 1.5 0 006.5 20h11a1.5 1.5 0 001.5-1.5V9M10 13h4"/>`,
		"history":   `<path d="M3.5 12a8.5 8.5 0 108.5-8.5A8.5 8.5 0 005.6 6.4L3.5 8.5"/><path d="M3.5 4v4.5H8M12 8v4.5l3 1.5"/>`,
		"dots":      `<circle cx="5" cy="12" r="2" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="2" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="2" fill="currentColor" stroke="none"/>`,
		"terminal":  `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M7 9.5l3 2.5-3 2.5M12.5 15h4.5"/>`,
		"globe":     `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3z"/>`,
		"pause":     `<rect x="6" y="5" width="4" height="14" rx="1"/><rect x="14" y="5" width="4" height="14" rx="1"/>`,
		"server":    `<rect x="3" y="4" width="18" height="6.5" rx="2"/><rect x="3" y="13.5" width="18" height="6.5" rx="2"/><path d="M7 7.25h.01M7 16.75h.01"/>`,
		"eye-off":   `<path d="M3 3l18 18"/><path d="M10.6 5.2A9.7 9.7 0 0112 5c5 0 8.5 4.2 9.5 7-.4 1.1-1.2 2.5-2.4 3.7M6.4 6.4C4.2 7.8 2.8 10.2 2.5 12c1 2.8 4.5 7 9.5 7a9.4 9.4 0 003.6-.7"/><path d="M9.9 9.9a3 3 0 004.2 4.2"/>`,
		"activity":  `<path d="M3 12h4l3-8 4 16 3-8h4"/>`,
		"restart":   `<path d="M20 12a8 8 0 11-2.6-5.9"/><path d="M20 4v5h-5"/>`,
		"code":      `<path d="M8.5 7L3.5 12l5 5M15.5 7l5 5-5 5"/>`,
		"back":      `<path d="M15 5l-7 7 7 7"/>`,
		"swatch":    `<circle cx="12" cy="12" r="9"/><path d="M12 3v18M12 12h9"/>`,
		"tag":       `<path d="M3.5 12.2V4.5a1 1 0 011-1h7.7a1 1 0 01.7.3l7.6 7.6a1 1 0 010 1.4l-7.7 7.7a1 1 0 01-1.4 0l-7.6-7.6a1 1 0 01-.3-.7z"/><path d="M8 8h.01"/>`,
		"warning":   `<path d="M12 3.5l9.5 16.5h-19L12 3.5z"/><path d="M12 10v4.5M12 17.5h.01"/>`,
		"link":      `<path d="M10 14a4 4 0 005.7 0l3-3a4 4 0 00-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 00-5.7 0l-3 3a4 4 0 005.7 5.7l1-1"/>`,
		"hash":      `<path d="M5 9h14M5 15h14M10 4L8 20M16 4l-2 16"/>`,
		"plus-box":  `<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M12 8.5v7M8.5 12h7"/>`,
		"sort":      `<path d="M4 7h10M4 12h7M4 17h4"/><path d="M17 5v14M14 16l3 3 3-3"/>`,
		"layout":    `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 10h18M9 10v10"/>`,
		"users-sm":  `<circle cx="12" cy="8" r="3.5"/><path d="M5 20c0-3.6 3.1-6 7-6s7 2.4 7 6"/>`,
		"stop":      `<rect x="6" y="6" width="12" height="12" rx="2"/>`,
		"power":     `<path d="M12 3v8"/><path d="M6.3 6.8a8 8 0 1011.4 0"/>`,
		"container": `<path d="M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3z"/><path d="M8 9.5v5M12 11.5v7M16 9.5v5"/>`,
	} {
		RegisterIcon(name, inner)
	}
}
