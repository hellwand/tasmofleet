package firmware

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

func dev(id int, name string, id2 model.Identity) model.Device {
	return model.Device{ID: model.DeviceID(id), Name: name, Identity: id2}
}

// Why: Prefetch downloads exactly what the fleet needs. A mixed fleet is the
// real case: the ESP8266 needs its build AND tasmota-minimal (the staged path),
// ESP32 and ESP32-C3 need their own chip builds and nothing else, and a device
// that cannot be updated must not drag a download in.
func TestFleetNeedsMixedFleet(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{
		"tasmota.bin.gz", "tasmota-sensors.bin.gz", "tasmota-minimal.bin.gz", "tasmota32.bin", "tasmota32c3.bin", "tasmota32s3.bin",
	}}
	devs := []model.Device{
		dev(1, "lamp-1m", model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "16.0.0", Variant: "tasmota", ProgramFlashSizeKB: 1024}),
		dev(2, "dimmer", model.Identity{LanguageKnown: true, Family: model.ChipESP32, Version: "16.1.0", Variant: "tasmota"}),
		dev(3, "c3-node", model.Identity{LanguageKnown: true, Family: model.ChipESP32C3, Version: "16.2.0", Variant: "tasmota", Image: "tasmota32c3"}),
		dev(4, "plug-sensors", model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "15.0.0", Variant: "sensors"}),
		dev(5, "mystery", model.Identity{}),
		dev(6, "excluded", model.Identity{LanguageKnown: true, Family: model.ChipESP32S3, Version: "15.0.0", Variant: "tasmota", Image: "tasmota32s3"}),
		dev(7, "stuck-minimal", model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "16.0.0", Variant: "minimal"}),
	}
	devs[5].OTAExcluded = true

	n := FleetNeeds(rel, devs)

	want := []string{"tasmota-minimal.bin.gz", "tasmota-sensors.bin.gz", "tasmota.bin.gz", "tasmota32.bin", "tasmota32c3.bin"}
	if !slices.Equal(n.Files, want) {
		t.Fatalf("files = %v, want %v", n.Files, want)
	}
	if len(n.Missing) != 0 {
		t.Errorf("missing = %v", n.Missing)
	}
	byName := map[string]DeviceNeed{}
	for _, d := range n.Devices {
		byName[d.Name] = d
	}
	if got := byName["lamp-1m"].Files; !slices.Equal(got, []string{"tasmota.bin.gz", "tasmota-minimal.bin.gz"}) {
		t.Errorf("1 MB ESP8266 files = %v", got)
	}
	if got := byName["plug-sensors"].Files; !slices.Equal(got, []string{"tasmota-sensors.bin.gz", "tasmota-minimal.bin.gz"}) {
		t.Errorf("variant must be kept: %v", got)
	}
	if got := byName["dimmer"].Files; !slices.Equal(got, []string{"tasmota32.bin"}) {
		t.Errorf("ESP32 files = %v (no minimal image on ESP32)", got)
	}
	if got := byName["c3-node"].Files; !slices.Equal(got, []string{"tasmota32c3.bin"}) {
		t.Errorf("C3 files = %v", got)
	}
	if got := byName["stuck-minimal"].Files; !slices.Equal(got, []string{"tasmota.bin.gz", "tasmota-minimal.bin.gz"}) {
		t.Errorf("a device stuck on minimal gets the standard build: %v", got)
	}
	if d := byName["mystery"]; len(d.Files) != 0 || d.Skip == "" || d.Position != PosUnknown {
		t.Errorf("unknown hardware must be skipped with a reason: %+v", d)
	}
	if d := byName["excluded"]; len(d.Files) != 0 || !strings.Contains(d.Skip, "excluded") {
		t.Errorf("excluded device: %+v", d)
	}
	for name, pos := range map[string]Position{"lamp-1m": PosBelow, "dimmer": PosAt, "c3-node": PosAbove, "mystery": PosUnknown} {
		if byName[name].Position != pos {
			t.Errorf("%s position = %s, want %s", name, byName[name].Position, pos)
		}
	}
	if used := n.UsedBy("tasmota-minimal.bin.gz"); len(used) != 3 {
		t.Errorf("minimal used by %d devices, want 3 ESP8266", len(used))
	}
}

