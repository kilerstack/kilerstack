package panel

// One icon set for the whole panel: inline SVG, 24x24 viewBox, stroke only,
// drawn for kilerstack. Templates use {{icon "table"}} or {{icon "table" 20}}.
// A module can add icons with RegisterIcon from init().

import (
	"fmt"
	"html/template"
	"sync"
)

var icons = struct {
	mu sync.RWMutex
	m  map[string]string
}{m: map[string]string{
	"brand":         `<path d="M12 21v-9"/><path d="M12 12c0-4 3-6.5 8-6.5 0 4.2-3 6.5-8 6.5z"/><path d="M12 15.5c0-3-2.2-5-6.5-5 0 3.2 2.2 5 6.5 5z"/>`,
	"home":          `<path d="M3 11l9-8 9 8"/><path d="M5 9.5V20h5v-6h4v6h5V9.5"/>`,
	"table":         `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 9.5h18M3 14.5h18M9.5 4v16"/>`,
	"sql":           `<path d="M4 6.5l5.5 5.5L4 17.5"/><path d="M12.5 18H20"/>`,
	"database":      `<ellipse cx="12" cy="5.5" rx="8" ry="3"/><path d="M4 5.5v13c0 1.7 3.6 3 8 3s8-1.3 8-3v-13"/><path d="M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3"/>`,
	"users":         `<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c0-3.6 2.9-6 6.5-6s6.5 2.4 6.5 6"/><path d="M16 4.7a3.5 3.5 0 010 6.6M18 14.4c2 .7 3.5 2.5 3.5 5.6"/>`,
	"storage":       `<path d="M3 8l2-4h14l2 4"/><rect x="3" y="8" width="18" height="12" rx="2"/><path d="M10 12.5h4"/>`,
	"bolt":          `<path d="M13 3L5 13.5h6L10 21l8-10.5h-6L13 3z"/>`,
	"realtime":      `<path d="M2.5 12H6l3-7.5 5 15 3-7.5h4.5"/>`,
	"shield":        `<path d="M12 3l8 3v6c0 4.5-3.2 8-8 9-4.8-1-8-4.5-8-9V6l8-3z"/><path d="M8.5 12l2.5 2.5 4.5-4.5"/>`,
	"logs":          `<rect x="4" y="3.5" width="16" height="17" rx="2"/><path d="M8 8.5h8M8 12.5h8M8 16.5h5"/>`,
	"sliders":       `<path d="M4 7h9M17 7h3M4 17h3M11 17h9"/><circle cx="15" cy="7" r="2"/><circle cx="9" cy="17" r="2"/>`,
	"search":        `<circle cx="11" cy="11" r="6.5"/><path d="M20 20l-4.3-4.3"/>`,
	"chevron-down":  `<path d="M6 9l6 6 6-6"/>`,
	"chevron-right": `<path d="M9 6l6 6-6 6"/>`,
	"updown":        `<path d="M8 9.5l4-4 4 4M8 14.5l4 4 4-4"/>`,
	"plus":          `<path d="M12 5v14M5 12h14"/>`,
	"x":             `<path d="M6 6l12 12M18 6L6 18"/>`,
	"copy":          `<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 012-2h9"/>`,
	"check":         `<path d="M5 12.5l4.5 4.5L19 7.5"/>`,
	"more":          `<circle cx="5.5" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.4" fill="currentColor" stroke="none"/><circle cx="18.5" cy="12" r="1.4" fill="currentColor" stroke="none"/>`,
	"sun":           `<circle cx="12" cy="12" r="4"/><path d="M12 2.5v2M12 19.5v2M2.5 12h2M19.5 12h2M5.3 5.3l1.4 1.4M17.3 17.3l1.4 1.4M18.7 5.3l-1.4 1.4M6.7 17.3l-1.4 1.4"/>`,
	"moon":          `<path d="M20 14.5A8 8 0 019.5 4 8 8 0 1020 14.5z"/>`,
	"monitor":       `<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>`,
	"user":          `<circle cx="12" cy="8" r="4"/><path d="M4 20c0-4 3.6-6 8-6s8 2 8 6"/>`,
	"logout":        `<path d="M10 4H6a2 2 0 00-2 2v12a2 2 0 002 2h4"/><path d="M15 8l4 4-4 4M19 12H9"/>`,
	"keyboard":      `<rect x="2.5" y="6" width="19" height="12" rx="2"/><path d="M6.5 10h.01M10 10h.01M14 10h.01M17.5 10h.01M7.5 14h9"/>`,
	"plug":          `<path d="M9 3v5M15 3v5"/><path d="M6 8h12v3a6 6 0 01-12 0V8z"/><path d="M12 17v4"/>`,
	"external":      `<path d="M14 4h6v6M20 4l-9 9"/><path d="M18 14v5a1 1 0 01-1 1H5a1 1 0 01-1-1V7a1 1 0 011-1h5"/>`,
	"refresh":       `<path d="M20 11a8 8 0 10-2.4 6.2"/><path d="M20 4v7h-7"/>`,
	"alert":         `<path d="M12 3.5l9.5 17h-19L12 3.5z"/><path d="M12 10v4.5M12 17.5h.01"/>`,
	"info":          `<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>`,
	"key":           `<circle cx="8" cy="15" r="4"/><path d="M11 12l9-9M16 7l3 3"/>`,
	"trash":         `<path d="M4 7h16M10 11v6M14 11v6"/><path d="M6 7l1 13h10l1-13M9 7V4h6v3"/>`,
	"edit":          `<path d="M4 20l4-1 11-11-3-3L5 16l-1 4z"/>`,
	"filter":        `<path d="M3 5h18l-7 8v6l-4-2v-4L3 5z"/>`,
	"download":      `<path d="M12 4v11M7 11l5 5 5-5M5 20h14"/>`,
	"upload":        `<path d="M12 16V5M7 9l5-5 5 5M5 20h14"/>`,
	"eye":           `<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>`,
	"lock":          `<rect x="5" y="11" width="14" height="9" rx="2"/><path d="M8 11V8a4 4 0 018 0v3"/>`,
	"phone":         `<rect x="7" y="2" width="10" height="20" rx="2"/><path d="M11 18h2"/>`,
	"mail":          `<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M3 7.5l9 6 9-6"/>`,
	"folder":        `<path d="M3 6a2 2 0 012-2h4l2 2h8a2 2 0 012 2v9a2 2 0 01-2 2H5a2 2 0 01-2-2V6z"/>`,
	"file":          `<path d="M6 3h8l5 5v13H6V3z"/><path d="M14 3v5h5"/>`,
	"clock":         `<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>`,
	"grid":          `<rect x="4" y="4" width="7" height="7" rx="1.5"/><rect x="13" y="4" width="7" height="7" rx="1.5"/><rect x="4" y="13" width="7" height="7" rx="1.5"/><rect x="13" y="13" width="7" height="7" rx="1.5"/>`,
	"list":          `<path d="M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01"/>`,
	"play":          `<path d="M7 4.5v15l12-7.5-12-7.5z"/>`,
	"cube":          `<path d="M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3z"/><path d="M12 12l8-4.5M12 12v9M12 12L4 7.5"/>`,
	"command":       `<path d="M9 6a3 3 0 10-3 3h12a3 3 0 10-3-3v12a3 3 0 103-3H6a3 3 0 103 3V6z"/>`,
	"policy":        `<path d="M12 3l8 3v6c0 4.5-3.2 8-8 9-4.8-1-8-4.5-8-9V6l8-3z"/><path d="M9 10h6M9 14h4"/>`,
	"panel":         `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>`,
}}

// RegisterIcon adds an icon. inner is the SVG content for a 24x24 stroke icon.
func RegisterIcon(name, inner string) {
	icons.mu.Lock()
	defer icons.mu.Unlock()
	icons.m[name] = inner
}

// icon renders an inline SVG. The content comes from this package only,
// never from user data, so it is safe as template.HTML.
func icon(name string, size ...int) template.HTML {
	s := 16
	if len(size) > 0 && size[0] > 0 {
		s = size[0]
	}
	icons.mu.RLock()
	inner, ok := icons.m[name]
	icons.mu.RUnlock()
	if !ok {
		inner = icons.m["file"]
	}
	return template.HTML(fmt.Sprintf(`<svg class="ic" width="%d" height="%d" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">%s</svg>`, s, s, inner))
}
