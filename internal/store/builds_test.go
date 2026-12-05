package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#895, CLAUDE.md safety rule 4): profile files hold Wi-Fi and MQTT passwords. They must be sealed at rest (a
// copied database file shows no password), come back unchanged only through BuildProfileFiles, and every other
// read must describe them by name, size and SHA-256 alone.
func TestBuildProfileFilesAreSealedAndOnlyDescribed(t *testing.T) {
	s, _, _ := newStore(t)
	secret := []byte(`#define STA_PASS1 "hunter22secret"` + "\n")
	id, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", CreatedBy: "adam"},
		map[string][]byte{"user_config_override.h": secret})
	if err != nil {
		t.Fatal(err)
	}
	var sealed string
	if err := s.db.QueryRowContext(ctx, `SELECT content_sealed FROM build_profile_files WHERE profile_id = ?`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "hunter22") {
		t.Fatalf("the file is stored in clear text: %q", sealed)
	}
	files, err := s.BuildProfileFiles(ctx, id)
	if err != nil || string(files["user_config_override.h"]) != string(secret) {
		t.Fatalf("BuildProfileFiles = %q, %v; the build needs the file as uploaded", files, err)
	}
	p, err := s.BuildProfile(ctx, id)
	sum := sha256.Sum256(secret)
	want := model.BuildFile{Name: "user_config_override.h", Size: int64(len(secret)), SHA256: hex.EncodeToString(sum[:])}
	if err != nil || len(p.Files) != 1 || p.Files[0] != want || p.Name != "plugs" || p.Family != model.ChipESP8266 || p.CreatedBy != "adam" || p.CreatedAt.IsZero() {
		t.Fatalf("BuildProfile = %+v, %v; want the metadata and %+v", p, err, want)
	}
	if _, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles}, nil); !errors.Is(err, ErrConflict) {
		t.Errorf("a second profile named plugs: %v, want ErrConflict", err)
	}

	cenv := []byte("[env:tasmota]\n")
	p.Name, p.TasmotaTag = "plugs-2", "v15.1.0"
	if err := s.UpdateBuildProfile(ctx, p, map[string][]byte{"platformio_tasmota_cenv.ini": cenv}, []string{"user_config_override.h"}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListBuildProfiles(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "plugs-2" || list[0].TasmotaTag != "v15.1.0" || len(list[0].Files) != 1 || list[0].Files[0].Name != "platformio_tasmota_cenv.ini" {
		t.Fatalf("ListBuildProfiles after the update = %+v, %v", list, err)
	}
	if err := s.UpdateBuildProfile(ctx, model.BuildProfile{ID: 999, Name: "x"}, nil, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("updating a missing profile: %v, want ErrNotFound", err)
	}
	if err := s.DeleteBuildProfile(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BuildProfile(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("BuildProfile after delete: %v, want ErrNotFound", err)
	}
	if err := s.DeleteBuildProfile(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting twice: %v, want ErrNotFound", err)
	}
}

// Why (#895): a file sealed under another secret.key must not reach the builder as garbage; the build has to stop
// with a reason.
func TestBuildProfileFilesUnreadableWithAnotherKey(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "p", Kind: model.BuildKindFiles}, map[string][]byte{"user_config_override.h": []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE build_profile_files SET content_sealed = 'garbage'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BuildProfileFiles(ctx, id); !errors.Is(err, ErrUnreadable) {
		t.Errorf("BuildProfileFiles = %v, want ErrUnreadable", err)
	}
}

// Why (#896): build history must stay bounded (each log is up to 256 KiB) without ever dropping a build that is
// still running, and a build must keep its name and result once its profile is deleted.
func TestFirmwareBuildsKeepTheNewestTenPerProfile(t *testing.T) {
	s, _, _ := newStore(t)
	pid, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "p", Kind: model.BuildKindFiles}, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "q", Kind: model.BuildKindFiles}, nil)
	if err != nil {
		t.Fatal(err)
	}
	running, err := s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: pid, ProfileName: "p", TasmotaTag: "v15.0.1", Env: "tasmota", State: model.BuildRunning})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: other, ProfileName: "q", State: model.BuildFailed}); err != nil {
		t.Fatal(err)
	}
	var last model.BuildID
	for range 12 {
		if last, err = s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: pid, ProfileName: "p", State: model.BuildSucceeded}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListFirmwareBuilds(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != buildsKept+1 || list[0].ID != last || list[len(list)-1].ID != running {
		t.Fatalf("builds of p: %d, newest %d, oldest %d; want %d final ones plus the running %d", len(list), list[0].ID, list[len(list)-1].ID, buildsKept, running)
	}
	if q, err := s.ListFirmwareBuilds(ctx, other); err != nil || len(q) != 1 {
		t.Errorf("the builds of another profile were pruned: %d, %v", len(q), err)
	}
	active, err := s.ActiveFirmwareBuilds(ctx)
	if err != nil || len(active) != 1 || active[0].ID != running || active[0].State != model.BuildRunning {
		t.Fatalf("ActiveFirmwareBuilds = %+v, %v", active, err)
	}

	b := active[0]
	b.State, b.Error, b.Log, b.RemoteID, b.FinishedAt = model.BuildFailed, "TasmoFleet restarted", "tail of the log\n", "r1", b.StartedAt
	if err := s.UpdateFirmwareBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteBuildProfile(ctx, pid); err != nil {
		t.Fatal(err)
	}
	got, err := s.FirmwareBuild(ctx, running)
	if err != nil || got.ProfileID != 0 || got.ProfileName != "p" || got.State != model.BuildFailed || got.Log != "tail of the log\n" || got.RemoteID != "r1" || got.FinishedAt.IsZero() {
		t.Fatalf("FirmwareBuild after the profile was deleted = %+v, %v", got, err)
	}
	if _, err := s.FirmwareBuild(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing build: %v, want ErrNotFound", err)
	}
	if err := s.UpdateFirmwareBuild(ctx, model.FirmwareBuild{ID: 9999, State: model.BuildFailed}); !errors.Is(err, ErrNotFound) {
		t.Errorf("updating a missing build: %v, want ErrNotFound", err)
	}
}

