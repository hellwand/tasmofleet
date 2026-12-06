package web

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/settings"
)

// #1328: a device on its safeboot image (ESP32) or the minimal firmware (ESP8266) answers almost every command with
// "Unknown". The device page must say so and grey out what cannot work there, instead of failing after the click
// with "The settings could not be read". The fact is Deps.FirmwareVariant (the app's overlay of what an INFO1 or the
// health poll showed), not the stored Identity.Variant: that one stays regular for a device already in the inventory
// (#558), so every test here stores "tasmota" and lets the lookup say what the device runs.

// safebootEnv is device 1 with every tab the page can have (Settings, Console, Backups, Changes, Replace), a policy
// whose one rule the device cannot answer, relays, and a settings snapshot remembered from before it went into
// safeboot. The STORED variant is "tasmota"; running is what FirmwareVariant answers and can be changed while the
// test runs ("safeboot", "minimal" or "tasmota").
func safebootEnv(t *testing.T, running string) (*env, *fakeSettings, *atomic.Value) {
	t.Helper()
	var now atomic.Value
	now.Store(running)
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300"}, last: &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: time.Now().Add(-time.Hour)}}
	rule := policy.Rule{ID: "r1", Name: "Telemetry", Command: "TelePeriod", Want: "300"}
	rep := PolicyReport{
		Rules:    []policy.Rule{rule},
		Devices:  []model.Device{{ID: 1, Name: "kitchen"}},
		Outcomes: []policy.Outcome{{DeviceID: 1, RuleIndex: 0, RuleID: "r1", Kind: policy.OutcomeUnknown}}, // what policy.Outcomes says of a limited device
	}
	e := setupWith(t, func(d *Deps) {
		d.Settings = fs
		d.DeviceCmd = &fakeCmd{reply: `{}`, state: "ON"}
		d.Backups = &adminBackups{}
		d.Restore = &replRestore{}
		d.Policy = &fakePolicy{rep: rep}
		d.OTA, d.Firmware = &fakeOTA{}, &fakeFW{} // Updates are on: the banner links the wizard
		d.FirmwareVariant = func(model.Device) string { return now.Load().(string) }
	})
	e.inv.mu.Lock()
	dev := e.inv.devs[1]
	dev.Identity.Variant = "tasmota"
	e.inv.devs[1] = dev
	e.inv.mu.Unlock()
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, LastSeen: time.Now(), SeenHTTP: time.Now(), Power: map[string]string{"POWER": "ON"}}
	return e, fs, &now
}

// tabOf is the tab row entry for label: its opening tag and whether the tab is a link.
func tabOf(t *testing.T, page, label string) (tag string, link bool) {
	t.Helper()
	m := regexp.MustCompile(`<(a|span) class="utab"[^>]*>` + regexp.QuoteMeta(label) + `(?: <span|</)`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no tab %q in\n%s", label, deviceHeaderOf(page))
	}
	return m[0], m[1] == "a"
}

