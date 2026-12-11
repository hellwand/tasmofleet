package web

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// envListEnv is the device list of setup with an environment on every device and three more devices, so the environment
// and the health filter have something to narrow: kitchen (production, online), attic (development, unknown),
// lab-off (lab, offline), lab-on (lab, online) and prod-off (production, offline).
func envListEnv(t *testing.T, mutate func(*Deps)) *env {
	t.Helper()
	e := setupWith(t, mutate)
	answered := model.Identity{Family: model.ChipESP32, DetectedAt: time.Now().Add(-48 * time.Hour)}
	set := func(id model.DeviceID, name string, env model.Environment, hl model.HealthState) {
		d, ok := e.inv.devs[id]
		if !ok {
			d = model.Device{ID: id, Name: name, Address: "10.0.0." + itoa(int(id)), Identity: answered}
		}
		d.Environment = env
		e.inv.devs[id] = d
		if hl != "" {
			e.health[id] = model.Health{DeviceID: id, State: hl, LastSeen: time.Now().Add(-time.Hour)}
		}
	}
	set(1, "kitchen", model.EnvProduction, "")
	set(2, "attic", model.EnvDevelopment, "")
	set(3, "lab-off", model.EnvLab, model.HealthOffline)
	set(4, "lab-on", model.EnvLab, model.HealthOnline)
	set(5, "prod-off", model.EnvProduction, model.HealthOffline)
	return e
}

var envRowIDs = regexp.MustCompile(`<tr data-id="(\d+)"`)

// listedIDs are the device ids of the table rows, in order.
func listedIDs(body string) string {
	var out []string
	for _, m := range envRowIDs.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, ",")
}

// Why (#1335): the reason for the environment is that a person can tell the offline devices that matter from the bench
// devices that are off on purpose. "Lab and offline" must leave exactly the offline lab devices: the environment
// narrows together with the health filter (and the other filters), it does not replace it.
func TestEnvironmentFilterCombinesWithHealth(t *testing.T) {
	e := envListEnv(t, nil)
	for _, c := range []struct{ q, want string }{
		{"environment=lab&health=offline", "3"},
		{"environment=lab", "3,4"},
		{"environment=production&health=offline", "5"},
		{"environment=development", "2"},
		{"health=offline", "3,5"},
	} {
		_, body := e.do(t, "GET", "/devices?sort=name&"+c.q, "operator", nil)
		if got := listedIDs(body); got != c.want {
			t.Errorf("%s: rows %q, want %q", c.q, got, c.want)
		}
	}
}

var envSelect = regexp.MustCompile(`(?s)<select name="environment"[^>]*>(.*?)</select>`)

// Why (#1335): the environments have a meaning order (what matters first), and the select shows it the way the Edit
// page and the tag do: Production, Development, Lab with the full word, each with its count, and only the ones that are
// in the fleet (as Chip and Tag offer only what is there). An alphabetical list would put Development first.
func TestEnvironmentOptionsInDisplayOrder(t *testing.T) {
	e := envListEnv(t, nil)
	_, body := e.do(t, "GET", "/devices?environment=lab", "operator", nil)
	m := envSelect.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no Environment select in the filter bar: %s", body)
	}
	want := `<option value="">All</option><option value="production">Production · 2</option><option value="development">Development · 1</option><option value="lab" selected>Lab · 2</option>`
	if got := squash(strings.TrimSpace(m[1])); got != want {
		t.Errorf("options\n got %s\nwant %s", got, want)
	}
	// Chip, Environment, Tag: the order of the mockup
	fam, env, tag := strings.Index(body, `name="family"`), strings.Index(body, `name="environment"`), strings.Index(body, `name="tag"`)
	if fam >= env || env >= tag {
		t.Errorf("want the Environment select between Chip and Tag (positions %d, %d, %d)", fam, env, tag)
	}
	// no development device: no Development option
	delete(e.inv.devs, 2)
	_, body = e.do(t, "GET", "/devices", "operator", nil)
	if m := envSelect.FindStringSubmatch(body); m == nil || strings.Contains(m[1], "development") {
		t.Errorf("an environment no device has is not offered: %v", m)
	}
}