// Why (#1049): a generated profile builds on its shared part, so deleting a shared part in use must be refused
// with its own error. Before, SQLite's RESTRICT refusal (SQLITE_CONSTRAINT_TRIGGER, 1811) passed mapErr unmapped
// and the delete answered 500: the admin learned neither why nor what to do. Once nothing uses the part, the
// delete goes through.
func TestDeletingAUsedSharedPartIsRefused(t *testing.T) {
	s, _, _ := newStore(t)
	shared, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "home", Kind: model.BuildKindShared}, map[string][]byte{"fields.json": []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	gen := model.BuildProfile{Name: "plug", Kind: model.BuildKindGenerated, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", SharedID: shared}
	genID, err := s.CreateBuildProfile(ctx, gen, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "bulb", Kind: model.BuildKindGenerated, Family: model.ChipESP32, Env: "tasmota32", TasmotaTag: "v15.0.1", SharedID: shared}, nil); err != nil {
		t.Fatal(err)
	}
	if p, err := s.BuildProfile(ctx, genID); err != nil || p.SharedID != shared || p.Kind != model.BuildKindGenerated {
		t.Fatalf("BuildProfile = %+v, %v; the generated profile must name its shared part", p, err)
	}
	if users, err := s.SharedPartUsers(ctx, shared); err != nil || strings.Join(users, ",") != "bulb,plug" {
		t.Fatalf("SharedPartUsers = %v, %v; want both users by name", users, err)
	}
	if err := s.DeleteBuildProfile(ctx, shared); !errors.Is(err, ErrProfileInUse) || errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteBuildProfile(used shared part) = %v; want ErrProfileInUse, never ErrNotFound", err)
	}
	if _, err := s.BuildProfile(ctx, shared); err != nil {
		t.Fatalf("the refused shared part is gone: %v", err)
	}
	// Moving one profile off the part and deleting the other frees it.
	gen.ID, gen.SharedID = genID, 0
	gen.Kind = model.BuildKindFiles
	if err := s.UpdateBuildProfile(ctx, gen, nil, nil); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.BuildProfile(ctx, genID); p.SharedID != 0 || p.Kind != model.BuildKindGenerated {
		t.Fatalf("after the update %+v; the shared part must be written and the kind never", p)
	}
	ps, _ := s.ListBuildProfiles(ctx)
	for _, p := range ps {
		if p.Name == "bulb" {
			if err := s.DeleteBuildProfile(ctx, p.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if users, err := s.SharedPartUsers(ctx, shared); err != nil || len(users) != 0 {
		t.Fatalf("SharedPartUsers = %v, %v; want none", users, err)
	}
	if err := s.DeleteBuildProfile(ctx, shared); err != nil {
		t.Fatalf("deleting the unused shared part: %v", err)
	}
	if err := s.DeleteBuildProfile(ctx, shared); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting it again = %v; want ErrNotFound", err)
	}
}

// Why (#898): the follow switch and the source a build reports are what the release and development channels rest on.
// The switch must survive a restart and an edit, and the commit and version of a succeeded build must come back from
// every read the build page and the follow check use (one build and the list of a profile), or a development build
// would show no version and a follow check would not see it.
func TestFollowSwitchAndReportedSourceRoundTrip(t *testing.T) {
	s, _, _ := newStore(t)
	p := model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Family: model.ChipESP8266, Env: "tasmota", TasmotaTag: "v15.0.1", FollowReleases: true}
	id, err := s.CreateBuildProfile(ctx, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.BuildProfile(ctx, id); err != nil || !got.FollowReleases {
		t.Fatalf("created profile = %+v, %v; want follow on", got, err)
	}
	p.ID, p.FollowReleases = id, false
	if err := s.UpdateBuildProfile(ctx, p, nil, nil); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListBuildProfiles(ctx); err != nil || len(list) != 1 || list[0].FollowReleases {
		t.Fatalf("profiles after switching follow off = %+v, %v", list, err)
	}

	bid, err := s.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: id, ProfileName: "plugs", TasmotaTag: "development", Env: "tasmota", State: model.BuildQueued})
	if err != nil {
		t.Fatal(err)
	}
	const commit = "0123456789abcdef0123456789abcdef01234567"
	if err := s.UpdateFirmwareBuild(ctx, model.FirmwareBuild{ID: bid, State: model.BuildSucceeded, SourceCommit: commit, SourceVersion: "16.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if b, err := s.FirmwareBuild(ctx, bid); err != nil || b.SourceCommit != commit || b.SourceVersion != "16.0.0.1" {
		t.Errorf("FirmwareBuild = %+v, %v; want the reported commit and version", b, err)
	}
	if list, err := s.ListFirmwareBuilds(ctx, id); err != nil || len(list) != 1 || list[0].SourceCommit != commit || list[0].SourceVersion != "16.0.0.1" {
		t.Errorf("ListFirmwareBuilds = %+v, %v; want the reported commit and version", list, err)
	}
}

