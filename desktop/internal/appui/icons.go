package appui

import "github.com/egoist/mygo/ui"

// Minimal outline icon set. Icons inherit the text colour of their parent.
func svgIcon(body string) *ui.SVG {
	const head = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">`
	return ui.MustParseSVG([]byte(head + body + `</svg>`))
}

var (
	iconHome     = svgIcon(`<path d="M3 10.5 12 3l9 7.5"/><path d="M5 9.5V20a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V9.5"/><path d="M9.5 21v-6h5v6"/>`)
	iconProfiles = svgIcon(`<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/>`)
	iconLogs     = svgIcon(`<path d="M8 6h13M8 12h13M8 18h13M3.5 6h.01M3.5 12h.01M3.5 18h.01"/>`)
	iconSettings = svgIcon(`<path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1.5 14h5M9.5 8h5M17.5 16h5"/>`)

	iconShield      = svgIcon(`<path d="M12 3.2 5.2 6v5.3c0 4.3 2.8 7.4 6.8 9.4 4-2 6.8-5.1 6.8-9.4V6L12 3.2Z"/>`)
	iconShieldCheck = svgIcon(`<path d="M12 3.2 5.2 6v5.3c0 4.3 2.8 7.4 6.8 9.4 4-2 6.8-5.1 6.8-9.4V6L12 3.2Z"/><path d="m9 12.2 2.1 2.1 4.1-4.2"/>`)
	iconAlert       = svgIcon(`<path d="M12 4.2 3.6 18.4c-.4.7.1 1.6.9 1.6h15c.8 0 1.3-.9.9-1.6L12 4.2Z"/><path d="M12 10v4.2M12 17.3h.01"/>`)
	iconRefresh     = svgIcon(`<path d="M20 11a8 8 0 0 0-14.3-4.7L3 9"/><path d="M3 4v5h5"/><path d="M4 13a8 8 0 0 0 14.3 4.7L21 15"/><path d="M21 20v-5h-5"/>`)

	iconServer = svgIcon(`<rect x="3.5" y="4" width="17" height="7" rx="2"/><rect x="3.5" y="13" width="17" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>`)
	iconGlobe  = svgIcon(`<circle cx="12" cy="12" r="8.5"/><path d="M3.5 12h17M12 3.5c2.4 2.4 3.6 5.3 3.6 8.5s-1.2 6.1-3.6 8.5c-2.4-2.4-3.6-5.3-3.6-8.5S9.6 5.9 12 3.5Z"/>`)
	iconWifi   = svgIcon(`<path d="M2.5 8.8a15 15 0 0 1 19 0"/><path d="M5.5 12.2a10.5 10.5 0 0 1 13 0"/><path d="M8.7 15.5a6 6 0 0 1 6.6 0"/><path d="M12 19h.01"/>`)

	iconCheck = svgIcon(`<path d="m5 12.6 4.3 4.3L19 6.9"/>`)
	iconPlus  = svgIcon(`<path d="M12 5v14M5 12h14"/>`)
	iconKey   = svgIcon(`<circle cx="8" cy="15.5" r="3.6"/><path d="m10.6 12.9 8-8M15.2 8.3l2.3 2.3M17.6 5.9 20 8.3"/>`)
	iconLock  = svgIcon(`<rect x="5" y="10.5" width="14" height="9.5" rx="2.4"/><path d="M8.2 10.5V8a3.8 3.8 0 0 1 7.6 0v2.5"/>`)
	iconCopy  = svgIcon(`<rect x="8.5" y="8.5" width="11" height="11" rx="2.2"/><path d="M15.5 8.5V6.7c0-1-.8-1.7-1.7-1.7H6.7C5.8 5 5 5.8 5 6.7v7.1c0 1 .8 1.7 1.7 1.7h1.8"/>`)
	iconInfo  = svgIcon(`<circle cx="12" cy="12" r="8.5"/><path d="M12 11v5M12 7.8h.01"/>`)
	iconPower = svgIcon(`<path d="M12 3v9"/><path d="M18.4 6.6a9 9 0 1 1-12.77.04"/>`)
)
