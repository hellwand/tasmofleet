package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
)

type fakeJobs struct {
	jobs   []model.Job
	err    error
	arts   []model.Artifact
	artErr error
}

func (f fakeJobs) ActiveJobs(context.Context) ([]model.Job, error) { return f.jobs, f.err }
func (f fakeJobs) ListArtifacts(context.Context) ([]model.Artifact, error) {
	return f.arts, f.artErr
}

// Why: a staged job needs two files at once, and the jobs of a batch share
// them; the delete refusal must name every holder of either.
func TestJobsByArtifactCoversTargetAndMinimal(t *testing.T) {
	got, err := jobsByArtifact(fakeJobs{jobs: []model.Job{
		{ID: 1, TargetArtifact: 10, MinimalArtifact: 11},
		{ID: 2, TargetArtifact: 10},
		{ID: 3}, // artifacts not chosen yet
	}})(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got[10]) != 2 || got[10][0] != 1 || got[10][1] != 2 || len(got[11]) != 1 || got[11][0] != 1 || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestJobsByArtifactPassesLookupErrors(t *testing.T) {
	if _, err := jobsByArtifact(fakeJobs{err: errors.New("db down")})(context.Background()); err == nil {
		t.Fatal("error swallowed: the cache would treat everything as unused")
	}
}

// Why (#1635): a scheduled or queued job that installs an uploaded image names
// it only by its custom key; TargetArtifact and MinimalArtifact stay 0 until
// planning finishes. An upload cannot be downloaded again, so the cache would
// delete the only copy and the job would fail later. Both the upload and its
// minimal copy (same key) must be held, by every job that names the key, and an
// unrelated upload must stay deletable.
func TestJobsByArtifactHoldsTheCustomImageOfAnUnplannedJob(t *testing.T) {
	got, err := jobsByArtifact(fakeJobs{
		jobs: []model.Job{
			{ID: 7, State: model.JobScheduled, TargetCustom: "abc"},
			{ID: 8, State: model.JobQueued, TargetCustom: "abc"},
			{ID: 9, State: model.JobQueued, TargetRelease: "16.0.0"}, // upstream job: no custom key
		},
		arts: []model.Artifact{
			{ID: 20, Source: firmware.CustomSource, Custom: "abc"},
			{ID: 21, Source: "custom-minimal", Custom: "abc"},
			{ID: 22, Source: firmware.CustomSource, Custom: "other"},
			{ID: 23, Source: "github"}, // upstream file: Custom is empty and must not match
		},
	})(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []model.ArtifactID{20, 21} {
		if !slices.Equal(got[id], []model.JobID{7, 8}) {
			t.Errorf("artifact %d held by %v, want jobs 7 and 8", id, got[id])
		}
	}
	if len(got) != 2 {
		t.Fatalf("got %v, want only the artifacts of key abc", got)
	}
}

// Why (#1635): after planning TargetArtifact is the upload itself; the same job
// must not appear twice in the refusal text.
func TestJobsByArtifactNamesAJobOncePerArtifact(t *testing.T) {
	got, err := jobsByArtifact(fakeJobs{
		jobs: []model.Job{{ID: 7, TargetArtifact: 20, TargetCustom: "abc"}},
		arts: []model.Artifact{{ID: 20, Source: firmware.CustomSource, Custom: "abc"}},
	})(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got[20], []model.JobID{7}) {
		t.Fatalf("got %v, want job 7 once", got[20])
	}
}

// Why (#1635): if the artifact list cannot be read the cache cannot tell what a
// custom job needs; the lookup must fail so that the delete is refused (fail
// closed), as it does when the job list cannot be read.
func TestJobsByArtifactPassesArtifactListErrors(t *testing.T) {
	_, err := jobsByArtifact(fakeJobs{
		jobs:   []model.Job{{ID: 7, TargetCustom: "abc"}},
		artErr: errors.New("db down"),
	})(context.Background())
	if err == nil {
		t.Fatal("error swallowed: the cache would treat the upload as unused")
	}
}

// Why (#1635): the end to end rule with the real job and artifact tables. A
// scheduled job holds its upload (and the minimal copy) against Delete, and a
// finished job holds nothing, so an upload is not stuck forever.
func TestDeleteRefusesTheUploadOfAScheduledJob(t *testing.T) {
	st := newTestStore(t)
	ctx := t.Context()
	dir := t.TempDir()
	c, err := firmware.New(firmware.Options{
		Dir:     dir,
		BaseURL: "http://172.31.12.61",
		Inspect: func([]byte) (model.ChipFamily, error) { return model.ChipFamily(""), errors.New("unused") },
		InUseBy: jobsByArtifact(st),
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := c.(firmware.Manager)
	if !ok {
		t.Fatal("cache does not implement Manager")
	}
	seed := func(key, source, name string) model.Artifact {
		t.Helper()
		a := model.Artifact{Release: "16.0.0", Filename: name, Source: source, Custom: key, Size: 4}
		p := filepath.Join(dir, "custom", key, a.Release, a.Filename)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		if a.ID, err = st.PutArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	live := seed("abc", firmware.CustomSource, "tasmota.bin.gz")
	liveMin := seed("abc", "custom-minimal", "tasmota-minimal.bin.gz")
	done := seed("def", firmware.CustomSource, "tasmota.bin.gz")

	dev, err := st.CreateDevice(ctx, model.Device{Name: "plug", Address: "172.31.12.5"})
	if err != nil {
		t.Fatal(err)
	}
	job := func(state model.JobState, key string) model.JobID {
		t.Helper()
		_, ids, err := st.CreateBatch(ctx, "u", []model.Job{{DeviceID: dev, State: state, Stage: model.StageFinal,
			Policy: model.PolicyOnlyNewer, TargetRelease: "16.0.0", TargetVariant: "tasmota", TargetCustom: key}})
		if err != nil {
			t.Fatal(err)
		}
		return ids[0]
	}
	scheduled := job(model.JobScheduled, "abc")
	job(model.JobSucceeded, "def")

	for _, a := range []model.Artifact{live, liveMin} {
		_, err := m.Delete(ctx, a.ID)
		var inUse *firmware.InUseError
		if !errors.Is(err, firmware.ErrInUse) || !errors.As(err, &inUse) || !slices.Contains(inUse.Jobs, scheduled) {
			t.Fatalf("Delete(%s) = %v, want an InUseError naming job %d", a.Filename, err, scheduled)
		}
		if _, err := st.GetArtifact(ctx, a.ID); err != nil {
			t.Errorf("%s: the refused delete removed the index row: %v", a.Filename, err)
		}
	}
	// Lifecycle guard (passes without the fix too): a finished job holds nothing.
	if _, err := m.Delete(ctx, done.ID); err != nil {
		t.Fatalf("Delete of the upload of a finished job: %v", err)
	}
}