// Why (#1335): an environment that does not exist (a typo, an old link, ?environment=staging) must not hide the whole
// fleet behind an empty list, and must not travel along with every later sort, chip or tag link: it reads as All, as a
// stale ?chip= does, and the Filters fold does not count it.
func TestUnknownEnvironmentReadsAsAll(t *testing.T) {
	e := envListEnv(t, nil)
	_, body := e.do(t, "GET", "/devices?sort=name&environment=staging", "operator", nil)
	if got := listedIDs(body); got != "2,1,3,4,5" {
		t.Errorf("rows %q, want the whole fleet", got)
	}
	if strings.Contains(body, "environment=staging") || strings.Contains(body, `value="staging"`) {
		t.Errorf("the stale environment travels with the page's links or form")
	}
	if m := envSelect.FindStringSubmatch(body); m == nil || strings.Contains(m[1], "selected") {
		t.Errorf("All must be the chosen option: %v", m)
	}
	if fold := regexp.MustCompile(`(?s)<summary[^>]*>(.*?)</summary>`).FindStringSubmatch(body[strings.Index(body, `<details class="dv-filters"`):]); fold == nil || strings.TrimSpace(fold[1]) != "Filters" {
		t.Errorf("the fold counts a stale environment: %v", fold)
	}
	// a valid one stays in the links of the list (sort header, tag links)
	_, body = e.do(t, "GET", "/devices?environment=lab", "operator", nil)
	if !strings.Contains(body, "environment=lab") {
		t.Errorf("the environment filter is lost from the sort links")
	}
}

// Why (#1335, A1-024): on a phone the Environment select lives in the Filters fold, so a person who left the fold shut
// must still see that the list is narrowed by it: "Filters (1)", and "Filters (2)" with the Chip.
func TestFiltersFoldCountsEnvironment(t *testing.T) {
	e := envListEnv(t, nil)
	label := regexp.MustCompile(`(?s)<summary[^>]*>(.*?)</summary>`)
	for _, c := range []struct{ q, want string }{
		{"environment=lab", "Filters (1)"},
		{"environment=lab&family=" + string(model.ChipESP32), "Filters (2)"},
	} {
		_, body := e.do(t, "GET", "/devices?"+c.q, "operator", nil)
		at := strings.Index(body, `<details class="dv-filters"`)
		if at < 0 {
			t.Fatalf("%s: no Filters fold", c.q)
		}
		fold := body[at:]
		fold = fold[:strings.Index(fold, "</details>")]
		if m := label.FindStringSubmatch(fold); m == nil || strings.TrimSpace(m[1]) != c.want {
			t.Errorf("%s: the summary reads %v, want %q", c.q, m, c.want)
		}
		if !strings.Contains(fold, `name="environment"`) {
			t.Errorf("%s: the Environment select belongs in the Filters fold", c.q)
		}
	}
}

// Why (#1335): sorting by environment groups the devices by what they are for, in the order the select and the
// maintainer's decision give (production, development, lab), not by the words: alphabetically development would come
// first and production last. A value outside the three (none in a real store) goes last in both directions.
func TestSortDevicesByEnvironment(t *testing.T) {
	mk := func(name string, env model.Environment) deviceRow {
		return deviceRow{Device: model.Device{Name: name, Environment: env}}
	}
	rows := func() []deviceRow {
		return []deviceRow{mk("a", model.EnvLab), mk("b", model.EnvProduction), mk("c", ""), mk("d", model.EnvDevelopment), mk("e", model.EnvProduction)}
	}
	for _, c := range []struct{ dir, want string }{
		{"asc", "b e d a c "},
		{"desc", "a d b e c "},
	} {
		r := rows()
		sortDevices(r, tableSort{"env", c.dir})
		if got := names(r); got != c.want {
			t.Errorf("sort env %s = %q, want %q", c.dir, got, c.want)
		}
	}
}

// Why (#1335, maintainer's decision): the environment is shown by default, right after Status, so it reads together
// with the state it explains, and a click on its header sorts. The admin's table (selection box, 15 columns) has 16
// cells and the spare cell of a pixel table makes 17: the hide and pin classes must reach that far, or the spare is
// dropped and the pinned Actions column has no rule (#828). Without the box it is 16 cells with the spare.
func TestEnvColumnDefaultAfterStatus(t *testing.T) {
	cols := tableDefs["devices"].Cols
	pos := map[string]int{}
	for i, cd := range cols {
		pos[cd.ID] = i
	}
	cd, ok := tableDefs["devices"].col("env")
	if !ok || cd.Off || !cd.Sort || cd.Label != "Environment" {
		t.Fatalf("env column = %+v (registered %v), want Environment, on by default and sortable", cd, ok)
	}
	if pos["env"] != pos["status"]+1 {
		t.Errorf("env must sit right after Status, positions %v", pos)
	}
	dataCols := regexp.MustCompile(`data-cols="([^"]*)"`)
	tableClass := regexp.MustCompile(`<table[^>]* class="([^"]*)" data-table="devices"`)
	for _, c := range []struct {
		name   string
		mutate func(*Deps)
		pr     string // the Actions column's pin class
	}{
		{"admin with selection", func(d *Deps) { d.DeviceCmd = &fakeCmd{} }, "pr17"},
		{"no selection", nil, "pr16"},
	} {
		e := envListEnv(t, c.mutate)
		_, body := e.do(t, "GET", "/devices", "admin", nil)
		dc, cls := dataCols.FindStringSubmatch(body), tableClass.FindStringSubmatch(body)
		if dc == nil || cls == nil {
			t.Fatalf("%s: the table was not rewritten (no data-cols or class): no Columns menu, no pinning", c.name)
		}
		if !strings.Contains(dc[1], "status:17,env:") || !strings.Contains(dc[1], ",~,") {
			t.Errorf("%s: data-cols %q, want env after status and the spare cell", c.name, dc[1])
		}
		if !strings.Contains(" "+cls[1]+" ", " "+c.pr+" ") {
			t.Errorf("%s: table classes %q, want the Actions column pinned as %s", c.name, cls[1], c.pr)
		}
		if !strings.Contains(body, `data-colid="env" checked`) {
			t.Errorf("%s: the Columns menu must offer Environment checked", c.name)
		}
		if strings.Count(body, `data-label="Environment"`) != 5 {
			t.Errorf("%s: want one Environment cell per device", c.name)
		}
	}
}