// Why (#85 review H1): a device in safeboot is sent "tasmota" by default. On ESP32-S2 that default
// cannot be resolved to a build (s2 and s2cdc report the same name), so the device is skipped
// instead of prefetching a build that may not be its own; ESP32-P4 gets the build of its chip
// revision.
func TestFleetNeedsSafebootTwoBuildChips(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{"tasmota32s2.bin", "tasmota32s2cdc.bin", "tasmota32p4.bin", "tasmota32p4r3.bin"}}
	devs := []model.Device{
		dev(1, "s2-safeboot", model.Identity{LanguageKnown: true, Family: model.ChipESP32S2, Hardware: "ESP32-S2 v0.0", Version: "16.0.0", Image: "release-safeboot", Variant: "safeboot"}),
		dev(2, "p4-safeboot", model.Identity{LanguageKnown: true, Family: model.ChipESP32P4, Hardware: "ESP32-P4 v3.1", Version: "16.0.0", Image: "release-safeboot", Variant: "safeboot"}),
	}
	n := FleetNeeds(rel, devs)
	if !slices.Equal(n.Files, []string{"tasmota32p4r3.bin"}) {
		t.Fatalf("files = %v, want only the P4 r3 build", n.Files)
	}
	for _, d := range n.Devices {
		if d.Name == "s2-safeboot" && (len(d.Files) != 0 || d.Skip == "") {
			t.Errorf("S2 in safeboot must be skipped with a reason: %+v", d)
		}
	}
}

// Why: a release that does not offer a file the fleet needs must be visible,
// not silently counted as "covered".
func TestFleetNeedsReportsFilesTheReleaseLacks(t *testing.T) {
	rel := Release{Version: "15.0.0", Files: []string{"tasmota.bin.gz"}}
	n := FleetNeeds(rel, []model.Device{
		dev(1, "a", model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "14.0.0", Variant: "tasmota"}),
	})
	if !slices.Equal(n.Files, []string{"tasmota.bin.gz"}) || !slices.Equal(n.Missing, []string{"tasmota-minimal.bin.gz"}) {
		t.Fatalf("files %v missing %v", n.Files, n.Missing)
	}
}

// Why: the device list and the firmware page must agree on "update available".
func TestUpdateAvailable(t *testing.T) {
	rels := []Release{{Version: "15.3.0"}, {Version: "16.0.0"}, {Version: "9.5.0"}}
	latest := Latest(rels)
	if latest != "16.0.0" {
		t.Fatalf("latest = %s (numeric, not lexical)", latest)
	}
	for v, want := range map[string]bool{"15.3.0": true, "9.5.0": true, "16.0.0": false, "16.1.0": false, "": false} {
		if got := UpdateAvailable(latest, model.Identity{Version: v}); got != want {
			t.Errorf("UpdateAvailable(%q) = %v", v, got)
		}
	}
	if UpdateAvailable("", model.Identity{Version: "1.0.0"}) {
		t.Error("no index, no update")
	}
}

