package web

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
)

// The release and development channels on the builder pages (#898).

// indexFW is the firmware cache with a release index in memory, as after the first fetch: the pages read it and
// never fetch (firmware.CachedLister).
type indexFW struct {
	firmware.Cache
	rels []firmware.Release
}

func (f indexFW) CachedReleases() []firmware.Release { return f.rels }

// withIndex is a builderEnv option that gives the pages a loaded release index, newest first.
func withIndex(versions ...string) func(*Deps) {
	return func(d *Deps) {
		var rels []firmware.Release
		for _, v := range versions {
			rels = append(rels, firmware.Release{Version: v})
		}
		d.Firmware = indexFW{Cache: d.Firmware, rels: rels}
	}
}

// bldFollowFields is a valid profile with the switch on or off and the Tasmota value given.
func bldFollowFields(name, tag string, follow bool) [][2]string {
	f := [][2]string{{"name", name}, {"family", "esp32"}, {"env", "tasmota32"}, {"tasmota", tag}}
	if follow {
		f = append(f, [2]string{"follow_releases", "true"})
	}
	return f
}

func (b *bldEnv) profileNamed(t *testing.T, name string) (model.BuildProfile, bool) {
	t.Helper()
	ps, err := b.svc.Profiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.Name == name {
			return p, true
		}
	}
	return model.BuildProfile{}, false
}

// Why (#898): the switch rebuilds a profile for each new Tasmota release and moves its tag. The form must be able to
// turn it on AND off: a checkbox posts nothing when off, so a save without the part is the way to say off. Before,
// the part was dropped and the stored value never changed from the page.
func TestBuilderFollowSwitchIsSavedAndCleared(t *testing.T) {
	b := builderEnv(t, true)
	if r, body := b.bldPost(t, "admin", BuilderCreatePath, bldFollowFields("on", "v15.0.1", true), bldFiles("")); r.StatusCode != 200 {
		t.Fatalf("add with the switch on: %d %s", r.StatusCode, body)
	}
	p, ok := b.profileNamed(t, "on")
	if !ok || !p.FollowReleases {
		t.Fatalf("stored %+v, want the switch on", p)
	}
	if rows := b.auditRows("firmware.builder.profile.create"); len(rows) != 1 || detailOf(rows[0].Detail)["follow"] != true {
		t.Errorf("the audit row of the save must say the switch was on: %+v", rows)
	}
	// Saving again without the part is off.
	if r, body := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(p.ID))}}, nil); r.StatusCode != 200 {
		t.Fatalf("save without the switch: %d %s", r.StatusCode, body)
	}
	if p, _ = b.profileNamed(t, "on"); p.FollowReleases {
		t.Errorf("the switch stayed on after a save without it: a checkbox that is off posts nothing")
	}
	// The profile page shows the stored state.
	b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(p.ID))}, {"follow_releases", "true"}}, nil)
	_, page := b.do(t, "GET", BuilderPath+"/profiles/"+strconv.Itoa(int(p.ID)), "admin", nil)
	if !regexp.MustCompile(`<input[^>]*name="follow_releases"[^>]*\schecked`).MatchString(page) && !regexp.MustCompile(`<input[^>]*\schecked[^>]*name="follow_releases"`).MatchString(page) {
		t.Errorf("the change form does not show the stored switch as on")
	}
	if !strings.Contains(page, msgBldFollows) {
		t.Errorf("the Build card of a profile that follows releases lacks %q", msgBldFollows)
	}
}

