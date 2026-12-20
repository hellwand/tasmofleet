package web

import (
	"slices"
	"strings"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The Settings page is six tabs (the layout also holds the Backups and Snapshots pages); each tab is a
// grid of cards, each card names the settings it holds, in reading order. A setting that no card names
// lands in Advanced, "Other settings", so it can never vanish from the UI. Adding a setting is: its
// sysconfig field, its key in a card here, and its sysFieldCopy entry.

// sysCardDef is a card of a tab. Stack is the column stack it sits in (#391: cards stack directly
// under each other per column, see ui.CardStacks); cards are listed stack by stack, so the document
// order is the phone reading order, unless Phone gives a card another place. Depends is the
// data-depends rule that switches the card off while it does not apply (sysform.js: is-off and inert). Special cards (Backups storage, the deleted devices' backups) have no keys.
type sysCardDef struct {
	ID, Title, Note, Depends string
	Stack                    int
	Phone                    int  // 1-based place on a phone when it differs from the document order; 0 = document order
	StepUp                   bool // saving asks the admin to confirm: a badge in the header
	Keys                     []string
	// FoldKeys are the keys of Keys that the card draws last, in a closed fold (FoldTitle) that opens only while a
	// row in it needs to be seen (sysPage.foldOpen). The rows stay in the card's Rows, so every walk over the rows
	// (refused, markFocus, hasProblem, sysEditable) reaches them; only the template splits them off.
	FoldKeys  []string
	FoldTitle string
}

// sysTabDef is a tab with its cards. Spans has one entry per stack: how many of the three
// columns it takes (ui.SpanAll for a full-width stack).
type sysTabDef struct {
	Slug, Label string
	Spans       []int
	Cards       []sysCardDef
}

// sysCard is a card with the rows it shows.
type sysCard struct {
	sysCardDef
	Rows []sysRow
	// ViewOnly is a card whose settings this viewer cannot confirm a change of (a Home Assistant sidebar admin): its rows
	// carry ViewOnly, and the card draws no confirm badge and no Test button (#443).
	ViewOnly bool
	Off      bool // the card's Depends rule does not hold for the configured values: drawn inactive by the server (#1087)
}

// sysTab is one tab of the page.
type sysTab struct {
	Label, Slug string
	Spans       []int
	Cards       []sysCard
}

// sysLayout is the approved tab order (maintainer, issues #275 and #1113) with the cards of each tab.
var sysLayout = []sysTabDef{
	{"general", "General", []int{1, 2}, []sysCardDef{
		// Simple or Full (#1051): one button that saves at once through its own form (sysModeBlock), not the save bar.
		{ID: "uimode", Title: "Mode", Stack: 0, Keys: []string{"UI_MODE"}},
		{ID: "logging", Title: "Logging & audit", Stack: 0, Keys: []string{"LOG_LEVEL", "AUDIT_RETENTION"}},
		{ID: "metrics", Title: "Prometheus metrics", Stack: 1, Keys: []string{"METRICS_ENABLED", "METRICS_TOKEN", "METRICS_DEVICE_LABELS"}},
	}},
	// Discovery joined Network (#1113): finding devices is limited to the device networks, so both sit on one tab. The
	// five cards are paired by height into the three columns, so no column ends far above the others.
	{"network", "Network & discovery", []int{1, 1, 1}, []sysCardDef{
		{ID: "networks", Title: "Device networks", Note: "Where your devices live.", Stack: 0, Keys: []string{"DEVICE_NETWORKS"}},
		{ID: "credentials", Title: "Default device credentials", Note: "Prefilled for new devices.", Stack: 0, Keys: []string{"DEVICE_DEFAULT_PASSWORD"}},
		{ID: "health", Title: "Health checks", Note: "How often devices are checked.", Stack: 1, Keys: []string{"POLL_INTERVAL", "POLICY_LIVE_INTERVAL", "TELEPERIOD", "CR_WARN_PERCENT"}},
		{ID: "mqttdiscovery", Title: "MQTT discovery", Stack: 1, Keys: []string{"DISCOVERY_MQTT"}},
		{ID: "scan", Title: "Network scan", Stack: 2, Keys: []string{"DISCOVERY_SCAN", "DISCOVERY_SCAN_INTERVAL", "DISCOVERY_SCAN_CIDRS"}},
	}},
	{"mqtt", "MQTT", []int{2, 1}, []sysCardDef{
		{ID: "broker", Title: "Broker", Note: "Changes apply at once.", Stack: 0, Keys: []string{"MQTT_URL", "MQTT_CA", "MQTT_USER", "MQTT_PASSWORD", "MQTT_ACL_WARNING_HIDDEN"}},
		{ID: "topics", Title: "Topics", Stack: 1, Keys: []string{"MQTT_FULLTOPIC"}},
		{ID: "topiccheck", Title: "Topic check", Note: "Whether a command to one device's topic can reach another device. Only reads what TasmoFleet stored; sends nothing.", Stack: 1},
		{ID: "devicepasswords", Title: "Device MQTT passwords", Note: "TasmoFleet needs each device's MQTT password to back up and restore over MQTT.", Stack: 0, Keys: []string{"MQTT_PASSWORD_FROM_BACKUPS"}},
	}},
	// Backups is the Devices -> Backups page, not a tab of the Settings page (sysRender splits it off, like
	// Snapshots). The entry stays in its place: sysAdvanced is an index into this list. The device table
	// is the one long list of the page, so on a phone it comes last and every short card sits above it (#684).
	{sysBackupsSlug, "Device backups", []int{2, 1}, []sysCardDef{
		{ID: "lastrun", Title: "Last run", Stack: 0, Phone: 1},
		{ID: "devices", Title: "Devices", Stack: 0, Phone: 6},
		{ID: "storage", Title: "Storage", Note: "Totals of every backup, deleted devices' included.", Stack: 1, Phone: 2},
		{ID: "orphans", Title: "Backups of deleted devices", Stack: 1, Phone: 3},
		{ID: "unreferenced", Title: "Unreferenced files", Stack: 1, Phone: 4},
		{ID: "schedule", Title: "Schedule", Note: "Device backups on chosen days at a time of day, and how many to keep.", Stack: 1, Phone: 5, Keys: []string{"BACKUP_DAYS", "BACKUP_TIME", "BACKUP_KEEP", "BACKUP_MAX_AGE"}},
	}},
	{"notifications", "Notifications", []int{1, 2}, []sysCardDef{
		{ID: "notify-events", Title: "Events", Note: "What is sent. Every channel gets the same events.", Stack: 0, Phone: 1,
			Keys: []string{"NOTIFY_UPDATE", "NOTIFY_UPDATE_WHEN", "NOTIFY_BACKUP", "NOTIFY_SNAPSHOT"}},
		{ID: "notify-browser", Title: "Browser", Note: "Desktop notifications while a TasmoFleet tab is open. Set per browser; nothing is stored on the server.", Stack: 0, Phone: 2},
		{ID: "notify-message", Title: "Message", Note: "Read-only preview.", Stack: 0, Phone: 5},
		{ID: "notify-push", Title: "Web Push", Note: "Notifications also with no TasmoFleet tab open, through the browser maker's push service. One subscription per browser.", Stack: 1, Phone: 3},
		{ID: "notify-webhook", Title: "Webhook", Note: "Home Assistant, ntfy, Gotify, anything that takes a POST.", Stack: 1, Phone: 4,
			Keys: []string{"NOTIFY_WEBHOOK", "NOTIFY_WEBHOOK_FORMAT", "NOTIFY_WEBHOOK_URL", "NOTIFY_WEBHOOK_AUTH", "NOTIFY_WEBHOOK_HEADER", "NOTIFY_WEBHOOK_SECRET"}},
		{ID: "notify-email", Title: "E-mail (SMTP)", Note: "Sends through your own mail server (SMTP).", Stack: 1, Phone: 6,
			Keys: []string{"NOTIFY_SMTP", "NOTIFY_SMTP_HOST", "NOTIFY_SMTP_PORT", "NOTIFY_SMTP_SECURITY", "NOTIFY_SMTP_USER", "NOTIFY_SMTP_PASSWORD", "NOTIFY_SMTP_FROM", "NOTIFY_SMTP_TO"}},
	}},
	{"signin", "Sign-in", []int{ui.SpanAll, 2, 1}, []sysCardDef{
		{ID: "mode", Title: "Sign-in mode", Stack: 0, StepUp: true, Keys: []string{"AUTH_MODE"}},
		// The four settings that are set once and rarely changed (what to ask for, where to read the user's name and
		// groups) sit in the closed fold of the card (#1116).
		{ID: "idp", Title: "Sign-in provider", Note: "Your identity provider, such as Authentik or Keycloak. Only used with single sign-on.", Stack: 1, Depends: "v.AUTH_MODE=oidc", StepUp: true,
			Keys:     []string{"OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET", "OIDC_DISPLAY_NAME", "OIDC_SCOPES", "OIDC_NAME_CLAIM", "OIDC_GROUPS_CLAIM", "OIDC_USERNAME_CLAIM"},
			FoldKeys: []string{"OIDC_SCOPES", "OIDC_NAME_CLAIM", "OIDC_GROUPS_CLAIM", "OIDC_USERNAME_CLAIM"}, FoldTitle: "Advanced mapping"},
		{ID: "roles", Title: "Roles", Note: "Who becomes an admin or an operator, by group.", Stack: 2, Depends: "v.AUTH_MODE!=local", StepUp: true,
			Keys: []string{"ADMIN_GROUPS", "OPERATOR_GROUPS"}},
	}},
	// The firmware settings are set once and rarely changed: they sit on Advanced (#1113). "Other settings" holds a
	// setting no card names (sysOtherCard is its index in this list) and shows only when it has one.
	{"advanced", "Advanced", []int{2, 1}, []sysCardDef{
		{ID: "source", Title: "Firmware source", Stack: 0, Keys: []string{"FIRMWARE_BASE_URL", "FIRMWARE_SOURCES", "FIRMWARE_REFRESH_INTERVAL", "FIRMWARE_KEEP_RELEASES"}},
		{ID: "crosscheck", Title: "Cross-check", Stack: 1, Keys: []string{"FIRMWARE_ALLOW_SINGLE_SOURCE"}},
		{ID: "ota", Title: "Updates (OTA)", Stack: 1, Keys: []string{"OTA_PARALLEL", "OTA_RESTORE_OTAURL"}},
		{ID: "other", Title: "Other settings", Stack: 1},
		{ID: "builder", Title: "Firmware builder", Note: "Optional: a tasmofleet-builder container that builds your own firmware. Off while the address is empty.", Stack: 0,
			Keys: []string{"BUILDER_URL", "BUILDER_TOKEN"}},
	}},
	// Snapshots is the System -> Snapshots page, not a tab of the Settings page (sysRender splits it
	// off): its schedule settings are saved through the same form machinery, with the page's own save bar.
	{sysSnapshotsSlug, "TasmoFleet backup", []int{2, 1}, []sysCardDef{
		{ID: "download", Title: "Download a snapshot", Stack: 0, Phone: 1},
		{ID: "stored", Title: "Stored snapshots", Stack: 0, Phone: 3},
		{ID: "snapshots", Title: "Schedule", Stack: 1, Phone: 2, Keys: []string{"SNAPSHOT_DAYS", "SNAPSHOT_TIME", "SNAPSHOT_KEEP"}},
		{ID: "restore", Title: "Restore", Note: "By hand, with the container stopped.", Stack: 1, Phone: 4},
	}},
}

// sysSnapshotsSlug is the layout entry of the Snapshots page.
const sysSnapshotsSlug = "snapshots"

// sysBackupsSlug is the layout entry of the Devices -> Backups page.
const sysBackupsSlug = "backups"

// sysTabCrumb is the step of the trail that names one tab of the Settings page ("MQTT", "Advanced"): a page
// opened from that tab sits below it, as it sits below the Settings entry. The label is the tab's own, read from
// sysLayout, so the trail cannot call a tab by another name than the tab bar does (#1000).
func sysTabCrumb(slug string) ui.Crumb {
	for _, t := range sysLayout {
		if t.Slug == slug {
			return ui.Crumb{Label: t.Label, Path: sysTabPath(t.Slug)}
		}
	}
	return ui.Crumb{Label: slug} // not a tab: sysLayout is the list, and the guard on the trails names the page
}

// sysTabQuery is the query that opens one tab of the Settings page ("?tab=mqtt"), the one place that spells it, so
// a renamed or mistyped slug cannot lead to another tab than the tab bar shows (#1056). An entry that sysLayout does
// not list gives "": the page then opens its first tab, never a dead link. It is the part to put behind a sub-path
// of sysPath that carries the tab to return to (sysPath + "/mqtt-test" + sysTabQuery("mqtt")).
func sysTabQuery(slug string) string {
	if sysTabSlug(slug) == "" {
		return ""
	}
	return "?tab=" + slug
}

// sysTabPath is the path of one tab of the Settings page, without the base. A query or a fragment goes behind it at
// the caller (sysTabPath(tab) + "&ok=saved"); a caller that appends "&..." must pass a slug that sysLayout lists
// (sysTabSlug checks one from a URL), as an unknown slug gives the plain path of the first tab.
func sysTabPath(slug string) string { return sysPath + sysTabQuery(slug) }

// sysAdvanced is the index of the Advanced tab and sysOtherCard the index of its catch-all card.
const sysAdvanced, sysOtherCard = 6, 3

// sysGroupCard is where a new setting that no card names yet lands, by its sysconfig group, so it
// shows next to its relatives; a group without an entry goes to Advanced, "Other settings".
var sysGroupCard = map[sysconfig.Group]string{
	sysconfig.GroupLogging: "logging", sysconfig.GroupAudit: "logging", sysconfig.GroupMetrics: "metrics",
	sysconfig.GroupNetwork: "networks", sysconfig.GroupHealth: "health", sysconfig.GroupMQTT: "broker",
	sysconfig.GroupDiscovery: "scan", sysconfig.GroupBackup: "schedule", sysconfig.GroupSnapshot: "snapshots", sysconfig.GroupFirmware: "source",
	sysconfig.GroupOTA: "ota", sysconfig.GroupSignIn: "idp", sysconfig.GroupNotify: "notify-events", sysconfig.GroupView: "uimode",
}

// sysPlace is the tab and card of a setting: the card that names it, else the card of its group,
// else Advanced.
func sysPlace(key string) (tab, card int) {
	for ti, t := range sysLayout {
		for ci, c := range t.Cards {
			if slices.Contains(c.Keys, key) {
				return ti, ci
			}
		}
	}
	if f, ok := sysconfig.Lookup(key); ok {
		for ti, t := range sysLayout {
			for ci, c := range t.Cards {
				if c.ID == sysGroupCard[f.Group] {
					return ti, ci
				}
			}
		}
	}
	return sysAdvanced, sysOtherCard
}

// The words of the Sign-in tab inside the Home Assistant app (#443), in one place. The sidebar sign-in is fixed by the
// profile (only administrators, always Admin), so it is a read-only row; AUTH_MODE then decides only the direct port.
const (
	sysIngressLabel     = "Home Assistant sidebar"
	sysIngressBadge     = "Home Assistant app"
	sysIngressValue     = "Home Assistant administrators, as Admin"
	sysIngressHelp      = "Other Home Assistant users can’t open TasmoFleet. Who is an administrator is set in Home Assistant, under Settings › People."
	sysDirectPortLabel  = "Direct port"
	sysDirectPortHelp   = "Only when the app has a port for TasmoFleet’s own web page, which is off unless you set one in the app’s Network settings in Home Assistant."
	sysRolesNoteIngress = "Single sign-on on the direct port: who becomes an admin or an operator, by group. A Home Assistant sign-in is always Admin."
	sysSignInViewOnly   = "A Home Assistant sign-in has nothing to confirm a sign-in change with. To change these, open the direct port and sign in as a local admin."
	sysNotSet           = "Not set"
	sysSecretStored     = "A value is stored"
)

// sysModeNote is the closing note of the Sign-in mode card.
func sysModeNote(ingress bool) string {
	if ingress {
		return "On the direct port the local admin always works as a fallback. Single sign-on needs the public address, which is set outside the app."
	}
	return "The local admin always works as a fallback. Single sign-on needs the public address, which is set outside the app."
}

// sysIngressOn says the app runs in Home Assistant: its ingress listener is set (INGRESS_LISTEN, whatever the value; the
// profile's default and an explicit one read the same). The row comes from the running configuration, so config stays the
// only source and the answer follows a restart.
func sysIngressOn(rows []sysconfig.Row) bool {
	return slices.ContainsFunc(rows, func(r sysconfig.Row) bool { return r.Key == "INGRESS_LISTEN" && r.Value != "" })
}

// applyHomeAssistant words the Sign-in tab for the Home Assistant app (#443): AUTH_MODE is the direct port, the Roles note
// says a sidebar sign-in is always Admin, and for a viewer who cannot confirm (SignInViewOnly) the cards that ask to
// confirm show their values as text.
func (p *sysPage) applyHomeAssistant() {
	if !p.Ingress {
		return
	}
	for ti := range p.Tabs {
		for ci := range p.Tabs[ti].Cards {
			c := &p.Tabs[ti].Cards[ci]
			if c.ID == "roles" {
				c.Note = sysRolesNoteIngress
			}
			c.ViewOnly = p.SignInViewOnly && c.StepUp
			for ri := range c.Rows {
				markHomeAssistant(&c.Rows[ri], c.ViewOnly)
			}
		}
	}
}

// markHomeAssistant sets the flags of a row and the rows hung under it.
func markHomeAssistant(r *sysRow, viewOnly bool) {
	r.Direct, r.ViewOnly = r.Key == "AUTH_MODE", viewOnly
	for i := range r.Deps {
		markHomeAssistant(&r.Deps[i], viewOnly)
	}
}

// sysTabsOf fills the layout with the rows. A setting that depends on a switch (sysFieldCopy.Dep)
// hangs under that switch when both sit in the same card.
func sysTabsOf(rows map[string]sysRow) []sysTab {
	tabs := make([]sysTab, len(sysLayout))
	for ti, def := range sysLayout {
		tabs[ti] = sysTab{Label: def.Label, Slug: def.Slug, Spans: def.Spans, Cards: make([]sysCard, len(def.Cards))}
		for ci, cd := range def.Cards {
			tabs[ti].Cards[ci] = sysCard{sysCardDef: cd}
		}
	}
	keys := make([]string, 0, len(rows))
	for _, f := range sysconfig.Fields() {
		if _, ok := rows[f.Key]; ok {
			keys = append(keys, f.Key)
		}
	}
	placed := map[string]bool{}
	for ti, def := range sysLayout {
		for ci, cd := range def.Cards {
			c := &tabs[ti].Cards[ci]
			for _, k := range cd.Keys {
				if row, ok := rows[k]; ok {
					c.Rows = append(c.Rows, row)
					placed[k] = true
				}
			}
		}
	}
	for _, k := range keys {
		if !placed[k] {
			ti, ci := sysPlace(k)
			tabs[ti].Cards[ci].Rows = append(tabs[ti].Cards[ci].Rows, rows[k])
		}
	}
	for ti := range tabs {
		for ci := range tabs[ti].Cards {
			c := &tabs[ti].Cards[ci]
			c.Rows = sysNest(c.Rows)
			c.Off = c.Depends != "" && !sysRuleOn(c.Depends, rows)
		}
	}
	return tabs
}

// sysNest hangs each dependent row under the switch it names, when that switch is in the card. A
// row may hang under a row that itself hangs under a switch (the webhook header under the
// authentication choice under the webhook switch).
func sysNest(rows []sysRow) []sysRow {
	var out []sysRow
	for _, r := range rows {
		dep := sysFieldCopy(r.Key).Dep
		if dep != "" {
			if target := sysFindRow(out, dep); target != nil {
				target.Deps = append(target.Deps, r)
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// sysFindRow finds a row by key among rows and the rows hung under them.
func sysFindRow(rows []sysRow, key string) *sysRow {
	for i := range rows {
		if rows[i].Key == key {
			return &rows[i]
		}
		if t := sysFindRow(rows[i].Deps, key); t != nil {
			return t
		}
	}
	return nil
}

// sysEditable lists the settings of a card the admin can change: the rows and the rows hung under them, without
// the ones the environment fixes. What a save of the card can touch, so what its badges may promise.
func sysEditable(rows []sysRow) []sysRow {
	var out []sysRow
	for _, r := range rows {
		for _, x := range append([]sysRow{r}, r.Deps...) {
			if !x.Locked && !x.ViewOnly {
				out = append(out, x)
			}
		}
	}
	return out
}

// sysRuleOn reads a data-depends rule for the values that are configured, as sysform.js (isOn: change both together) reads it from the
// controls of the form: "v.KEY" (a switch is on), "v.KEY=val" (the setting has that value) and "v.KEY!=val" (it has
// another). A setting the environment fixes has no control, so its configured value counts; an editable one counts
// as the form shows it, which after a refused save is what was posted. A rule that names no setting of the page
// says nothing, so what it guards stays on, as the script leaves such an element alone.
func sysRuleOn(rule string, rows map[string]sysRow) bool {
	name, want, op := rule, "", ""
	if i := strings.Index(rule, "!="); i >= 0 {
		name, want, op = rule[:i], rule[i+2:], "!="
	} else if i := strings.Index(rule, "="); i >= 0 {
		name, want, op = rule[:i], rule[i+1:], "="
	}
	row, ok := rows[strings.TrimPrefix(name, "v.")]
	if !ok {
		return true
	}
	cur := row.Posted
	if row.Locked {
		cur = row.Value
	}
	switch op {
	case "=":
		return cur == want
	case "!=":
		return cur != want
	}
	return cur == "true"
}

// ruleOn reads a data-depends rule for the values this page shows, over every row of every tab.
func (p sysPage) ruleOn(rule string) bool {
	if rule == sysTLSRule {
		return p.MQTT.TLS // the broker row's switch has no row of its own: the page's broker parts say what it shows
	}
	rows := map[string]sysRow{}
	var walk func(rs []sysRow)
	walk = func(rs []sysRow) {
		for _, r := range rs {
			rows[r.Key] = r
			walk(r.Deps)
		}
	}
	for _, t := range p.Tabs {
		for _, c := range t.Cards {
			walk(c.Rows)
		}
	}
	return sysRuleOn(rule, rows)
}

// depHidden is whether the group of settings under this row's switch is hidden, not faded, while the switch is off
// (sysCopy.HideDeps). A group that holds a refused value or a stored secret to enter again is never hidden: a message
// in a hidden field is a save that fails for no visible reason (#1115).
func (p sysPage) depHidden(row sysRow) bool {
	return sysFieldCopy(row.Key).HideDeps && !slices.ContainsFunc(row.Deps, sysRow.hasProblem)
}

// depOff is whether the page itself draws that hidden group off (and inert): a page without scripts shows the state of
// the stored settings, sysform.js keeps it current while the form changes. Groups that are only faded are drawn as
// they always were, so the page without scripts changes for the hidden ones alone.
func (p sysPage) depOff(row sysRow) bool {
	return p.depHidden(row) && !p.ruleOn(sysDependsOn(row.Key))
}

// sysCardData is the frame every settings card shares: header, notes, badges and its phone place. A card
// that draws its rows differently (the Backups schedule, with its fold) still uses it, so the frame is
// not copied.
func sysCardData(p sysPage, c sysCard) ui.SettingsCardData {
	return ui.SettingsCardData{ID: "card-" + c.ID, Title: c.Title, Note: c.Note, NoteHTML: sysCardNote(p, c),
		Class: ui.StackRank(c.Phone), Depends: c.Depends, Off: c.Off, Badges: sysCardBadges(c),
		Plain: c.ID == "devicepasswords" && p.PW != nil} // its counts and list stack under the switch like the storage card's
}

// hasProblem is a row with an error or a stored secret that must be entered again: the page opens
// the tab it sits on.
func (r sysRow) hasProblem() bool {
	if r.Err != "" || r.NeedsReentry {
		return true
	}
	return slices.ContainsFunc(r.Deps, sysRow.hasProblem)
}

// foldKey is whether the card draws the setting in its fold.
func (c sysCard) foldKey(key string) bool { return slices.Contains(c.FoldKeys, key) }

// foldRows are the rows of the card's fold and plainRows the others, both in card order.
func (c sysCard) foldRows() (fold, plain []sysRow) {
	for _, r := range c.Rows {
		if c.foldKey(r.Key) {
			fold = append(fold, r)
		} else {
			plain = append(plain, r)
		}
	}
	return fold, plain
}

// foldOpen is whether the card's fold is drawn open: a row in it holds a problem (a refused value, a stored secret to
// enter again), or its setting is one that a refused save asked to confirm (the dialog is about it, so the typed value
// is not left behind a closed fold). Read from the rows on every render: nothing is stored, the next normal load is closed.
func (p sysPage) foldOpen(c sysCard) bool {
	fold, _ := c.foldRows()
	return slices.ContainsFunc(fold, func(r sysRow) bool { return r.hasProblem() || slices.Contains(p.StepUpKeys, r.Key) })
}

// sysFirstProblemTab is the tab the Settings page opens on: the first in tab order that holds a refused input (its
// field then takes the focus, markFocus), else the first that holds another problem (a stored secret to enter again, a
// refused setting the environment fixes), else "". The Backups and Snapshots entries are pages of their own and never
// a tab to open (#1113: before, the LAST tab with a problem opened, so the first message stayed hidden).
func sysFirstProblemTab(tabs []sysTab) string {
	settings := slices.DeleteFunc(slices.Clone(tabs), func(t sysTab) bool { return t.Slug == sysSnapshotsSlug || t.Slug == sysBackupsSlug })
	for _, t := range settings {
		if len(t.refused()) > 0 {
			return t.Slug
		}
	}
	for _, t := range settings {
		if slices.ContainsFunc(t.Cards, func(c sysCard) bool { return slices.ContainsFunc(c.Rows, sysRow.hasProblem) }) {
			return t.Slug
		}
	}
	return ""
}

// sysStepUpPlace is where a refused save puts its confirmation: the first protected setting of the save in the order the
// page shows them (tab, card, place in the card), as the person reads it in the dialog (Field, and Tab where the setting
// sits on a tab of the Settings page), and the slug of that tab, "" when the setting is on the Backups or Snapshots page.
type sysStepUpPlace struct{ Field, Tab, Slug string }

// sysStepUpFirst is the place of the first of keys in page order, or false for none. A setting on a tab of the Settings
// page comes before one on the Backups or Snapshots page: those are pages of their own, never a tab to open.
func sysStepUpFirst(keys []string) (sysStepUpPlace, bool) {
	type rank struct{ page, tab, card, pos int }
	var best rank
	var bestKey string
	for _, k := range keys {
		ti, ci := sysPlace(k)
		slug := sysLayout[ti].Slug
		r := rank{tab: ti, card: ci, pos: slices.Index(sysLayout[ti].Cards[ci].Keys, k)}
		if slug == sysSnapshotsSlug || slug == sysBackupsSlug {
			r.page = 1
		}
		if r.pos < 0 {
			r.pos = len(sysLayout[ti].Cards[ci].Keys) // a setting that no card names comes last in its card
		}
		if bestKey == "" || r.page < best.page || (r.page == best.page && (r.tab < best.tab || (r.tab == best.tab && (r.card < best.card || (r.card == best.card && r.pos < best.pos))))) {
			best, bestKey = r, k
		}
	}
	if bestKey == "" {
		return sysStepUpPlace{}, false
	}
	place := sysStepUpPlace{Field: sysKeyLabel(bestKey)}
	if best.page == 0 {
		place.Tab, place.Slug = sysLayout[best.tab].Label, sysLayout[best.tab].Slug
	}
	return place, true
}

// refused is the keys of the refused settings that this tab shows at an input, in page order. A locked setting
// (fixed by the environment) draws no input and no message, so it is not among them: refusedStray words it instead.
func (t sysTab) refused() []string {
	var out []string
	var walk func(rows []sysRow)
	walk = func(rows []sysRow) {
		for _, r := range rows {
			if r.Err != "" && !r.Locked {
				out = append(out, r.Key)
			}
			walk(r.Deps)
		}
	}
	for _, c := range t.Cards {
		walk(c.Rows)
	}
	return out
}

// refusedShown is the refused settings that this page shows at an input: the rows of the tabs it draws that carry
// an error. The summary counts them, the tab bar marks the tabs that hold them and the page's own banner words the
// rest, from this one walk, so they cannot disagree about which message sits where.
func (p sysPage) refusedShown() map[string]bool {
	shown := map[string]bool{}
	for _, t := range p.Tabs {
		for _, k := range t.refused() {
			shown[k] = true
		}
	}
	return shown
}

// markFocus gives the focus to the first refused input of the shown tab in page order, so the browser scrolls it
// into view after the refusal (a full page render); the save bar then does not say "No unsaved changes" above a
// page that shows nothing wrong. Controls that carry no description attributes (segments, chips, radio cards) cannot
// take it: a refusal there still shows its message.
func (p *sysPage) markFocus() {
	var mark func(rows []sysRow) bool
	mark = func(rows []sysRow) bool {
		for i := range rows {
			if rows[i].Err != "" && !rows[i].Locked {
				rows[i].Focus = true
				return true
			}
			if mark(rows[i].Deps) {
				return true
			}
		}
		return false
	}
	for ti := range p.Tabs {
		if p.Tabs[ti].Slug != p.Active {
			continue
		}
		for ci := range p.Tabs[ti].Cards {
			if mark(p.Tabs[ti].Cards[ci].Rows) {
				return
			}
		}
	}
}

// refusedCount is how many refused settings the page shows at an input (the summary's number).
func (p sysPage) refusedCount() int { return len(p.refusedShown()) }

// refusedBanner is the message for the refused settings that have no input on this page, or "".
func (p sysPage) refusedBanner() string {
	shown := p.refusedShown()
	return refusedStray(p.Refused, func(k string) bool { return shown[k] }, len(shown) >= 2)
}

// sysCopy is what the page says about a setting: a short label and help (one line, at most 72
// characters), the longer text behind the info button, the width class and the switch it depends on.
type sysCopy struct {
	Label string // replaces the sysconfig label where the card already says what it is about
	Term  string // the setting's technical name, drawn after the label in mono (the word the provider's own page uses)
	Help  string
	Info  string
	Width string // full, half or xs
	Dep   string // key of the switch this setting only matters for
	// HideDeps hides the settings that hang under this switch while it is off (the page draws them hidden, sysform.js
	// follows the switch), where the others are only faded: a scan that is off has no interval or networks to show.
	HideDeps bool
	Unit     string // what the number in the field counts, drawn right of the input ("days", "% full")
	Days     bool   // the field shows and takes whole days; the stored value and the environment keep their duration form (sysDays)
}

// sysCopies is the copy of every setting. Help is the one line under the field; Info is the rest.
var sysCopies = map[string]sysCopy{
	"NOTIFY_UPDATE":      {Help: "One message per job, not per device.", Width: "full"},
	"NOTIFY_UPDATE_WHEN": {Label: "Send when", Width: "full", Dep: "NOTIFY_UPDATE"},
	"NOTIFY_BACKUP":      {Help: "One message per run, listing the devices.", Width: "full", Info: "Counts the scheduled run only. A manual backup shows its error on screen. All devices that fail in one run make one message."},
	"NOTIFY_SNAPSHOT":    {Help: "The nightly SQLite snapshot.", Width: "full"},
	"NOTIFY_WEBHOOK":     {Help: "POST a message when an event above happens.", Width: "full"},
	"NOTIFY_WEBHOOK_FORMAT": {Help: "What the receiver expects.", Width: "full", Dep: "NOTIFY_WEBHOOK",
		Info: "Generic JSON and Home Assistant send the same body."},
	"NOTIFY_WEBHOOK_URL": {Help: "http or https. Local addresses are fine.", Width: "full", Dep: "NOTIFY_WEBHOOK", Info: "The address is stored as entered. Its path and query can be a secret (a Home Assistant webhook id): the audit log, the status line and the logs show only scheme, host and port."},
	"NOTIFY_WEBHOOK_AUTH": {Width: "full", Dep: "NOTIFY_WEBHOOK",
		Info: "None: a Home Assistant webhook id is its own secret. Secret header: a fixed header such as a bearer token, sent with every message."},
	"NOTIFY_WEBHOOK_HEADER": {Width: "half", Dep: "NOTIFY_WEBHOOK_AUTH"},
	"NOTIFY_WEBHOOK_SECRET": {Help: "Write-only. Empty keeps it, for the same address only.", Width: "half", Dep: "NOTIFY_WEBHOOK_AUTH",
		Info: "Sent only to the exact address it was entered for. Change the address (host, port, scheme, path or query) and it must be entered again; a save or a test without it sends none."},
	"BUILDER_URL": {Label: "Address", Help: "Empty = off. Changing it asks you to confirm.", Width: "full",
		Info: "Plain http:// only to a local builder: its Docker service name on a shared Docker network, such as http://tasmofleet-builder:8095, or a private IP address, such as http://192.168.1.20:8095. Any other host, a name with a dot included, goes behind a TLS proxy: use its https:// address. Build profiles, with their Wi-Fi and MQTT passwords, are sent here."},
	"BUILDER_TOKEN": {Label: "Token", Help: "Write-only. Empty keeps it, for the same address only.", Width: "full",
		Info: "The builder's TASMOFLEET_BUILDER_TOKEN. Sent only to the exact address it was entered for. Change the address and it must be entered again."},
	"NOTIFY_SMTP":          {Help: "One message per event.", Width: "full"},
	"NOTIFY_SMTP_HOST":     {Width: "grow", Dep: "NOTIFY_SMTP"},
	"NOTIFY_SMTP_PORT":     {Width: "port", Dep: "NOTIFY_SMTP"},
	"NOTIFY_SMTP_SECURITY": {Width: "tls", Dep: "NOTIFY_SMTP"},
	"NOTIFY_SMTP_USER":     {Help: "Empty if the server needs no login.", Width: "half", Dep: "NOTIFY_SMTP"},
	"NOTIFY_SMTP_PASSWORD": {Help: "Write-only. Empty keeps it, for the same server only.", Width: "half", Dep: "NOTIFY_SMTP",
		Info: "Sent only to the server, port, security and user it was entered for. Change one of them and it must be entered again; a save or a test without it sends none."},
	"NOTIFY_SMTP_FROM": {Width: "half", Dep: "NOTIFY_SMTP"},
	"NOTIFY_SMTP_TO":   {Help: "Several addresses separated by commas.", Width: "half", Dep: "NOTIFY_SMTP"},

	"UI_MODE":         {Width: "full"}, // drawn by sysModeBlock, which carries its own words (sysModeWords)
	"LOG_LEVEL":       {Help: "Applies at once. Debug is verbose.", Width: "full"},
	"AUDIT_RETENTION": {Help: "At least 1 day.", Width: "xs", Days: true, Unit: "days", Info: "Audit events and finished jobs (with their logs) older than this are deleted. A running job is never removed."},

	"METRICS_ENABLED":       {Help: "Turns on /metrics for a Prometheus server.", Width: "full"},
	"METRICS_TOKEN":         {Help: "Only for a Prometheus on another machine. Empty: this machine only.", Width: "half", Dep: "METRICS_ENABLED", Info: "The bearer token a Prometheus on another machine sends (Authorization: Bearer ...). Without one, only a Prometheus on this host that does not come through a proxy is served. Applies at once."},
	"METRICS_DEVICE_LABELS": {Help: "Off: the metrics carry counts only.", Width: "full"},

	"DEVICE_NETWORKS":         {Help: "Address ranges, one per line or comma separated.", Width: "full", Info: "TasmoFleet never contacts an address outside these networks: no polling, no scan, no update."},
	"POLL_INTERVAL":           {Help: "Only for devices without MQTT. At least 1s.", Width: "xs"},
	"POLICY_LIVE_INTERVAL":    {Help: "For the policy view. 0 = never.", Width: "xs", Info: "Each device is read in the background at this interval, spread out, and nothing is changed. With 0 only MQTT updates and the manual check refresh the view."},
	"CR_WARN_PERCENT":         {Help: "Between 50 and 100.", Width: "xs", Unit: "% full", Info: "The device page warns when the memory that holds a device's settings text is fuller than this. A full one cannot save long values such as the update address."},
	"TELEPERIOD":              {Help: "Offline after twice this time plus a minute.", Width: "xs", Info: "How often devices are expected to report their status (Tasmota calls it TelePeriod). A device without a report for twice this time plus a minute counts as offline."},
	"DEVICE_DEFAULT_PASSWORD": {Help: "Stored, never shown. Prefills new devices.", Width: "half", Info: "Prefilled as the web password when you add a device or accept a discovered one (user admin). Each device keeps its own copy; you can still change it per device."},

	"MQTT_URL":                {Width: "full"},
	"MQTT_CA":                 {Help: caHelp, Info: caInfo, Width: "full"}, // drawn by sysInput (a text kept as typed) in a group that follows the TLS switch of the broker row
	"MQTT_USER":               {Help: "Empty if the broker needs no login.", Width: "half"},
	"MQTT_PASSWORD":           {Help: "Write-only. Empty keeps it.", Width: "half"},
	"MQTT_ACL_WARNING_HIDDEN": {Width: "full"}, // drawn by sysACLHide: its hint is the field's Help, whole
	"MQTT_FULLTOPIC":          {Help: "Must contain %prefix% and %topic% once each. Discovery uses its own.", Width: "full"},
	"MQTT_PASSWORD_FROM_BACKUPS": {Label: "Take device passwords from backups", Help: "Read from each device's newest decoded backup.", Width: "full",
		Info: "After every backup, and once over the existing backups at start: equal to the broker password means the broker's, empty means no password, anything else is stored sealed. A password typed after the backup stays. The value is never shown or logged."},

	"DISCOVERY_MQTT":          {Help: "Needs MQTT. New devices are only suggested; you add them yourself.", Width: "full"},
	"DISCOVERY_SCAN":          {Label: "Scheduled network scan", Help: "Probes the scan networks on a schedule.", Width: "full", HideDeps: true},
	"DISCOVERY_SCAN_INTERVAL": {Help: "At least 1h.", Width: "xs", Dep: "DISCOVERY_SCAN"},
	"DISCOVERY_SCAN_CIDRS":    {Help: "Up to 1,024 addresses each (a /22).", Width: "full", Dep: "DISCOVERY_SCAN"},

	"BACKUP_DAYS":    {Label: "Days", Help: "None ticked = manual only.", Width: "full"},
	"BACKUP_TIME":    {Label: "Time", Width: "full", Info: "A run missed while TasmoFleet was down starts late within 60 minutes; after that it is skipped and a notification is sent. Saving the schedule never starts a run."},
	"BACKUP_KEEP":    {Help: "Lowering this can delete the oldest backups.", Width: "xs"},
	"SNAPSHOT_DAYS":  {Label: "Days", Help: "None ticked = off.", Width: "full"},
	"SNAPSHOT_TIME":  {Label: "Time", Width: "full", Info: "A snapshot missed while TasmoFleet was down is taken late within 60 minutes; after that it is skipped and a notification is sent. Saving the schedule never takes one."},
	"SNAPSHOT_KEEP":  {Label: "Snapshots kept", Help: "The oldest are deleted first.", Width: "xs"},
	"BACKUP_MAX_AGE": {Help: "Younger backups are never deleted, even above the count per device.", Width: "xs", Days: true, Unit: "days", Info: "0 days protects nothing: only the count per device decides."},

	"FIRMWARE_BASE_URL":            {Help: "Plain http:// address devices fetch firmware from.", Width: "full", Info: "Devices download firmware from this address, so it is the address of this container as the devices reach it, for example http://192.168.1.10. Required for updates."},
	"FIRMWARE_SOURCES":             {Help: "Two sources let TasmoFleet check one against the other.", Width: "full"},
	"FIRMWARE_REFRESH_INTERVAL":    {Help: "0 = only when TasmoFleet starts.", Width: "xs", Info: "How often the sources are asked for new firmware versions in the background, for example 6h."},
	"FIRMWARE_KEEP_RELEASES":       {Help: "0 = keep all.", Width: "xs", Info: "Older cached firmware is deleted after each check for new versions and once a day. Files a queued or running update needs, and uploads, stay."},
	"FIRMWARE_ALLOW_SINGLE_SOURCE": {Help: "Off (recommended): two sources must agree.", Width: "full", Info: "Off: a firmware file must be offered by two sources with the same checksum. On: one source is enough. Shown in the warning colour while on."},

	"OTA_PARALLEL":       {Help: "Applies to the whole fleet.", Width: "xs"},
	"OTA_RESTORE_OTAURL": {Help: "Off: devices keep this server's address.", Width: "full", Info: "For an update, the device's update address (OtaUrl) is set to this server. On: the address it had before is put back once the update is verified."},

	"AUTH_MODE":           {Label: "How people sign in", Width: "full"},
	"OIDC_ISSUER":         {Term: "Issuer URL", Help: "Exactly as your provider publishes it.", Width: "full", Info: "Must equal the issuer in the provider's discovery document (/.well-known/openid-configuration), character for character. Authentik's ends with a slash, e.g. https://auth.example/application/o/tasmofleet/; with another provider the slash may be missing, and adding it makes discovery fail."},
	"OIDC_CLIENT_ID":      {Help: "Registered for TasmoFleet at your provider.", Width: "full"},
	"OIDC_CLIENT_SECRET":  {Help: "Write-only.", Width: "half", Info: "Sent only to the address it was entered for. Change the sign-in provider address and the secret must be entered again."},
	"OIDC_SCOPES":         {Help: "What to ask the provider for, comma separated.", Width: "half"},
	"OIDC_NAME_CLAIM":     {Help: "Default: name.", Width: "half", Info: "Claim with the person's full name, shown instead of the user name. Users can override it on their Account page."},
	"OIDC_DISPLAY_NAME":   {Help: "“Sign in with <name>”.", Width: "half", Info: "Name shown on the sign-in button. Default: Single sign-on."},
	"ADMIN_GROUPS":        {Help: "Comma separated, as the provider names them.", Width: "full"},
	"OPERATOR_GROUPS":     {Help: "Comma separated, as the provider names them.", Width: "full"},
	"OIDC_GROUPS_CLAIM":   {Help: "Default: groups.", Width: "half", Info: "Claim in the ID token that lists the user's groups."},
	"OIDC_USERNAME_CLAIM": {Help: "Default: preferred_username.", Width: "half", Info: "Claim shown as the user name."},
}

// sysFieldCopy is the copy of a setting; one without an entry (a new field) falls back to the
// sysconfig help, cut to its first sentence, and the half width.
func sysFieldCopy(key string) sysCopy {
	if c, ok := sysCopies[key]; ok {
		return c
	}
	f, _ := sysconfig.Lookup(key)
	help, _, _ := strings.Cut(f.Help, ". ")
	if len(help) > 72 {
		help = strings.TrimSpace(help[:72])
	}
	return sysCopy{Help: help, Width: "half", Info: f.Help}
}

// sysLabel is the label of a row: the card's own wording, else the sysconfig label.
func sysLabel(r sysRow) string {
	if r.Direct {
		return sysDirectPortLabel
	}
	if l := sysFieldCopy(r.Key).Label; l != "" {
		return l
	}
	return r.Label
}

// sysKeyLabel is the label of a setting as the page draws it (sysLabel for a key): the card's own wording, else the
// sysconfig label. The dialog that asks to confirm a change names the setting by it.
func sysKeyLabel(key string) string {
	if l := sysFieldCopy(key).Label; l != "" {
		return l
	}
	f, _ := sysconfig.Lookup(key)
	return f.Label
}

// sysChecked lists the choices of a list setting that are on.
func sysChecked(r sysRow) []string {
	return strings.Split(r.Posted, ",")
}

// sysCardBadges are the badges in a card's header: the note that saving asks to confirm (not on a card with nothing
// in it to save). "Needs restart" is never here: it sits in the label row of the field it belongs to (#1114), so a
// setting has one place for it.
func sysCardBadges(c sysCard) []ui.SettingsBadge {
	var out []ui.SettingsBadge
	if c.StepUp && len(sysEditable(c.Rows)) > 0 {
		out = append(out, ui.SettingsBadge{Tone: ui.ToneAccent, Label: "Asks you to confirm"})
	}
	return out
}

// sysDependsOn is the control a dependent setting follows: the setting's own on/off control.
func sysDependsOn(key string) string {
	if key == "NOTIFY_WEBHOOK_AUTH" {
		return "v." + key + "=" + config.NotifyAuthHeader // a choice, not a switch: the header fields follow "Secret header"
	}
	return "v." + key
}

// snapDeleteText is the dialog text of "Delete" on a stored snapshot.
func snapDeleteText(name string) string {
	return "The snapshot " + name + " is deleted from the data directory. The running database and the other snapshots are not touched."
}

// sysDiscoveryButton is the button from the discovery card to the page where the finds are added: it names the page as
// the navigation does and, when devices wait, how many.
func sysDiscoveryButton(waiting int) string {
	if waiting > 0 {
		return "Review " + plural(waiting, "new device")
	}
	return "Go to Add devices"
}

// sysWebhookExample is the line under the webhook format select for each format: an address to start from and what
// the receiver gets. Every format the server accepts (config.NotifyChoices) needs one; a test walks that list.
var sysWebhookExample = map[string]string{
	config.NotifyFormatJSON:          "Example: https://example.com/hook. The body is JSON with event, result, title and text.",
	config.NotifyFormatHomeAssistant: "Example: http://homeassistant.local:8123/api/webhook/<id>. The automation reads trigger.json.title and trigger.json.text.",
	config.NotifyFormatNtfy:          "Example: https://ntfy.sh/<topic>. A plain text message with a title and a priority.",
	config.NotifyFormatGotify:        "Example: http://gotify.local/message. Put the application token in the secret header X-Gotify-Key, not in the address.",
}

// sysFormatRule is the data-depends rule of the example line of one webhook format: the select has that value.
func sysFormatRule(format string) string { return "v.NOTIFY_WEBHOOK_FORMAT=" + format }

// sysFullTabs are the Settings tabs that Simple mode does not offer (#1051).
var sysFullTabs = []string{"signin", "advanced"}

// listed is whether the tab bar and the phone picker offer the tab. Simple mode (#1051) leaves out Sign-in and
// Advanced, except the tab that is open (?tab=signin opens it, and the bar must show which tab is current) and a tab
// that holds a refused setting (its badge says where the message is). The panels stay in the form in both modes, so a
// save posts and validates every setting as in Full.
func (p sysPage) listed(t sysTab) bool {
	return !p.Simple || !slices.Contains(sysFullTabs, t.Slug) || t.Slug == p.Active || len(t.refused()) > 0
}

// modeRow is the UI_MODE setting as the page shows it (the Mode card on General), false when the page has none.
func (p sysPage) modeRow() (sysRow, bool) {
	for _, t := range p.Tabs {
		for _, c := range t.Cards {
			for _, r := range c.Rows {
				if r.Key == "UI_MODE" {
					return r, true
				}
			}
		}
	}
	return sysRow{}, false
}

// modeNext is the mode the Mode card's button switches to, false when there is no button: the page has no Mode card,
// or the container configuration fixes the mode.
func (p sysPage) modeNext() (string, bool) {
	row, ok := p.modeRow()
	if !ok || row.Locked {
		return "", false
	}
	return sysOtherMode(row.Value), true
}

// sysOtherMode is the mode a switch from cur leads to: Full from Simple, Simple from anything else.
func sysOtherMode(cur string) string {
	if cur == config.UIModeSimple {
		return config.UIModeFull
	}
	return config.UIModeSimple
}

// sysModeWords is what the Mode card says about a mode: its name and what it shows.
func sysModeWords(mode string) (title, text string) {
	if mode == config.UIModeSimple {
		return "Simple mode", "Policy, GPIO templates, Locations, the firmware Builder, TasmoFleet backup, the Audit log and the Sign-in and Advanced settings tabs are hidden. Their pages still open by their address."
	}
	return "Full mode", "Everything is shown: Policy, GPIO templates, Locations, the firmware Builder, TasmoFleet backup, the Audit log and the Sign-in and Advanced settings tabs."
}

// sysModeButton is the label of the Mode card's button.
func sysModeButton(next string) string {
	if next == config.UIModeSimple {
		return "Switch to Simple mode"
	}
	return "Switch to Full mode"
}

// sysTLSRule is the data-depends rule of what only matters for a TLS broker (the CA certificate): the name of the
// broker row's TLS switch, which sysform.js reads like every other control.
const sysTLSRule = "mqtt.tls"