// Why: a device whose language build was never read from its page (MQTT only) could need the plain or
// a language file, so the fleet lists none for it and says what is missing instead of guessing. A
// device where no language build exists (a C3) is not held up by that.
func TestFleetNeedsSkipsAnUnreadLanguageWithAReadableReason(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{"tasmota.bin.gz", "tasmota-minimal.bin.gz", "tasmota32c3.bin"}}
	devs := []model.Device{
		dev(1, "mqtt-lamp", model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Image: "release-tasmota", Variant: "tasmota"}),
		dev(2, "mqtt-c3", model.Identity{Family: model.ChipESP32C3, Version: "16.0.0", Image: "release-tasmota32c3", Variant: "tasmota"}),
	}
	n := FleetNeeds(rel, devs)
	got := map[string]DeviceNeed{}
	for _, d := range n.Devices {
		got[d.Name] = d
	}
	if s := got["mqtt-lamp"].Skip; s != "language choice needed" || len(got["mqtt-lamp"].Files) != 0 {
		t.Errorf("unread language: skip %q files %v", s, got["mqtt-lamp"].Files)
	}
	if got["mqtt-c3"].Skip != "" || !slices.Equal(got["mqtt-c3"].Files, []string{"tasmota32c3.bin"}) {
		t.Errorf("c3 needs no page: skip %q files %v", got["mqtt-c3"].Skip, got["mqtt-c3"].Files)
	}
}

// Why (#1146): the update picker and the Firmware page count the devices an update takes. A device that only lacks its
// language build, or the build of an ESP32-S2, is one the preview asks about (#686), unlike unknown hardware, where
// nothing can be chosen until a build is named; all have a Skip text, so the flag is what tells them apart (a string
// compare in the web package would be a second copy of this wording).
func TestFleetNeedsFlagsOnlyTheChoicesThePreviewAsks(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{"tasmota.bin.gz", "tasmota-minimal.bin.gz"}}
	devs := []model.Device{
		dev(1, "mqtt-lamp", model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Image: "release-tasmota", Variant: "tasmota"}),
		dev(2, "mystery", model.Identity{Family: model.ChipUnknown, Version: "16.0.0"}),
		dev(4, "s2", model.Identity{Family: model.ChipESP32S2, Version: "16.0.0", Image: "release-tasmota32", Variant: "tasmota", LanguageKnown: true}),
		dev(3, "known", model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "16.0.0", Image: "release-tasmota", Variant: "tasmota"}),
	}
	got := map[string]DeviceNeed{}
	for _, d := range FleetNeeds(rel, devs).Devices {
		got[d.Name] = d
	}
	if !got["mqtt-lamp"].NeedsChoice {
		t.Errorf("an unread language is a choice the preview resolves: %+v", got["mqtt-lamp"])
	}
	if got["mystery"].Skip == "" || got["mystery"].NeedsChoice {
		t.Errorf("unknown hardware is a dead end, not a language choice: %+v", got["mystery"])
	}
	if !got["s2"].NeedsChoice {
		t.Errorf("the two builds of an S2 are a choice the preview resolves: %+v", got["s2"])
	}
	if got["known"].Skip != "" || got["known"].NeedsChoice {
		t.Errorf("a device with a build needs no choice: %+v", got["known"])
	}
}

// Why (#1572): the Firmware page names every device that needs no file with the reason. A device on a custom or
// unrecognised build is one TasmoFleet only replaces when asked, and the page must say that in a sentence, not print
// the wrapped fwselect refusal ("select: device runs "unknown": fwselect: ..."). It stays no choice the preview
// resolves on its own (NeedsChoice false): the build override is a step of its own.
func TestFleetNeedsSaysPlainlyThatACustomBuildIsOnlyReplacedOnRequest(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{"tasmota32.bin"}}
	custom := dev(1, "office-monitor", model.Identity{LanguageKnown: true, Family: model.ChipESP32, Version: "16.0.0", Image: "tasmota32-gate0540b", Variant: "unknown"})
	got := FleetNeeds(rel, []model.Device{custom}).Devices[0]
	if got.Skip != ErrCustomFirmware.Error() || len(got.Files) != 0 || got.NeedsChoice {
		t.Errorf("a custom build: skip %q files %v needs choice %v, want %q, no files, no choice", got.Skip, got.Files, got.NeedsChoice, ErrCustomFirmware.Error())
	}
	for _, internal := range []string{"fwselect", "select:", `"unknown"`, "variant change"} {
		if strings.Contains(got.Skip, internal) {
			t.Errorf("the reason %q shows the internal text %q", got.Skip, internal)
		}
	}
}

