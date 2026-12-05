package store

import (
	"errors"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// linkFixture is a device, a profile and three stored images: one a succeeded build of the profile made, one a plain
// upload, and one a failed build left behind, with their custom keys.
type linkFixture struct {
	s                              *SQLite
	dev                            model.DeviceID
	profile                        model.BuildProfileID
	build                          model.BuildID
	builtKey, uploadKey, failedKey string
}

func newLinkFixture(t *testing.T) linkFixture {
	t.Helper()
	s, _, _ := newStore(t)
	dev, err := s.CreateDevice(ctx, model.Device{Name: "plug", Address: "10.0.0.1", Port: 80})
	if err != nil {
		t.Fatal(err)
	}
	prof, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v16.1.0"},
		map[string][]byte{"user_config_override.h": []byte("#define X 1\n")})
	if err != nil {
		t.Fatal(err)
	}
	image := func(key, sha string) model.ArtifactID {
		id, err := s.PutArtifact(ctx, model.Artifact{Release: "16.1.0", Filename: "tasmota.bin.gz", Family: model.ChipESP8266, Variant: "tasmota",
			Size: 10, SHA256: sha, Source: "custom", Custom: key, FetchedAt: time.Unix(1000, 0)})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PutCustomMeta(ctx, CustomMeta{ArtifactID: id, Label: key, UploadedAt: time.Unix(1000, 0)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	f := linkFixture{s: s, dev: dev, profile: prof, builtKey: "aaaaaaaaaa", uploadKey: "bbbbbbbbbb", failedKey: "cccccccccc"}
	built := image(f.builtKey, "aa")
	image(f.uploadKey, "bb")
	failed := image(f.failedKey, "cc")
	if f.build, err = s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: prof, ProfileName: "plugs", State: model.BuildSucceeded, ArtifactID: built}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: prof, ProfileName: "plugs", State: model.BuildFailed, ArtifactID: failed}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f linkFixture) link(t *testing.T) (BuildLink, bool) {
	t.Helper()
	l, err := f.s.DeviceBuildLink(ctx, f.dev)
	if errors.Is(err, ErrNotFound) {
		return l, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return l, true
}

// Why (#897): the device page names the profile a device's firmware came from, and the update page lists that
// profile's newest build first for it. Only an image a succeeded build made is a built image; installing anything
// else (an upstream release, a plain upload, the leftover of a failed build) means the device no longer runs a
// built image, and a link kept then would name a profile the device does not run.
func TestOnlyTheImageOfASucceededBuildLinksTheDevice(t *testing.T) {
	t0 := time.Unix(5000, 0)
	for _, tc := range []struct {
		name string
		key  func(linkFixture) string
	}{
		{"upstream release", func(linkFixture) string { return "" }},
		{"plain upload", func(f linkFixture) string { return f.uploadKey }},
		{"image of a failed build", func(f linkFixture) string { return f.failedKey }},
		{"unknown key", func(linkFixture) string { return "dddddddddd" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLinkFixture(t)
			if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, f.builtKey, t0); err != nil {
				t.Fatal(err)
			}
			l, ok := f.link(t)
			if !ok || l.ProfileID != f.profile || l.ProfileName != "plugs" || l.BuildID != f.build || !l.LinkedAt.Equal(t0) {
				t.Fatalf("after installing the built image: %+v %v; want profile %d build %d", l, ok, f.profile, f.build)
			}
			if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, tc.key(f), t0.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if l, ok := f.link(t); ok {
				t.Fatalf("the device still names profile %+v after installing something else", l)
			}
		})
	}
}

// Why: the link is written off the OTA engine's thread, so two writes for one device can land out of order. The one
// of the later install must win: an older write neither replaces nor removes a newer link.
func TestAnOlderInstallNeverOverwritesANewerLink(t *testing.T) {
	f := newLinkFixture(t)
	t0 := time.Unix(5000, 0)
	if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, f.builtKey, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, "", t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.link(t); !ok {
		t.Fatal("an older upstream install removed the newer link")
	}
	if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, f.builtKey, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if l, _ := f.link(t); !l.LinkedAt.Equal(t0) {
		t.Fatalf("an older write replaced the link: %+v", l)
	}
}

// Why: the link must not outlive what it names. A deleted device or profile takes it along (CASCADE); a pruned build
// leaves the profile, which is still what the device runs.
func TestTheLinkEndsWithItsDeviceOrProfile(t *testing.T) {
	f := newLinkFixture(t)
	if err := f.s.SetDeviceBuildFromInstall(ctx, f.dev, f.builtKey, time.Unix(5000, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.ExecContext(ctx, `DELETE FROM firmware_builds WHERE id = ?`, f.build); err != nil {
		t.Fatal(err)
	}
	if l, ok := f.link(t); !ok || l.BuildID != 0 || l.ProfileID != f.profile {
		t.Fatalf("a pruned build must keep the profile link: %+v %v", l, ok)
	}
	all, err := f.s.DeviceBuildLinks(ctx)
	if err != nil || len(all) != 1 || all[f.dev].ProfileName != "plugs" {
		t.Fatalf("DeviceBuildLinks = %+v, %v", all, err)
	}
	if err := f.s.DeleteBuildProfile(ctx, f.profile); err != nil {
		t.Fatal(err)
	}
	if l, ok := f.link(t); ok {
		t.Fatalf("the link outlived its profile: %+v", l)
	}

	g := newLinkFixture(t)
	if err := g.s.SetDeviceBuildFromInstall(ctx, g.dev, g.builtKey, time.Unix(5000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := g.s.DeleteDevice(ctx, g.dev); err != nil {
		t.Fatal(err)
	}
	if all, err := g.s.DeviceBuildLinks(ctx); err != nil || len(all) != 0 {
		t.Fatalf("the link outlived its device: %+v, %v", all, err)
	}
}

// Why (#897): the update page labels a built image with its profile and orders it by the device's link; a plain
// upload or the leftover of a failed build must not look built.
func TestCustomMetaNamesTheBuildOnlyForASucceededBuild(t *testing.T) {
	f := newLinkFixture(t)
	metas, err := f.s.ListCustomMeta(ctx)
	if err != nil || len(metas) != 3 {
		t.Fatalf("ListCustomMeta = %+v, %v", metas, err)
	}
	for _, m := range metas {
		built := m.Label == f.builtKey
		if built && (m.BuildID != f.build || m.ProfileID != f.profile || m.ProfileName != "plugs") {
			t.Errorf("the built image does not name its build: %+v", m)
		}
		if !built && (m.BuildID != 0 || m.ProfileID != 0 || m.ProfileName != "") {
			t.Errorf("%s is named as built: %+v", m.Label, m)
		}
	}
	if err := f.s.DeleteBuildProfile(ctx, f.profile); err != nil {
		t.Fatal(err)
	}
	metas, err = f.s.ListCustomMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range metas {
		if m.Label == f.builtKey && (m.ProfileID != 0 || m.ProfileName != "plugs") {
			t.Errorf("a deleted profile's image keeps the build's snapshot name: %+v", m)
		}
	}
}
