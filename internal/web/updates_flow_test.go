package web

import (
	"html"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
)

// The New update picker and the Firmware page count the devices an update takes (#1146, A4-003).

// countFleet is one device of each kind the two pages used to count differently. Release 16.1.0 is the newest.
func countFleet() ([]model.Device, fakeHealth, []model.Job) {
	now := time.Now()
	id := func(chip model.ChipFamily, ver string) model.Identity {
		return model.Identity{LanguageKnown: true, Family: chip, Version: ver, Variant: "tasmota", DetectedAt: now}
	}
	devs := []model.Device{
		{ID: 1, Name: "ok-lamp", Address: "10.0.1.1", Identity: id(model.ChipESP8266, "16.0.0")},
		{ID: 2, Name: "off-lamp", Address: "10.0.1.2", Identity: id(model.ChipESP8266, "16.0.0")},
		{ID: 3, Name: "busy-lamp", Address: "10.0.1.3", Identity: id(model.ChipESP8266, "16.0.0")},
		{ID: 4, Name: "mystery", Address: "10.0.1.4", Identity: id(model.ChipUnknown, "15.0.0")},
		{ID: 5, Name: "mqtt-lamp", Address: "10.0.1.5", Identity: model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Variant: "tasmota", DetectedAt: now}},
		{ID: 6, Name: "current", Address: "10.0.1.6", Identity: id(model.ChipESP32, "16.1.0")},
	}
	health := fakeHealth{}
	for _, d := range devs {
		health[d.ID] = model.Health{DeviceID: d.ID, State: model.HealthOnline, LastSeen: now}
	}
	health[2] = model.Health{DeviceID: 2, State: model.HealthOffline, LastSeen: now.Add(-time.Hour)}
	jobs := []model.Job{{ID: 1, BatchID: 7, DeviceID: 3, State: model.JobAwaitReboot, TargetRelease: "16.1.0", CreatedAt: now}}
	return devs, health, jobs
}

func countEnv(t *testing.T) *env {
	t.Helper()
	devs, health, jobs := countFleet()
	fw := &fakeMgrFW{releases: baseRelease()}
	return setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts = fw, fw
		d.Inventory = newInv(devs...)
		d.Health = health
		d.Jobs = &fakeJobs{jobs: jobs}
		d.OTA = &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	})
}

var checkedBox = regexp.MustCompile(`<input type="checkbox" name="id" value="(\d+)"[^>]*? checked`)

// Why: the Firmware page said "Update 3 devices" and the picker it opens preselected 2: the page counted every
// device with an older version and a build, the picker also left out the offline and the busy ones, and each had its
// own version comparison. The person pressing the button reads the number as a promise. Both now count through
// updatableNow: the ok lamp and the MQTT-only lamp (its language is chosen in the preview, #686). The offline and the
// busy lamp are blocked, the unknown hardware needs a build named first, and the current one is not older.
func TestFirmwareCountEqualsThePickerPreselection(t *testing.T) {
	e := countEnv(t)
	_, fwBody := e.do(t, "GET", "/firmware?release=16.1.0", "operator", nil)
	card := fwSection(t, fwBody, "release")
	m := regexp.MustCompile(`Update (\d+) devices?…`).FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("no Update N devices button on the Firmware page:\n%s", card)
	}
	_, pick := e.do(t, "GET", "/updates/new?release=16.1.0", "operator", nil)
	var got []string
	for _, c := range checkedBox.FindAllStringSubmatch(pick, -1) {
		got = append(got, c[1])
	}
	slices.Sort(got)
	if want := []string{"1", "5"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the picker preselects devices %v, want %v", got, want)
	}
	if m[1] != "2" {
		t.Errorf("the Firmware page says %s devices, the picker preselects %d", m[1], len(got))
	}
}

// Why: eight greyed-out rows among forty are a puzzle ("why can I not pick them?"). The picker says it once, above
// the list, with the count per reason; the reasons are the ones of the rows (updateBlocks), so the line cannot drift
// from what the rows say.
func TestPickerSumsUpWhatCannotBeUpdated(t *testing.T) {
	e := countEnv(t)
	_, body := e.do(t, "GET", "/updates/new?release=16.1.0", "operator", nil)
	if want := "2 can't be updated: 1 In a running job, 1 Offline"; !strings.Contains(html.UnescapeString(visibleText(body)), want) {
		t.Errorf("want %q in the picker:\n%s", want, tail(html.UnescapeString(visibleText(body))))
	}
	if strings.Contains(html.UnescapeString(visibleText(countEnvAllFine(t))), "can't be updated") {
		t.Error("a fleet where every device can be updated has nothing to sum up")
	}
}

