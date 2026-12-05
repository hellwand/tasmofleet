package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
)

// publishCounter counts the images AddCustom stored. A stored image is listed in custom firmware and offered on the
// update page at once, so a count above zero means the image was published, however briefly.
type publishCounter struct {
	Images
	mu     sync.Mutex
	stored int
}

func (p *publishCounter) AddCustom(ctx context.Context, in firmware.CustomInput) (firmware.CustomImage, error) {
	ci, err := p.Images.AddCustom(ctx, in)
	if err == nil {
		p.mu.Lock()
		p.stored++
		p.mu.Unlock()
	}
	return ci, err
}

func (p *publishCounter) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stored
}

// Why (#1550): an image in custom firmware is listed on the firmware page and offered on the update page as soon as
// it is stored. A built image whose bytes are not the ones the builder described, or whose header names another chip
// family than the profile's, must never be stored, not even for the moment before a delete: a person who picks it
// in that moment, or a delete that fails, would leave an image nobody checked where it can be rolled out.
func TestARefusedImageIsNeverPublished(t *testing.T) {
	img := make([]byte, 1100)
	hdr, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "firmware-headers", "tasmota.bin.gz.hdr"))
	if err != nil {
		t.Fatal(err)
	}
	copy(img, hdr)
	sum := sha256.Sum256(img)
	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(img) }
	described := func(im builderapi.Image) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"GET /v1/builds/{id}/image": serve,
			"GET /v1/builds/{id}": jsonAnswer(200, builderapi.Build{State: builderapi.StateSucceeded, Image: &im})}
	}
	for name, tc := range map[string]struct {
		harness func(t *testing.T) *harness
		want    string
	}{
		"size": {func(t *testing.T) *harness {
			h, _ := edgeHarness(t, described(builderapi.Image{Name: "tasmota.bin", Size: int64(len(img)) - 1, SHA256: hex.EncodeToString(sum[:])}))
			return h
		}, "not the one the builder described"},
		"sha256": {func(t *testing.T) *harness {
			h, _ := edgeHarness(t, described(builderapi.Image{Name: "tasmota.bin", Size: int64(len(img)), SHA256: strings.Repeat("0", 64)}))
			return h
		}, "not the one the builder described"},
		"larger than custom firmware takes": {func(t *testing.T) *harness {
			h, _ := edgeHarness(t, described(builderapi.Image{Name: "tasmota.bin", Size: firmware.MaxCustomUpload + 1, SHA256: hex.EncodeToString(sum[:])}))
			return h
		}, "larger than custom firmware takes"},
		"chip family": {func(t *testing.T) *harness {
			h := newHarness(t, false)
			h.runner.set(func(f *fakeRunner) { f.hdr = "tasmota32.bin.hdr" })
			return h
		}, "esp32"},
	} {
		t.Run(name, func(t *testing.T) {
			h := tc.harness(t)
			pc := &publishCounter{Images: h.svc.images}
			h.svc.images = pc
			got := h.build() // a profile for ESP8266
			if got.State != model.BuildFailed || got.ArtifactID != 0 || !strings.Contains(got.Error, tc.want) {
				t.Fatalf("build = %+v; want failed with %q", got, tc.want)
			}
			if n := pc.count(); n != 0 {
				t.Errorf("the refused image was stored %d time(s) before it was refused", n)
			}
			if imgs, err := h.fw.(firmware.Custom).CustomImages(ctx); err != nil || len(imgs) != 0 {
				t.Errorf("custom firmware lists %+v, %v; want nothing", imgs, err)
			}
		})
	}
	t.Run("a matching image is stored once", func(t *testing.T) {
		h, _ := edgeHarness(t, described(builderapi.Image{Name: "tasmota.bin", Size: int64(len(img)), SHA256: hex.EncodeToString(sum[:])}))
		pc := &publishCounter{Images: h.svc.images}
		h.svc.images = pc
		if got := h.build(); got.State != model.BuildSucceeded || got.ArtifactID == 0 || pc.count() != 1 {
			t.Fatalf("build = %+v, stored %d; want one stored image", got, pc.count())
		}
	})
}

