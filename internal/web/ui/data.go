// Package ui holds the templ components of the web UI: the page shell and, as pages are
// ported, the design system's components with typed props. The package knows nothing about
// handlers or the domain; internal/web builds the data and renders the components.
package ui

// IngressSignInLine is what the account menu, the phone's account sheet and the drawer foot say instead of Sign out
// for a person who came in through the Home Assistant sidebar (#443).
const IngressSignInLine = "Signed in through Home Assistant"

// ShellData is what the page shell needs from the request: who is looking, which page is
// current, which features are on and the notices to show.
type ShellData struct {
	Title string
	// Nav is the current page's key ("dashboard", "devices", "policy", ...); NavGroup maps it to its menu group.
	Nav  string
	Path string // request path below Base: tells a group's page from a page deeper in it (crumbs)
	Base string // URL path prefix when served below a path
	CSRF string
	// Crumbs is the end of the page's breadcrumb trail: the steps below its group and sub-navigation
	// entry, which Trail puts in front (#1000). Nil derives the end from the title.
	Crumbs []Crumb
	// Theme is the user's choice, "light" or "dark"; "" follows the system (Auto).
	Theme string
	// News is how many releases are new since the user last opened What's new (N5): the avatar's
	// dot and "N new since last visit" in the user menu; 0 draws neither.
	News int
	// Version is the running version as the About page prints it; the header shows it as a small
	// link to What's new. "" draws nothing.
	Version string

	UserName   string
	UserMethod string // how the user signed in: "header", "local" or an identity provider
	RoleName   string
	IsAdmin    bool
	// Ingress is set for a person who came in through the Home Assistant sidebar (#443). Home Assistant owns that
	// session, so the menus draw the line "Signed in through Home Assistant" where Sign out would be.
	Ingress bool

	Flash    string // confirmation after a redirect ("Saved.")
	Banner   string // standing notice for admins, e.g. no device networks yet
	Live     bool   // open the SSE stream
	EventSeq uint64 // Hub.Seq when the page was built: the stream asks for a resync when more events followed

	// Status is the bar fixed to the bottom of the page.
	Status StatusBar

	// Features switch menu entries on; a missing service has no page.
	Transactions, Firmware, Policy, Templates, Locations, Discovery, SysConfig, Snapshots, Backups bool

	// Builder is the firmware builder (#895): its page exists and is switched on. The menu lists it only outside Simple mode.
	Builder bool

	// Simple is Simple mode (#1051): the views leave out what an everyday user does not need (Policy, GPIO templates, Locations,
	// the firmware Builder, TasmoFleet backup, Audit log). It only hides: it is no permission, and a page left out of the menu still opens by its
	// address. Filled from the handler's one simpleMode method; nothing but view builders may read it.
	Simple bool

	// Asset maps a static file name to its hashed name (file?v=hash), so a new build changes the URL.
	Asset func(name string) string
}

// static is the URL of a static file.
func (d ShellData) static(name string) string {
	if d.Asset != nil {
		name = d.Asset(name)
	}
	return d.Base + "/static/" + name
}
