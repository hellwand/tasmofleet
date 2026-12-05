package builder

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
)

// fakeCommit is the commit fakeSource reports for every tree.
const fakeCommit = "0123456789abcdef0123456789abcdef01234567"

// devProfile stores a development profile for ESP8266.
func (h *harness) devProfile(name string) model.BuildProfile {
	h.t.Helper()
	p, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Name: name, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: builderapi.Development,
		Files: map[string][]byte{"user_config_override.h": []byte(overrideH)}})
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// Why (#898): a development build has no release tag that could name its image. The image must be filed under the
// version the builder read from the tree (16.0.0.1), never under the word "development" (custom firmware refuses it,
// after a whole compile), it must be marked as a development image for the update page, and the build must keep the
// commit and version it was made from, which is the only record of what a development build contains.
func TestDevelopmentBuildIsFiledUnderTheReportedVersion(t *testing.T) {
	h := newHarness(t, false)
	p := h.devProfile("lab")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildSucceeded || got.SourceVersion != "16.0.0.1" || got.SourceCommit != fakeCommit || got.TasmotaTag != builderapi.Development {
		t.Fatalf("build = %+v; want succeeded at development with version 16.0.0.1 and the commit", got)
	}
	if stored, err := h.svc.Build(ctx, b.ID); err != nil || stored.SourceVersion != "16.0.0.1" || stored.SourceCommit != fakeCommit {
		t.Fatalf("stored build = %+v, %v; the page reads the source from the stored row", stored, err)
	}
	imgs, err := h.fw.(firmware.Custom).CustomImages(ctx)
	if err != nil || len(imgs) != 1 || imgs[0].Artifact.Release != "16.0.0.1" || !imgs[0].Development {
		t.Fatalf("custom images = %+v, %v; want one development image of 16.0.0.1", imgs, err)
	}
	for _, v := range []any{b, got, h.builds(p.ID)} {
		for _, sec := range secrets {
			if contains(jsonOf(t, v), sec) {
				t.Errorf("%T carries %q", v, sec)
			}
		}
	}
}

// Why (#898): a release build is also recorded with the source it was really built from, so the build page shows the
// commit of every new build. Its image stays filed under the tag, and it is no development image.
func TestReleaseBuildStoresTheReportedSource(t *testing.T) {
	h := newHarness(t, false)
	p := h.profile("plugs", model.ChipESP8266, "tasmota")
	b, err := h.svc.StartBuild(ctx, "adam", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := h.wait(b.ID)
	if got.State != model.BuildSucceeded || got.SourceVersion != "15.0.1" || got.SourceCommit != fakeCommit {
		t.Fatalf("build = %+v; want succeeded with version 15.0.1 and the commit", got)
	}
	imgs, err := h.fw.(firmware.Custom).CustomImages(ctx)
	if err != nil || len(imgs) != 1 || imgs[0].Artifact.Release != "15.0.1" || imgs[0].Development {
		t.Fatalf("custom images = %+v, %v; want one release image of 15.0.1", imgs, err)
	}
}

// Why (#898, version skew): a builder from before 0.55.0 does not build the development branch and answers such a
// request with "tasmota must be a release tag", which tells the admin nothing about the real fix. TasmoFleet must ask
// the builder first and end the build with the one fixed text that names the fix, without sending the profile (its
// files hold passwords) to a builder that cannot use it.
func TestDevelopmentBuildOnAnOldBuilderFailsWithTheFixedText(t *testing.T) {
	for name, health := range map[string]string{
		"no features":   `{"version":"0.54.1","busy":false}`,
		"other feature": `{"version":"0.54.1","busy":false,"features":["something"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			h, sc := edgeHarness(t, map[string]http.HandlerFunc{
				"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(health)) },
			})
			p := h.devProfile("lab")
			b, err := h.svc.StartBuild(ctx, "adam", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if b.State != model.BuildFailed || b.Error != msgTooOld {
				t.Fatalf("build = %+v; want failed with exactly %q", b, msgTooOld)
			}
			if stored, err := h.svc.Build(ctx, b.ID); err != nil || stored.Error != msgTooOld {
				t.Fatalf("stored build = %+v, %v", stored, err)
			}
			if sc.count.has("POST /v1/builds") {
				t.Errorf("the profile was sent to a builder that cannot build it: %v", sc.count.reqs)
			}
		})
	}
	t.Run("a builder that does not answer the question", func(t *testing.T) {
		h, sc := edgeHarness(t, map[string]http.HandlerFunc{"GET /v1/health": jsonAnswer(500, builderapi.ErrorBody{Error: "broken"})})
		b, err := h.svc.StartBuild(ctx, "adam", h.devProfile("lab").ID)
		if err != nil || b.State != model.BuildFailed || !strings.Contains(b.Error, "asking the builder what it can build failed") || sc.count.has("POST /v1/builds") {
			t.Fatalf("build = %+v, %v; want failed with the reason and nothing sent", b, err)
		}
	})
	t.Run("a release build still goes to the old builder", func(t *testing.T) {
		h, sc := edgeHarness(t, map[string]http.HandlerFunc{
			"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"version":"0.54.1"}`)) },
		})
		p := h.profile("plugs", model.ChipESP8266, "tasmota")
		if b, err := h.svc.StartBuild(ctx, "adam", p.ID); err != nil || b.State != model.BuildQueued || !sc.count.has("POST /v1/builds") {
			t.Fatalf("StartBuild = %+v, %v; a release build needs no feature", b, err)
		}
	})
}

