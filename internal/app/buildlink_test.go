package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/metrics"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// builtImageKey stores a succeeded build of the profile "plugs" with its image and returns the image's key.
func builtImageKey(t *testing.T, st *store.SQLite) string {
	t.Helper()
	ctx := t.Context()
	prof, err := st.CreateBuildProfile(ctx, model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v16.1.0"},
		map[string][]byte{"user_config_override.h": []byte("#define X 1\n")})
	if err != nil {
		t.Fatal(err)
	}
	const key = "aaaaaaaaaa"
	art, err := st.PutArtifact(ctx, model.Artifact{Release: "16.1.0", Filename: "tasmota.bin.gz", Family: model.ChipESP8266, Variant: "tasmota",
		Size: 10, SHA256: "aa", Source: "custom", Custom: key, FetchedAt: time.Unix(1000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: prof, ProfileName: "plugs", State: model.BuildSucceeded, ArtifactID: art}); err != nil {
		t.Fatal(err)
	}
	return key
}

func linkedProfile(t *testing.T, st *store.SQLite, id model.DeviceID) string {
	t.Helper()
	l, err := st.DeviceBuildLink(t.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return l.ProfileName
}

// notifierFixture is a runtime whose job notifier can run: the event hub and the metrics it writes to.
func notifierFixture(t *testing.T) (*runtime, *store.SQLite, model.DeviceID) {
	t.Helper()
	a, st, ids, _ := fwFixture(t, "10.0.0.1")
	a.svc.Hub = events.NewHub(16)
	a.svc.Std = metrics.NewStandard(metrics.NewRegistry(), "test", false)
	a.buildLinks = st
	return a, st, ids[0]
}

// Why (#897): the device page names the profile a device's firmware came from. Only an update job that really
// installed the built image may say so: a skipped job (already on the target, no plan) installed nothing, a failed or
// cancelled one left the device on what it ran, a running one has not finished, and a policy, command, backup or
// template job installs no firmware. A push or an MQTT upload installs the image as much as a download does.
func TestOnlyASucceededInstallOfABuiltImageLinksTheDevice(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  model.Job
		want string
	}{
		{"download succeeded", model.Job{State: model.JobSucceeded, Plan: model.PlanDirect}, "plugs"},
		{"staged succeeded", model.Job{State: model.JobSucceeded, Plan: model.PlanStaged}, "plugs"},
		{"push succeeded", model.Job{State: model.JobSucceeded, Plan: model.PlanDirect, Delivery: model.DeliveryPush}, "plugs"},
		{"mqtt upload succeeded", model.Job{State: model.JobSucceeded, Plan: model.PlanDirect, MQTTUpload: true}, "plugs"},
		{"skipped, already on target", model.Job{State: model.JobSucceeded}, ""},
		{"failed", model.Job{State: model.JobFailed, Plan: model.PlanDirect}, ""},
		{"cancelled", model.Job{State: model.JobCancelled, Plan: model.PlanDirect}, ""},
		{"still running", model.Job{State: model.JobAwaitReboot, Plan: model.PlanDirect}, ""},
		{"policy job", model.Job{State: model.JobSucceeded, Plan: model.PlanDirect, Kind: model.KindPolicy}, ""},
		{"command job", model.Job{State: model.JobSucceeded, Plan: model.PlanDirect, Kind: model.KindCommand}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, st, id := notifierFixture(t)
			tc.job.DeviceID, tc.job.TargetCustom, tc.job.UpdatedAt = id, builtImageKey(t, st), time.Unix(5000, 0)
			jobNotifier{rt: a}.JobChanged(tc.job, model.JobEvent{})
			a.bgWG.Wait()
			if got := linkedProfile(t, st, id); got != tc.want {
				t.Fatalf("linked profile %q, want %q", got, tc.want)
			}
		})
	}
}

// Why (#897): a device that got an upstream release after a built image no longer runs that profile; the page must
// stop naming it. A skipped upstream job installed nothing and keeps the link.
func TestASucceededUpstreamInstallEndsTheLink(t *testing.T) {
	a, st, id := notifierFixture(t)
	key := builtImageKey(t, st)
	n := jobNotifier{rt: a}
	n.JobChanged(model.Job{DeviceID: id, State: model.JobSucceeded, Plan: model.PlanDirect, TargetCustom: key, UpdatedAt: time.Unix(5000, 0)}, model.JobEvent{})
	a.bgWG.Wait()
	n.JobChanged(model.Job{DeviceID: id, State: model.JobSucceeded, TargetRelease: "16.2.0", UpdatedAt: time.Unix(6000, 0)}, model.JobEvent{})
	a.bgWG.Wait()
	if got := linkedProfile(t, st, id); got != "plugs" {
		t.Fatalf("a skipped job changed the link to %q", got)
	}
	n.JobChanged(model.Job{DeviceID: id, State: model.JobSucceeded, Plan: model.PlanDirect, TargetRelease: "16.2.0", UpdatedAt: time.Unix(7000, 0)}, model.JobEvent{})
	a.bgWG.Wait()
	if got := linkedProfile(t, st, id); got != "" {
		t.Fatalf("the device still names %q after an upstream install", got)
	}
}

// blockingLinks holds every write until release is closed.
type blockingLinks struct {
	*store.SQLite
	entered chan struct{}
	release chan struct{}
}

func (b blockingLinks) SetDeviceBuildFromInstall(ctx context.Context, dev model.DeviceID, key string, at time.Time) error {
	close(b.entered)
	<-b.release
	return b.SQLite.SetDeviceBuildFromInstall(ctx, dev, key, at)
}

// Why: JobChanged runs on the OTA engine's thread, which drives every running update; a database write there would
// hold all of them up. The link must be written in the background, and shutdown (bgWG) must wait for it.
func TestTheLinkIsWrittenOffTheEngineThread(t *testing.T) {
	a, st, id := notifierFixture(t)
	bl := blockingLinks{SQLite: st, entered: make(chan struct{}), release: make(chan struct{})}
	a.buildLinks = bl
	job := model.Job{DeviceID: id, State: model.JobSucceeded, Plan: model.PlanDirect, TargetCustom: builtImageKey(t, st), UpdatedAt: time.Unix(5000, 0)}
	returned := make(chan struct{})
	go func() {
		jobNotifier{rt: a}.JobChanged(job, model.JobEvent{})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		close(bl.release)
		t.Fatal("JobChanged waited for the link write")
	}
	select {
	case <-bl.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the link was never written")
	}
	close(bl.release)
	a.bgWG.Wait()
	if got := linkedProfile(t, st, id); got != "plugs" {
		t.Fatalf("linked profile %q after bgWG.Wait, want plugs", got)
	}
}
