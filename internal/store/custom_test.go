package store

import (
	"errors"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why: provenance of an uploaded image (who, which label) must survive a
// restart and must not outlive the image; a stale row would show a label for
// a file that no longer exists.
func TestCustomMetaRoundTripAndCascade(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.PutArtifact(ctx, model.Artifact{Release: "16.0.0.9", Filename: "tasmota.bin.gz", Family: model.ChipESP8266,
		Variant: "tasmota", Size: 10, SHA256: "ab", Source: "custom", FetchedAt: time.Unix(1000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	m := CustomMeta{ArtifactID: id, Label: "my build", OriginalName: "x.bin", UploadedBy: "admin", UploadedAt: time.Unix(2000, 0)}
	if err := s.PutCustomMeta(ctx, m); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListCustomMeta(ctx)
	if err != nil || len(got) != 1 || got[0].Label != "my build" || got[0].UploadedBy != "admin" || !got[0].UploadedAt.Equal(m.UploadedAt) {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if err := s.DeleteArtifact(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ListCustomMeta(ctx); len(got) != 0 {
		t.Fatalf("meta outlived its artifact: %+v", got)
	}
	if err := s.PutCustomMeta(ctx, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("meta for a missing artifact must be refused, got %v", err)
	}
}

// Why: a self-built image carries the version and file name of the upstream
// release it was built from. Both must live in the table side by side, and the
// upstream lookup must never return the upload (it would be served as official).
func TestCustomArtifactCoexistsWithUpstreamOfTheSameReleaseAndName(t *testing.T) {
	s, _, _ := newStore(t)
	base := model.Artifact{Release: "16.0.0", Filename: "tasmota.bin.gz", Family: model.ChipESP8266, Variant: "tasmota", Size: 10, SHA256: "aa", FetchedAt: time.Unix(1000, 0)}
	up := base
	up.Source = "github"
	upID, err := s.PutArtifact(ctx, up)
	if err != nil {
		t.Fatal(err)
	}
	mine := base
	mine.Source, mine.Custom, mine.SHA256 = "custom", "abcdef0123", "bb"
	myID, err := s.PutArtifact(ctx, mine)
	if err != nil {
		t.Fatalf("same release and name as upstream: %v", err)
	}
	if _, err := s.PutArtifact(ctx, mine); !errors.Is(err, ErrConflict) {
		t.Errorf("the same upload twice: %v", err)
	}
	got, err := s.FindArtifact(ctx, "16.0.0", "tasmota.bin.gz")
	if err != nil || got.ID != upID || got.Custom != "" {
		t.Fatalf("FindArtifact = %+v, %v", got, err)
	}
	got, err = s.FindCustomArtifact(ctx, "abcdef0123", "16.0.0", "tasmota.bin.gz")
	if err != nil || got.ID != myID || got.Release != "16.0.0" || got.Custom != "abcdef0123" {
		t.Fatalf("FindCustomArtifact = %+v, %v", got, err)
	}
	if _, err := s.FindCustomArtifact(ctx, "0000000000", "16.0.0", "tasmota.bin.gz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another key: %v", err)
	}
	if _, err := s.FindCustomArtifact(ctx, "", "16.0.0", "tasmota.bin.gz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an empty key must not reach upstream rows: %v", err)
	}
	all, _ := s.ListArtifacts(ctx)
	for _, a := range all {
		if a.Release != "16.0.0" {
			t.Errorf("the namespace prefix leaked: %+v", a)
		}
	}
}

// Why (#898): an image built from the development branch must never be offered like a release build. Its version
// (16.0.0.1) looks like a release, so the only proof of its channel is the tag of the build that made it, which the
// listing must carry; a release build carries its release tag and a plain upload none.
func TestCustomMetaCarriesTheTagOfTheBuildThatMadeIt(t *testing.T) {
	s, _, _ := newStore(t)
	pid, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "lab", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "development"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	art := func(release string) model.ArtifactID {
		t.Helper()
		id, err := s.PutArtifact(ctx, model.Artifact{Release: release, Filename: "tasmota.bin.gz", Family: model.ChipESP8266, Variant: "tasmota", Size: 10,
			SHA256: release, Source: "custom", Custom: release, FetchedAt: time.Unix(1000, 0)})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PutCustomMeta(ctx, CustomMeta{ArtifactID: id, Label: release, UploadedBy: "adam", UploadedAt: time.Unix(2000, 0)}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	built := func(tag string, a model.ArtifactID) {
		t.Helper()
		id, err := s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: pid, ProfileName: "lab", TasmotaTag: tag, Env: "tasmota", State: model.BuildQueued})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateFirmwareBuild(ctx, model.FirmwareBuild{ID: id, State: model.BuildSucceeded, ArtifactID: a}); err != nil {
			t.Fatal(err)
		}
	}
	dev, rel, up := art("16.0.0.1"), art("15.0.1"), art("15.0.2")
	built("development", dev)
	built("v15.0.1", rel)
	metas, err := s.ListCustomMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[model.ArtifactID]string{dev: "development", rel: "v15.0.1", up: ""}
	for _, m := range metas {
		if m.BuildTag != want[m.ArtifactID] {
			t.Errorf("artifact %d (%s): build tag %q, want %q", m.ArtifactID, m.Label, m.BuildTag, want[m.ArtifactID])
		}
	}
	if len(metas) != 3 {
		t.Fatalf("listed %d images, want 3", len(metas))
	}
}
