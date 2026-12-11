package web

import (
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// filterFleetEnv is the Backups page of fleetFixture with the devices behind its rows in the inventory, tagged and of a
// chip family, so the bar of the device list (search, Chip, Tag) has something to narrow by:
// attic (upstairs, ESP32), balcony (basement, ESP8266), cellar (basement, ESP32), garage (basement, ESP32),
// kitchen (kitchen, ESP8266) and porch (no tag, ESP32).
func filterFleetEnv(t *testing.T, fleet *fakeFleet) *env {
	t.Helper()
	dev := func(id model.DeviceID, name string, fam model.ChipFamily, tags ...string) model.Device {
		return model.Device{ID: id, Name: name, Address: "10.0.0." + itoa(int(id)), Tags: tags, Identity: model.Identity{Family: fam}}
	}
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) {
		d.BackupFleet = fleet
		d.Inventory = newInv(
			dev(1, "attic", model.ChipESP32, "upstairs"), dev(2, "balcony", model.ChipESP8266, "basement"),
			dev(3, "cellar", model.ChipESP32, "basement"), dev(4, "garage", model.ChipESP32, "basement"),
			dev(5, "kitchen", model.ChipESP8266, "kitchen"), dev(6, "porch", model.ChipESP32),
		)
	}, "TASMOFLEET_BACKUP_DAYS=mon,tue,wed,thu,fri,sat,sun")
	return e
}

var chipWithCount = regexp.MustCompile(`<a class="chip" href="([^"]*)"[^>]*><span class="chip-l">([^<]*)</span><span class="chip-n">(\d+)</span>`)

// chipCounts is the number each status chip of the page shows, by label.
func chipCounts(body string) map[string]string {
	out := map[string]string{}
	for _, m := range chipWithCount.FindAllStringSubmatch(squash(body), -1) {
		out[m[2]] = m[3]
	}
	return out
}

// rowNames are the device names of the table rows of the Devices card, in order.
func rowNames(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`aria-label="Select ([^"]*)"`).FindAllStringSubmatch(cardOf(t, body, "devices"), -1) {
		if m[1] != "all devices on this page" { // the header box
			out = append(out, m[1])
		}
	}
	return out
}

// Why (#1198): someone who tags devices "basement" wants to see, and then back up, the devices of that group that
// have no backup or an old one. The table was narrowed by the status chip alone, and its counts were the fleet's,
// so a chip said "Skipped 5" over a list that showed two. The tag, like the search and the Chip of the device list,
// is ANDed with the status chip, and every chip count (All and Needs attention included) counts the narrowed fleet.
func TestFleetBackupsTagNarrowsTheListAndEveryChipCount(t *testing.T) {
	e := filterFleetEnv(t, fleetFixture(time.Now()))
	_, body := e.do(t, "GET", "/devices/backups?tag=basement&filter=old", "admin", nil)
	if got := rowNames(t, body); len(got) != 1 || got[0] != "balcony" {
		t.Errorf("basement AND older than 7 days is balcony alone, got %v", got)
	}
	want := map[string]string{"All": "3", "Needs attention": "3", "No backup": "1", "Older than 7 days": "1", "Failed last run": "1", "Skipped": "2"}
	got := chipCounts(body)
	for label, n := range want {
		if got[label] != n {
			t.Errorf("chip %q says %q, the basement devices give %s", label, got[label], n)
		}
	}
	// the default list is chosen from the narrowed fleet: three basement devices need a look
	_, body = e.do(t, "GET", "/devices/backups?tag=basement", "admin", nil)
	if got := rowNames(t, body); len(got) != 3 {
		t.Errorf("the page opens on Needs attention of the basement: %v", got)
	}
	if c := chipsOf(body)["Needs attention"]; c[1] == "" {
		t.Errorf("Needs attention is the current chip while a basement device needs it, got %v", c)
	}
	// attic is fine, the fleet needs attention elsewhere, but not within its tag: the page opens on All, not on an empty list
	_, body = e.do(t, "GET", "/devices/backups?tag=upstairs", "admin", nil)
	if got := rowNames(t, body); len(got) != 1 || got[0] != "attic" {
		t.Errorf("nothing upstairs needs attention, so the page opens on All with attic: %v", got)
	}
	if _, ok := chipsOf(body)["Needs attention"]; ok {
		t.Error("a Needs attention chip with 0 devices is drawn")
	}
	if c := chipsOf(body)["All"]; c[1] == "" {
		t.Errorf("All is the current chip, got %v", c)
	}
}

