package ui

import "strings"

// The navigation model of the shell (design v2, design/v2/README.md):
// four groups in the top bar, the group's pages in the sub-navigation, the same lists in the
// phone drawer and on /nav. One model feeds all of them, so they cannot drift apart.

// NavItem is one page of a group.
type NavItem struct {
	Key, Label, Path string
	Current          bool
}

// NavGroupData is one top-bar group with the pages of it this user may open. Path is where the group button
// leads: its first page.
type NavGroupData struct {
	Key, Label, Path string
	Current          bool
	Items            []NavItem
}

// Crumb is one step of the breadcrumb trail; a crumb without Path is plain text. KeepQuery marks
// a link to a list whose filter and sort listback.js restores from the browser tab (#127).
type Crumb struct {
	Label, Path string
	KeepQuery   bool
}

// NavGroup names the group a page belongs to ("dashboard", "devices", "updates", "system"). The
// key "device" is a page of one device (its tabs and the pages that act on it): it belongs to the
// Devices group and lights no sub-navigation entry, because a device is reached from several
// tabs and hangs directly under the group in the trail. Pages outside the menu (messages, not found, the setup) belong to Dashboard, as the prototype's error
// screens do, so the header has the dashboard's height (no sub-navigation row, #1106) and the title never jumps.
func NavGroup(nav string) string {
	switch nav {
	case "dashboard", "", "setup":
		return "dashboard"
	case "devices", "device", "discovery", "policy", "backups", "templates", "locations":
		return "devices"
	case "updates", "transactions", "firmware", "builder":
		return "updates"
	case "system", "snapshots", "users", "audit", "about", "styleguide", "account":
		return "system"
	}
	return "dashboard"
}

// groupLabels are the names of the groups, spelled once: the top bar, the drawer and the trail read them
// through Groups, and the phone header reads them through AreaLabel.
var groupLabels = map[string]string{"dashboard": "Dashboard", "devices": "Devices", "updates": "Updates", "system": "System"}

// AreaLabel is the name of the area a page belongs to: the label of its top-bar group. The phone header shows it
// and never the page's own title (#1079): the header is one line that cannot break at a word, so a title such as
// "<device name> backups" was cut mid-word and "Users" stood above the h1 "Users". The h1 below carries the name.
// A page outside the menu belongs to Dashboard, as in NavGroup.
func AreaLabel(nav string) string { return groupLabels[NavGroup(nav)] }

// navItemKey is the sub-navigation entry a page lights up. A page that is no entry lights the one it is reached
// from (#1106): Add devices is the Devices list's button, the style guide is linked from About.
func navItemKey(nav string) string {
	switch nav {
	case "discovery":
		return "devices"
	case "styleguide":
		return "about"
	case "updates":
		return "transactions"
	case "system":
		return "settings"
	}
	return nav
}

// Groups lists the groups and the pages of the navigation this user may open (#1106). The switched-on features
// decide (a missing service has no page, so it has no entry), and so does the role: an admin-only page is no entry
// for anybody else, and a group left without an entry is not shown (an operator has no System group). Simple mode
// leaves out Policy, Templates, Locations, Builder, TasmoFleet backup and Audit log (#1051); the pages stay (see ShellData.Simple). The pages
// still enforce their own permission (403); the menu only stops offering what would refuse. Each page has one
// entry: Add devices is the Devices list's button and the style guide is linked from About, not entries of their own.
func (d ShellData) Groups() []NavGroupData {
	type entry struct {
		key, label, path string
		on               bool
		admin            bool // the page answers 403 to other roles
	}
	cur := navItemKey(d.Nav)
	var out []NavGroupData
	add := func(key string, items ...entry) {
		g := NavGroupData{Key: key, Label: groupLabels[key], Current: NavGroup(d.Nav) == key}
		for _, e := range items {
			if e.on && (d.IsAdmin || !e.admin) {
				g.Items = append(g.Items, NavItem{Key: e.key, Label: e.label, Path: e.path, Current: g.Current && e.key == cur})
			}
		}
		if len(g.Items) == 0 {
			return
		}
		g.Path = g.Items[0].Path // the group button leads to its first page, which this user may open
		out = append(out, g)
	}
	add("dashboard", entry{"dashboard", "Dashboard", "/", true, false})
	add("devices",
		entry{"devices", "List", "/devices", true, false},
		entry{"policy", "Policy", "/policy", d.Policy && !d.Simple, false},
		entry{"backups", "Device backups", "/devices/backups", d.Backups, false},
		// Last: the GPIO templates are hardware setup, used now and then (#1457). Like Policy, Simple mode leaves them out.
		entry{"templates", "Templates", "/devices/templates", d.Templates && !d.Simple, false},
		// After Templates, which keeps its place (#1341): where devices are is setup too, an admin's page, and Simple mode leaves it out.
		entry{"locations", "Locations", "/devices/locations", d.Locations && !d.Simple, true},
	)
	add("updates",
		entry{"transactions", "Activity", "/transactions", d.Transactions, false},
		entry{"firmware", "Firmware", "/firmware", d.Firmware, false},
		entry{"builder", "Builder", "/firmware/builder", d.Builder && !d.Simple, true},
	)
	add("system",
		entry{"settings", "Settings", "/settings/system", d.SysConfig, true},
		entry{"snapshots", "TasmoFleet backup", "/settings/system/snapshots", d.Snapshots && !d.Simple, true},
		entry{"audit", "Audit log", "/audit", !d.Simple, true},
		entry{"users", "Users", "/users", true, true},
		entry{"about", "About", "/about", true, true},
	)
	return out
}