// Why (#898): only a release profile can follow releases. The service refuses the switch for a development profile
// (it has no release to move to) and for a shared part (it is not built on its own); the page passes the switch on
// and shows the refusal instead of dropping it, which would store a profile the person did not ask for. A refusal is
// audited and stores nothing.
func TestBuilderFollowRefusedForDevelopmentAndSharedPart(t *testing.T) {
	b := builderEnv(t, true)
	sp, _ := b.addShared(t, "home", "")
	shared := append(bldSharedFields("home2"), [2]string{"follow_releases", "true"})
	gen := append(bldFollowFields("gen dev", "development", true), [2]string{"kind", "generated"}, [2]string{"shared", strconv.Itoa(int(sp.ID))},
		[2]string{"user_config_override.h", "#define X\n"})
	for _, tc := range []struct {
		name, profile string
		path          string
		fields        [][2]string
		files         map[string][]byte
		action        string
		reason        string
	}{
		{"development", "dev", BuilderCreatePath, bldFollowFields("dev", "development", true), bldFiles(""), "firmware.builder.profile.create", "release tag"},
		{"generated development", "gen dev", BuilderCreatePath, gen, nil, "firmware.builder.profile.create", "release tag"},
		{"shared part", "home2", BuilderCreatePath, append(shared, [2]string{"kind", "shared"}), nil, "firmware.builder.shared.create", "shared part"},
	} {
		before := len(b.auditRows(tc.action))
		r, body := b.bldPost(t, "admin", tc.path, tc.fields, tc.files)
		if r.StatusCode != 422 || !strings.Contains(body, tc.reason) {
			t.Errorf("%s: %d %q, want 422 with %q", tc.name, r.StatusCode, body, tc.reason)
		}
		if _, ok := b.profileNamed(t, tc.profile); ok {
			t.Errorf("%s: the profile was stored although the service refuses the switch", tc.name)
		}
		rows := b.auditRows(tc.action)
		if len(rows) != before+1 || rows[len(rows)-1].Result != "refused" {
			t.Errorf("%s: the refusal is not audited as refused: %+v", tc.name, rows)
		}
	}
	// Changing a profile that follows releases to Development with the switch still on is refused, and the stored
	// profile stays as it was: the form keeps the switch visible while it is on, so the person can turn it off.
	if r, body := b.bldPost(t, "admin", BuilderCreatePath, bldFollowFields("moves", "v15.0.1", true), bldFiles("")); r.StatusCode != 200 {
		t.Fatalf("add: %d %s", r.StatusCode, body)
	}
	mv, _ := b.profileNamed(t, "moves")
	var r *result
	var body string
	r, body = b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(mv.ID))}, {"tasmota", "development"}, {"follow_releases", "true"}}, nil)
	if after, _ := b.profileNamed(t, "moves"); r.StatusCode != 422 || !strings.Contains(body, "release tag") || after.TasmotaTag != "v15.0.1" || !after.FollowReleases {
		t.Errorf("release+switch changed to development: %d %q, stored %+v; want 422 and the profile unchanged", r.StatusCode, body, after)
	}
	// A value other than the checkbox's own is a broken form, not an off switch.
	r, _ = b.bldPost(t, "admin", BuilderCreatePath, append(bldValid("odd"), [2]string{"follow_releases", "yes"}), bldFiles(""))
	if _, ok := b.profileNamed(t, "odd"); r.StatusCode != 400 || ok {
		t.Errorf("follow_releases=yes: %d, stored %v; want 400 and nothing stored", r.StatusCode, ok)
	}
	// A generated release profile has the switch like a files profile.
	rel := append(bldFollowFields("gen rel", "v15.0.1", true), [2]string{"kind", "generated"}, [2]string{"shared", strconv.Itoa(int(sp.ID))},
		[2]string{"user_config_override.h", "#define X\n"})
	if r, body := b.bldPost(t, "admin", BuilderCreatePath, rel, nil); r.StatusCode != 200 {
		t.Fatalf("generated release profile with the switch: %d %s", r.StatusCode, body)
	}
	if p, ok := b.profileNamed(t, "gen rel"); !ok || !p.FollowReleases {
		t.Errorf("generated release profile stored as %+v, want the switch on", p)
	}
}

