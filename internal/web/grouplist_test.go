package web

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// The device list grouped by location (#1732).

var (
	grpHeads   = regexp.MustCompile(`<span class="grp-name">([^<]*)</span>\s*<span class="grp-n">([^<]*)</span>`)
	groupSel   = regexp.MustCompile(`(?s)<select name="group"[^>]*>(.*?)</select>`)
	tableTag   = regexp.MustCompile(`<table[^>]*data-table="devices"[^>]*>`)
	locColCell = regexp.MustCompile(`data-cols="[^"]*location:[^",]*grp`)
)

// tableHeads lists the headings of the table only: the phone cards repeat them.
func tableHeads(body string) string {
	if i := strings.Index(body, `class="dcards"`); i >= 0 {
		body = body[:i]
	}
	var out []string
	for _, m := range grpHeads.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1]+" ("+m[2]+")")
	}
	return strings.Join(out, ", ")
}

// Why: "what is where, and what of it is down" is the question a fleet in several places asks. Each location is one
// block, the home base first and then by name as on the Locations page, each block in the chosen sort; a location
// without a device in the list has no heading, and the heading counts the block's devices and offline ones.
func TestGroupByLocationOrdersBlocks(t *testing.T) {
	e := locListEnv(t, threePlaces())
	for dir, want := range map[string]string{"asc": "2,1,5,3,4", "desc": "1,2,5,4,3"} {
		_, body := e.do(t, "GET", "/devices?group=location&sort=name&dir="+dir, "operator", nil)
		if got := listedIDs(body); got != want {
			t.Errorf("%s: rows %q, want %q", dir, got, want)
		}
		if got, want := tableHeads(body), "Home base (2 devices), Garden shed (1 device · 1 offline), Workshop (2 devices · 1 offline)"; got != want {
			t.Errorf("%s: headings %q, want %q", dir, got, want)
		}
	}
	// a filter narrows the blocks: what it leaves out is neither listed nor counted
	_, body := e.do(t, "GET", "/devices?group=location&health=offline", "operator", nil)
	if got, want := tableHeads(body), "Garden shed (1 device · 1 offline), Workshop (1 device · 1 offline)"; got != want {
		t.Errorf("filtered headings %q, want %q", got, want)
	}
}

// Why: the grouping is a way of looking at the list, so it stays while the person filters, sorts and reloads, and the
// heading says the location, so the Location column goes while grouped. That column belongs to the person's layout:
// it is marked as hidden for this view only (":grp" and its width for tables.js), and the Columns menu does not offer
// a switch that the grouping would overrule.
func TestGroupByLocationKeepsTheLayout(t *testing.T) {
	fp := newFakePrefs()
	e := envListEnv(t, func(d *Deps) { d.Locations, d.Prefs = threePlaces(), fp })
	for id, loc := range map[model.DeviceID]model.LocationID{1: model.HomeLocation, 2: model.HomeLocation, 3: 2, 4: 2, 5: 3} {
		d := e.inv.devs[id]
		d.LocationID = loc
		e.inv.devs[id] = d
	}
	if resp, _ := e.doJSON(t, "/prefs/table.devices", "operator", `{"v":["location"],"w":{"location":12}}`); resp.StatusCode/100 != 2 {
		t.Fatalf("saving the layout: %d", resp.StatusCode)
	}
	_, body := e.do(t, "GET", "/devices?group=location", "operator", nil)
	m := groupSel.FindStringSubmatch(body)
	if m == nil || squash(strings.TrimSpace(m[1])) != `<option value="">Nothing</option><option value="location" selected>Location</option>` {
		t.Fatalf("Group by select: %v", m)
	}
	if strings.Contains(body, "Filters (1)") {
		t.Error("grouping counts as a filter")
	}
	tag := tableTag.FindString(body)
	if !locColCell.MatchString(tag) || !strings.Contains(tag, `data-grpw="12"`) {
		t.Errorf("the Location column is not marked as hidden for the grouping only:\n%s", tag)
	}
	if !strings.Contains(body, `Location</label><span class="colfix">Hidden while grouped</span>`) {
		t.Error("the Columns menu offers Location while grouped")
	}
	if !regexp.MustCompile(`data-sortbase="[^"]*group=location`).MatchString(body) || !regexp.MustCompile(`hx-get="[^"]*group=location`).MatchString(body) {
		t.Error("a sort or a live reload loses the grouping")
	}
	drawn := strings.Count(regexp.MustCompile(`<colgroup>.*?</colgroup>`).FindString(body), "<col ")
	if want := fmt.Sprintf(`colspan="%d" data-span-all`, drawn); drawn == 0 || !strings.Contains(body, want) {
		t.Errorf("a heading does not span the %d drawn columns (want %s)", drawn, want)
	}
	_, plain := e.do(t, "GET", "/devices", "operator", nil)
	if strings.Contains(plain, "grp-btn") || strings.Contains(tableTag.FindString(plain), "grp") {
		t.Error("the plain list carries the grouping")
	}
}

// Why: in one place there is nothing to group by. The select is not offered, and an old link with ?group=location
// shows the plain list and does not pass the parameter on.
func TestGroupByNeedsTwoLocations(t *testing.T) {
	e := envListEnv(t, func(d *Deps) { d.Locations = newFakeLocations() })
	_, body := e.do(t, "GET", "/devices?group=location", "operator", nil)
	if strings.Contains(body, `name="group"`) || strings.Contains(body, "grp-btn") || strings.Contains(body, "group=location") {
		t.Error("one location is grouped")
	}
}

// Why: a device whose location was deleted while the list was built must not vanish from a grouped list.
func TestGroupRowsKeepsAGoneLocation(t *testing.T) {
	rows := []deviceRow{{Device: model.Device{ID: 1, LocationID: 9}}, {Device: model.Device{ID: 2, LocationID: model.HomeLocation}, Location: "Home base"}}
	g := groupRows(rows, []model.Location{{ID: model.HomeLocation, Name: "Home base"}})
	if rows[0].Device.ID != 2 || rows[1].Device.ID != 1 || g[0].Name != "Home base" || g[1].Name != msgGroupLocationGone {
		t.Errorf("rows %+v groups %+v", rows, g)
	}
	// Two deleted locations, their devices in name order: one "Unknown location" block, not one heading per device.
	rows = []deviceRow{{Device: model.Device{ID: 1, LocationID: 8}}, {Device: model.Device{ID: 2, LocationID: 9}}, {Device: model.Device{ID: 3, LocationID: 8}}}
	if g := groupRows(rows, []model.Location{{ID: model.HomeLocation, Name: "Home base"}}); len(g) != 1 || g[0].Count != msgGroupCount(3, 0) {
		t.Errorf("gone locations give %+v, want one block of 3", g)
	}
}