// currentGroup is the group of the page, if the user can see it.
func (d ShellData) currentGroup() (NavGroupData, bool) {
	for _, g := range d.Groups() {
		if g.Current {
			return g, true
		}
	}
	return NavGroupData{}, false
}

// WayBack is where a refused or missing page leads back to, by name and path (below the base path): the
// entry the page lights up when it is more than the group's own first page, else the group (its button's
// target), else the dashboard. Nothing here decides who may open what: it reads the same model as the tabs,
// which lists only pages this user may open, so the button never leads to the page that refused (#1085).
// An admin page refused to an operator has no group they can see, so it leads to the dashboard.
func (d ShellData) WayBack() (label, path string) {
	g, ok := d.currentGroup()
	if !ok || g.Key == "dashboard" {
		return "Dashboard", "/"
	}
	for _, it := range g.Items {
		if it.Current && it.Path != g.Path {
			return it.Label, it.Path
		}
	}
	return g.Label, g.Path
}

// Trail is the breadcrumb trail the page draws: nil below three steps (#1106). A trail of one or two steps only
// repeats the top bar, the sub-navigation and the h1 ("Devices / List" above "Devices"), so it is not drawn. The
// one exception is a trail that starts with a crumb keeping the list query: on a device's page the Devices crumb
// is the only way back to the list as the person left it (#127; the top-bar Devices opens the plain list). The
// full page and the out-of-band swaps (CrumbsOOB) both draw what Trail returns, so they cannot disagree.
func (d ShellData) Trail() []Crumb {
	t := d.trail()
	if len(t) < 3 && (len(t) == 0 || !t[0].KeepQuery) {
		return nil
	}
	return t
}

// trail is the whole trail of the page, and the only place that builds its start (#1000): the group (the top-bar
// button), then the sub-navigation entry the page lights up, then the page's own steps (Crumbs, which therefore
// holds no group and no entry). The trail and the lit entry cannot disagree, because both come from Groups(). A
// page that lights no entry (a device) goes straight from the group to its own steps. Without own steps the trail
// ends at the entry, or at the title when the page is deeper than the entry. Pages outside the groups this user
// sees get Dashboard / title.
func (d ShellData) trail() []Crumb {
	home := Crumb{Label: "Dashboard", Path: "/"}
	g, ok := d.currentGroup()
	if !ok {
		return append([]Crumb{home}, d.steps()...)
	}
	var item NavItem
	for _, it := range g.Items {
		if it.Current {
			item = it
		}
	}
	onItem := item.Key != "" && strings.TrimSuffix(d.Path, "/") == strings.TrimSuffix(item.Path, "/")
	if g.Key == "dashboard" {
		if onItem && len(d.Crumbs) == 0 {
			return []Crumb{{Label: "Dashboard"}}
		}
		return append([]Crumb{home}, d.steps()...)
	}
	group := Crumb{Label: g.Label}
	if g.Key != "system" { // System has no page of its own
		group.Path = g.Path
	}
	// A device page leads back to the list as the person left it (#127, listback.js).
	group.KeepQuery = d.Nav == "device"
	if item.Key == "" { // a page of the group that is no menu entry (a device, the account page)
		return append([]Crumb{group}, d.steps()...)
	}
	entry := Crumb{Label: item.Label}
	// A page that is the entry's own answer (a POST result titled like it) is the entry: no doubled crumb.
	below := len(d.Crumbs) > 0 || (!onItem && d.Title != item.Label)
	if !below {
		return []Crumb{group, entry}
	}
	entry.Path = item.Path // every entry is a page this user may open (Groups)
	return append([]Crumb{group, entry}, d.steps()...)
}

// steps is the page's own steps, or its title when it has none.
func (d ShellData) steps() []Crumb {
	if len(d.Crumbs) > 0 {
		return d.Crumbs
	}
	return []Crumb{{Label: d.Title}}
}

// Initials are the avatar's letters: the first letters of the first two words of the name, or
// the first two letters of a one-word name, upper case.
func Initials(name string) string {
	f := strings.Fields(name)
	var r []rune
	switch {
	case len(f) >= 2:
		r = append([]rune(f[0])[:1], []rune(f[1])[:1]...)
	case len(f) == 1:
		r = []rune(f[0])
		if len(r) > 2 {
			r = r[:2]
		}
	default:
		return "?"
	}
	return strings.ToUpper(string(r))
}

// FirstName is the name on the avatar button: the first word of the display name.
func FirstName(name string) string {
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	return name
}

// RoleLine says what the user may do under their name in the account menu: "Admin" or "Operator". How they signed
// in is not in it (#1077): the account page explains that, and the menu has to be readable by someone who does not
// know what a proxy or SSO is. No role, no line.
func (d ShellData) RoleLine() string {
	if d.RoleName == "" {
		return ""
	}
	return strings.ToUpper(d.RoleName[:1]) + d.RoleName[1:]
}