// auditRows are the rows recorded so far under action.
func (b *bldEnv) auditRows(action string) []model.AuditEvent {
	b.aud.mu.Lock()
	defer b.aud.mu.Unlock()
	var out []model.AuditEvent
	for _, e := range b.aud.events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// tasmotaSelect returns the values of the options of the first Tasmota select in page, in order.
func tasmotaSelect(page string) (values []string, found bool) {
	m := regexp.MustCompile(`(?s)<select name="tasmota".*?</select>`).FindString(page)
	if m == "" {
		return nil, false
	}
	for _, o := range regexp.MustCompile(`<option value="([^"]*)"`).FindAllStringSubmatch(m, -1) {
		values = append(values, o[1])
	}
	return values, true
}

// Why (#898): a typo in the tag fails only after minutes of compiling, so the field offers what the release index
// knows, newest first, then the development branch. A stored tag the index no longer lists stays an option (the
// profile must not lose its value on a save). Before the first fetch there is no index: the field is the text input
// of old, and a page view never fetches one.
func TestBuilderTasmotaFieldOffersReleasesAndDevelopment(t *testing.T) {
	b := builderEnv(t, true, withIndex("16.1.0", "16.0.0", "15.2.0"))
	if r, body := b.bldPost(t, "admin", BuilderCreatePath, bldFollowFields("old", "v14.0.0", false), bldFiles("")); r.StatusCode != 200 {
		t.Fatalf("add: %d %s", r.StatusCode, body)
	}
	p, _ := b.profileNamed(t, "old")
	_, list := b.do(t, "GET", BuilderPath, "admin", nil)
	got, ok := tasmotaSelect(list)
	// The first option is the disabled "Choose" of a new profile (empty value).
	if want := " v16.1.0 v16.0.0 v15.2.0 development"; !ok || strings.Join(got, " ") != want {
		t.Errorf("the add form offers %q, want %q (newest first, development last)", got, want)
	}
	_, page := b.do(t, "GET", BuilderPath+"/profiles/"+strconv.Itoa(int(p.ID)), "admin", nil)
	got, _ = tasmotaSelect(page)
	if want := "v16.1.0 v16.0.0 v15.2.0 v14.0.0 development"; strings.Join(got, " ") != want {
		t.Errorf("the change form offers %q, want %q: the stored tag must stay an option", got, want)
	}
	if !regexp.MustCompile(`<option value="v14.0.0" selected`).MatchString(page) {
		t.Errorf("the stored tag is not the selected option")
	}
	if !strings.Contains(list, `<optgroup label="Development branch">`) || !strings.Contains(list, "Development (newest commit)") {
		t.Errorf("the development choice is missing or not named")
	}

	none := builderEnv(t, true)
	_, list = none.do(t, "GET", BuilderPath, "admin", nil)
	if _, found := tasmotaSelect(list); found {
		t.Errorf("without a release index the field is a select")
	}
	if !strings.Contains(list, `<input name="tasmota"`) {
		t.Errorf("without a release index the field must be the text input")
	}
}

// Why (#898): the table shows the channel of each profile in its Tasmota cell: the tag, the Development tag, and for a
// release profile whose switch is on a line saying it is rebuilt. A profile whose switch is off shows only its tag.
func TestBuilderProfilesTableShowsTheChannel(t *testing.T) {
	b := builderEnv(t, true)
	for _, f := range [][2]any{{"follows", "v15.0.1"}, {"fixed", "v15.0.1"}, {"newest", "development"}} {
		on := f[0] == "follows"
		if r, body := b.bldPost(t, "admin", BuilderCreatePath, bldFollowFields(f[0].(string), f[1].(string), on), bldFiles("")); r.StatusCode != 200 {
			t.Fatalf("add %v: %d %s", f, r.StatusCode, body)
		}
	}
	_, list := b.do(t, "GET", BuilderPath, "admin", nil)
	row := func(name string) string {
		for _, r := range strings.Split(list, "<tr") {
			if strings.Contains(r, ">"+name+"</a>") {
				return r
			}
		}
		t.Fatalf("no row for %s", name)
		return ""
	}
	const line = "Rebuilt for each new release"
	if r := row("follows"); !strings.Contains(r, line) || !strings.Contains(r, "v15.0.1") {
		t.Errorf("a following profile must show its tag and %q:\n%s", line, r)
	}
	if r := row("fixed"); strings.Contains(r, line) || !strings.Contains(r, "v15.0.1") {
		t.Errorf("a profile with the switch off must show only its tag:\n%s", r)
	}
	if r := row("newest"); !strings.Contains(r, `<span class="tag">Development</span>`) || strings.Contains(r, line) || strings.Contains(r, "mono") && strings.Contains(r, ">development<") {
		t.Errorf("a development profile shows the Development tag, no version and no rebuild line:\n%s", r)
	}
}

// Why (#898): a development build has no tag to name it, so the pages name its source: the version the builder
// reported and the commit it built, linked to Tasmota's repository (the full hash is the title). A release build
// shows them too when reported; a build that did not report them (running, failed, from before 0.55) shows none.
func TestBuilderBuildShowsVersionAndCommit(t *testing.T) {
	b := builderEnv(t, true)
	ctx := context.Background()
	p := b.addProfile(t, "dev")
	const sha = "4f9c2e1a0b3d5e7f9a1c3e5b7d9f1a3c5e7b9d1f"
	mk := func(s model.FirmwareBuild) string {
		s.ProfileID, s.ProfileName, s.Env, s.StartedBy, s.StartedAt = p.ID, p.Name, "tasmota32", "admin", time.Now()
		id, err := b.st.CreateFirmwareBuild(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return BuilderPath + "/builds/" + strconv.Itoa(int(id))
	}
	_, page := b.do(t, "GET", mk(model.FirmwareBuild{State: model.BuildSucceeded, TasmotaTag: "development", SourceVersion: "16.1.0.2", SourceCommit: sha}), "admin", nil)
	for _, want := range []string{
		"<dt>Version</dt><dd class=\"mono\">16.1.0.2</dd>",
		`<a href="https://github.com/arendst/Tasmota/commit/` + sha + `" title="` + sha + `">4f9c2e1</a>`,
		"Tasmota development branch, environment tasmota32.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the build page lacks %q:\n%.3000s", want, page)
		}
	}
	_, old := b.do(t, "GET", mk(model.FirmwareBuild{State: model.BuildFailed, TasmotaTag: "v15.0.1", Error: "x"}), "admin", nil)
	if strings.Contains(old, "<dt>Version</dt>") || strings.Contains(old, "<dt>Commit</dt>") || !strings.Contains(old, "Tasmota v15.0.1, environment tasmota32.") {
		t.Errorf("a build without a reported source shows Version or Commit, or lost its tag:\n%.3000s", old)
	}
	// The profile's history has the Version column: version and short commit, "-" when none.
	_, prof := b.do(t, "GET", BuilderPath+"/profiles/"+strconv.Itoa(int(p.ID)), "admin", nil)
	if !strings.Contains(prof, `<th scope="col">Version</th>`) || !strings.Contains(prof, `<span class="mono">16.1.0.2</span>`) || !strings.Contains(prof, "· 4f9c2e1") {
		t.Errorf("the history lacks the Version column or its values:\n%.3000s", prof)
	}
}

// Why (#898): a build TasmoFleet started itself for a new release must not read "System" (a person looking at the
// audit would not know what that means or who to ask); it says what happened. A build a person started keeps their
// name.
func TestBuilderSystemBuildSaysTasmoFleetStartedIt(t *testing.T) {
	b := builderEnv(t, true)
	ctx := context.Background()
	p := b.addProfile(t, "follows")
	mk := func(by string) string {
		id, err := b.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v16.1.0", Env: "tasmota32",
			State: model.BuildFailed, StartedBy: by, StartedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return BuilderPath + "/builds/" + strconv.Itoa(int(id))
	}
	_, sys := b.do(t, "GET", mk("system"), "admin", nil)
	if !strings.Contains(sys, "<dt>Started by</dt><dd class=\"\">TasmoFleet for release v16.1.0</dd>") || strings.Contains(sys, "<dt>Started by</dt><dd class=\"\">System</dd>") {
		t.Errorf("a system build must say who started it and for which release:\n%.3000s", sys)
	}
	_, own := b.do(t, "GET", mk("admin"), "admin", nil)
	if strings.Contains(own, "TasmoFleet for release") {
		t.Errorf("a build started by a person says TasmoFleet started it")
	}
}