// Why (#1328): the page offered Settings, Changes and Back up on a device that cannot do any of them, and each ended
// in a failure after the click. A person must see, before clicking, that the device runs its recovery firmware, why
// those are off, and that Restart, the Console and Replace (which never contacts the old device) still work. The two
// variants say different things: a restart from TasmoFleet (Restart 1) starts safeboot again, Restart in the device's own web UI
// switches back to the normal firmware if it is intact (#1613: a person stuck in safeboot must learn the way back that
// needs no upload, and what to do when it fails), and minimal is the first step of an
// update that brings the normal firmware back; neither text may claim the relays are inactive, because they keep their
// PowerOnState (docs/research/tasmota-minimal-and-ota.md).
func TestADeviceOnLimitedFirmwareIsSaidAndWhatCannotWorkThereIsGreyed(t *testing.T) {
	for _, c := range []struct {
		running, badge, banner string
		limited                bool
	}{
		{"safeboot", "Safeboot", "Restarting from TasmoFleet starts safeboot again. Restart in the device's own web UI switches back to the normal firmware if it is intact; otherwise a firmware upload or an update brings it back.", true},
		{"minimal", "Minimal firmware", "It is the first step of a two-step update; finishing the update brings the normal firmware back.", true},
		{"tasmota", "", "", false},
	} {
		t.Run(c.running, func(t *testing.T) {
			e, _, _ := safebootEnv(t, c.running)
			_, page := e.do(t, "GET", "/devices/1", "admin", nil)
			head := deviceHeaderOf(page)
			why := "Not available while the device runs " + c.running + " firmware"
			if c.limited {
				if !regexp.MustCompile(`class="bdg t-warn[^"]*"[^>]*>(?:<[^>]*>)*` + c.badge + `<`).MatchString(head) {
					t.Errorf("no warn badge %q in the header:\n%s", c.badge, head)
				}
				body := visibleText(page)
				if !strings.Contains(body, "This device runs its "+c.running+" firmware.") || !strings.Contains(html.UnescapeString(body), c.banner) { // the page escapes the apostrophe
					t.Errorf("the overview lacks the banner for %s:\n%s", c.running, body)
				}
				if strings.Contains(body, "relays are not active") || strings.Contains(body, "Relays, ") {
					t.Errorf("the banner says the relays are inactive; they keep their PowerOnState:\n%s", body)
				}
				if link := sliceBetween(page, `id="dev-limited"`, "</div></div>"); !strings.Contains(link, `href="/tf/updates/new?id=1"`) {
					t.Errorf("the banner does not link the update wizard: %s", link)
				}
				// Back up names its reason in the line the button points at, not only in a title
				if bu := buttonTag(page, "Back up"); !blockedButton(bu) {
					t.Errorf("Back up is not blocked: %s", bu)
				}
				if line := elementText(page, "devhd-why", "</p>"); !strings.Contains(line, "Back up: "+why) {
					t.Errorf("the reason line of Back up is %q, want it to say %q", line, why)
				}
				for _, tab := range []string{"Settings", "Changes"} {
					tag, link := tabOf(t, page, tab)
					if link || !strings.Contains(tag, `aria-disabled="true"`) || !strings.Contains(tag, `title="`+why+`"`) {
						t.Errorf("tab %q is not disabled with the reason %q: %s", tab, why, tag)
					}
				}
				if sw := sliceBetween(page, `class="pwr devrelay-sw"`, "</button>"); !strings.Contains(sw, "disabled") || !strings.Contains(sw, "this firmware does not take switch commands from TasmoFleet") {
					t.Errorf("the relay switch is not disabled with the reason: %s", sw)
				}
				if v := tileValue(t, page, "policy"); !strings.Contains(v, "Not read") || !strings.Contains(v, "runs "+c.running+" firmware") {
					t.Errorf("the Policy tile says %q, want it to say why no rule was read", v)
				}
				// the version is what was read from the normal firmware: no suffix is invented for it
				if text := visibleText(head); strings.Contains(text, "("+c.running+")") {
					t.Errorf("the version carries a suffix that was never read: %s", text)
				}
			} else {
				if text := visibleText(head); strings.Contains(text, "Safeboot") || strings.Contains(text, "Minimal firmware") {
					t.Errorf("a regular device carries a limited-firmware mark: %s", text)
				}
				if strings.Contains(visibleText(page), "This device runs its") || strings.Contains(page, "Not available while the device runs") {
					t.Error("the banner or a reason is still on the page of a regular device")
				}
				if bu := buttonTag(page, "Back up"); blockedButton(bu) {
					t.Errorf("Back up is blocked on a regular device: %s", bu)
				}
				for _, tab := range []string{"Settings", "Changes"} {
					if tag, link := tabOf(t, page, tab); !link {
						t.Errorf("tab %q is disabled on a regular device: %s", tab, tag)
					}
				}
			}
			// Replace, the Console and Backups stay: Replace never contacts the old device and takes its newest backup,
			// and a device stuck in safeboot is a typical candidate; Restart and the Console are how a recovery starts
			for _, tab := range []string{"Console", "Backups", "Replace device"} {
				if tag, link := tabOf(t, page, tab); !link || strings.Contains(tag, "aria-disabled") {
					t.Errorf("the %s tab must stay a link: %s", tab, tag)
				}
			}
			if rb := buttonTag(page, "Restart"); rb != "" || !strings.Contains(page, ">Restart</a>") {
				t.Errorf("Restart must stay a usable link (a blocked one is a button): %s", rb)
			}
		})
	}
}

