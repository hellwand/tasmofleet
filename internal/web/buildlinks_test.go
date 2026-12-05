package web

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// fakeLinks is the build profile link of each device (#897).
type fakeLinks map[model.DeviceID]store.BuildLink

func (f fakeLinks) DeviceBuildLink(_ context.Context, id model.DeviceID) (store.BuildLink, error) {
	if l, ok := f[id]; ok {
		return l, nil
	}
	return store.BuildLink{}, store.ErrNotFound
}

func (f fakeLinks) DeviceBuildLinks(context.Context) (map[model.DeviceID]store.BuildLink, error) {
	return f, nil
}

// Why (#897): a person who updates a device built with a profile should find that profile's newest build at the top of
// the images, named by its profile. It must stay a suggestion by place only: never checked (C11), and the other images
// keep their newest-first order behind it. Every image card names its chip, which select.js narrows the offer by (C3);
// an upstream release fits every chip and carries none.
func TestReleaseOptionsPutTheLinkedProfilesNewestBuildFirstUnchecked(t *testing.T) {
	img := func(key string, fam model.ChipFamily, build model.BuildID, prof model.BuildProfileID) firmware.CustomImage {
		ci := firmware.CustomImage{Artifact: model.Artifact{Custom: key, Release: "16.1.0", Family: fam}, Label: key, BuildID: build, ProfileID: prof}
		if prof != 0 {
			ci.ProfileName = "plugs"
		}
		return ci
	}
	uploads := []firmware.CustomImage{ // newest first, as CustomImages lists them
		img("upload", model.ChipESP32, 0, 0),
		img("new", model.ChipESP8266, 9, 3),
		img("old", model.ChipESP8266, 8, 3),
		img("other", model.ChipESP8266, 7, 4),
	}
	rels := []firmware.Release{{Version: "16.1.0"}}
	values := func(cards []ui.Option) []string {
		var out []string
		for _, c := range cards {
			out = append(out, c.Value)
		}
		return out
	}
	cards, _ := releaseOptions(rels, uploads, "16.1.0")
	cards = linkedFirst(cards, uploads, nil)
	if got, want := strings.Join(values(cards), " "), "16.1.0 custom:upload custom:new custom:old custom:other"; got != want {
		t.Fatalf("without a link the images keep their order: %s, want %s", got, want)
	}
	cards, _ = releaseOptions(rels, uploads, "16.1.0")
	cards = linkedFirst(cards, uploads, map[model.BuildProfileID]bool{3: true})
	if got, want := strings.Join(values(cards), " "), "16.1.0 custom:new custom:upload custom:old custom:other"; got != want {
		t.Fatalf("the linked profile's newest build must come first among the images: %s, want %s", got, want)
	}
	for _, c := range cards {
		if c.Checked != (c.Value == "16.1.0") {
			t.Errorf("%s: checked %v; only the chosen release is checked", c.Value, c.Checked)
		}
		fam, isImage := c.Attrs["data-image-family"]
		if isImage != strings.HasPrefix(c.Value, customReleasePrefix) {
			t.Errorf("%s: data-image-family %v; every image card and only those name a chip", c.Value, c.Attrs)
		}
		if c.Value == "custom:upload" && fam != "esp32" {
			t.Errorf("the upload names %v, want its own chip esp32", fam)
		}
	}
	if cards[1].Label != "Built: plugs (16.1.0)" || cards[2].Label != "Custom firmware 16.1.0" {
		t.Errorf("labels %q, %q: a built image is named by its profile, an upload is not", cards[1].Label, cards[2].Label)
	}
}

// Why (#898): a build of the newest development commit is a test image. Its card says so in its label (the person
// must not take it for a release build), the label carries the version the builder reported, and no card of the
// custom group is ever checked unless the person came from its build page (C11). The labels of release builds do not
// change.
func TestReleaseOptionsLabelADevelopmentBuildAndNeverCheckIt(t *testing.T) {
	mk := func(key, ver string, dev bool) firmware.CustomImage {
		return firmware.CustomImage{Artifact: model.Artifact{Custom: key, Release: ver, Family: model.ChipESP32}, Label: key,
			BuildID: 9, ProfileID: 4, ProfileName: "dev plugs", Development: dev}
	}
	uploads := []firmware.CustomImage{mk("dev", "16.1.0.2", true), mk("rel", "16.1.0", false)}
	rels := []firmware.Release{{Version: "16.1.0"}}
	for _, chosen := range []string{"", "16.1.0", "custom:rel"} {
		cards, _ := releaseOptions(rels, uploads, chosen)
		if got := cards[1]; got.Label != "Built (development): dev plugs (16.1.0.2)" || got.Checked {
			t.Errorf("chosen %q: development card %q checked %v, want the development label and unchecked", chosen, got.Label, got.Checked)
		}
		if got := cards[2]; got.Label != "Built: dev plugs (16.1.0)" {
			t.Errorf("chosen %q: a release build is labelled %q, want it unchanged", chosen, got.Label)
		}
	}
	// The build page's link names the image: that is the person's own click, so only then it is checked.
	cards, _ := releaseOptions(rels, uploads, "custom:dev")
	if !cards[1].Checked || cards[2].Checked {
		t.Errorf("chosen custom:dev: checked %v/%v, want the development card only", cards[1].Checked, cards[2].Checked)
	}
}

