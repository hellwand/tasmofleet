package web

import (
	"cmp"
	"context"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The header every device page shares (design v2, WP P3; prototype screen "device"): name and
// state, the address / chip / firmware line with "Update to x.y.z", the buttons Power, Restart,
// Back up, Edit and Delete, the offline banner and the device tabs. Its data is deviceTabs,
// built by headOf for the overview, the settings, the console, the drift and the backups tab.

// devPath is the path of a device page below the base: "/devices/7" plus the rest.
func devPath(id model.DeviceID, rest string) string {
	return "/devices/" + strconv.FormatInt(int64(id), 10) + rest
}

// deviceCrumbs is the end of the trail of a device page: the device, which hangs directly under the Devices
// group (nav "device" lights no sub-navigation entry, so Trail goes from the group to the device).
func deviceCrumbs(d model.Device) []ui.Crumb {
	return []ui.Crumb{{Label: d.Name}}
}

// deviceMessageView is the view of a message page that answers an action on one device: it reads
// Devices / <device> / <title> and lights no tab, like the confirmation page it follows.
func (h *handler) deviceMessageView(r *http.Request, d model.Device, title string, data any) view {
	v := h.view(r, title, "device", data)
	v.Crumbs = []ui.Crumb{{Label: d.Name, Path: devPath(d.ID, "")}, {Label: title}}
	return v
}

// headOf builds the device header and tabs for the viewer: tabsFor plus what needs the
// handler (the cached release feed for "Update to", the drift and replace capabilities).
func (h *handler) headOf(ctx context.Context, v view, d model.Device, hl model.Health, running *model.Job, active string) deviceTabs {
	f, p, ok := h.transportOf(ctx, d.ID)
	return h.headWith(v, d, hl, running, active, f, p, ok)
}

// headWith is headOf for a caller that has the facts and paths already (f is what p was decided from).
func (h *handler) headWith(v view, d model.Device, hl model.Health, running *model.Job, active string, f transport.Facts, p transport.Paths, pathsOK bool) deviceTabs {
	t := tabsFor(v, d, hl, running, active)
	t.APIOff = hl.APIOff()
	if pathsOK && !t.APIOff {
		// The router learns of a refusal (its memory) before the tracker records it: the tile already says "HTTP API
		// off" then (shownHTTP) and the paths already have none, so the buttons must follow the tile's rule over the
		// same facts that built the paths, not wait for the tracker's next poll (#1043). This only ever adds to hl.APIOff().
		t.APIOff = reachOf(d, hl, shownHTTP(f.HTTP, hl), h.d.Clock.Now()).APIOff
	}
	t.applyPaths(p, pathsOK)
	t.limitTo(h.limitedOf(d))
	// The notice follows the device's backup path, not whether Back up is pressable right now: a running job disables
	// the button, but the warning must stay (and the header must not change height) until the broker has an ACL.
	if pathsOK && p.Backup == transport.MQTT && h.brokerACLOpen() {
		t.ACL = true
	}
	t.Moved = h.movedOf(d)
	t.CanReplace = h.canReplace(v)
	_, t.Drift = h.d.Backups.(LiveSnapshotter)
	if cl, ok := h.d.Firmware.(firmware.CachedLister); ok && v.Features.Updates {
		if latest := firmware.Latest(cl.CachedReleases()); firmware.UpdateAvailable(latest, d.Identity) {
			t.UpdateTo = latest
		}
	}
	if t.offline() {
		t.OfflineSince = offlineSince(d, hl)
		t.OfflineSinceText = ui.StampRelativeText(h.d.Clock.Now(), t.OfflineSince)
		t.OfflineHTTP = offlineHTTPNote(hl)
	}
	return t
}

// movedNote is the header's note that the device reports another address than the one TasmoFleet uses (#1333).
type movedNote struct {
	IP, Stored string
	At         time.Time // when the network facts were read, as Words
	Words      string
}

// movedIP is the IP the device reports when it contradicts the stored address. The overview's IP address row is wider: it
// shows every reading that differs (addressRows). A DNS name, an address of the other family and the same address in
// another spelling contradict nothing. Nor does the Wi-Fi address of a board that also has Ethernet: the facts hold one
// interface (the Wi-Fi one while it has an address), so TasmoFleet may well be using the other. An address with a zone is
// refused: the zone is local to one host, and netip.ParseAddr takes any text as one, so a device could put a sentence into
// the header.
func movedIP(d model.Device) (string, bool) {
	if d.Net.ReadAt.IsZero() || !d.Net.Wired && macShown(d, true) != d.MAC {
		return "", false
	}
	ip, err := netip.ParseAddr(d.Net.IP)
	stored, serr := netip.ParseAddr(d.Address)
	if err != nil || serr != nil {
		return "", false
	}
	ip, stored = ip.Unmap(), stored.Unmap()
	if ip.Zone() != "" || stored.Zone() != "" || ip.IsUnspecified() || ip.Is4() != stored.Is4() || ip == stored {
		return "", false
	}
	return ip.String(), true
}

// movedOf is the header's note, nil when the device reports no other address. A reading is stamped only when it was made
// at the address that is stored now: UpdateDevice (and Replace) reset the stamp when the target changes, and the facts are
// written only under a guard of address, port and MAC (#1404). So the note can say the direction (the device reports X,
// TasmoFleet uses Y) and offer to change the address, which is the only way out. It offers nothing else: the link opens the
// plain Edit form with no address in it, and no waiting New address is read, so a proposal that is older than the stored
// address is never a way to undo a correction. Rows whose address changed before this reset keep their stamp until the next
// read, which is why the age stays in the note. It is made from what is stored and looks nothing up: the header is built
// on every page and every live refresh.
func (h *handler) movedOf(d model.Device) *movedNote {
	ip, ok := movedIP(d)
	if !ok {
		return nil
	}
	return &movedNote{IP: ip, Stored: d.Address, At: d.Net.ReadAt, Words: agoWords(h.d.Clock.Now(), d.Net.ReadAt)}
}

// offlineHTTPNote is what HTTP showed after the device went offline by its last will: the page's probe reaches
// such a device (#456), and the banner must not say "until the device is back" under a Reachability tile that
// says its web page answers (#447). The background poll decides whether that makes the device reachable (#619):
// its next answer or refusal makes the device online, so this note covers the time until then.
func offlineHTTPNote(hl model.Health) string {
	switch {
	case hl.HTTPRefusedAt.After(hl.Since) && hl.HTTPRefusedAt.After(hl.SeenHTTP):
		return "Its web page answers: " + apiOffName + ", and MQTT does not reach it. " + apiOffFix
	case hl.SeenHTTP.After(hl.Since):
		return "Its MQTT last will says offline, but it answered over HTTP since."
	}
	return ""
}

// headTabs are the device tabs of the header. A tab the device cannot use right now says why.
func (t deviceTabs) headTabs() []ui.Tab {
	p := func(rest string) string { return t.Base + devPath(t.ID, rest) }
	tabs := []ui.Tab{{Label: "Overview", Href: p(""), Current: t.Active == "overview"}}
	if t.Settings {
		tabs = append(tabs, ui.Tab{Label: "Settings", Href: p("/settings"), Current: t.Active == "settings", Reason: cmp.Or(t.SettingsWhy, t.limitedWhy())})
	}
	if t.Console {
		tabs = append(tabs, ui.Tab{Label: "Console", Href: p("/console"), Current: t.Active == "console", Reason: t.ConsoleWhy})
	}
	tabs = append(tabs, ui.Tab{Label: "Backups", Href: p("/backups"), Current: t.Active == "backups"})
	if t.Drift {
		tabs = append(tabs, ui.Tab{Label: "Changes", Href: p("/drift"), Current: t.Active == "drift", Reason: t.limitedWhy()})
	}
	if t.CanReplace {
		tabs = append(tabs, ui.Tab{Label: "Replace device", Href: p("/replace"), Current: t.Active == "replace"})
	}
	return tabs
}

// moreItems are the entries of the header's "⋯" menu, which a phone shows in place of the Edit and Delete buttons: the
// rare actions of an admin, Delete last and after a rule so it never sits beside the others (#1079). Each is a link to
// the page that does the work and checks the role itself; Delete opens its dialog (#1123), the page is the target
// without JavaScript.
func (t deviceTabs) moreItems() []ui.MenuItem {
	items := []ui.MenuItem{{Label: "Edit", Href: t.Base + devPath(t.ID, "/edit")}}
	if t.CanReplace {
		items = append(items, ui.MenuItem{Label: "Replace device", Href: t.Base + devPath(t.ID, "/replace")})
	}
	return append(items, ui.MenuItem{Label: "Delete", Href: t.Base + devPath(t.ID, "/delete"), Dialog: deviceDeleteDialogID, Danger: true, Sep: true})
}

// stateBadge is the header's status badge, the one the device list shows: "Updating" while an operation holds the
// device (it is silent on purpose, in the accent tone: it is not a health state), else the health state.
func (t deviceTabs) stateBadge() ui.StatusBadgeData {
	if t.Updating {
		return ui.StatusBadgeData{State: "updating", Tone: ui.ToneAccent, Label: "Updating"}
	}
	return statusBadgeOf(t.Health, "")
}

// limitedBadge is the header's warn badge beside the status of a device on limited firmware (#1328), "" for any other.
func (t deviceTabs) limitedBadge() string {
	switch t.Limited {
	case "safeboot":
		return limitedBadgeSafeboot
	case "minimal":
		return limitedBadgeMinimal
	}
	return ""
}

// offline says whether the header shows the offline banner.
func (t deviceTabs) offline() bool { return !t.Updating && t.Health == model.HealthOffline }

// The ids of the two banners of the header's slot; the buttons that cannot act name one of them as their reason.
const (
	offBannerID    = "devhd-off"
	notYetBannerID = "devhd-notyet"
)

// offlineBanner is the offline banner: a lead (since when) and one sentence. When HTTP showed something after the
// device went offline (OfflineHTTP), that is the sentence: "until it is back" must not sit under a Reachability tile
// that says the device's web page answers (#447).
func (t deviceTabs) offlineBanner() ui.BannerData {
	b := ui.BannerData{Tone: ui.ToneWarn, ID: offBannerID, Text: "Controls are off until it is back."}
	if t.OfflineHTTP != "" {
		b.Text = t.OfflineHTTP
	}
	if t.OfflineSince.IsZero() {
		b.Title = "Offline."
	} else {
		b.Title, b.TitleAt, b.TitleAtText, b.TitleAfter = "Offline since ", t.OfflineSince, t.OfflineSinceText, "."
	}
	return b
}

// headPage renders a device tab: the shell with the device trail around content.
func (h *handler) headPage(w http.ResponseWriter, r *http.Request, status int, page string, v view, d model.Device, content templ.Component) {
	v.Crumbs = deviceCrumbs(d)
	h.show(w, r, status, page, v, content)
}

// chipText is a chip family as the prototype writes it: "ESP8266", "ESP32", "ESP32-C3".
func chipText(f model.ChipFamily) string {
	s := strings.ToUpper(string(f))
	if strings.HasPrefix(s, "ESP32") && len(s) > len("ESP32") {
		s = "ESP32-" + s[len("ESP32"):]
	}
	return s
}

// tileStale reports whether a tile says "Last reported": every tile of an offline device except Reachability,
// whose "Offline" is the current state.
func tileStale(t tile, l liveView) bool {
	return l.Off && t.Key != "reach"
}

// backPath is the tab the header's Back up returns to (headBack accepts it).
func (t deviceTabs) backPath() string {
	if t.Active == "overview" || t.Active == "" {
		return ""
	}
	return "/" + t.Active
}

// updatingTitle and updatingText are the overview's banner while an operation holds the device:
// it is silent on purpose, which is not a failure.
func updatingTitle(j model.Job) string {
	switch {
	case j.IsCommand():
		return "A command is being sent to this device:"
	case j.IsBackup():
		return "A backup is running:"
	case j.IsPolicy():
		return "This device is being made compliant with the policy:"
	case j.IsTemplate():
		return "A GPIO template is being applied to this device:"
	}
	return "This device is being updated:"
}

func updatingText(j model.Job) string {
	switch {
	case j.IsCommand(), j.IsBackup():
		return "Other commands are paused until it has finished."
	case j.IsPolicy(), j.IsTemplate():
		return "Commands are paused until it has finished."
	}
	return "It does not answer while it downloads and reboots, so this is not a failure. Commands are paused until the update finishes."
}

// nameHint warns that Tasmota keeps only 32 characters of a FriendlyName (the edit form).
func nameHint(name string) string {
	if len([]rune(name)) > 32 {
		return "Tasmota stores only the first 32 characters as FriendlyName. TasmoFleet keeps the full name."
	}
	return ""
}

// addressHelp is the line under the address of the edit form.
func addressHelp(hasPassword bool) string {
	s := "IP address or hostname. Doesn’t change the device’s own network settings."
	if hasPassword {
		s += " If you change it, the stored web password will be sent to the new address."
	}
	return s
}

func portValue(p int) string {
	if p == 0 {
		return ""
	}
	return strconv.Itoa(p)
}

func passwordPlaceholder(has bool) string {
	if has {
		return "Unchanged"
	}
	return ""
}

func mqttPasswordPlaceholder(has bool) string {
	if has {
		return "Unchanged"
	}
	return ""
}

func mqttPasswordHelp(has bool) string {
	if has {
		return "Used with “This device’s own”. Leave empty to keep the stored password; stored encrypted."
	}
	return "Used with “This device’s own”. Stored encrypted, never shown again."
}

func passwordHelp(has bool) string {
	if has {
		return "Leave empty to keep the stored password."
	}
	return "Stored encrypted."
}

// offlineSince is when the device went offline, as far as TasmoFleet knows: the state change, or
// the last time it answered when that is later (the change was recorded before this run).
func offlineSince(d model.Device, hl model.Health) time.Time {
	seen := lastContact(d, hl)
	if hl.Since.After(seen) {
		return hl.Since
	}
	return seen
}

// healthMore is the detail of a state change as the tail of the Activity line.
func healthMore(source model.HealthSource, detail string) string {
	if d := healthDetail(source, detail); d != "" {
		return " · " + d
	}
	return ""
}

// keepPart is a piece of a sentence for keepTogether.
type keepPart struct {
	Text string
	Keep bool // the "(SetOption128 N)" of the HTTP API wording
}

var setOptionParen = regexp.MustCompile(`\(SetOption128 [01]\)`)

// keepParts cuts s around each "(SetOption128 0)" / "(SetOption128 1)".
func keepParts(s string) []keepPart {
	var out []keepPart
	last := 0
	for _, m := range setOptionParen.FindAllStringIndex(s, -1) {
		if m[0] > last {
			out = append(out, keepPart{Text: s[last:m[0]]})
		}
		out = append(out, keepPart{Text: s[m[0]:m[1]], Keep: true})
		last = m[1]
	}
	if last < len(s) {
		out = append(out, keepPart{Text: s[last:]})
	}
	return out
}

// relaySwitchAttrs are the attributes of a relay switch that is disabled for a reason: the reason as its hover
// text and as the line the switch is described by (the note under the relay box, "dev-relays-why").
func relaySwitchAttrs(why string) templ.Attributes {
	if why == "" {
		return nil
	}
	return templ.Attributes{"title": why, "aria-describedby": "dev-relays-why"}
}