// imageRoutes is a builder that reports a succeeded build with source st and serves a matching ESP8266 image.
func imageRoutes(t *testing.T, st builderapi.Build) map[string]http.HandlerFunc {
	t.Helper()
	img := make([]byte, 1100)
	hdr, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "firmware-headers", "tasmota.bin.gz.hdr"))
	if err != nil {
		t.Fatal(err)
	}
	copy(img, hdr)
	sum := sha256.Sum256(img)
	st.State, st.Image = builderapi.StateSucceeded, &builderapi.Image{Name: "tasmota.bin", Size: int64(len(img)), SHA256: hex.EncodeToString(sum[:])}
	return map[string]http.HandlerFunc{
		"GET /v1/builds/{id}":       jsonAnswer(200, st),
		"GET /v1/builds/{id}/image": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(img) },
	}
}

// Why (#898): the reported source decides under which version an image is offered for rollout. A development build
// without a version or a commit cannot be named, a commit that is not a full hash is not a commit, and a release build
// whose reported version is not its tag was built from something else: each must fail before anything is stored, so no
// image is offered under a version it does not have. A builder from before 0.55.0 reports no source for a release
// build, which must keep working with the tag as its version.
func TestReportedSourceDecidesWhetherTheImageIsStored(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dev         bool
		st          builderapi.Build
		wantErr     string // "" = succeeded
		wantVersion string
		wantCommit  string
	}{
		{"development without version", true, builderapi.Build{Commit: fakeCommit}, "no version or no commit", "", ""},
		{"development without commit", true, builderapi.Build{Version: "16.0.0.1"}, "no version or no commit", "", ""},
		{"development with a short commit", true, builderapi.Build{Version: "16.0.0.1", Commit: "0123abc"}, "not a full commit hash", "", ""},
		{"development reporting the word development", true, builderapi.Build{Version: "development", Commit: fakeCommit}, "version must be dotted numbers", "", ""},
		{"release with another version", false, builderapi.Build{Version: "15.0.2", Commit: fakeCommit}, `reported version "15.0.2" for the tag v15.0.1`, "", ""},
		{"release with a malformed commit", false, builderapi.Build{Version: "15.0.1", Commit: strings.ToUpper(fakeCommit)}, "not a full commit hash", "", ""},
		{"release from an old builder", false, builderapi.Build{}, "", "15.0.1", ""},
		{"development", true, builderapi.Build{Version: "16.0.0.1", Commit: fakeCommit}, "", "16.0.0.1", fakeCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := edgeHarness(t, imageRoutes(t, tc.st))
			pc := &publishCounter{Images: h.svc.images}
			h.svc.images = pc
			p := h.profile("p", model.ChipESP8266, "tasmota")
			if tc.dev {
				p = h.devProfile("d")
			}
			b, err := h.svc.StartBuild(ctx, "adam", p.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := h.wait(b.ID)
			if tc.wantErr != "" {
				if got.State != model.BuildFailed || !strings.Contains(got.Error, tc.wantErr) || pc.count() != 0 || got.SourceVersion != "" || got.SourceCommit != "" {
					t.Fatalf("build = %+v, stored %d; want failed with %q and nothing stored", got, pc.count(), tc.wantErr)
				}
				return
			}
			if got.State != model.BuildSucceeded || got.SourceVersion != tc.wantVersion || got.SourceCommit != tc.wantCommit || pc.count() != 1 {
				t.Fatalf("build = %+v, stored %d; want succeeded at %s (commit %q)", got, pc.count(), tc.wantVersion, tc.wantCommit)
			}
			imgs, err := h.fw.(firmware.Custom).CustomImages(ctx)
			if err != nil || len(imgs) != 1 || imgs[0].Artifact.Release != tc.wantVersion {
				t.Fatalf("custom images = %+v, %v; want the image filed under %s", imgs, err, tc.wantVersion)
			}
		})
	}
}