// Why (#897): only the devices the server selected order the images; a linked device that is not selected must not
// move its profile's build up.
func TestLinkedProfilesAreThoseOfTheSelectedDevices(t *testing.T) {
	h := &handler{d: Deps{BuildLinks: fakeLinks{1: {ProfileID: 3}, 2: {ProfileID: 4}}}}
	got := h.linkedProfiles(t.Context(), []updateOption{{Device: model.Device{ID: 1}, Selected: true}, {Device: model.Device{ID: 2}}, {Device: model.Device{ID: 5}, Selected: true}})
	if len(got) != 1 || !got[3] {
		t.Fatalf("linked = %v, want only profile 3", got)
	}
}

// Why (#897): the update page offers a built image through the same card as an upload; the page must carry its label
// and chip to the browser and never preselect it, also when the device's link puts it first.
func TestUpdatePageShowsTheBuiltImageFirstForALinkedDevice(t *testing.T) {
	e, _, st := customEnv(t, func(d *Deps) { d.BuildLinks = fakeLinks{1: {DeviceID: 1, ProfileID: 1, ProfileName: "plugs"}} })
	for i, label := range []string{"built", "plain"} {
		ct, body := uploadForm(t, [][2]string{{"label", label}, {"version", "16.0.0.5"}, {"variant", ""}}, "x.bin", append(headerOf(t, "tasmota.bin.gz"), byte(i)))
		if resp, out := e.uploadFirmware(t, "admin", ct, body); resp.StatusCode != 200 {
			t.Fatalf("upload %s: %d %s", label, resp.StatusCode, out)
		}
	}
	metas, err := st.ListCustomMeta(t.Context())
	if err != nil || len(metas) != 2 || metas[1].Label != "built" {
		t.Fatalf("metas %+v, %v", metas, err)
	}
	prof, err := st.CreateBuildProfile(t.Context(), model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v16.0.0.5"},
		map[string][]byte{"user_config_override.h": []byte("x")})
	if err != nil || prof != 1 {
		t.Fatalf("profile %d, %v", prof, err)
	}
	if _, err := st.CreateFirmwareBuild(t.Context(), model.FirmwareBuild{ProfileID: prof, ProfileName: "plugs", State: model.BuildSucceeded, ArtifactID: metas[1].ArtifactID}); err != nil {
		t.Fatal(err)
	}
	order := func(body string) string {
		var out []string
		for _, m := range regexp.MustCompile(`<b>(Built: [^<]*|Custom firmware [^<]*)</b>`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, " | ")
	}
	_, none := e.do(t, "GET", "/updates/new", "operator", nil)
	if got := order(none); got != "Custom firmware 16.0.0.5 | Built: plugs (16.0.0.5)" {
		t.Errorf("nothing selected: %q, want the images newest first", got)
	}
	_, sel := e.do(t, "GET", "/updates/new?id=1", "operator", nil)
	if got := order(sel); got != "Built: plugs (16.0.0.5) | Custom firmware 16.0.0.5" {
		t.Errorf("device 1 selected: %q, want its profile's build first", got)
	}
	if regexp.MustCompile(`value="custom:[^"]*" checked`).MatchString(sel) {
		t.Error("a built image must never be preselected (C11)")
	}
	if strings.Count(sel, `data-image-family="esp8266"`) != 2 || !strings.Contains(sel, "data-image-hint") {
		t.Errorf("every image card names its chip, and the page has the place for the reason:\n%s", between(sel, "2 · Release", "3 · Options"))
	}
}

// Why (#897): the device page says which profile a device's firmware was built with, so a person knows what to rebuild.
// Only admins may open the builder, and only while it is switched on; an operator reads the name as text, and a device
// without a link shows no row.
func TestDevicePageNamesTheBuildProfile(t *testing.T) {
	links := fakeLinks{1: {DeviceID: 1, ProfileID: 7, ProfileName: "<b>plugs</b>"}}
	on := builderEnv(t, true, func(d *Deps) { d.BuildLinks = links })
	_, admin := on.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(admin, "<dt>Firmware</dt>") || !strings.Contains(admin, "Built with profile &lt;b&gt;plugs&lt;/b&gt;") {
		t.Fatalf("the row is missing or not escaped:\n%s", between(admin, `id="dc-ident"`, "</section>"))
	}
	if !strings.Contains(admin, `href="/tf/firmware/builder/profiles/7"`) {
		t.Errorf("admins get the link to the profile:\n%s", between(admin, `id="dc-ident"`, "</section>"))
	}
	_, op := on.do(t, "GET", "/devices/1", "operator", nil)
	if !strings.Contains(op, "Built with profile") || strings.Contains(op, "/firmware/builder") {
		t.Errorf("an operator reads the profile without a link to the builder")
	}
	if _, other := on.do(t, "GET", "/devices/2", "admin", nil); strings.Contains(other, "Built with profile") {
		t.Errorf("a device without a link shows the row")
	}
	off := builderEnv(t, false, func(d *Deps) { d.BuildLinks = links })
	if _, admin := off.do(t, "GET", "/devices/1", "admin", nil); !strings.Contains(admin, "Built with profile") || strings.Contains(admin, "/firmware/builder/profiles/7") {
		t.Errorf("with the builder off the name stays and the link goes")
	}
}