// Why (#1328): the stored Identity.Variant of a device in the inventory stays regular while it sits in safeboot, because
// an identity read from limited firmware is never stored (#558). The page must follow what the app has seen NOW, in
// both directions and without a change of the stored row: a device that boots into safeboot gains the marks, one that
// leaves it loses them (the live refresh renders the same builders), and a device that is offline AND in safeboot is
// first of all offline: its reasons keep the real cause.
func TestTheMarksFollowWhatTheDeviceRunsNowAndComeBack(t *testing.T) {
	e, _, running := safebootEnv(t, "safeboot")
	_, page := e.do(t, "GET", "/devices/1", "admin", nil)
	_, live := e.do(t, "GET", "/devices/1/live", "admin", nil)
	if !strings.Contains(deviceHeaderOf(page), ">Safeboot<") || !strings.Contains(visibleText(live), "This device runs its safeboot firmware.") {
		t.Fatalf("a device in safeboot lacks the badge or the banner (stored variant is regular)")
	}
	running.Store("tasmota") // an INFO1 of a regular build arrived
	_, page = e.do(t, "GET", "/devices/1", "admin", nil)
	_, live = e.do(t, "GET", "/devices/1/live", "admin", nil)
	if strings.Contains(deviceHeaderOf(page), "Safeboot") || strings.Contains(visibleText(live), "safeboot firmware") || strings.Contains(live, "Not available while the device runs") {
		t.Errorf("the marks stay after the device runs regular firmware again:\n%s", visibleText(live))
	}
	if tag, link := tabOf(t, page, "Settings"); !link {
		t.Errorf("Settings stays disabled after the device is regular again: %s", tag)
	}
	if bu := buttonTag(page, "Back up"); blockedButton(bu) {
		t.Errorf("Back up stays blocked after the device is regular again: %s", bu)
	}
	if sw := sliceBetween(page, `class="pwr devrelay-sw"`, "</button>"); strings.Contains(sw, "disabled") {
		t.Errorf("the relay switch stays disabled: %s", sw)
	}

	running.Store("safeboot")
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOffline, LastSeen: time.Now().Add(-time.Hour), Since: time.Now().Add(-time.Hour)}
	_, page = e.do(t, "GET", "/devices/1", "admin", nil)
	if tag, _ := tabOf(t, page, "Settings"); !strings.Contains(tag, `title="`+reasonOffline+`"`) {
		t.Errorf("an offline device's Settings tab names the offline reason: %s", tag)
	}
	if strings.Contains(sliceBetween(page, `id="devhd-slot"`, "</div>"), "safeboot") {
		t.Error("the offline banner was replaced by the firmware reason")
	}
	if bu := buttonTag(page, "Back up"); describedBy(bu) != "devhd-off" {
		t.Errorf("Back up does not point at the offline banner: %s", bu)
	}
	if head := deviceHeaderOf(page); !strings.Contains(head, ">Safeboot<") {
		t.Errorf("an offline device in safeboot loses its badge:\n%s", head)
	}
}