// Why (#1335, the same rule Tags got in #1006): a person who saved a column order before Environment existed keeps that
// order; the new column is added at the end of the unpinned columns (before the Power column pinned right), not put in
// the middle of a layout they chose. It is still shown, because it is on by default.
func TestSavedOrderGetsEnvAtTheEnd(t *testing.T) {
	saved := `{"o":["status","reach","firmware","family","address","uptime","wifi","restart","otaurl","grouptopic","tags","power"]}`
	out := string(applyTablePrefs([]byte(sampleTable), map[string]string{"table.devices": saved}))
	if !strings.Contains(out, `data-order="status,reach,firmware,family,address,uptime,wifi,restart,otaurl,grouptopic,tags,power,env"`) {
		t.Errorf("want env appended to the saved order: %s", out)
	}
	hd := regexp.MustCompile(`<th[^>]*>(?:<[^>]*>)*([A-Za-z ·-]+)`).FindAllStringSubmatch(out, -1)
	var heads []string
	for _, m := range hd {
		heads = append(heads, m[1])
	}
	if got := strings.Join(heads, "|"); !strings.Contains(got, "Tags|Environment|Power") {
		t.Errorf("want Environment between the last unpinned column and Power, headers %s", got)
	}
}

// Why (#828, #1335): tables.js and tableprefs.go put hcN, plN, prN, pelN and perN on a table for its N-th cell, and
// app.css has one rule per N. The two are one number kept in two places: maxHideClasses. A table with more cells than
// the CSS has rules loses its pinning and hiding without an error; CSS rules beyond the number are rules no table can
// get. So app.css must have every family exactly up to maxHideClasses, and the new Environment column needs its width.
func TestTableClassesHaveCSSUpToMax(t *testing.T) {
	raw, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	for n := 1; n <= maxHideClasses+1; n++ {
		for _, want := range []string{
			fmt.Sprintf("table.hc%d\n", n), fmt.Sprintf("table.pl%d > ", n), fmt.Sprintf("table.pr%d > ", n),
			fmt.Sprintf("table.pel%d > ", n), fmt.Sprintf("table.per%d > ", n),
			fmt.Sprintf("left: var(--pl%d, 0px)", n), fmt.Sprintf("right: var(--pr%d, 0px)", n),
		} {
			has := strings.Contains(css, want) || strings.Contains(css, strings.Replace(want, "\n", " ", 1))
			if n <= maxHideClasses && !has {
				t.Errorf("app.css has no %q (maxHideClasses is %d)", strings.TrimSpace(want), maxHideClasses)
			}
			if n > maxHideClasses && has {
				t.Errorf("app.css has %q beyond maxHideClasses %d: raise the constant with it", strings.TrimSpace(want), maxHideClasses)
			}
		}
	}
	if !regexp.MustCompile(`table\.devtable col\.c-env \{\s*width:`).MatchString(css) {
		t.Error("app.css has no width for the Environment column (col.c-env)")
	}
}