// Why (#898): a development profile builds the newest commit, so there is no release for it to follow, and a shared
// part is never built on its own. The switch must be refused on save for both, also when an edit turns a following
// release profile into a development one; on a release profile (uploaded or generated) it is kept.
func TestFollowIsRefusedForDevelopmentAndSharedParts(t *testing.T) {
	h := newHarness(t, false)
	rel := ProfileInput{Name: "plugs", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", FollowReleases: true}
	p, err := h.svc.CreateProfile(ctx, "adam", rel)
	if err != nil || !p.FollowReleases {
		t.Fatalf("a following release profile: %+v, %v", p, err)
	}
	dev := rel
	dev.Name, dev.TasmotaTag = "lab", builderapi.Development
	if _, err := h.svc.CreateProfile(ctx, "adam", dev); !errors.Is(err, ErrInvalid) {
		t.Errorf("a following development profile: %v, want ErrInvalid", err)
	}
	edit := rel
	edit.TasmotaTag = builderapi.Development
	if _, err := h.svc.UpdateProfile(ctx, p.ID, edit); !errors.Is(err, ErrInvalid) {
		t.Errorf("switching a following profile to development: %v, want ErrInvalid", err)
	}
	if stored, _ := h.svc.Profile(ctx, p.ID); stored.TasmotaTag != "v15.0.1" || !stored.FollowReleases {
		t.Errorf("the refused edit changed the profile: %+v", stored)
	}
	dev.FollowReleases = false
	if _, err := h.svc.CreateProfile(ctx, "adam", dev); err != nil {
		t.Errorf("a development profile without follow: %v", err)
	}

	sp := h.shared("base")
	if _, err := h.svc.UpdateProfile(ctx, sp.ID, ProfileInput{Name: "base", FollowReleases: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a following shared part: %v, want ErrInvalid", err)
	}
	g, err := h.svc.CreateProfile(ctx, "adam", ProfileInput{Kind: model.BuildKindGenerated, Name: "kitchen", Family: model.ChipESP8266, Env: "tasmota",
		TasmotaTag: "v15.0.1", SharedID: sp.ID, FollowReleases: true})
	if err != nil || !g.FollowReleases {
		t.Errorf("a following generated profile: %+v, %v", g, err)
	}
	gdev := ProfileInput{Kind: model.BuildKindGenerated, Name: "kitchen", Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: builderapi.Development,
		SharedID: sp.ID, FollowReleases: true}
	if _, err := h.svc.UpdateProfile(ctx, g.ID, gdev); !errors.Is(err, ErrInvalid) {
		t.Errorf("a following generated development profile: %v, want ErrInvalid", err)
	}
	gdev.TasmotaTag = "15.0.1" // the release rule comes first and still holds
	if _, err := h.svc.UpdateProfile(ctx, g.ID, gdev); !errors.Is(err, ErrInvalid) {
		t.Errorf("a generated profile with a tag that is no release: %v, want ErrInvalid", err)
	}
}

// jsonOf is v as JSON, for the checks that no result carries a file's content.
func jsonOf(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
