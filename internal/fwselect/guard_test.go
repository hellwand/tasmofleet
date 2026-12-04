package fwselect

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

const rel = "16.0.0"

func art(fn string, fam model.ChipFamily, variant, lang string) model.Artifact {
	return model.Artifact{Release: rel, Filename: fn, Family: fam, Variant: variant, Language: lang, Safeboot: strings.Contains(fn, "safeboot")}
}

func fwURL(fn string) string { return "http://10.0.0.5/fw/" + rel + "/" + fn }

var (
	artTasmota  = art("tasmota.bin.gz", model.ChipESP8266, "tasmota", "")
	artSensors  = art("tasmota-sensors.bin.gz", model.ChipESP8266, "sensors", "")
	artMinimal  = art("tasmota-minimal.bin.gz", model.ChipESP8266, "minimal", "")
	artDE       = art("tasmota-DE.bin.gz", model.ChipESP8266, "tasmota", "DE")
	artESP32    = art("tasmota32.bin", model.ChipESP32, "tasmota", "")
	artESP32DE  = art("tasmota32-DE.bin", model.ChipESP32, "tasmota", "DE")
	artSolo1    = art("tasmota32solo1.bin", model.ChipESP32, "tasmota", "")
	artC3       = art("tasmota32c3.bin", model.ChipESP32C3, "tasmota", "")
	artS2       = art("tasmota32s2.bin", model.ChipESP32S2, "tasmota", "")
	artS2CDC    = art("tasmota32s2cdc.bin", model.ChipESP32S2, "tasmota", "")
	artP4       = art("tasmota32p4.bin", model.ChipESP32P4, "tasmota", "")
	artP4R3     = art("tasmota32p4r3.bin", model.ChipESP32P4, "tasmota", "")
	keepChoice  = Choice{Release: rel}
	changeTo    = func(v string) Choice { return Choice{Release: rel, Variant: v, AllowVariantChange: true} }
	changeLang  = func(l string) Choice { return Choice{Release: rel, Language: l, AllowVariantChange: true} }
	withVariant = func(a model.Artifact, v string) model.Artifact { a.Variant = v; return a }
	withFamily  = func(a model.Artifact, f model.ChipFamily) model.Artifact { a.Family = f; return a }
)

type guardCase struct {
	name string
	id   model.Identity
	a    model.Artifact
	url  string // empty: the correct firmware server URL for a
	c    Choice
	want error
}

func runGuard(t *testing.T, tests []guardCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := tt.url
			if u == "" {
				u = fwURL(tt.a.Filename)
			}
			wantErr(t, Guard(tt.id, tt.a, u, tt.c), tt.want)
		})
	}
}

