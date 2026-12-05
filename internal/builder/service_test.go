package builder

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

var secrets = []string{"wifi-secret-1", "mqtt pass 2", "web-secret-3", "tok-secret-4"}

// Why (#895, #896, CLAUDE.md safety rule 4): a build sends the profile to the builder and must end as a custom
// image the update page offers (version from the tag, the profile's family). Profile files hold Wi-Fi and MQTT
// passwords: no answer of the service (profiles, builds, the stored log) may carry a file's content, only its
// name, size and SHA-256, and the builder must be told to drop the build (its unredacted log and the image).
func TestBuildStoresTheImageAndNoReadCarriesFileContents(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("plugs", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil || b.State != model.BuildQueued || b.RemoteID == "" || b.InputsSHA256 == "" {
		t.Fatalf("StartBuild = %+v, %v", b, err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildSucceeded || got.ArtifactID == 0 || got.FinishedAt.IsZero() {
		t.Fatalf("build = %+v", got)
	}
	imgs, err := h.fw.(firmware.Custom).CustomImages(ctx)
	if err != nil || len(imgs) != 1 || imgs[0].Artifact.ID != got.ArtifactID || imgs[0].Artifact.Family != model.ChipESP8266 ||
		imgs[0].Artifact.Release != "15.0.1" || imgs[0].Label != "plugs #"+strconv.FormatInt(int64(got.ID), 10) || imgs[0].UploadedBy != "adam" {
		t.Fatalf("custom images = %+v, %v", imgs, err)
	}
	if !strings.Contains(got.Log, "Compiling tasmota") || !strings.Contains(got.Log, hidden) {
		t.Fatalf("log = %q; want the build output with the values hidden", got.Log)
	}
	if !h.count.has("DELETE /v1/builds/" + b.RemoteID + " " + testToken) {
		t.Errorf("the builder was not told to drop the build: %v", h.count.reqs)
	}

	profiles, _ := h.svc.Profiles(ctx)
	one, _ := h.svc.Profile(ctx, p.ID)
	builds, _ := h.svc.Builds(ctx, p.ID)
	for _, v := range []any{p, profiles, one, builds, got, b} {
		raw, _ := json.Marshal(v)
		for _, s := range secrets {
			if contains(raw, s) {
				t.Errorf("%T carries %q: %s", v, s, raw)
			}
		}
	}
	if len(one.Files) != 2 || one.Files[1].Name != "user_config_override.h" || one.Files[1].Size != int64(len(overrideH)) || len(one.Files[1].SHA256) != 64 {
		t.Errorf("profile files = %+v; want name, size and SHA-256 of each", one.Files)
	}
}

// Why (#896, spec 8.7): the chip family of an image comes from its header, never from the profile. A profile that
// says ESP8266 but builds an ESP32 image must not leave that image where the update page offers it to the
// profile's devices: the artifact is deleted and the build fails with the reason.
func TestFamilyMismatchFailsAndLeavesNoImage(t *testing.T) {
	h := newHarness(t, false)
	h.runner.set(func(f *fakeRunner) { f.hdr = "tasmota32.bin.hdr" })
	p := h.profile("wrong", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildFailed || got.ArtifactID != 0 || !strings.Contains(got.Error, "esp32") {
		t.Fatalf("build = %+v", got)
	}
	if arts, err := h.st.ListArtifacts(ctx); err != nil || len(arts) != 0 {
		t.Fatalf("artifacts left: %+v, %v", arts, err)
	}
}

// Why (#896, plan-85 risks): the same bytes twice are refused by the custom path (C7); a rebuild that produces
// them must fail with that reason, not report a second image.
func TestIdenticalRebuildFails(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("same", model.ChipESP8266, "tasmota")
	for i, want := range []model.BuildState{model.BuildSucceeded, model.BuildFailed} {
		b, err := h.svc.StartBuild(ctx, "adam", p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := h.wait(b.ID); got.State != want || (i == 1 && !strings.Contains(got.Error, "already stored")) {
			t.Fatalf("build %d = %+v", i, got)
		}
	}
}

// Why (#896, off by default): with no builder address, or no usable token, TasmoFleet must behave as without the
// builder: no request leaves, no build starts, stored profiles stay readable and editable.
func TestOffSendsNoRequest(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("p", model.ChipESP8266, "tasmota")
	for _, cfg := range [][2]string{{"", testToken}, {h.srv.URL, ""}, {"  ", testToken}, {"ftp://builder", testToken}} {
		h.svc.Configure(cfg[0], cfg[1])
		if h.svc.Enabled() {
			t.Errorf("%q: the builder is on", cfg)
		}
		if _, err := h.svc.StartBuild(ctx, "adam", p.ID); !errors.Is(err, ErrOff) {
			t.Errorf("%q: StartBuild = %v, want ErrOff", cfg, err)
		}
	}
	if _, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: "p", State: model.BuildRunning, RemoteID: "r"}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.UpdateProfile(ctx, p.ID, ProfileInput{Name: "p2", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1"}); err != nil {
		t.Errorf("editing a profile while off: %v", err)
	}
	if n := h.count.n(); n != 0 {
		t.Fatalf("the builder got %d requests while off: %v", n, h.count.reqs)
	}
	if active, _ := h.st.ActiveFirmwareBuilds(ctx); len(active) != 0 {
		t.Errorf("Recover left %d builds active", len(active))
	}
}

// Why (#896, BUILDER_URL applies live): clearing the address in Settings must turn the builder off at once, without
// a restart, and setting it again must turn it on.
func TestClearingTheAddressTurnsTheBuilderOffWithoutRestart(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("p", model.ChipESP8266, "tasmota")
	if !h.svc.Enabled() {
		t.Fatal("the builder is off with an address and a token")
	}
	h.svc.Configure("", "")
	if _, err := h.svc.StartBuild(ctx, "adam", p.ID); h.svc.Enabled() || !errors.Is(err, ErrOff) {
		t.Fatalf("after clearing: enabled %v, StartBuild %v", h.svc.Enabled(), err)
	}
	h.svc.Configure(h.srv.URL, testToken)
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil || h.wait(b.ID).State != model.BuildSucceeded {
		t.Fatalf("after setting it again: %v", err)
	}
}

// Why (#896, docs/security/firmware-builder.md): a builder on another host goes behind a TLS proxy; the client must
// work with an https:// address and check the certificate.
func TestHTTPSBuilderWorks(t *testing.T) {
	h := newHarness(t, true)
	p := h.profile("tls", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.wait(b.ID); got.State != model.BuildSucceeded {
		t.Fatalf("build over https = %+v", got)
	}
	h.svc.roots = nil // a certificate the system does not trust is refused
	h.svc.Configure(h.srv.URL, testToken)
	b, err = h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil || b.State != model.BuildFailed || !strings.Contains(b.Error, "certificate") {
		t.Fatalf("an untrusted certificate: %+v, %v", b, err)
	}
}

// Why (#896): a settings change while a build runs sends that build to nowhere: the old builder must be told to
// cancel it with the OLD address and token (so it does not block the next build for 45 minutes), the new builder
// gets nothing from it, and the row ends failed with the reason.
func TestSettingsChangeDuringABuildCancelsItOnTheOldBuilder(t *testing.T) {
	h := newHarness(t, false)
	gate := make(chan struct{})
	h.runner.set(func(f *fakeRunner) { f.gate = gate })
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.waitRunning(b.ID)
	if err := h.svc.DeleteProfile(ctx, p.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("deleting the profile of a running build: %v, want ErrBusy", err)
	}
	if _, err := h.svc.StartBuild(ctx, "adam", p.ID); !errors.Is(err, ErrBusy) {
		t.Errorf("a second build: %v, want ErrBusy", err)
	}
	other, otherCount := startBuilder(t, false, &fakeRunner{})
	h.svc.Configure(other.URL, "another-token-0123456789abcdef0123")
	got := h.wait(b.ID)
	if got.State != model.BuildFailed || got.Error != "the builder settings changed" {
		t.Fatalf("build = %+v", got)
	}
	if !h.count.has("DELETE /v1/builds/" + b.RemoteID + " " + testToken) {
		t.Errorf("the old builder was not told to cancel: %v", h.count.reqs)
	}
	if n := otherCount.n(); n != 0 {
		t.Errorf("the new builder got %d requests about the old build", n)
	}
}

// Why: Cancel in the UI must stop the build on the builder and record it as cancelled, not failed.
func TestCancelBuild(t *testing.T) {
	h := newHarness(t, false)
	h.runner.set(func(f *fakeRunner) { f.gate = make(chan struct{}) })
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.waitRunning(b.ID)
	if err := h.svc.CancelBuild(ctx, b.ID+1); !errors.Is(err, ErrNotRunning) {
		t.Errorf("cancelling another build: %v", err)
	}
	if err := h.svc.CancelBuild(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if got := h.wait(b.ID); got.State != model.BuildCancelled || !h.count.has("DELETE ") {
		t.Fatalf("build = %+v", got)
	}
}

// Why: a cancel that waits for a build that does not stop must give the request back when the browser leaves.
func TestCancelBuildReturnsWithTheContext(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("p", model.ChipESP8266, "tasmota")
	r := &running{id: 9, profile: p.ID, stop: func() {}, done: make(chan struct{})}
	h.svc.mu.Lock()
	h.svc.cur = r
	h.svc.mu.Unlock()
	c, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.svc.CancelBuild(c, 9); err == nil {
		t.Fatal("CancelBuild returned nil with an ended context and a build that did not stop")
	}
	h.svc.mu.Lock()
	h.svc.cur = nil
	h.svc.mu.Unlock()
}

// Why (#896, lifecycle): a build that runs while TasmoFleet stops has no poller after the start. Stopping cancels
// it on the builder and marks it failed; a row a crash left active is cancelled and failed by Recover at start, so
// no build stays "running" forever.
func TestStopAndRestartEndEveryActiveBuild(t *testing.T) {
	h := newHarness(t, false)
	h.runner.set(func(f *fakeRunner) { f.gate = make(chan struct{}) })
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.waitRunning(b.ID)
	h.svc.Close()
	got, _ := h.svc.Build(ctx, b.ID)
	if got.State != model.BuildFailed || got.Error != "TasmoFleet stopped during the build" || !h.count.has("DELETE /v1/builds/"+b.RemoteID) {
		t.Fatalf("after Close: %+v", got)
	}

	orphan, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: "p", State: model.BuildQueued, RemoteID: "gone-id"})
	if err != nil {
		t.Fatal(err)
	}
	svc := newService(t, Options{Store: h.st, Images: h.fw.(Images)})
	svc.Configure(h.srv.URL, testToken)
	if err := svc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Build(ctx, orphan); got.State != model.BuildFailed || got.Error != "TasmoFleet restarted during the build" {
		t.Fatalf("orphan after Recover: %+v", got)
	}
	if !h.count.has("DELETE /v1/builds/gone-id") {
		t.Error("the orphan was not removed from the builder")
	}
}

// Why: a profile is checked with the builder's own rules when it is saved, so a stored profile can always be sent,
// and the label of its images stays within what the custom path accepts.
func TestProfileValidation(t *testing.T) {
	h := newHarness(t, false)
	ok := ProfileInput{Name: "plugs", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1"}
	bad := []func(*ProfileInput){
		func(in *ProfileInput) { in.Name = " " },
		func(in *ProfileInput) { in.Name = strings.Repeat("n", maxNameRunes+1) },
		func(in *ProfileInput) { in.Name = "a\nb" },
		func(in *ProfileInput) { in.Family = "" },
		func(in *ProfileInput) { in.TasmotaTag = "15.0.1" },
		func(in *ProfileInput) { in.Env = "-e x" },
		func(in *ProfileInput) { in.Files = map[string][]byte{"../platformio.ini": nil} },
	}
	for i, mod := range bad {
		in := ok
		mod(&in)
		if _, err := h.svc.CreateProfile(ctx, "adam", in); !errors.Is(err, ErrInvalid) {
			t.Errorf("case %d: %v, want ErrInvalid", i, err)
		}
	}
	p, err := h.svc.CreateProfile(ctx, "adam", ok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.CreateProfile(ctx, "adam", ok); err == nil {
		t.Error("a second profile of the same name was stored")
	}
	in := ok
	in.Files = map[string][]byte{"user_config_override.h": []byte("#define X 1\n")}
	if p, err = h.svc.UpdateProfile(ctx, p.ID, in); err != nil || len(p.Files) != 1 {
		t.Fatalf("adding a file: %+v, %v", p, err)
	}
	in = ok
	in.Remove = []string{"user_config_override.h"}
	in.TasmotaTag = "bad"
	if _, err := h.svc.UpdateProfile(ctx, p.ID, in); !errors.Is(err, ErrInvalid) {
		t.Errorf("an invalid update: %v", err)
	}
	in.TasmotaTag = "v15.0.1"
	if p, err = h.svc.UpdateProfile(ctx, p.ID, in); err != nil || len(p.Files) != 0 {
		t.Fatalf("removing the file: %+v, %v", p, err)
	}
	if _, err := h.svc.UpdateProfile(ctx, 999, ok); err == nil {
		t.Error("updating a missing profile")
	}
	if err := h.svc.DeleteProfile(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.StartBuild(ctx, "adam", p.ID); err == nil {
		t.Error("a deleted profile was built")
	}
}

// Why: a build needs the firmware cache to keep its image; without FIRMWARE_BASE_URL it must be refused before
// anything is sent.
func TestBuildNeedsTheFirmwareCache(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("p", model.ChipESP8266, "tasmota")
	svc := newService(t, Options{Store: h.st})
	svc.Configure(h.srv.URL, testToken)
	if _, err := svc.StartBuild(ctx, "adam", p.ID); !errors.Is(err, ErrNoFirmware) || h.count.n() != 0 {
		t.Fatalf("StartBuild = %v, %d requests", err, h.count.n())
	}
}

// Why: a failed compile must end as failed with the builder's short reason and the compiler error in the log.
func TestFailedCompileIsReported(t *testing.T) {
	h := newHarness(t, false)
	h.runner.set(func(f *fakeRunner) { f.fail = true })
	p := h.profile("p", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildFailed || !strings.Contains(got.Error, "env tasmota failed") || !strings.HasSuffix(got.Log, "error: 'x' undeclared\n") {
		t.Fatalf("build = %+v", got)
	}
}

// Why (#1049, CLAUDE.md safety rule 4): a generated profile must build from the files generated out of its shared
// part and its own lines (the builder echoes what it got), and the two passwords of the shared part must never come
// back: not in the stored log (also the short one and the C-escaped form), not in any read of the service, not in
// an error. They exist only sealed and in the request to the builder.
func TestGeneratedBuildSendsGeneratedFilesAndHidesBothPasswords(t *testing.T) {
	h := newHarness(t, false)
	sp := h.shared("home")
	p := h.generated("plug", sp.ID)
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildSucceeded {
		t.Fatalf("build = %+v", got)
	}
	for _, want := range []string{`#define MQTT_HOST "broker.lan"`, "#define USE_RULES_COMPRESSION", "// Profile\n#define USE_EXPRESSION"} {
		if !strings.Contains(got.Log, want) {
			t.Errorf("the builder did not get the generated file: log lacks %q:\n%s", want, got.Log)
		}
	}
	// A refused change with both passwords in it: the error names the field, never a value.
	_, uerr := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "home", Fields: SharedFields{MQTTHost: "x\ny", MQTTPassword: "new-" + fixtureWiFiPass, WiFiPassword: fixtureWiFiPass}})
	if !errors.Is(uerr, ErrInvalid) {
		t.Fatalf("UpdateProfile with a line break = %v; want ErrInvalid", uerr)
	}
	view, _ := h.svc.SharedPart(ctx, sp.ID)
	profiles, _ := h.svc.Profiles(ctx)
	one, _ := h.svc.Profile(ctx, sp.ID)
	builds, _ := h.svc.Builds(ctx, p.ID)
	forbidden := []string{fixtureWiFiPass, `wifi\"pass\\word-42`, `"ab\""`, `MQTT_PASS "ab`}
	for _, v := range []any{got, view, profiles, one, builds, b, uerr.Error()} {
		raw, _ := json.Marshal(v)
		for _, s := range forbidden {
			if strings.Contains(string(raw), s) || strings.Contains(got.Log, s) {
				t.Errorf("%T or the log carries %q", v, s)
			}
		}
	}
	if !view.MQTTPasswordSet || !view.WiFiPasswordSet || view.MQTTHost != "broker.lan" {
		t.Errorf("SharedPart = %+v; want the fields and that both passwords are stored", view)
	}
	for _, f := range one.Files {
		if f.Name == FileFields {
			return
		}
	}
	t.Errorf("the shared part's fields are not stored as %s: %+v", FileFields, one.Files)
}

// Why (#1049): an image built before its shared part changed holds the old broker or Wi-Fi values, so the page must
// be able to say it is outdated: the inputs a build would have now differ from the build's own after the shared part
// is edited, and stay equal while nothing that reaches the builder changed (a rename does not).
func TestEditingTheSharedPartMarksItsProfilesBuildsOutdated(t *testing.T) {
	h := newHarness(t, false)
	sp := h.shared("home")
	p := h.generated("plug", sp.ID)
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(b.ID)
	now, err := h.svc.CurrentInputs(ctx, p.ID)
	if err != nil || now != b.InputsSHA256 {
		t.Fatalf("CurrentInputs = %q, %v; want the build's %q while nothing changed", now, err, b.InputsSHA256)
	}
	if _, err := h.svc.UpdateProfile(ctx, p.ID, ProfileInput{Name: "plug renamed", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", SharedID: sp.ID}); err != nil {
		t.Fatal(err)
	}
	if now, _ := h.svc.CurrentInputs(ctx, p.ID); now != b.InputsSHA256 {
		t.Errorf("a rename marked the build outdated")
	}
	// An empty password keeps the stored one: saving the form without retyping it changes nothing.
	if _, err := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "home", Fields: SharedFields{MQTTHost: "broker.lan", MQTTPort: 1883, MQTTUser: "fleet", WiFiSSID: "Home"}}); err != nil {
		t.Fatal(err)
	}
	if now, _ := h.svc.CurrentInputs(ctx, p.ID); now != b.InputsSHA256 {
		t.Errorf("saving the shared part with the passwords left empty changed the inputs: a stored password was lost")
	}
	if _, err := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "home", Fields: SharedFields{MQTTHost: "broker2.lan", MQTTPort: 1883, MQTTUser: "fleet", WiFiSSID: "Home"}}); err != nil {
		t.Fatal(err)
	}
	if now, _ := h.svc.CurrentInputs(ctx, p.ID); now == b.InputsSHA256 {
		t.Errorf("the shared part's broker changed, but the build is not outdated")
	}
}

// Why (#1049): a password field has to be emptied on purpose (the checkbox); a text box is cleared through Remove.
// Both must reach the generated file, or a removed password keeps being built into firmware.
func TestClearingAPasswordAndABox(t *testing.T) {
	h := newHarness(t, false)
	sp := h.shared("home")
	p := h.generated("plug", sp.ID)
	if _, err := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "home", Clear: []string{FieldMQTTPassword}, Remove: []string{"user_config_override.h"},
		Fields: SharedFields{MQTTHost: "broker.lan"}}); err != nil {
		t.Fatal(err)
	}
	view, _ := h.svc.SharedPart(ctx, sp.ID)
	if view.MQTTPasswordSet || !view.WiFiPasswordSet {
		t.Errorf("SharedPart = %+v; want the MQTT password cleared and the Wi-Fi password kept", view)
	}
	pp, _ := h.svc.Profile(ctx, p.ID)
	files, _, err := h.svc.inputs(ctx, pp)
	if err != nil {
		t.Fatal(err)
	}
	if hdr := string(files["user_config_override.h"]); strings.Contains(hdr, "MQTT_PASS") || strings.Contains(hdr, "USE_RULES_COMPRESSION") || !strings.Contains(hdr, "STA_PASS1") {
		t.Errorf("generated file after clearing:\n%s", hdr)
	}
}

// Why (#1049): a shared part has no chip family, release or env of its own, so a build of it can only fail; it
// is refused before anything reaches the builder, and the slot stays free for the next build.
func TestASharedPartCannotBeBuilt(t *testing.T) {
	h := newHarness(t, false)
	sp := h.shared("home")
	n := h.count.n()
	if _, err := h.svc.StartBuild(ctx, "adam", sp.ID); !errors.Is(err, ErrSharedPart) {
		t.Fatalf("StartBuild(shared part) = %v; want ErrSharedPart", err)
	}
	if bs, _ := h.svc.Builds(ctx, sp.ID); len(bs) != 0 || h.count.n() != n {
		t.Errorf("a build was stored (%v) or sent (%d requests)", bs, h.count.n()-n)
	}
	p := h.generated("plug", sp.ID)
	if b, err := h.svc.StartBuild(ctx, "adam", p.ID); err != nil {
		t.Fatalf("the next build was refused: %v", err)
	} else {
		h.wait(b.ID)
	}
}

// Why (#1049): the database only knows that shared_id names some profile. A generated profile on an uploaded
// profile, on another generated one or on none would generate from fields that are not there, so the service
// refuses each; a shared part in use is kept with its own error.
func TestGeneratedProfileNeedsASharedPart(t *testing.T) {
	h := newHarness(t, false)
	files := h.profile("uploaded", model.ChipESP8266, "tasmota")
	sp := h.shared("home")
	gen := h.generated("plug", sp.ID)
	for name, id := range map[string]model.BuildProfileID{"uploaded": files.ID, "generated": gen.ID, "none": 0, "unknown": 999} {
		_, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Kind: model.BuildKindGenerated, Name: "x-" + name, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", SharedID: id})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("generated profile on %s = %v; want ErrInvalid", name, err)
		}
		_, err = h.svc.UpdateProfile(ctx, gen.ID, ProfileInput{Name: "plug", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", SharedID: id})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("moving the profile to %s = %v; want ErrInvalid", name, err)
		}
	}
	if err := h.svc.DeleteProfile(ctx, sp.ID); !errors.Is(err, store.ErrProfileInUse) {
		t.Errorf("DeleteProfile(used shared part) = %v; want store.ErrProfileInUse", err)
	}
	if users, _ := h.svc.SharedPartUsers(ctx, sp.ID); len(users) != 1 || users[0] != "plug" {
		t.Errorf("SharedPartUsers = %v", users)
	}
}

// idStore fails BuildProfile or BuildProfileFiles for one profile only, so a step after a first read that worked
// fails (a generated profile reads itself, then its shared part).
type idStore struct {
	store.BuildStore
	id      model.BuildProfileID
	profile bool // BuildProfile(id) fails
	files   bool // BuildProfileFiles(id) fails
}

func (f idStore) BuildProfile(ctx context.Context, id model.BuildProfileID) (model.BuildProfile, error) {
	if f.profile && id == f.id {
		return model.BuildProfile{}, errStore
	}
	return f.BuildStore.BuildProfile(ctx, id)
}

func (f idStore) BuildProfileFiles(ctx context.Context, id model.BuildProfileID) (map[string][]byte, error) {
	if f.files && id == f.id {
		return nil, errStore
	}
	return f.BuildStore.BuildProfileFiles(ctx, id)
}

// Why (#1049): every way a shared part or a generated profile can be wrong or unreadable must refuse the save or the
// build with an error, never generate files from fields that are not there: fields.json is never removed by a form
// (it holds the passwords), a shared part needs a name and only the two boxes, a box never holds the include guard, a
// kind TasmoFleet does not know is refused, and a store that fails or a fields.json that cannot be read stops the
// outdated check and the build.
func TestSharedPartsRefuseWhatTheyCannotUse(t *testing.T) {
	h := newHarness(t, false)
	sp := h.shared("home")
	gen := h.generated("plug", sp.ID)
	for name, in := range map[string]ProfileInput{
		"remove fields.json": {Name: "home", Remove: []string{FileFields}},
		"no name":            {Name: " "},
		"a CA file":          {Name: "home", Files: map[string][]byte{"local_ca_data.h": []byte("x")}},
	} {
		if _, err := h.svc.UpdateProfile(ctx, sp.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("shared part, %s: %v; want ErrInvalid", name, err)
		}
	}
	guard := ProfileInput{Name: "plug", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", SharedID: sp.ID,
		Files: map[string][]byte{"user_config_override.h": []byte("#define _USER_CONFIG_OVERRIDE_H_\n")}}
	if _, err := h.svc.UpdateProfile(ctx, gen.ID, guard); !errors.Is(err, ErrInvalid) {
		t.Errorf("generated profile with the include guard: %v; want ErrInvalid", err)
	}
	if _, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Kind: "template", Name: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown kind: %v; want ErrInvalid", err)
	}
	if _, err := h.svc.CurrentInputs(ctx, 999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CurrentInputs(unknown) = %v", err)
	}
	if _, err := h.svc.CurrentInputs(ctx, sp.ID); !errors.Is(err, ErrSharedPart) {
		t.Errorf("CurrentInputs(shared part) = %v; want ErrSharedPart", err)
	}

	// A failing store, on the shared part's row, its files, or the generated profile's own files.
	for name, st := range map[string]idStore{
		"shared row":   {BuildStore: h.st, id: sp.ID, profile: true},
		"shared files": {BuildStore: h.st, id: sp.ID, files: true},
		"own files":    {BuildStore: h.st, id: gen.ID, files: true},
	} {
		h.svc.st = st
		if _, err := h.svc.CurrentInputs(ctx, gen.ID); !errors.Is(err, errStore) {
			t.Errorf("%s: CurrentInputs = %v; want the store error", name, err)
		}
	}
	h.svc.st = h.st

	// A fields.json that cannot be read (here: not JSON) is unreadable everywhere it is needed.
	if err := h.st.UpdateBuildProfile(ctx, model.BuildProfile{ID: sp.ID, Name: "home"}, map[string][]byte{FileFields: []byte("{not json")}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SharedPart(ctx, sp.ID); !errors.Is(err, store.ErrUnreadable) {
		t.Errorf("SharedPart = %v; want ErrUnreadable", err)
	}
	if _, err := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "home"}); !errors.Is(err, store.ErrUnreadable) {
		t.Errorf("UpdateProfile of the shared part = %v; want ErrUnreadable", err)
	}
	if _, err := h.svc.CurrentInputs(ctx, gen.ID); !errors.Is(err, store.ErrUnreadable) {
		t.Errorf("CurrentInputs = %v; want ErrUnreadable", err)
	}
	if _, err := h.svc.StartBuild(ctx, "adam", gen.ID); !errors.Is(err, store.ErrUnreadable) {
		t.Errorf("StartBuild = %v; want ErrUnreadable", err)
	}
}