// Why (#1550): a built image can be rolled out like an uploaded one, and an upload leaves a firmware.custom.upload
// row. So every build leaves exactly one firmware.builder.build.end row whichever way it ends (an image, a failed
// compile, a refused image, a cancel, a stop of TasmoFleet, a restart, the builder refusing the build), by the person
// who started it, naming the artifact on success and the reason otherwise. No row may carry a password of the
// profile or the builder token. When the builder refuses the build at once, the end row is written before the web
// handler writes the start row (StartBuild returns first), so the log shows the end above the start.
func TestEveryBuildEndIsAuditedOnce(t *testing.T) {
	type outcome struct {
		h     *harness
		b     model.FirmwareBuild
		actor string
	}
	start := func(t *testing.T, h *harness) model.FirmwareBuild {
		t.Helper()
		p := h.profile("p", model.ChipESP8266, "tasmota")
		b, err := h.svc.StartBuild(ctx, "adam", p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	held := func(t *testing.T) (*harness, model.FirmwareBuild) {
		h := newHarness(t, false)
		h.runner.set(func(f *fakeRunner) { f.gate = make(chan struct{}) })
		b := start(t, h)
		h.waitRunning(b.ID)
		return h, b
	}
	for name, tc := range map[string]struct {
		run    func(t *testing.T) outcome
		state  model.BuildState
		result string
		reason string
	}{
		"image": {func(t *testing.T) outcome {
			h := newHarness(t, false)
			return outcome{h, h.wait(start(t, h).ID), "adam"}
		}, model.BuildSucceeded, "ok", ""},
		"compile fails": {func(t *testing.T) outcome {
			h := newHarness(t, false)
			h.runner.set(func(f *fakeRunner) { f.fail = true })
			return outcome{h, h.wait(start(t, h).ID), "adam"}
		}, model.BuildFailed, "failed", "the build failed"},
		"image refused": {func(t *testing.T) outcome {
			h := newHarness(t, false)
			h.runner.set(func(f *fakeRunner) { f.hdr = "tasmota32.bin.hdr" })
			return outcome{h, h.wait(start(t, h).ID), "adam"}
		}, model.BuildFailed, "failed", "esp32"},
		"cancel": {func(t *testing.T) outcome {
			h, b := held(t)
			if err := h.svc.CancelBuild(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			return outcome{h, h.wait(b.ID), "adam"}
		}, model.BuildCancelled, "failed", "cancelled"},
		"TasmoFleet stops": {func(t *testing.T) outcome {
			h, b := held(t)
			h.svc.Close()
			got, _ := h.svc.Build(ctx, b.ID)
			return outcome{h, got, "adam"}
		}, model.BuildFailed, "failed", "TasmoFleet stopped during the build"},
		"builder refuses the build": {func(t *testing.T) outcome {
			h, _ := edgeHarness(t, map[string]http.HandlerFunc{"POST /v1/builds": jsonAnswer(400, builderapi.ErrorBody{Error: "no thanks " + testToken})})
			return outcome{h, start(t, h), "adam"}
		}, model.BuildFailed, "failed", "no thanks"},
		"restart during the build": {func(t *testing.T) outcome {
			h, _ := edgeHarness(t, nil)
			id, err := h.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileName: "p", State: model.BuildRunning, RemoteID: "r9", StartedBy: "eve"})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.svc.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			got, _ := h.svc.Build(ctx, id)
			return outcome{h, got, "eve"}
		}, model.BuildFailed, "failed", "TasmoFleet restarted during the build"},
	} {
		t.Run(name, func(t *testing.T) {
			o := tc.run(t)
			if o.b.State != tc.state {
				t.Fatalf("build = %+v; want %s", o.b, tc.state)
			}
			ends := o.h.aud.ends(o.b.ID)
			if len(ends) != 1 {
				t.Fatalf("%d build.end rows for build %d; want exactly one: %+v", len(ends), o.b.ID, o.h.aud.events)
			}
			e := ends[0]
			var d map[string]any
			if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
				t.Fatalf("detail %q: %v", e.Detail, err)
			}
			if e.Actor != o.actor || e.Result != tc.result || d["state"] != string(tc.state) || d["profile"] != "p" {
				t.Errorf("row = %+v; want actor %s, result %s, state %s, profile p", e, o.actor, tc.result, tc.state)
			}
			if tc.result == "ok" {
				imgs, err := o.h.fw.(firmware.Custom).CustomImages(ctx)
				if err != nil || len(imgs) != 1 {
					t.Fatalf("custom images = %+v, %v", imgs, err)
				}
				a := imgs[0].Artifact
				if d["artifact"] != float64(o.b.ArtifactID) || d["label"] != imgs[0].Label || d["release"] != a.Release || d["file"] != a.Filename ||
					d["family"] != string(a.Family) || d["sha256"] != a.SHA256 || d["size"] != float64(a.Size) || d["reason"] != nil {
					t.Errorf("detail = %v; want the stored image %+v (%s)", d, a, imgs[0].Label)
				}
			} else if r, _ := d["reason"].(string); !strings.Contains(r, tc.reason) || d["artifact"] != nil {
				t.Errorf("detail = %v; want the reason %q and no artifact", d, tc.reason)
			}
			o.h.aud.mu.Lock()
			defer o.h.aud.mu.Unlock()
			for _, ev := range o.h.aud.events {
				for _, s := range append([]string{testToken, "wifi-secret-1"}, secrets...) {
					if strings.Contains(ev.Detail, s) || strings.Contains(ev.Target, s) {
						t.Errorf("audit row %s carries %q: %s", ev.Action, s, ev.Detail)
					}
				}
			}
		})
	}
}
