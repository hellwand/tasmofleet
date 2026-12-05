package builder

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
)

// FollowReleases rebuilds the profiles that follow Tasmota releases for the newest release R of the cached index
// (#898). It runs after every successful index refresh and after every build end. A profile is due when its switch is
// on, it is not a shared part, its tag is a release below R and it has no build at R in any state (one attempt per
// profile and release: a failed one is not retried, also not one Recover ended after a restart). One due profile is
// started as "system" when the builder is on and idle (no build here, and its health says not busy); the others
// wait for the end of that build, which runs this check again. A due profile that cannot start (its files cannot be
// read) is logged and passed over, so it never holds up the ones after it. A profile with a succeeded build at R has its tag
// moved to R; nothing else moves it. Nothing is kept between checks: every check reads the profiles, their builds and
// the cached index again, so a restart loses nothing. An empty index does nothing.
func (s *Service) FollowReleases(ctx context.Context) {
	if s.index == nil {
		return
	}
	s.followMu.Lock()
	defer s.followMu.Unlock()
	latest := firmware.Latest(s.index.CachedReleases())
	release := "v" + latest
	if latest == "" || !builderapi.TagPattern.MatchString(release) {
		return
	}
	profiles, err := s.st.ListBuildProfiles(ctx)
	if err != nil {
		s.log.Warn("firmware builder: reading the profiles for new releases", "err", err)
		return
	}
	var due []model.BuildProfile
	for _, p := range profiles {
		if !follows(p, latest) {
			continue
		}
		builds, err := s.st.ListFirmwareBuilds(ctx, p.ID)
		if err != nil {
			s.log.Warn("firmware builder: reading the builds of a following profile", "profile", p.ID, "err", err)
			continue
		}
		// Any other state at release is the one attempt (failed, cancelled) or still running: nothing to do.
		if state := stateAt(builds, release); state == model.BuildSucceeded {
			s.moveTag(ctx, p, release)
		} else if state == "" {
			due = append(due, p)
		}
	}
	if len(due) > 0 {
		s.rebuild(ctx, due, release)
	}
}

// follows reports whether p follows releases and is on a release below latest (a version without "v").
func follows(p model.BuildProfile, latest string) bool {
	return p.FollowReleases && p.Kind != model.BuildKindShared && builderapi.TagPattern.MatchString(p.TasmotaTag) &&
		firmware.CompareVersions(strings.TrimPrefix(p.TasmotaTag, "v"), latest) < 0
}

// stateAt is BuildSucceeded when one of builds succeeded at tag, otherwise the state of a build at tag, "" when
// there is none.
func stateAt(builds []model.FirmwareBuild, tag string) model.BuildState {
	var state model.BuildState
	for _, b := range builds {
		if b.TasmotaTag != tag {
			continue
		}
		if b.State == model.BuildSucceeded {
			return b.State
		}
		state = b.State
	}
	return state
}

// moveTag moves the profile's tag to release after its build there succeeded, unless an admin changed the tag or
// switched follow off since the profile was read (store.SetBuildProfileTag).
func (s *Service) moveTag(ctx context.Context, p model.BuildProfile, release string) {
	moved, err := s.st.SetBuildProfileTag(ctx, p.ID, p.TasmotaTag, release)
	if err != nil {
		s.log.Warn("firmware builder: moving a following profile to the new release", "profile", p.ID, "err", err)
		return
	}
	if !moved {
		return
	}
	s.log.Info("firmware builder: profile moved to the new release", "profile", p.ID, "from", p.TasmotaTag, "to", release)
	s.record(ctx, systemActor, "firmware.builder.profile.update", "build-profile:"+strconv.FormatInt(int64(p.ID), 10),
		map[string]any{"name": p.Name, "tasmota": release, "from": p.TasmotaTag}, "ok")
}

// rebuild starts the build of the first due profile that can start at release, as "system", when the builder is on
// and idle. Off, busy or a health check that fails creates no build row, so the attempt at release is not used up and
// the next check tries again. A profile whose start fails before its build row exists (an unreadable file, a store
// error) uses nothing up either; it is logged and the next due profile is tried, so one broken profile cannot keep the
// others from their build.
func (s *Service) rebuild(ctx context.Context, due []model.BuildProfile, release string) {
	s.mu.Lock()
	cl, idle := s.cl, s.cur == nil && s.starting == 0
	s.mu.Unlock()
	if cl == nil || !idle || s.images == nil {
		return
	}
	h, err := cl.health(ctx)
	if err != nil {
		s.log.Warn("firmware builder: the builder did not answer the health check", "err", newRedactor(nil, cl.token).errText(err.Error()))
		return
	}
	if h.Busy {
		return
	}
	for _, p := range due {
		b, err := s.start(ctx, systemActor, p.ID, release)
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrOff) || errors.Is(err, ErrNoFirmware) {
			return // the slot was taken meanwhile, or the builder or the cache is gone: the next check tries again
		}
		if err != nil {
			s.log.Warn("firmware builder: the build for the new release did not start", "profile", p.ID, "err", err)
			continue
		}
		result := "ok"
		if b.State == model.BuildFailed { // the builder refused it; the build page shows why
			result = "failed"
		}
		s.record(ctx, systemActor, "firmware.builder.build.rebuild", buildTarget(b.ID),
			map[string]any{"profile": p.Name, "tasmota": release, "from": p.TasmotaTag, "env": p.Env}, result)
		return
	}
}