// Why: the summary is a comma list of short reasons. An API-off device's block reason is two sentences with the fix; in
// the list it read as "…, 1 HTTP API off (SetOption128 0). Add the device by its own IP … advised then." The row already
// carries the fix, so the summary names the state only.
func TestBlockedGroupKeepsTheSummaryShort(t *testing.T) {
	if got := blockedGroup(reasonAPIOff); got != apiOffName {
		t.Errorf("blockedGroup(reasonAPIOff) = %q, want %q", got, apiOffName)
	}
	sum := cannotUpdateSummary(map[string]int{blockedGroup(reasonAPIOff): 1, "Offline": 2})
	if want := "3 can't be updated: 2 Offline, 1 " + apiOffName; sum != want {
		t.Errorf("summary = %q, want %q", sum, want)
	}
	if strings.Contains(sum, "Referer") {
		t.Errorf("the fix text belongs on the row, not in the summary: %q", sum)
	}
}

// tail is the end of a page's text, where the picker and its summary are: enough to read in a failure message.
func tail(s string) string {
	return s[max(0, len(s)-700):]
}

func countEnvAllFine(t *testing.T) string {
	t.Helper()
	devs, _, _ := countFleet()
	fw := &fakeMgrFW{releases: baseRelease()}
	e := setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts = fw, fw
		d.Inventory = newInv(devs[0], devs[5])
		d.Health = fakeHealth{1: {DeviceID: 1, State: model.HealthOnline, LastSeen: time.Now()}, 6: {DeviceID: 6, State: model.HealthOnline, LastSeen: time.Now()}}
		d.Jobs = &fakeJobs{}
		d.OTA = &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	})
	_, body := e.do(t, "GET", "/updates/new?release=16.1.0", "operator", nil)
	return body
}

// Why: a device that never answered said "Never answered" and then "Unknown" on the row, the same thing twice
// (A4-027); its status word is the reason, so the reason is printed once.
func TestNeverAnsweredRowSaysItOnce(t *testing.T) {
	fw := &fakeMgrFW{releases: baseRelease()}
	e := setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts = fw, fw
		d.Inventory = newInv(model.Device{ID: 1, Name: "ghost", Address: "10.0.2.1"})
		d.Health = fakeHealth{}
		d.Jobs = &fakeJobs{}
		d.OTA = &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	})
	_, body := e.do(t, "GET", "/updates/new?release=16.1.0", "operator", nil)
	row := between(body, `class="upd-pick-row"`, "</label>")
	text := visibleText(row)
	if !strings.Contains(text, "Never answered") || strings.Contains(text, "Unknown") {
		t.Errorf("the row says it twice or not at all: %q", text)
	}
}

// Why: the unit that decides what "can be updated" means, in one place. Position, the block and the build each
// remove a device; a missing language does not (the preview asks for it), unknown hardware does.
func TestUpdatableNow(t *testing.T) {
	below := firmware.DeviceNeed{Position: firmware.PosBelow}
	for name, tc := range map[string]struct {
		n       firmware.DeviceNeed
		blocked string
		want    bool
	}{
		"older and free":      {below, "", true},
		"older but offline":   {below, "Offline", false},
		"current":             {firmware.DeviceNeed{Position: firmware.PosAt}, "", false},
		"newer":               {firmware.DeviceNeed{Position: firmware.PosAbove}, "", false},
		"version unknown":     {firmware.DeviceNeed{Position: firmware.PosUnknown}, "", false},
		"unknown hardware":    {firmware.DeviceNeed{Position: firmware.PosBelow, Skip: "no build can be chosen: x"}, "", false},
		"excluded from OTA":   {firmware.DeviceNeed{Position: firmware.PosBelow, Skip: "excluded from OTA"}, "", false},
		"language to choose":  {firmware.DeviceNeed{Position: firmware.PosBelow, Skip: "language choice needed", NeedsChoice: true}, "", true},
		"language and a busy": {firmware.DeviceNeed{Position: firmware.PosBelow, Skip: "language choice needed", NeedsChoice: true}, "In a running job", false},
	} {
		if got := updatableNow(tc.n, tc.blocked); got != tc.want {
			t.Errorf("%s: updatableNow = %v, want %v", name, got, tc.want)
		}
	}
}
