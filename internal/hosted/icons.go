package hosted

import "html/template"

// iconPaths are the drawings of the pages' line icons, on a 24 unit grid.
var iconPaths = map[string]string{
	"alert":    `<path d="M12 4l9 16H3z"/><path d="M12 10v4M12 17v.5"/>`,
	"arrow":    `<path d="M5 12h14M13 6l6 6-6 6"/>`,
	"bus":      `<rect x="5" y="3" width="14" height="15" rx="2"/><path d="M5 10h14M7.5 18v2.5M16.5 18v2.5M8.5 14.5h.01M15.5 14.5h.01"/>`,
	"calendar": `<rect x="3" y="5" width="18" height="16" rx="2"/><path d="M3 10h18M8 3v4M16 3v4"/>`,
	"check":    `<path d="M5 12.5l4.5 4.5L19 7.5"/>`,
	"clock":    `<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>`,
	"code":     `<path d="M8 7l-5 5 5 5M16 7l5 5-5 5"/>`,
	"copy":     `<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/>`,
	"detour":   `<path d="M5 21v-8a4 4 0 0 1 4-4h10"/><path d="M16 6l3 3-3 3"/><path d="M5 9V3"/>`,
	"external": `<path d="M14 4h6v6M20 4l-9 9"/><path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/>`,
	"gift":     `<rect x="3" y="8" width="18" height="5" rx="1"/><path d="M5 13v7h14v-7M12 8v12"/><path d="M12 8C10 4 6.5 5 7.5 7.5 8 8 12 8 12 8zM12 8c2-4 5.5-3 4.5-.5C16 8 12 8 12 8z"/>`,
	"key":      `<circle cx="8" cy="15" r="4"/><path d="M11 12l9-9M17 6l3 3M14.5 8.5l2 2"/>`,
	"lift":     `<rect x="4" y="3" width="16" height="18" rx="2"/><path d="M12 3v18"/><path d="M6.5 10l2-2.5 2 2.5"/><path d="M13.5 14l2 2.5 2-2.5"/>`,
	"lock":     `<rect x="5" y="10" width="14" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>`,
	"mail":     `<rect x="3" y="5" width="18" height="14" rx="2"/><path d="M3.5 7l8.5 6 8.5-6"/>`,
	"menu":     `<path d="M4 7h16M4 12h16M4 17h16"/>`,
	"plug":     `<path d="M9 3v5M15 3v5"/><path d="M7 8h10v3a5 5 0 0 1-10 0z"/><path d="M12 16v5"/>`,
	"refresh":  `<path d="M20 11a8 8 0 1 0-2.3 5.7"/><path d="M20 4v7h-7"/>`,
	"route":    `<rect x="3" y="16.5" width="5" height="5" rx="1"/><rect x="16" y="2.5" width="5" height="5" rx="1"/><path d="M8 19h4.5a2.5 2.5 0 0 0 2.5-2.5v-9A2.5 2.5 0 0 1 17.5 5"/>`,
	"shield":   `<path d="M12 3l7 3v5c0 4.5-3 8.3-7 10-4-1.7-7-5.5-7-10V6z"/><path d="M9 12l2 2 4-4"/>`,
	"train":    `<rect x="6" y="3" width="12" height="13" rx="3"/><path d="M6 10h12M9 16l-2 5M15 16l2 5M9 13h.01M15 13h.01"/>`,
	"trash":    `<path d="M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3"/>`,
	"users":    `<path d="M16 20v-1a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4v1"/><circle cx="9.5" cy="8" r="3.5"/><path d="M21 20v-1a4 4 0 0 0-3-3.9"/><path d="M15.5 4.3a3.5 3.5 0 0 1 0 6.9"/>`,
	"walk":     `<circle cx="13" cy="4.5" r="1.8"/><path d="M10 21l2.2-6.5L15 17v4"/><path d="M12.2 14.5L11 9.5l4 1.2 2 3"/><path d="M11 9.5L8 11.5V15"/>`,
	"x":        `<path d="M6 6l12 12M18 6L6 18"/>`,
}

// icon draws one line icon in the current text colour, hidden from screen
// readers: the words beside it say what it means.
func icon(name string) template.HTML {
	return template.HTML(`<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" ` + //nolint:gosec // fixed drawings
		`stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">` + iconPaths[name] + `</svg>`)
}

// googleG is Google's own mark, as its sign-in branding rules require.
func googleG() template.HTML {
	return `<svg viewBox="0 0 48 48" aria-hidden="true" focusable="false"><path fill="#EA4335" d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z"/><path fill="#4285F4" d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 7.09-10.36 7.09-17.65z"/><path fill="#FBBC05" d="M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 3.88.92 7.54 2.56 10.78l7.97-6.19z"/><path fill="#34A853" d="M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.15 1.45-4.92 2.3-8.16 2.3-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z"/></svg>`
}