// Why (#1328): a greyed tab is a hint, not a lock. A bookmark, a history entry or a crafted request still reaches the
// URL, and the failing live read ("The settings could not be read") is exactly what the person was meant not to see.
// Nothing is read from, and nothing is written to, a device that answers none of the commands. The read and apply
// counts are the evidence: the fake would answer a read.
func TestSettingsOfADeviceOnLimitedFirmwareAreNeitherReadNorWritten(t *testing.T) {
	for _, variant := range []string{"safeboot", "minimal"} {
		t.Run(variant, func(t *testing.T) {
			e, fs, _ := safebootEnv(t, variant)
			form := url.Values{"csrf": {"tok"}, "TelePeriod": {"60"}, "orig.TelePeriod": {"300"}}
			for _, c := range []struct{ name, method, path, nothing string }{
				{"tab with a remembered reading", "GET", "/devices/1/settings", "Nothing was read."},
				{"live form", "GET", "/devices/1/settings/form", "Nothing was read."},
				{"save", "POST", "/devices/1/settings", "Nothing was written."},
			} {
				var f url.Values
				if c.method == "POST" {
					f = form
				}
				resp, body := e.do(t, c.method, c.path, "admin", f)
				if resp.StatusCode != 409 || !strings.Contains(visibleText(body), "runs "+variant+" firmware") {
					t.Errorf("%s: %d, want 409 naming the firmware:\n%s", c.name, resp.StatusCode, visibleText(body))
				}
				if strings.Contains(body, "settings/form") {
					t.Errorf("%s: the page still fetches the live form", c.name)
				}
				// The whole text stands in one place (#1465, #1476): the closing sentence is what tells a person the way
				// on, and the link back to the device (under the base path, here /tf) is the way itself. The function
				// is pinned to the sentence, so a dropped or swapped piece fails here and not on a person's screen.
				want := "The device runs " + variant + " firmware, which cannot read or change settings. " + c.nothing +
					" Its settings can be changed once the normal firmware is back."
				if got := msgSettingsLimited(variant, c.nothing); got != want {
					t.Errorf("%s: msgSettingsLimited = %q, want %q", c.name, got, want)
				}
				if !strings.Contains(visibleText(body), want) {
					t.Errorf("%s: the page does not say the whole sentence %q:\n%s", c.name, want, visibleText(body))
				}
				if !regexp.MustCompile(`<a [^>]*href="/tf/devices/1"[^>]*>Back to kitchen</a>`).MatchString(body) {
					t.Errorf("%s: no link back to the device:\n%s", c.name, body)
				}
			}
			// no remembered reading: the loading state would fetch the form at once
			fs.mu.Lock()
			fs.last = nil
			fs.mu.Unlock()
			if resp, body := e.do(t, "GET", "/devices/1/settings", "admin", nil); resp.StatusCode != 409 || strings.Contains(body, "settings/form") {
				t.Errorf("tab without a reading: %d, fetches the form: %v", resp.StatusCode, strings.Contains(body, "settings/form"))
			}
			if n := fs.reads.Load(); n != 0 {
				t.Errorf("the device was read %d times", n)
			}
			if len(fs.applyIn) != 0 {
				t.Errorf("a change was sent to the device: %v", fs.applyIn)
			}
		})
	}
	// the same URLs work again once the device runs regular firmware (the check is not just "always refuse")
	e, fs, _ := safebootEnv(t, "tasmota")
	if resp, _ := e.do(t, "GET", "/devices/1/settings/form", "admin", nil); resp.StatusCode != 200 || fs.reads.Load() != 1 {
		t.Errorf("a regular device: form %d, reads %d, want 200 and one read", resp.StatusCode, fs.reads.Load())
	}
	if resp, _ := e.do(t, "POST", "/devices/1/settings", "admin", url.Values{"csrf": {"tok"}, "TelePeriod": {"60"}, "orig.TelePeriod": {"300"}}); resp.StatusCode != 200 || len(fs.applyIn) != 1 {
		t.Errorf("a regular device: save %d, applied %v", resp.StatusCode, fs.applyIn)
	}
}