// Why (#1335): the environment is the device's kind, so it stands in the list row, on the phone card and in the
// header of every device tab, as a tag after the state it explains. PROD is the one that stands out (tag-strong),
// DEV and LAB are the muted tag. The code alone means nothing to a screen reader, so the full word follows it.
func TestEnvironmentTagInRowCardAndHeader(t *testing.T) {
	e := envListEnv(t, nil)
	prod := `<span class="tag tag-strong" title="Production">PROD<span class="sr-only"> Production</span></span>`
	lab := `<span class="tag" title="Lab">LAB<span class="sr-only"> Lab</span></span>`
	dev := `<span class="tag" title="Development">DEV<span class="sr-only"> Development</span></span>`
	_, body := e.do(t, "GET", "/devices?environment=lab", "operator", nil)
	body = squash(body)
	cell := regexp.MustCompile(`<td data-label="Environment"[^>]*>(.*?)</td>`).FindAllStringSubmatch(body, -1)
	if len(cell) != 2 {
		t.Errorf("want two Environment cells (the two lab devices), got %d", len(cell))
	}
	for i, c := range cell {
		if strings.TrimSpace(c[1]) != lab {
			t.Errorf("cell %d = %q, want the LAB tag", i, c[1])
		}
	}
	// the card's badge row: the status (its slot closes with the badge) and then the tag
	cards := regexp.MustCompile(`<span class="dcard-badges"><span class="dcard-st".*?<span class="dcard-last"`).FindAllString(body, -1)
	if len(cards) != 2 {
		t.Fatalf("want two phone cards, got %d", len(cards))
	}
	for _, c := range cards {
		if !strings.Contains(c, `</span></span>`+lab) {
			t.Errorf("want the LAB tag on the phone card right after the status badge: %s", c)
		}
	}
	for id, want := range map[string]string{"1": prod, "2": dev, "3": lab} {
		_, page := e.do(t, "GET", "/devices/"+id, "operator", nil)
		name := regexp.MustCompile(`(?s)<div class="devhd-name">.*?</div>`).FindString(squash(page))
		if !regexp.MustCompile(`</span>` + regexp.QuoteMeta(want)).MatchString(name) {
			t.Errorf("device %s: want %s right after the status badge in %s", id, want, name)
		}
	}
	// a value outside the three (no real store has one) draws nothing rather than a tag nobody can read
	d := e.inv.devs[1]
	d.Environment = "staging"
	e.inv.devs[1] = d
	_, page := e.do(t, "GET", "/devices/1", "operator", nil)
	if name := regexp.MustCompile(`(?s)<div class="devhd-name">.*?</div>`).FindString(page); strings.Contains(name, `class="tag`) {
		t.Errorf("an unknown environment draws a tag: %s", name)
	}
}

// Why (#1335): Device backups narrows its rows by the device list's filter bar (#1198), so "back up the lab devices"
// is the same filter there: the Environment select, with the fleet's counts, narrows the rows and every chip count,
// and a stale value reads as All and is not carried into the chip links.
func TestFleetBackupsFilterByEnvironment(t *testing.T) {
	dev := func(id model.DeviceID, name string, env model.Environment) model.Device {
		return model.Device{ID: id, Name: name, Address: "10.0.0." + itoa(int(id)), Environment: env}
	}
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) {
		d.BackupFleet = fleetFixture(time.Now())
		d.Inventory = newInv(
			dev(1, "attic", model.EnvLab), dev(2, "balcony", model.EnvProduction), dev(3, "cellar", model.EnvLab),
			dev(4, "garage", model.EnvProduction), dev(5, "kitchen", model.EnvProduction), dev(6, "porch", model.EnvDevelopment),
		)
	}, "TASMOFLEET_BACKUP_DAYS=mon,tue,wed,thu,fri,sat,sun")
	_, body := e.do(t, "GET", "/devices/backups?environment=lab&filter=all", "admin", nil)
	if got := strings.Join(rowNames(t, body), ","); got != "attic,cellar" {
		t.Errorf("the lab devices are attic and cellar, got %v", got)
	}
	if got := chipCounts(body)["All"]; got != "2" {
		t.Errorf("All counts the 2 lab devices, got %q", got)
	}
	m := envSelect.FindStringSubmatch(body)
	want := `<option value="">All</option><option value="production">Production · 3</option><option value="development">Development · 1</option><option value="lab" selected>Lab · 2</option>`
	if m == nil || squash(strings.TrimSpace(m[1])) != want {
		t.Errorf("Environment select %v, want %s", m, want)
	}
	for label, c := range chipsOf(body) {
		if !strings.Contains(c[0], "environment=lab") {
			t.Errorf("chip %q drops the environment: %s", label, c[0])
		}
	}
	_, body = e.do(t, "GET", "/devices/backups?environment=staging&filter=all", "admin", nil)
	if got := rowNames(t, body); len(got) != 6 {
		t.Errorf("a stale environment reads as All, got %v", got)
	}
	if strings.Contains(body, "environment=staging") {
		t.Error("the stale environment travels with the page's links")
	}
}