// Why (#898): a following profile moves to a new release only after the build at that release succeeded, and that move
// runs on its own, possibly while an admin edits the profile. It must change the tag only while the tag is still the
// one the check read and follow is still on: an admin who picked another tag or switched follow off in the meantime
// keeps their choice.
func TestSetBuildProfileTagMovesOnlyAnUnchangedFollowingProfile(t *testing.T) {
	s, _, _ := newStore(t)
	id, err := s.CreateBuildProfile(ctx, model.BuildProfile{Name: "plugs", Kind: model.BuildKindFiles, Env: "tasmota", TasmotaTag: "v15.0.1", FollowReleases: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tag := func() string {
		t.Helper()
		p, err := s.BuildProfile(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return p.TasmotaTag
	}
	if moved, err := s.SetBuildProfileTag(ctx, id, "v15.0.0", "v16.0.0"); err != nil || moved || tag() != "v15.0.1" {
		t.Fatalf("move from a tag the profile no longer has: moved %v, %v, tag %s; the admin's tag must stay", moved, err, tag())
	}
	if moved, err := s.SetBuildProfileTag(ctx, id, "v15.0.1", "v16.0.0"); err != nil || !moved || tag() != "v16.0.0" {
		t.Fatalf("move of an unchanged following profile: moved %v, %v, tag %s; want v16.0.0", moved, err, tag())
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE build_profiles SET follow_releases = 0 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if moved, err := s.SetBuildProfileTag(ctx, id, "v16.0.0", "v16.1.0"); err != nil || moved || tag() != "v16.0.0" {
		t.Fatalf("move after follow was switched off: moved %v, %v, tag %s; want no move", moved, err, tag())
	}
}