// Why (#1328): the Backups tab offered a backup of a device whose backup is refused (#558); the person learned it only
// after the click. The header's Back up is blocked on this tab too and the empty tab says why nothing can be taken now;
// the Console says why so few commands work.
func TestBackupsAndConsolePagesSayWhatLimitedFirmwareMeans(t *testing.T) {
	e, _, _ := safebootEnv(t, "safeboot")
	_, page := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if bu := buttonTag(page, "Back up"); !blockedButton(bu) {
		t.Errorf("the header's Back up is not blocked on the Backups tab: %q", bu)
	}
	if text := visibleText(page); !strings.Contains(text, "Can’t back up yet Not available while the device runs safeboot firmware") {
		t.Errorf("the Backups page does not say why:\n%s", text)
	}
	_, console := e.do(t, "GET", "/devices/1/console", "admin", nil)
	if text := visibleText(console); !strings.Contains(text, "Safeboot knows only a few commands.") {
		t.Errorf("the Console has no hint:\n%s", text)
	}
	e, _, _ = safebootEnv(t, "tasmota")
	_, console = e.do(t, "GET", "/devices/1/console", "admin", nil)
	if strings.Contains(visibleText(console), "knows only a few commands") {
		t.Error("the hint is on the Console of a regular device")
	}
	_, page = e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if strings.Contains(visibleText(page), "Can’t back up yet") || blockedButton(buttonTag(page, "Back up")) {
		t.Error("Back up is blocked on a regular device")
	}
}

// Why (#1328): the Changes page of a device offers "Back up now" beside the comparison. The comparison can still be on
// the page for a device that went into safeboot since (the read is kept for a throttle interval), and the button would
// fail with the same refusal as the header's Back up. It goes with the firmware, and is back when the device is regular.
func TestTheChangesPageOffersNoBackupNowOnLimitedFirmware(t *testing.T) {
	for _, c := range []struct {
		running string
		offered bool
	}{{"safeboot", false}, {"minimal", false}, {"tasmota", true}} {
		bk := &diffBackups{files: map[model.BackupID][]byte{2: []byte(`{"Status1":{"StatusPRM":{"Uptime":"1T00:00:00"}}}`)},
			live: []byte(`{"Status1":{"StatusPRM":{"Uptime":"9T00:00:00"}}}`)}
		bk.list = []model.Backup{{ID: 2, DeviceID: 1, Kind: model.BackupSnapshot, TakenAt: time.Now().Add(-time.Hour), Version: "16.0.0"}}
		e := setupWith(t, func(d *Deps) {
			d.Backups = bk
			d.FirmwareVariant = func(model.Device) string { return c.running }
		})
		resp, body := e.do(t, "GET", "/devices/1/drift", "operator", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: drift %d\n%s", c.running, resp.StatusCode, visibleText(body))
		}
		if got := strings.Contains(visibleText(body), "Back up now"); got != c.offered {
			t.Errorf("%s: Back up now offered = %v, want %v:\n%s", c.running, got, c.offered, visibleText(body))
		}
	}
}

// Why (#1328): without the lookup (a web.Deps built without the app) the stored variant stands, so an inventory row
// that does say safeboot (a probe stored it) is still shown as limited.
func TestWithoutTheLookupTheStoredVariantDecides(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Settings = &fakeSettings{values: map[string]string{}}; d.Backups = &adminBackups{} })
	e.inv.mu.Lock()
	dev := e.inv.devs[1]
	dev.Identity.Variant = "safeboot"
	e.inv.devs[1] = dev
	e.inv.mu.Unlock()
	_, page := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(deviceHeaderOf(page), ">Safeboot<") {
		t.Errorf("a stored safeboot variant is not shown without the lookup:\n%s", deviceHeaderOf(page))
	}
}