// TestGuardPasses: with every rule satisfied the guard must let the update
// through, otherwise the fleet can never be updated at all.
func TestGuardPasses(t *testing.T) {
	runGuard(t, []guardCase{
		{name: "esp8266 same variant", id: idESP8266, a: artTasmota, c: keepChoice},
		{name: "esp8266 minimal stage", id: idESP8266, a: artMinimal, c: keepChoice},
		{name: "esp8266 minimal stage for sensors device", id: idSensors, a: artMinimal, c: keepChoice},
		{name: "esp8266 minimal stage for german device", id: idESP8266DE, a: artMinimal, c: keepChoice},
		{name: "esp8266 sensors keep", id: idSensors, a: artSensors, c: keepChoice},
		{name: "esp8266 german keep", id: idESP8266DE, a: artDE, c: keepChoice},
		{name: "s2 build s2 gets s2", id: idS2Real, a: artS2, c: Choice{Release: rel, Build: "s2"}},
		{name: "s2 build s2cdc gets s2cdc", id: idS2Real, a: artS2CDC, c: Choice{Release: rel, Build: "s2cdc"}},
		// After planning, the job holds Variant tasmota (from Select) and the build.
		{name: "s2 build s2cdc, job choice after planning", id: idS2Real, a: artS2CDC, c: Choice{Release: rel, Build: "s2cdc", Variant: "tasmota", AllowVariantChange: true}},
		{name: "esp8266 variant change with flag", id: idESP8266, a: artSensors, c: changeTo("sensors")},
		{name: "esp8266 language change with flag", id: idESP8266, a: artDE, c: changeLang("DE")},
		{name: "esp8266 back to english with flag", id: idESP8266DE, a: artTasmota, c: changeLang(LanguageEnglish)},
		{name: "minimal device with explicit choice", id: idMinimal, a: artTasmota, c: changeTo("tasmota")},
		{name: "esp32", id: idESP32, a: artESP32, c: keepChoice},
		{name: "esp32 german", id: idESP32DE, a: artESP32DE, c: keepChoice},
		{name: "solo1", id: idSolo1, a: artSolo1, c: keepChoice},
		{name: "c3", id: idC3, a: artC3, c: keepChoice},
		{name: "p4 below revision 3", id: idP4, a: artP4, c: keepChoice},
		{name: "p4r3", id: idP4R3, a: artP4R3, c: keepChoice},
		{name: "choice without release", id: idESP8266, a: artTasmota, c: Choice{}},
		{name: "url with port and base path", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://fw.lan:8080/tasmofleet/fw/16.0.0/tasmota.bin.gz"},
		{name: "url exactly 100 characters", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://" + strings.Repeat("h", 100-len("http:///fw/16.0.0/tasmota.bin.gz")) + "/fw/16.0.0/tasmota.bin.gz"},
		{name: "fixture identity", id: fixtureIdentity(t, "bedroom-cabinet"), a: artTasmota, c: keepChoice},
		{name: "fixture identity esp32", id: fixtureIdentity(t, "office-monitor-guest"), a: artESP32, c: keepChoice},
	})
}

func fixtureIdentity(t *testing.T, dev string) model.Identity {
	t.Helper()
	id, err := Detect(fixtureInputs(t, dev))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Rule 1: never update a device whose hardware we do not know.
func TestGuardRule1UnknownHardware(t *testing.T) {
	noVersion := idESP8266
	noVersion.Version = ""
	noVariant := idESP8266
	noVariant.Variant = ""
	oddHW := idESP8266
	oddHW.Hardware = "ESP8299"
	runGuard(t, []guardCase{
		{name: "unknown family", id: idUnknownHW, a: artESP32, c: keepChoice, want: ErrUnknownHardware},
		{name: "empty identity", id: model.Identity{}, a: artTasmota, c: keepChoice, want: ErrUnknownHardware},
		{name: "no version", id: noVersion, a: artTasmota, c: keepChoice, want: ErrUnknownHardware},
		{name: "no variant", id: noVariant, a: artTasmota, c: keepChoice, want: ErrUnknownHardware},
		{name: "hardware string no longer recognised", id: oddHW, a: artTasmota, c: keepChoice, want: ErrUnknownHardware},
	})
}

// Rule 2: the header-proven artifact family must equal the device family.
// This is the rule that prevents bricking by a binary for another CPU.
func TestGuardRule2FamilyMismatch(t *testing.T) {
	wrongHW := idESP8266
	wrongHW.Hardware = "ESP32-D0WD"
	runGuard(t, []guardCase{
		{name: "esp32 artifact to esp8266", id: idESP8266, a: artESP32, c: keepChoice, want: ErrFamilyMismatch},
		{name: "esp8266 artifact to esp32", id: idESP32, a: artTasmota, c: keepChoice, want: ErrFamilyMismatch},
		{name: "c3 artifact to esp32", id: idESP32, a: artC3, c: keepChoice, want: ErrFamilyMismatch},
		{name: "esp32 artifact to c3", id: idC3, a: artESP32, c: keepChoice, want: ErrFamilyMismatch},
		{name: "s2 artifact to p4", id: idP4, a: artS2CDC, c: keepChoice, want: ErrFamilyMismatch},
		{name: "header says esp32 for a c3 name", id: idC3, a: withFamily(artC3, model.ChipESP32), c: keepChoice, want: ErrFamilyMismatch},
		{name: "identity family contradicts its hardware", id: wrongHW, a: artTasmota, c: keepChoice, want: ErrFamilyMismatch},
	})
}

// Rule 3: the file name family must agree with header and device, and the
// URL must be exactly the firmware server URL of this artifact. A name that
// lies, or a URL pointing elsewhere, means the device would fetch something
// the header check never saw.
func TestGuardRule3FilenameMismatch(t *testing.T) {
	lying := artTasmota
	lying.Filename = "tasmota32.bin.gz"
	otherRelease := artTasmota
	otherRelease.Release = "15.0.0"
	noRelease := artTasmota
	noRelease.Release = ""
	runGuard(t, []guardCase{
		{name: "esp32 name with esp8266 header", id: idESP8266, a: lying, c: keepChoice, want: ErrFilenameMismatch},
		{name: "c3 name with esp32 header and device", id: idESP32, a: withFamily(artC3, model.ChipESP32), c: keepChoice, want: ErrFilenameMismatch},
		{name: "unparseable name", id: idESP8266, a: art("firmware.bin.gz", model.ChipESP8266, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "unknown chip build name", id: idESP32, a: art("tasmota32h21.bin", model.ChipESP32, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "variant metadata disagrees with name", id: idSensors, a: withVariant(artTasmota, "sensors"), c: keepChoice, want: ErrFilenameMismatch},
		{name: "language metadata disagrees with name", id: idESP8266DE, a: art("tasmota.bin.gz", model.ChipESP8266, "tasmota", "DE"), c: keepChoice, want: ErrFilenameMismatch},
		{name: "url basename differs", id: idESP8266, a: artTasmota, c: keepChoice, url: fwURL("tasmota-sensors.bin.gz"), want: ErrFilenameMismatch},
		{name: "url basename differs only by case", id: idESP8266, a: artTasmota, c: keepChoice, url: fwURL("Tasmota.bin.gz"), want: ErrFilenameMismatch},
		{name: "url other release dir", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5/fw/15.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url not under /fw/", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url upstream host", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://ota.tasmota.com/tasmota/release/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url https", id: idESP8266, a: artTasmota, c: keepChoice, url: "https://10.0.0.5/fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url no scheme", id: idESP8266, a: artTasmota, c: keepChoice, url: "10.0.0.5/fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url no host", id: idESP8266, a: artTasmota, c: keepChoice, url: "http:///fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url with query", id: idESP8266, a: artTasmota, c: keepChoice, url: fwURL("tasmota.bin.gz") + "?x=1", want: ErrFilenameMismatch},
		{name: "url with query hiding the name", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5/evil?/fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url with fragment", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5/x#/fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url with space", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5 /fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "url with dot segment", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://10.0.0.5/fw/x/../16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "artifact of another release than chosen", id: idESP8266, a: otherRelease, c: keepChoice, url: "http://10.0.0.5/fw/15.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
		{name: "artifact without release", id: idESP8266, a: noRelease, c: Choice{}, url: "http://10.0.0.5/fw//tasmota.bin.gz", want: ErrFilenameMismatch},
	})
}

// Rule 4: safeboot and factory images are never OTA targets (factory images
// contain bootloader and partition table; safeboot replaces the recovery
// partition, not the app).
func TestGuardRule4Safeboot(t *testing.T) {
	flagged := artESP32
	flagged.Safeboot = true
	unflagged := art("tasmota32-safeboot.bin", model.ChipESP32, "safeboot", "")
	unflagged.Safeboot = false
	runGuard(t, []guardCase{
		{name: "safeboot flag", id: idESP32, a: flagged, c: keepChoice, want: ErrSafeboot},
		{name: "safeboot name without flag", id: idESP32, a: unflagged, c: keepChoice, want: ErrSafeboot},
		{name: "c3 safeboot", id: idC3, a: art("tasmota32c3-safeboot.bin", model.ChipESP32C3, "safeboot", ""), c: keepChoice, want: ErrSafeboot},
		{name: "factory image", id: idESP32, a: art("tasmota32.factory.bin", model.ChipESP32, "tasmota", ""), c: keepChoice, want: ErrSafeboot},
		{name: "c3 factory image", id: idC3, a: art("tasmota32c3.factory.bin", model.ChipESP32C3, "tasmota", ""), c: keepChoice, want: ErrSafeboot},
	})
}

// Rule 5: ESP8266 takes gzip OTA images, ESP32 the plain app image. The
// wrong container is rejected by the device at best, flashed raw at worst.
func TestGuardRule5Extension(t *testing.T) {
	runGuard(t, []guardCase{
		{name: "esp8266 plain bin", id: idESP8266, a: art("tasmota.bin", model.ChipESP8266, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "esp32 gz", id: idESP32, a: art("tasmota32.bin.gz", model.ChipESP32, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "c3 gz", id: idC3, a: art("tasmota32c3.bin.gz", model.ChipESP32C3, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "map file", id: idESP8266, a: art("tasmota.map.gz", model.ChipESP8266, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "zip", id: idESP32, a: art("tasmota32.bin.zip", model.ChipESP32, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
		{name: "no extension", id: idESP32, a: art("tasmota32", model.ChipESP32, "tasmota", ""), c: keepChoice, want: ErrFilenameMismatch},
	})
}

// Rule 6: solo1 and dual-core builds share chip_id 0, so the header cannot
// tell them apart; a dual-core build does not boot on single-core hardware.
func TestGuardRule6SingleCore(t *testing.T) {
	runGuard(t, []guardCase{
		{name: "dual core build to solo1", id: idSolo1, a: artESP32, c: keepChoice, want: ErrFamilyMismatch},
		{name: "solo1 build to dual core", id: idESP32, a: artSolo1, c: keepChoice, want: ErrFamilyMismatch},
		{name: "esp32 variant to solo1", id: idSolo1, a: art("tasmota32-bluetooth.bin", model.ChipESP32, "bluetooth", ""), c: changeTo("bluetooth"), want: ErrFamilyMismatch},
		{name: "single flag contradicts hardware", id: func() model.Identity { i := idESP32; i.SingleCore = true; return i }(), a: artSolo1, c: keepChoice, want: ErrFamilyMismatch},
	})
}

// Rule 7: the artifact must be exactly what Select gives for this device and
// choice; changing variant or language needs the explicit flag. The minimal
// stage is the one exception (it is a transit image, not a variant change).
func TestGuardRule7Variant(t *testing.T) {
	runGuard(t, []guardCase{
		{name: "variant change without flag", id: idESP8266, a: artSensors, c: keepChoice, want: ErrVariantChange},
		{name: "variant named but flag missing", id: idESP8266, a: artSensors, c: Choice{Release: rel, Variant: "sensors"}, want: ErrVariantChange},
		{name: "language change without flag", id: idESP8266, a: artDE, c: keepChoice, want: ErrVariantChange},
		{name: "language dropped without flag", id: idESP8266DE, a: artTasmota, c: keepChoice, want: ErrVariantChange},
		{name: "flag set but artifact is not the chosen variant", id: idESP8266, a: art("tasmota-lite.bin.gz", model.ChipESP8266, "lite", ""), c: changeTo("sensors"), want: ErrVariantChange},
		{name: "flag set without a chosen variant", id: idESP8266, a: artSensors, c: Choice{Release: rel, AllowVariantChange: true}, want: ErrVariantChange},
		{name: "esp32 variant change without flag", id: idESP32, a: art("tasmota32-lvgl.bin", model.ChipESP32, "lvgl", ""), c: keepChoice, want: ErrVariantChange},
		// #85 review H1: an S2 build is never provable, whatever the choice.
		{name: "s2 device gets s2", id: idS2, a: art("tasmota32s2.bin", model.ChipESP32S2, "tasmota", ""), c: changeTo("tasmota"), want: ErrUnknownHardware},
		{name: "s2 device gets s2cdc", id: idS2, a: artS2CDC, c: changeTo("tasmota"), want: ErrUnknownHardware},
		// #88: the build is the user's explicit choice; Guard holds the artifact to it.
		{name: "s2 build s2 gets the s2cdc artifact", id: idS2Real, a: artS2CDC, c: Choice{Release: rel, Build: "s2"}, want: ErrVariantChange},
		{name: "s2 build s2cdc gets the s2 artifact", id: idS2Real, a: artS2, c: Choice{Release: rel, Build: "s2cdc"}, want: ErrVariantChange},
		{name: "s2 custom image, build alone, gets s2", id: idS2Custom, a: artS2, c: Choice{Release: rel, Build: "s2"}, want: ErrVariantChange},
		{name: "s2 without build gets s2cdc", id: idS2Real, a: artS2CDC, c: changeTo("tasmota"), want: ErrBuildChoiceNeeded},
		{name: "classic esp32 with a build", id: idESP32, a: artESP32, c: Choice{Release: rel, Build: "s2"}, want: ErrNoSuchVariant},
		{name: "p4 revision 3.1 with build p4", id: idP4R3, a: artP4, c: Choice{Release: rel, Build: "p4"}, want: ErrNoSuchVariant},
		{name: "p4r3 device gets plain p4", id: idP4R3, a: artP4, c: changeTo("tasmota"), want: ErrVariantChange},
		{name: "p4 device gets p4r3", id: idP4, a: artP4R3, c: changeTo("tasmota"), want: ErrVariantChange},
		{name: "minimal device without choice", id: idMinimal, a: artTasmota, c: keepChoice, want: ErrVariantChange},
		{name: "unknown variant device", id: idUnknownV, a: artTasmota, c: keepChoice, want: ErrVariantChange},
		{name: "minimal stage when target is refused", id: idUnknownV, a: artMinimal, c: keepChoice, want: ErrVariantChange},
		{name: "minimal stage with impossible target", id: idESP8266DE, a: artMinimal, c: changeTo("sensors"), want: ErrNoSuchVariant},
		{name: "minimal artifact with wrong metadata language", id: idESP8266, a: art("tasmota-minimal.bin.gz", model.ChipESP8266, "minimal", "DE"), c: keepChoice, want: ErrFilenameMismatch},
	})
}

// Rule 8: Tasmota stores OtaUrl in a 100 character settings slot; a longer
// URL is truncated on the device and fetches something else.
func TestGuardRule8URLLength(t *testing.T) {
	long := "http://" + strings.Repeat("h", 101-len("http:///fw/16.0.0/tasmota.bin.gz")) + "/fw/16.0.0/tasmota.bin.gz"
	if len(long) != 101 {
		t.Fatalf("test URL has %d characters", len(long))
	}
	runGuard(t, []guardCase{
		{name: "101 characters", id: idESP8266, a: artTasmota, c: keepChoice, url: long, want: ErrFilenameMismatch},
		{name: "very long", id: idESP8266, a: artTasmota, c: keepChoice, url: "http://" + strings.Repeat("a", 500) + "/fw/16.0.0/tasmota.bin.gz", want: ErrFilenameMismatch},
	})
}

// genIdentity is the identity Detect reads from one Status 2 shape of testdata/fixtures/firmware-versions.json
// (the old generations are SRC rows, read from the Tasmota source at their tag). The language counts as read,
// as on a device reached over HTTP, so that only the version decides.
func genIdentity(t *testing.T, version, hw string) model.Identity {
	t.Helper()
	var forms []struct{ Version, Hardware string }
	if err := json.Unmarshal(readFixture(t, "firmware-versions.json"), &forms); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(forms, func(f struct{ Version, Hardware string }) bool { return f.Version == version && f.Hardware == hw }) {
		t.Fatalf("%s on %q is not a row of firmware-versions.json", version, hw)
	}
	id, err := Detect(Inputs{Status2: status2(version, hw)})
	if err != nil {
		t.Fatal(err)
	}
	id.LanguageKnown = true
	return id
}

func withVersion(id model.Identity, v string) model.Identity { id.Version = v; return id }

// artAt is an artifact of another release than rel, with the firmware server URL that goes with it.
func artAt(release string, a model.Artifact) (model.Artifact, string) {
	a.Release = release
	return a, "http://10.0.0.5/fw/" + release + "/" + a.Filename
}

// Rule 9 (#892): Tasmota after 16.0.0 dropped every SettingsDelta step below 10.0.0.3 (arendst/Tasmota
// 05dbdf048, 179264f48, 099f97d4c; the issue comment checked it against the tree), for every chip family. A
// device older than that which is flashed past 16.0.0 boots with a settings block nobody migrates: its
// configuration is lost or misread. So it may go to 16.0.0 at most, and from there on as usual. One row per
// Tasmota generation, and the boundary rows (exactly 10.0.0.3, exactly 16.0.0, 16.0.0.1) keep the comparison
// honest.
func TestGuardRule9SettingsMigration(t *testing.T) {
	v5 := genIdentity(t, "5.14.0", "")
	v6 := genIdentity(t, "6.7.1(sonoff)", "")
	v7 := genIdentity(t, "7.2.0(tasmota)", "ESP8266EX")
	v8 := genIdentity(t, "8.5.1(release-tasmota)", "ESP8266EX")
	v9 := genIdentity(t, "9.5.0(release-tasmota)", "ESP8266EX")
	v9esp32 := genIdentity(t, "9.5.0(release-tasmota32)", "ESP32-D0WDQ6")
	v10 := genIdentity(t, "10.0.0(release-tasmota)", "ESP8266EX")
	c3 := withVersion(idC3, "9.5.0.2") // the ESP32-C3 memmove step of 9.5.0.2 is one of the removed ones
	min9 := withVersion(idMinimal, "9.5.0")
	floor := withVersion(idESP8266, MigrationFloor)
	current := withVersion(idESP8266, "16.0.0")

	to := func(release string, a model.Artifact) (model.Artifact, string, Choice) {
		a, u := artAt(release, a)
		return a, u, Choice{Release: release}
	}
	var tests []guardCase
	add := func(name string, id model.Identity, release string, a model.Artifact, variant string, want error) {
		a, u, c := to(release, a)
		if variant != "" {
			c.Variant, c.AllowVariantChange = variant, true
		}
		tests = append(tests, guardCase{name: name, id: id, a: a, url: u, c: c, want: want})
	}
	// Below 7.x Status 2 carries no Hardware: these stay refused as unknown hardware, whatever the target.
	add("5.14 to 16.1", v5, "16.1.0", artTasmota, "", ErrUnknownHardware)
	add("5.14 to 16.0", v5, "16.0.0", artTasmota, "", ErrUnknownHardware)
	add("6.7.1 to 16.1", v6, "16.1.0", artTasmota, "", ErrUnknownHardware)
	add("6.7.1 to 16.0", v6, "16.0.0", artTasmota, "", ErrUnknownHardware)
	// 7.2 reports a bare image tag: only with an explicit variant. 16.0.0 is no step for it: Tasmota stopped
	// migrating firmware older than 8.1.0 in 9.2.0.6, and 16.0.0 resets such a settings block to its defaults
	// (keeping only Wi-Fi and MQTT), so module, template, rules and names would be lost. Tasmota's migration
	// path takes it to 8.5.1 first, which only an uploaded image can be.
	add("7.2 bare tag to 16.1 with variant", v7, "16.1.0", artTasmota, "tasmota", ErrMigrationPath)
	add("7.2 bare tag to 16.0 with variant", v7, "16.0.0", artTasmota, "tasmota", ErrMigrationPath)
	add("7.2 bare tag to 8.5.0.1, past the path step", v7, "8.5.0.1", artTasmota, "tasmota", nil)
	add("7.2 bare tag to 8.5.1.1, past the path step", v7, "8.5.1.1", artTasmota, "tasmota", ErrMigrationPath)
	add("7.2 bare tag to a custom 8.5.1 with variant", v7, PathStep, artTasmota, "tasmota", nil)
	add("8.0.0 to 16.0, below the path floor", withVersion(v8, "8.0.0"), "16.0.0", artTasmota, "", ErrMigrationPath)
	add("exactly 8.1.0 to 16.0", withVersion(v8, PathFloor), "16.0.0", artTasmota, "", nil)
	add("exactly 8.1.0 to 16.1", withVersion(v8, PathFloor), "16.1.0", artTasmota, "", ErrSettingsMigration)
	add("8.5.1 to 16.1", v8, "16.1.0", artTasmota, "", ErrSettingsMigration)
	add("8.5.1 to 16.0.0.1", v8, "16.0.0.1", artTasmota, "", ErrSettingsMigration)
	add("8.5.1 to 16.0", v8, "16.0.0", artTasmota, "", nil)
	add("9.5 to 16.1", v9, "16.1.0", artTasmota, "", ErrSettingsMigration)
	add("9.5 to 16.0", v9, "16.0.0", artTasmota, "", nil)
	add("9.5 to 15.3, not past the step", v9, "15.3.0", artTasmota, "", nil)
	// Staged ESP8266 step: the minimal stage and the final stage both carry the step release.
	add("9.5 minimal stage of 16.0", v9, "16.0.0", artMinimal, "", nil)
	add("9.5 minimal stage of 16.1", v9, "16.1.0", artMinimal, "", ErrSettingsMigration)
	add("9.5 esp32 to 16.1", v9esp32, "16.1.0", artESP32, "", ErrSettingsMigration)
	add("9.5 esp32 to 16.0", v9esp32, "16.0.0", artESP32, "", nil)
	add("9.5.0.2 c3 to 16.1", c3, "16.1.0", artC3, "", ErrSettingsMigration)
	add("9.5.0.2 c3 to 16.0", c3, "16.0.0", artC3, "", nil)
	add("minimal 9.5 to 16.1", min9, "16.1.0", artTasmota, "tasmota", ErrSettingsMigration)
	add("minimal 9.5 to 16.0", min9, "16.0.0", artTasmota, "tasmota", nil)
	// 10.0.0 is below the floor too: its settings version is 0x0A000000, older than the oldest kept step.
	add("10.0.0 to 16.1", v10, "16.1.0", artTasmota, "", ErrSettingsMigration)
	add("10.0.0 to 16.0", v10, "16.0.0", artTasmota, "", nil)
	add("exactly 10.0.0.3 to 16.1", floor, "16.1.0", artTasmota, "", nil)
	add("16.0 to 16.1", current, "16.1.0", artTasmota, "", nil)
	runGuard(t, tests)

	// Fail closed: a version the comparison cannot read is never taken as new enough.
	bad := withVersion(idESP8266, "x9")
	a, u := artAt("16.1.0", artTasmota)
	if err := Guard(bad, a, u, Choice{Release: "16.1.0"}); err == nil {
		t.Fatal("Guard let an unreadable device version through to 16.1.0")
	}
}

// TestGuardRule9RefusesVersionsOutsideTheStrictForm: the migration stop must read the device version before it
// lets a release past the step through (#892); a version outside the plain numeric form is refused, never guessed
// as new enough (#1054 moved the order into tasmotaver, the strict gate stays here). An artifact release with a
// suffix, a v or an image name never reaches the comparison: it is not a firmware server URL. A numeric release
// whose field overflows does, and is refused there.
func TestGuardRule9RefusesVersionsOutsideTheStrictForm(t *testing.T) {
	var tests []guardCase
	for _, bad := range []struct {
		v           string
		releaseWant error
	}{
		{"16.0.0-rc1", ErrFilenameMismatch},
		{"v16.0.0", ErrFilenameMismatch},
		{"16.0.0(release-tasmota)", ErrFilenameMismatch},
		{"99999999999999999999.0.0", errBadVersion},
	} {
		a, u := artAt("16.1.0", artTasmota)
		tests = append(tests, guardCase{name: "device " + bad.v, id: withVersion(idESP8266, bad.v), a: a, url: u, c: Choice{Release: "16.1.0"}, want: errBadVersion})
		a, u = artAt(bad.v, artTasmota)
		tests = append(tests, guardCase{name: "release " + bad.v, id: withVersion(idESP8266, "16.0.0"), a: a, url: u, c: Choice{Release: bad.v}, want: bad.releaseWant})
	}
	runGuard(t, tests)
}