// Why (#1198): the search and the Chip select do what they do on the device list, from the same matcher, and every
// link of the card keeps them. A chip, a sort header or a page link that dropped the filter would show another list
// than the one the person narrowed, and the live refresh would swap it in.
func TestFleetBackupsSearchAndChipNarrowAndEveryLinkKeepsTheBar(t *testing.T) {
	e := filterFleetEnv(t, fleetFixture(time.Now()))
	_, body := e.do(t, "GET", "/devices/backups?q=a&family=esp32&filter=all", "admin", nil)
	// the name or the address has an "a", and the chip is ESP32: attic, cellar and garage
	if got := rowNames(t, body); strings.Join(got, ",") != "attic,cellar,garage" {
		t.Errorf("the bar leaves attic, cellar and garage, got %v", got)
	}
	if got := chipCounts(body)["All"]; got != "3" {
		t.Errorf("All counts the 3 devices the bar leaves, got %q", got)
	}
	links := regexp.MustCompile(`(?:href|hx-get)="(/tf/devices/backups\?[^"]*)"`).FindAllStringSubmatch(cardOf(t, body, "devices"), -1)
	if len(links) < 8 {
		t.Fatalf("the card has chips, sort headers, a pager and the live address; found %d links", len(links))
	}
	for _, m := range links {
		l := html.UnescapeString(m[1])
		if !strings.Contains(l, "q=a") || !strings.Contains(l, "family=esp32") {
			t.Errorf("the link %q drops the search or the Chip", l)
		}
	}
}

// Why (#1198): a Backups row that has no device in the inventory (a delete that raced the read) must not slip past
// a filter that asks for what only a stored device has. Without a bar filter the row shows as it did.
func TestFleetBackupsRowWithoutAStoredDeviceFailsClosedUnderTheBar(t *testing.T) {
	fleet := fleetFixture(time.Now())
	fleet.rows = append(fleet.rows, model.BackupDeviceRow{DeviceID: 99, Name: "ghost"})
	e := filterFleetEnv(t, fleet)
	_, body := e.do(t, "GET", "/devices/backups?filter=all", "admin", nil)
	if !strings.Contains(cardOf(t, body, "devices"), `aria-label="Select ghost"`) {
		t.Error("without a bar filter the row is listed as before")
	}
	_, body = e.do(t, "GET", "/devices/backups?filter=all&q=ghost", "admin", nil)
	if got := rowNames(t, body); len(got) != 0 {
		t.Errorf("a name that only the Backups row knows must not match: %v", got)
	}
}

// Why (#1198): "Select all 3 filtered" and "5 selected (2 hidden by the filter)" can only be right when the page knows
// every filtered id, not only the ones on this page, and every id of the fleet to drop a selected device that is gone.
// Both are the admin's: a viewer has no boxes and so no use for them.
func TestFleetBackupsAdminPageCarriesEveryFilteredIDAndEveryFleetID(t *testing.T) {
	e := filterFleetEnv(t, fleetFixture(time.Now()))
	_, body := e.do(t, "GET", "/devices/backups?tag=basement&filter=all&per=1", "admin", nil)
	ids := regexp.MustCompile(`<div data-select-ids[^>]*data-filtered="([^"]*)"[^>]*data-fleet="([^"]*)"`).FindStringSubmatch(body)
	if ids == nil {
		t.Fatalf("the page carries no id lists: %s", cardOf(t, body, "devices"))
	}
	if ids[1] != "2,3,4" {
		t.Errorf("the filtered ids are the three basement devices on every page, got %q", ids[1])
	}
	if ids[2] != "1,2,3,4,5,6" {
		t.Errorf("the fleet ids are all six devices, got %q", ids[2])
	}
	if !strings.Contains(body, `data-select-keep="picker"`) {
		t.Error("the Devices card does not keep its selection across pages and filters")
	}
	for _, role := range []string{"operator"} {
		_, body = e.do(t, "GET", "/devices/backups?tag=basement&filter=all", role, nil)
		if strings.Contains(body, `data-select-ids`) || strings.Contains(body, `data-select-keep`) || strings.Contains(body, `type="checkbox"`) {
			t.Errorf("%s has no boxes and gets no id lists", role)
		}
		if !strings.Contains(body, `name="tag"`) {
			t.Errorf("%s may filter by tag too", role)
		}
	}
}