// Why (#1593): the Firmware page prints Skip after the device name, so it must be a plain clause for every refusal
// Select can give a device, never the wrapped internal text ("no build can be chosen: select: ...: fwselect: ...").
// The build choice of an ESP32-S2 wraps ErrUnknownHardware, so it must be told apart from truly unknown hardware: the
// person is asked to choose a build there, and "unknown hardware" would send them looking for a fault that is none.
// Equally, a device TasmoFleet never read (silent, or behind a wrong password) must not be said to have hardware it
// cannot match: nothing was looked at, and the fix is reachability or credentials.
func TestFleetNeedsSaysEveryRefusalInAPlainClause(t *testing.T) {
	rel := Release{Version: "16.1.0", Files: []string{"tasmota.bin.gz", "tasmota32.bin", "tasmota32c3.bin"}}
	cases := []struct {
		name string
		id   model.Identity
		want string // a word of the clause that belongs to this refusal only
	}{
		{"never-probed", model.Identity{Family: model.ChipUnknown, Version: "16.0.0"}, "has not been read yet"},
		{"p4-out-of-range", model.Identity{Family: model.ChipESP32P4, Hardware: "ESP32-P4 v2.0", Version: "16.0.0", Image: "release-tasmota32", Variant: "tasmota", LanguageKnown: true}, "cannot match"},
		{"s2-without-build", model.Identity{Family: model.ChipESP32S2, Version: "16.0.0", Image: "release-tasmota32", Variant: "tasmota", LanguageKnown: true}, "build chosen"},
		{"language-unread", model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Image: "release-tasmota", Variant: "tasmota"}, "language choice"},
		{"custom-build", model.Identity{Family: model.ChipESP32, Version: "16.0.0", Image: "tasmota32-gate0540b", Variant: "unknown", LanguageKnown: true}, "custom or unrecognised"},
		{"language-build-in-use", model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Image: "release-tasmota", Variant: "tasmota", Language: "EN", LanguageKnown: true}, "different build"},
		{"variant-not-built", model.Identity{Family: model.ChipESP32C3, Version: "16.0.0", Image: "release-sensors", Variant: "sensors", LanguageKnown: true}, "does not build"},
	}
	seen := map[string]string{}
	for _, c := range cases {
		got := FleetNeeds(rel, []model.Device{dev(1, c.name, c.id)}).Devices[0]
		if len(got.Files) != 0 || got.Skip == "" {
			t.Errorf("%s: skip %q files %v, want a refusal with a reason", c.name, got.Skip, got.Files)
			continue
		}
		for _, internal := range []string{"fwselect:", "select:", "no build can be chosen", "refusing to guess", `"`} {
			if strings.Contains(got.Skip, internal) {
				t.Errorf("%s: the reason %q shows the internal text %q", c.name, got.Skip, internal)
			}
		}
		if !strings.Contains(got.Skip, c.want) {
			t.Errorf("%s: the reason %q does not say %q", c.name, got.Skip, c.want)
		}
		seen[c.name] = got.Skip
	}
	if seen["never-probed"] == seen["p4-out-of-range"] {
		t.Errorf("a device never read and one whose hardware is known but unmatched share the reason %q: the first needs its reachability or credentials looked at, the second is a hardware limit", seen["never-probed"])
	}
	if s := seen["s2-without-build"]; strings.Contains(strings.ToLower(s), "hardware") {
		t.Errorf("the S2 build choice reads as a hardware fault: %q", s)
	}
}

// Why: an error this package does not know must not leak its text to the page; the fallback is the guard for a refusal
// that fwselect gains later.
func TestSkipReasonKeepsTheTextOfAnUnknownErrorOffThePage(t *testing.T) {
	got := skipReason(fmt.Errorf("select: something new: %w", errors.New("fwselect: brand new refusal")))
	if got != skipFallback || strings.Contains(got, "fwselect") || strings.Contains(got, "select:") {
		t.Errorf("skip reason %q, want the fallback %q", got, skipFallback)
	}
}