// Why (#1198): the filter bar is one component of the device list, shared. The device list's markup must not change by
// being shared: the goldens are what the list rendered before the bar was extracted (plain, and with every
// parameter set), with the one deliberate change since: the Environment select between Chip and Tag (#1335). This is a
// guard of a refactor, so it passes before and after; it fails when the bar drifts.
func TestDeviceListFilterBarMarkupIsUnchanged(t *testing.T) {
	e := setup(t)
	for name, path := range map[string]string{
		"plain":    "/devices",
		"filtered": "/devices?q=att&tag=kitchen&family=esp32&chip=outdated&health=online&sort=wifi&dir=desc",
	} {
		_, body := e.do(t, "GET", path, "admin", nil)
		i := strings.Index(body, `<form class="dv-tools"`)
		j := strings.Index(body[i:], `</form>`)
		want, err := os.ReadFile("testdata/devices-filterbar-" + name + ".html")
		if err != nil {
			t.Fatal(err)
		}
		// whitespace between elements is not compared: the hidden inputs are drawn by a loop now and sit without a space
		if got := squash(body[i : i+j+len("</form>")]); got != squash(string(want)) {
			t.Errorf("%s: the device list's filter bar changed.\n got: %s\nwant: %s", name, got, want)
		}
	}
}

// Why (#1198): Backups reuses the bar, so its search and its Chip and Tag options are the device list's, the same
// options with the same counts (counted by one function over the same devices), not a second list that can drift.
func TestFleetBackupsBarOffersTheDeviceListsOptions(t *testing.T) {
	e := filterFleetEnv(t, fleetFixture(time.Now()))
	opts := func(body, name string) []string {
		sel := between(body, `<select name="`+name+`"`, `</select>`)
		var out []string
		for _, m := range regexp.MustCompile(`<option value="([^"]*)"[^>]*>([^<]*)</option>`).FindAllStringSubmatch(sel, -1) {
			out = append(out, m[1]+"|"+m[2])
		}
		return out
	}
	_, list := e.do(t, "GET", "/devices", "admin", nil)
	_, bk := e.do(t, "GET", "/devices/backups", "admin", nil)
	for _, name := range []string{"family", "tag"} {
		a, b := opts(list, name), opts(bk, name)
		if len(a) < 3 || strings.Join(a, ",") != strings.Join(b, ",") {
			t.Errorf("%s options differ: device list %v, backups %v", name, a, b)
		}
	}
	if !strings.Contains(bk, `class="dv-q" name="q"`) || !strings.Contains(bk, `form="bk-filter"`) {
		t.Error("the bar's search is not on the Backups page, or it does not belong to the page's own GET form")
	}
}

// Why (#1153, #1198): the card's refresh asks for its own address, which spells out the filter, sort, page and size the
// page was opened without. The bar stands outside the swapped region and keeps what the page was opened with, so the
// signature must not depend on how the request spelled them: a page opened on a bare address, refreshed at its own
// hx-get address, would otherwise differ in the bar's hidden fields and be swapped on the first event for nothing.
func TestFleetBackupsLiveRefreshOfABarFilteredPageSwapsNothing(t *testing.T) {
	e := filterFleetEnv(t, fleetFixture(time.Now()))
	for _, path := range []string{"/devices/backups?tag=basement", "/devices/backups?q=a&filter=all&sort=newest"} {
		_, body := e.do(t, "GET", path, "admin", nil)
		tag := regexp.MustCompile(`<div id="bk-rows"(?:[^>"]|"[^"]*")*>`).FindString(body)
		u, err := url.Parse(attrOf(tag, "hx-get"))
		if err != nil || u.Path == "" {
			t.Fatalf("%s: no live address: %s", path, tag)
		}
		if r, got := refresh(t, e, "admin", u.RawQuery, liveSigOf(t, body)); r.StatusCode != 204 || got != "" {
			t.Errorf("%s: the refresh of an unchanged page: %d, want 204", path, r.StatusCode)
		}
	}
}
