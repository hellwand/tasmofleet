package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/templates"
)

// fakeTemplates is the service of the GPIO templates tab with canned answers. It records what the
// pages asked for, because the pages' job is to pass the person's choice on unchanged.
type fakeTemplates struct {
	ov        templates.Overview
	prev      templates.Preview
	applyErr  error
	refusals  []templates.Refusal
	gotRefs   []templates.Refs
	refreshed bool
	gotPrev   *templates.Request
	gotApply  *templates.Request
	gotDigest string
	actor     string
}

func (f *fakeTemplates) Overview(_ context.Context, refs templates.Refs, refresh bool) (templates.Overview, error) {
	f.gotRefs = append(f.gotRefs, refs)
	f.refreshed = f.refreshed || refresh
	return f.ov, nil
}

func (f *fakeTemplates) Preview(_ context.Context, req templates.Request) (templates.Preview, error) {
	f.gotPrev = &req
	return f.prev, nil
}

func (f *fakeTemplates) Apply(_ context.Context, actor string, req templates.Request, digest string) (model.BatchID, []templates.Refusal, error) {
	f.gotApply, f.gotDigest, f.actor = &req, digest, actor
	if f.applyErr != nil {
		return 0, nil, f.applyErr
	}
	return 42, f.refusals, nil
}

// gpio8266 is a 14-slot ESP8266 template: relay on GPIO14 (slot 13 is ADC0... slot 12 = GPIO14).
func gpio8266(relaySlot int) []int {
	g := make([]int, 14)
	g[0] = 32*0 + 1 // User on GPIO0: shown as "User"
	g[relaySlot] = 224
	return g
}

func tdev(id model.DeviceID, name string, tpl policy.GPIOTemplate, live bool) templates.DeviceView {
	t := tpl
	return templates.DeviceView{ID: id, Name: name, Family: model.ChipESP8266, Source: templates.SourceLive, ReadAt: time.Date(2026, 11, 1, 15, 58, 0, 0, time.UTC),
		Reading: policy.TemplateDevice{ID: id, Family: model.ChipESP8266, Live: live, Module: &policy.ModuleReading{Number: 0, Name: "Generic"}, Template: &t}}
}

// gtFixture: three plugs share "Gosund SP111"; two have the reference layout, "balcony-plug" has its
// relay on another slot. attic is not judged.
func gtFixture() *fakeTemplates {
	ref := policy.GPIOTemplate{Name: "Gosund SP111", GPIO: gpio8266(12), Base: 45}
	odd := policy.GPIOTemplate{Name: "Gosund SP111", GPIO: gpio8266(11), Base: 45}
	a, b, c := tdev(10, "tv-plug", ref, true), tdev(11, "router-plug", ref, true), tdev(12, "balcony-plug", odd, true)
	key := policy.GroupKey{Family: model.ChipESP8266, Name: "Gosund SP111"}
	refr := policy.Reference{Device: a.Reading, How: policy.RefMostCommon, Count: 2, Of: 3}
	diff, _ := policy.DiffTemplates(model.ChipESP8266, odd, ref)
	a.Plan = &policy.ApplyPlan{Device: 10, Matches: true}
	b.Plan = &policy.ApplyPlan{Device: 11, Matches: true}
	c.Plan = &policy.ApplyPlan{Device: 12, Diff: diff, Commands: []string{`Template {"NAME":"Gosund SP111"}`}, Restarts: true}
	return &fakeTemplates{ov: templates.Overview{
		Groups:    []templates.GroupView{{Key: key, Devices: []templates.DeviceView{a, b, c}, Reference: &refr}},
		NotJudged: []templates.DeviceView{{ID: 13, Name: "attic-plug", NotJudgedReason: "Offline, no backup yet."}},
		ReadAt:    time.Date(2026, 11, 1, 15, 58, 0, 0, time.UTC),
	}, prev: templates.Preview{
		Group: key, Reference: a, ReferenceTemplate: ref, Digest: "abc123",
		Rows: []templates.PreviewRow{{Device: func() templates.DeviceView {
			d := c
			d.PowerOnStateText = "After the restart it follows PowerOnState 1 (on)."
			return d
		}(), Plan: *c.Plan}},
		Excluded:   []templates.Excluded{{Device: b, Why: "matches the reference"}},
		Applicable: 1, BackupLine: "A backup is taken first; nothing is sent if it fails.", RestartLine: "Each device restarts once. Relays can switch while the pins change; after the restart they follow their PowerOnState.",
	}}
}

func gtEnv(t *testing.T, f *fakeTemplates) *env {
	t.Helper()
	return setupWith(t, func(d *Deps) {
		d.Policy = &fakePolicy{rep: fleetReport()}
		d.Templates = f
		d.BackupBatch = &fakeBackupBatch{}
	})
}

// Why: only an admin may change devices. An operator reads the comparison but is offered no Apply,
// no tick box, and the preview refuses them even when the form is posted by hand.
func TestGPIOTemplatesTabIsReadOnlyForOperators(t *testing.T) {
	fake := gtFixture()
	e := gtEnv(t, fake)
	r, body := e.do(t, "GET", "/devices/templates", "operator", nil)
	if r.StatusCode != 200 || !strings.Contains(body, "balcony-plug") || !strings.Contains(body, "Different pins") {
		t.Fatalf("operator tab: %d\n%s", r.StatusCode, body)
	}
	if strings.Contains(body, "match tv-plug") || strings.Contains(body, `name="pick"`) {
		t.Error("an operator is offered Apply")
	}
	r, _ = e.do(t, "POST", "/devices/templates/preview", "operator", url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "pick": {"12"}})
	if r.StatusCode != 403 {
		t.Errorf("operator preview: %d, want 403", r.StatusCode)
	}
	// The preview and "Read again" read devices live: only POST (with the CSRF token), never a GET a page can be made to send.
	for _, path := range []string{"/devices/templates/preview", "/devices/templates/read", "/devices/templates/apply"} {
		for _, role := range []string{"operator", "admin"} {
			if r, _ := e.do(t, "GET", path+"?family=esp8266&name=Gosund+SP111&ref=10&pick=12", role, nil); r.StatusCode != 404 && r.StatusCode != 405 { // the app answers a wrong method with its 404 page
				t.Errorf("%s GET %s: %d, want the route not to answer a GET", role, path, r.StatusCode)
			}
		}
	}
	if fake.refreshed || fake.gotPrev != nil || fake.gotApply != nil {
		t.Error("a GET read the devices live or applied something")
	}
	f := fake
	r, _ = e.do(t, "POST", "/devices/templates/apply", "operator", url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "pick": {"12"}, "confirm": {"1"}, "digest": {"abc123"}})
	if r.StatusCode != 403 || f.gotApply != nil {
		t.Errorf("operator apply: %d, applied=%v, want 403 and nothing applied", r.StatusCode, f.gotApply != nil)
	}
	_, adm := e.do(t, "GET", "/devices/templates", "admin", nil)
	for _, want := range []string{"Make 1 device match tv-plug…", `name="pick" value="12"`, "most common, 2 of 3 read live", "Can’t be compared", "Offline, no backup yet.", "GPIO templates"} {
		if !strings.Contains(adm, want) {
			t.Errorf("admin tab misses %q", want)
		}
	}
}

// Why: a timestamp that can be older than today must carry its date (maintainer rule 2026-11-01).
// "Read live" and the backup dates use the dated stamp, never the bare clock.
func TestGPIOTemplatesTimestampsCarryDates(t *testing.T) {
	e := gtEnv(t, gtFixture())
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if !strings.Contains(body, `data-ts="date-time"`) {
		t.Error("no dated stamp on the page")
	}
	for _, bad := range []string{`data-ts="time"`} {
		if strings.Contains(body[strings.Index(body, `gt-bar`):], bad) {
			t.Errorf("a bare clock stamp %s on the tab", bad)
		}
	}
}

// Why: the reference is the person's choice each time (decision Q3): ?ref goes to the service as
// given for the group the device belongs to, and an id that is in no group is dropped, so a forged
// link cannot name a reference the service never offered.
func TestGPIOTemplatesChosenReferenceIsPassedAndForgedIsDropped(t *testing.T) {
	f := gtFixture()
	e := gtEnv(t, f)
	e.do(t, "GET", "/devices/templates?ref=11&ref=999&ref=x", "admin", nil)
	last := f.gotRefs[len(f.gotRefs)-1]
	key := policy.GroupKey{Family: model.ChipESP8266, Name: "Gosund SP111"}
	if len(last) != 1 || last[key] != 11 {
		t.Fatalf("refs passed: %v, want only device 11 for the group", last)
	}
}

// Why: devices restart and relays may switch, so Apply needs the person's consent (decision on #327; since #1143 the
// consent is the Apply button's own name and value, no tick box). Without it nothing is applied, however the form
// arrives: a request that does not carry confirm=1 is answered with the preview and a 422.
func TestGPIOTemplatesApplyNeedsTheConsent(t *testing.T) {
	f := gtFixture()
	e := gtEnv(t, f)
	form := url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "how": {"most-common"}, "pick": {"12"}, "digest": {"abc123"}}
	r, body := e.do(t, "POST", "/devices/templates/apply", "admin", form)
	if r.StatusCode != 422 || f.gotApply != nil || !strings.Contains(body, "Confirm with the button") {
		t.Fatalf("untouched form: %d, applied=%v\n%s", r.StatusCode, f.gotApply != nil, body)
	}
	form.Set("confirm", "1")
	r, _ = e.do(t, "POST", "/devices/templates/apply", "admin", form)
	if r.StatusCode != 303 || !strings.HasSuffix(r.Header.Get("Location"), "/transactions/42") {
		t.Fatalf("confirmed form: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if f.gotApply == nil || f.gotApply.Reference != 10 || len(f.gotApply.Devices) != 1 || f.gotApply.Devices[0] != 12 || f.gotDigest != "abc123" || f.actor != "test:admin" {
		t.Fatalf("apply request %+v digest %q actor %q", f.gotApply, f.gotDigest, f.actor)
	}
}

// Why: the preview is the only look at the exact command before devices restart: it names the
// command, the backup, the restart with PowerOnState, and why the other devices are left out.
func TestGPIOTemplatesPreviewShowsCommandBackupAndRestart(t *testing.T) {
	f := gtFixture()
	e := gtEnv(t, f)
	r, body := e.do(t, "POST", "/devices/templates/preview", "admin", url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "how": {"chosen"}, "pick": {"12", "11"}})
	if r.StatusCode != 200 {
		t.Fatalf("%d\n%s", r.StatusCode, body)
	}
	for _, want := range []string{"Apply the Gosund SP111 template to 1 device", `Template {&#34;NAME&#34;:&#34;Gosund SP111&#34;}`, "A backup is taken first; nothing is sent if it fails.",
		"Restarts the device", "PowerOnState 1 (on)", "matches the reference", `name="confirm"`, `name="digest" value="abc123"`, "Chosen:", "Show the exact command"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview misses %q", want)
		}
	}
	// Apply judges the same request as the preview, or the digest (which covers the excluded devices) cannot match.
	if !strings.Contains(body, `name="pick" value="11"`) || !strings.Contains(body, `name="pick" value="12"`) {
		t.Error("the apply form does not carry every device of the previewed request")
	}
	if f.gotPrev == nil || len(f.gotPrev.Devices) != 2 {
		t.Errorf("preview request %+v", f.gotPrev)
	}
	if f.gotApply != nil {
		t.Error("a preview must never apply")
	}
}

// Why: when a device changed between preview and apply the person must see the new plan, not get
// a transaction nobody looked at.
func TestGPIOTemplatesStaleDigestShowsAFreshPreview(t *testing.T) {
	f := gtFixture()
	f.applyErr = templates.ErrStaleDigest
	e := gtEnv(t, f)
	r, body := e.do(t, "POST", "/devices/templates/apply", "admin", url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "pick": {"12"}, "confirm": {"1"}, "digest": {"old"}})
	if r.StatusCode != 409 || !strings.Contains(body, "changed since you looked") || !strings.Contains(body, `name="digest" value="abc123"`) {
		t.Fatalf("stale: %d\n%s", r.StatusCode, body)
	}
}

// Why: a group with a tie must preselect nothing: no Apply, variants named, and the choice link on
// every live device.
func TestGPIOTemplatesGroupWithoutReferenceAsksForOne(t *testing.T) {
	f := gtFixture()
	f.ov.Groups[0].Reference, f.ov.Groups[0].NeedsReference = nil, true
	for i := range f.ov.Groups[0].Devices {
		f.ov.Groups[0].Devices[i].Plan = nil
	}
	e := gtEnv(t, f)
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	for _, want := range []string{"Choose a model layout.", "Variant A", "Variant B", "Use as model layout", "?ref=10"} {
		if !strings.Contains(body, want) {
			t.Errorf("misses %q", want)
		}
	}
	if strings.Contains(body, " match ") {
		t.Error("Apply offered without a model layout")
	}
	// No yardstick, so no row is marked as one (#547), and the rows keep their id order.
	if strings.Contains(body, "is-ref") || strings.Contains(body, ">Model layout</span>") {
		t.Error("a group without a reference marks a reference row")
	}
	rows := gtRowRe.FindAllStringSubmatch(body, -1)
	if len(rows) != 3 || rows[0][2] != "tv-plug" || rows[1][2] != "router-plug" || rows[2][2] != "balcony-plug" {
		t.Errorf("rows %v, want id order", rows)
	}
}

// agedFixture is gtFixture with the readings taken `age` ago, the third plug read `balconyAge` ago and
// marked as the service marks it (stale when past the hour).
func agedFixture(age time.Duration, source templates.Source) *fakeTemplates {
	f := gtFixture()
	for gi := range f.ov.Groups {
		for di := range f.ov.Groups[gi].Devices {
			d := &f.ov.Groups[gi].Devices[di]
			d.ReadAt, d.Source = time.Now().Add(-age), source
			d.Reading.Live = source == templates.SourceLive
		}
	}
	f.ov.ReadAt = time.Now().Add(-age)
	return f
}

// Why (#599): the tab is drawn from what was read before and never waits for a device; it asks the
// page to read the devices by itself (a POST with the CSRF header, busy meanwhile), carrying the
// chosen reference, and shows each row's age.
func TestGPIOTemplatesTabShowsCachedReadingsWithAgeAndRefreshesByItself(t *testing.T) {
	f := agedFixture(3*time.Minute+20*time.Second, templates.SourceLive)
	e := gtEnv(t, f)
	_, body := e.do(t, "GET", "/devices/templates?ref=11", "admin", nil)
	for _, want := range []string{`hx-post="/tf/devices/templates/read?ref=11"`, `hx-trigger="load"`, `aria-busy="true"`, `hx-target="#gt-page"`, "3m ago", "Reading the devices now"} {
		if !strings.Contains(body, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	if f.refreshed {
		t.Error("the GET read the devices: the page must come from what is cached")
	}
	if strings.Contains(body, ">Stale<") {
		t.Error("3 minute old readings carry the stale marker")
	}
}

// Why (#599): the page's own refresh swaps into the page, so it must be the page body only, with no
// second refresh in it (it would loop), and a device that could not be read must be named as such
// while its old reading stays.
func TestGPIOTemplatesRefreshAnswersThePageBodyAndReportsFailures(t *testing.T) {
	f := agedFixture(10*time.Minute, templates.SourceLive)
	f.ov.ReadFailed = 1
	f.ov.Groups[0].Devices[2].ReadFailed = true
	e := gtEnv(t, f)
	resp, body := e.do(t, "POST", "/devices/templates/read", "operator", url.Values{"csrf": {"tok"}}, "HX-Request", "true")
	if resp.StatusCode != 200 || !f.refreshed {
		t.Fatalf("status %d, refreshed %v", resp.StatusCode, f.refreshed)
	}
	if strings.Contains(body, "<html") || !strings.Contains(body, `id="gt-page"`) || strings.Contains(body, `hx-trigger="load"`) {
		t.Errorf("not just the page body without a new refresh:\n%s", shortDump(body))
	}
	for _, want := range []string{"Refresh failed for 1 device.", "refresh failed", "balcony-plug", "10m ago"} {
		if !strings.Contains(body, want) {
			t.Errorf("refreshed page lacks %q", want)
		}
	}
}

// Why (#599): an old reading must not look current. It carries the word Stale (not only a colour), the
// age, and says why it is not offered for applying.
func TestGPIOTemplatesMarksStaleReadings(t *testing.T) {
	f := agedFixture(3*time.Hour, templates.SourceStale)
	for gi := range f.ov.Groups {
		for di := range f.ov.Groups[gi].Devices {
			d := &f.ov.Groups[gi].Devices[di]
			d.Plan = &policy.ApplyPlan{Device: d.ID, Refusal: policy.RefuseNotLive, Reason: "the template was read from a backup; only live readings are applied"}
		}
	}
	_, body := gtEnv(t, f).do(t, "GET", "/devices/templates", "admin", nil)
	for _, want := range []string{">Stale<", "last read live", "3h ago", "shown as stale, never applied"} {
		if !strings.Contains(body, want) {
			t.Errorf("stale page lacks %q", want)
		}
	}
	if strings.Contains(body, "read from a backup") {
		t.Error("an old live reading is described as coming from a backup")
	}
}

// Why (#599): the settings cache, the templates service and the web pages each use the one-hour
// threshold; they must not drift apart, or one page would call a value current that another calls stale.
func TestStaleThresholdIsTheSameEverywhere(t *testing.T) {
	if settings.StaleAfter != time.Hour || templates.StaleAfter != time.Hour || staleAfter != time.Hour {
		t.Errorf("thresholds: settings %v, templates %v, web %v; want 1h each", settings.StaleAfter, templates.StaleAfter, staleAfter)
	}
}

// Why (#599): the pages decide "stale" themselves from the age, and must draw the line where the services
// do (cache: live up to and including one hour), or a reading the service still treats as live would
// already carry the Stale marker.
func TestReadAgeIsStaleOnlyPastTheHour(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	if a := newReadAge(now, now.Add(-staleAfter)); a.Stale {
		t.Error("exactly one hour old is marked stale")
	}
	if a := newReadAge(now, now.Add(-staleAfter-time.Second)); !a.Stale || a.Words != "1h ago" {
		t.Errorf("one hour and a second: %+v, want stale, \"1h ago\"", a)
	}
	if a := newReadAge(now, now); a.Words != "just now" || a.Stale {
		t.Errorf("read now: %+v", a)
	}
}

// Why (#599): without JavaScript the page never refreshes itself; its status must say so and name the
// way (the Read again button) instead of promising a refresh. The stylesheet for that case hides the
// promise and the ring.
func TestGPIOTemplatesNoScriptSaysTheRefreshNeedsJavaScript(t *testing.T) {
	_, body := gtEnv(t, agedFixture(3*time.Minute, templates.SourceLive)).do(t, "GET", "/devices/templates", "admin", nil)
	if !strings.Contains(body, "<noscript><span>This page needs JavaScript to refresh by itself. Use Read again.") {
		t.Error("no <noscript> note in the refresh line")
	}
	css, err := os.ReadFile("static/noscript.css")
	if err != nil || !strings.Contains(string(css), `.agebar [data-guard-note]`) || !strings.Contains(string(css), `.agebar[aria-busy="true"]::after`) {
		t.Errorf("noscript.css does not hide the refreshing text and spinner: %v", err)
	}
}

// Why (#599): "read again when this page opens" is false for a device that is offline; the row must
// say it waits for the device instead.
func TestGPIOTemplatesStaleRowOfAnOfflineDeviceDoesNotPromiseARead(t *testing.T) {
	f := agedFixture(3*time.Hour, templates.SourceStale)
	for gi := range f.ov.Groups {
		for di := range f.ov.Groups[gi].Devices {
			d := &f.ov.Groups[gi].Devices[di]
			d.Plan = &policy.ApplyPlan{Device: d.ID, Refusal: policy.RefuseNotLive, Reason: "x"}
			d.OfflineSince = time.Now().Add(-2 * time.Hour)
		}
	}
	_, body := gtEnv(t, f).do(t, "GET", "/devices/templates", "admin", nil)
	if !strings.Contains(body, "The device is offline, so it is read again when it is back.") || strings.Contains(body, "It is read again when this page opens.") {
		t.Error("an offline device's stale row promises a read on open")
	}
}

// gtGroupFix is one group of n devices (ids first..first+n-1, named <name>-1…) that all match the
// most common template, the first one being the reference. flip(i, true) makes device i differ.
func gtGroupFix(name string, first model.DeviceID, n int) templates.GroupView {
	ref := policy.GPIOTemplate{Name: name, GPIO: gpio8266(12), Base: 45}
	g := templates.GroupView{Key: policy.GroupKey{Family: model.ChipESP8266, Name: name}}
	for i := 0; i < n; i++ {
		d := tdev(first+model.DeviceID(i), strings.ToLower(name)+"-"+strconv.Itoa(i+1), ref, true)
		d.Plan = &policy.ApplyPlan{Device: d.ID, Matches: true}
		g.Devices = append(g.Devices, d)
	}
	g.Reference = &policy.Reference{Device: g.Devices[0].Reading, How: policy.RefMostCommon, Count: n, Of: n}
	return g
}

// gtSetDiffers changes the verdict of device i of g, the way a new read of that device does.
func gtSetDiffers(g *templates.GroupView, i int, differs bool) {
	d := &g.Devices[i]
	if !differs {
		d.Plan = &policy.ApplyPlan{Device: d.ID, Matches: true}
		return
	}
	ref, odd := *g.Reference.Device.Template, *d.Reading.Template
	odd.GPIO = gpio8266(11)
	d.Reading.Template = &odd
	diff, _ := policy.DiffTemplates(model.ChipESP8266, odd, ref)
	d.Plan = &policy.ApplyPlan{Device: d.ID, Diff: diff, Commands: []string{"Template {}"}, Restarts: true}
}

var (
	gtCardRe  = regexp.MustCompile(`<section class="(r\d+) ucard gt-card" aria-label="([^"]+)"`)
	gtStackRe = regexp.MustCompile(`<div class="cstack[ "]`) // not "cstacks", the wrapper
	gtRowRe   = regexp.MustCompile(`(?s)<li class="(gt-row[^"]*)">.*?class="gt-name"[^>]*>([^<]+)</a>`)
)

// gtLayout reads the page back as the person sees it: the cards in reading order (the phone's order,
// carried by the r1, r2… classes) and the column stack each one sits in.
func gtLayout(body string) (order []string, column map[string]int) {
	column = map[string]int{}
	byRank := map[int]string{}
	for col, part := range gtStackRe.Split(body, -1)[1:] {
		for _, m := range gtCardRe.FindAllStringSubmatch(part, -1) {
			n, _ := strconv.Atoi(m[1][1:])
			byRank[n] = m[2]
			column[m[2]] = col
		}
	}
	for n := 1; n <= len(byRank); n++ {
		order = append(order, byRank[n])
	}
	return order, column
}

// Why (#549): the page refreshes itself and the person is reading it. A device's new verdict must
// not move any card: the order of the groups is the service's (chip family, template name), never
// the read results, and a card stays in its column (no cards hopping between the two stacks).
func TestGPIOTemplatesGroupsKeepPlaceWhenAVerdictChanges(t *testing.T) {
	f := &fakeTemplates{ov: templates.Overview{ReadAt: time.Date(2026, 11, 1, 15, 58, 0, 0, time.UTC)}}
	f.ov.Groups = []templates.GroupView{gtGroupFix("Alpha", 10, 2), gtGroupFix("Beta", 20, 2), gtGroupFix("Gamma", 30, 2), gtGroupFix("Delta", 40, 2)}
	e := gtEnv(t, f)
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	order, column := gtLayout(body)
	if got := strings.Join(order, ","); got != "Alpha,Beta,Gamma,Delta" {
		t.Fatalf("reading order %s, want the service order Alpha,Beta,Gamma,Delta\n%s", got, body)
	}
	want := column

	// Each case is one new read: a device of that group now differs (the only one, so its pin table
	// opens and the card grows), or the group needing attention is the last one.
	for _, c := range []struct{ group string }{{"Alpha"}, {"Beta"}, {"Delta"}} {
		for i := range f.ov.Groups {
			if f.ov.Groups[i].Key.Name == c.group {
				gtSetDiffers(&f.ov.Groups[i], 1, true)
			}
		}
		_, body = e.do(t, "GET", "/devices/templates", "admin", nil)
		order2, column2 := gtLayout(body)
		if strings.Join(order2, ",") != strings.Join(order, ",") {
			t.Errorf("%s now differs: group order %v, was %v", c.group, order2, order)
		}
		for k, v := range want {
			if column2[k] != v {
				t.Errorf("%s now differs: card %q moved from column %d to %d", c.group, k, v, column2[k])
			}
		}
		for i := range f.ov.Groups {
			gtSetDiffers(&f.ov.Groups[i], 1, false)
		}
	}
}

// Why (#547): the model layout is the yardstick of its group, so its device is the first row, whatever the
// device ids or the order the devices were read in, and it is marked in its own colour (chip and row
// class), not like the devices that merely match. The others keep their id order.
func TestGPIOTemplatesReferenceIsTheFirstRowAndMarked(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *fakeTemplates)
		want  []string // row names in order
	}{
		{"chosen reference with a higher id", func(f *fakeTemplates) {
			g := &f.ov.Groups[0]
			g.Reference = &policy.Reference{Device: g.Devices[2].Reading, How: policy.RefChosen, Count: 1, Of: 3}
		}, []string{"balcony-plug", "tv-plug", "router-plug"}},
		{"most common reference after a deviating device with a lower id", func(f *fakeTemplates) {
			g := &f.ov.Groups[0]
			g.Reference = &policy.Reference{Device: g.Devices[1].Reading, How: policy.RefMostCommon, Count: 2, Of: 3}
			gtSetDiffers(g, 0, true)
		}, []string{"router-plug", "tv-plug", "balcony-plug"}},
		{"most common reference that is already first", func(f *fakeTemplates) {}, []string{"tv-plug", "router-plug", "balcony-plug"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := gtFixture()
			c.setup(f)
			e := gtEnv(t, f)
			_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
			rows := gtRowRe.FindAllStringSubmatch(body, -1)
			if len(rows) != len(c.want) {
				t.Fatalf("rows %v, want %v\n%s", rows, c.want, body)
			}
			for i, r := range rows {
				if r[2] != c.want[i] {
					t.Errorf("row %d is %q, want %q", i, r[2], c.want[i])
				}
				isRef := strings.Contains(r[1], "is-ref")
				if isRef != (i == 0) {
					t.Errorf("row %q has class %q: is-ref must mark the first row (the reference) only", r[2], r[1])
				}
			}
			if strings.Count(body, ">Model layout</span>") != 1 {
				t.Errorf("the Model layout chip appears %d times, want once", strings.Count(body, ">Model layout</span>"))
			}
			start := strings.Index(body, `class="gt-row is-ref"`)
			if start < 0 {
				t.Fatal("no row carries the is-ref class")
			}
			first := body[start:]
			if i := strings.Index(first, "</li>"); !strings.Contains(first[:i], "Model layout</span>") {
				t.Errorf("the reference row does not carry the Reference chip:\n%s", first[:i])
			}
		})
	}
}

// Why (#1086): "Not judged" is the word of the rules (a device a rule cannot judge). The GPIO templates have
// their own idea, a template that cannot be compared with its group's reference, and the page showed both under
// one word: the rule tile said 5, the template summary 10. The page also has nothing to do with the rules'
// fleet counts: no summary line, no live check. fleetReport has one device that is "not judged" for a rule, so
// a count that leaks from the policy header would show up here.
func TestGPIOTemplatesPageSpeaksOfTemplatesNotOfRules(t *testing.T) {
	e := gtEnv(t, gtFixture())
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if strings.Contains(strings.ToLower(body), "not judged") {
		t.Error("the templates page says \"not judged\": that is the rules' word")
	}
	for _, want := range []string{"1 group · 1 device with different pins · 1 with nothing to compare", `aria-label="Nothing to compare"`, "<h2>Nothing to compare "} {
		if !strings.Contains(body, want) {
			t.Errorf("the templates page lacks %q", want)
		}
	}
	for _, bad := range []string{`class="pol-sum"`, `id="live-tile"`, " compliant", `class="itiles"`} {
		if strings.Contains(body, bad) {
			t.Errorf("the templates page carries the policy header's %q", bad)
		}
	}
	if strings.Contains(body, `class="utab"`) || strings.Contains(body, ">Deviating devices") {
		t.Error("the Policy tab row is still on the templates page")
	}
}

// Why (#1457): GPIO templates are hardware setup, not a rule, and they are used now and then. They are the last tab
// under Devices, and the page is no Policy page any more: its own header, no Policy tab row, no New rule, no
// policy summary. The Policy tabs are exactly the four that are about rules.
func TestGPIOTemplatesAreADevicesTabNotAPolicyTab(t *testing.T) {
	e := gtEnv(t, gtFixture())
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	var items []string // the Devices tabs in order, the lit one marked with *
	for _, m := range regexp.MustCompile(`<a class="sn-item" href="[^"]*"( aria-current="page")?>\s*([^<]*?)\s*</a>`).FindAllStringSubmatch(body, -1) {
		items = append(items, map[bool]string{true: "*", false: ""}[m[1] != ""]+m[2])
	}
	// This env has no fleet backups page; the full order is in ui/nav_test.go.
	if got, want := strings.Join(items, ","), "List,Policy,*Templates"; got != want {
		t.Errorf("Devices tabs = %s, want %s", got, want)
	}
	if !strings.Contains(body, "<h1>GPIO templates</h1>") || strings.Contains(body, "<h1>Policy</h1>") || strings.Contains(body, `aria-label="Policy views"`) {
		t.Error("the page keeps the Policy header")
	}
	_, pol := e.do(t, "GET", "/policy", "admin", nil)
	tabs := pol[strings.Index(pol, `aria-label="Policy views"`):]
	tabs = tabs[:strings.Index(tabs, "</nav>")]
	var got []string
	for _, m := range regexp.MustCompile(`class="utab[^"]*"[^>]*>\s*([^<]*?)\s*(?:<|$)`).FindAllStringSubmatch(tabs, -1) {
		got = append(got, strings.TrimSpace(m[1]))
	}
	if want := "Rules,Deviating devices,History,Import / export"; strings.Join(got, ",") != want {
		t.Errorf("Policy tabs = %v, want %s", got, want)
	}
}

// gtMain is the page's own content: from the page container on, without the shell around it.
func gtMain(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `class="pol-page"`)
	if i < 0 {
		t.Fatalf("no page container in\n%s", shortDump(body))
	}
	return body[i:]
}

var gtTagRe = regexp.MustCompile(`<[^>]*>`)

// gtText is the visible text of a page part, tags removed and entities left as they are.
func gtText(s string) string { return gtTagRe.ReplaceAllString(s, " ") }

func gtPreviewForm(how string) url.Values {
	return url.Values{"csrf": {"tok"}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "how": {how}, "pick": {"12", "11"}}
}

// Why (#1143, A5-034): the person is about to restart a device, and the one thing they need is what changes on
// it ("GPIO12: Relay1 → ..."). The Template JSON is the exact command for the few who want to check it; it
// stands behind a closed fold and never before the changes. On main the command is an open block ("Sends") in
// the card, so this fails on the closed fold and the summary; the order is part of the contract too.
func TestGPIOTemplatesPreviewShowsTheChangesBeforeTheCommand(t *testing.T) {
	e := gtEnv(t, gtFixture())
	r, body := e.do(t, "POST", "/devices/templates/preview", "admin", gtPreviewForm("chosen"))
	if r.StatusCode != 200 {
		t.Fatalf("%d\n%s", r.StatusCode, body)
	}
	page := gtMain(t, body)
	brace, arrow, banner := strings.Index(page, "{"), strings.Index(page, "→"), strings.Index(page, "Restarts the device")
	if brace < 0 || arrow < 0 || banner < 0 {
		t.Fatalf("the preview lacks the command (%d), a change line (%d) or the banner (%d)\n%s", brace, arrow, banner, shortDump(page))
	}
	if banner >= arrow || arrow >= brace {
		t.Errorf("order wrong: banner at %d, first change at %d, first { at %d; want banner, changes, command", banner, arrow, brace)
	}
	if !strings.Contains(page, `<details class="gt-exact"><summary>Show the exact command</summary>`) || strings.Contains(page, "<details open") {
		t.Errorf("the command is not behind a closed \"Show the exact command\" fold:\n%s", shortDump(page))
	}
	// The four steps are one line, and nothing promises a number of minutes the applier does not keep.
	for _, gone := range []string{"What happens", "Backup first.", "Verify.", "2 minutes"} {
		if strings.Contains(page, gone) {
			t.Errorf("the preview still carries %q", gone)
		}
	}
	// The phone order is the document order: no card is lifted to the front by a rank, so the device's own
	// change is never behind the layout table and the excluded list.
	if regexp.MustCompile(`class="r\d+ `).MatchString(page) {
		t.Error("a preview card carries a phone rank class: the changes must come first by document order")
	}
	if dev, lay := strings.Index(page, `aria-label="balcony-plug"`), strings.Index(page, `aria-label="Model layout"`); dev < 0 || lay < 0 || dev > lay {
		t.Errorf("the device card (%d) must come before the model layout card (%d)", dev, lay)
	}
}

// Why (#1143, A5-029): "Reference" is a word of this code, not of the person's: they have devices of one model
// and want the same pin layout on all of them. The tab says Model layout, Same and Different pins and offers
// "Make 1 device match tv-plug…", for both roles and for a group that has no layout yet.
func TestGPIOTemplatesTabSaysModelLayoutNotReference(t *testing.T) {
	f := gtFixture()
	e := gtEnv(t, f)
	for _, role := range []string{"admin", "operator"} {
		_, body := e.do(t, "GET", "/devices/templates", role, nil)
		text := gtText(gtMain(t, body))
		if strings.Contains(strings.ToLower(body[strings.Index(body, `id="gt-page"`):]), "reference") {
			t.Errorf("%s: the tab still says reference", role)
		}
		for _, want := range []string{"Devices of the same model should have the same pin layout.", "Model layout", "Same", "Different pins"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the tab lacks %q", role, want)
			}
		}
		if strings.Contains(text, "Differs") || strings.Contains(text, "Matches") {
			t.Errorf("%s: the tab still says Differs or Matches", role)
		}
		if role == "admin" && !strings.Contains(text, "Make 1 device match tv-plug…") {
			t.Errorf("admin: no \"Make 1 device match tv-plug…\"\n%s", shortDump(text))
		}
	}
	// the same words where no layout has been chosen yet, and the preview's table
	f.ov.Groups[0].Reference, f.ov.Groups[0].NeedsReference = nil, true
	for i := range f.ov.Groups[0].Devices {
		f.ov.Groups[0].Devices[i].Plan = nil
	}
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if strings.Contains(strings.ToLower(body[strings.Index(body, `id="gt-page"`):]), "reference") {
		t.Error("the tab of a group without a layout still says reference")
	}
	// The reason a device is left out is the service's sentence ("matches the reference"), not the page's: the
	// page's own words are checked with a neutral one.
	f.prev.Excluded[0].Why = "already has it"
	_, body = e.do(t, "POST", "/devices/templates/preview", "admin", gtPreviewForm("chosen"))
	if strings.Contains(strings.ToLower(gtMain(t, body)), "reference") {
		t.Errorf("the preview still says reference:\n%s", shortDump(gtText(gtMain(t, body))))
	}
}

// Why (#1143, A5-033): this tab is about templates, and "New rule" in its header sent people looking for a way to
// add a template to the rules. The rules page keeps it.
func TestGPIOTemplatesTabHasNoNewRule(t *testing.T) {
	e := gtEnv(t, gtFixture())
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if strings.Contains(body, "New rule") {
		t.Error("the GPIO templates tab offers New rule")
	}
	if strings.Contains(body, `aria-label="Policy views"`) {
		t.Error("the Policy tab row is on the templates page (#1457)")
	}
	_, body = e.do(t, "GET", "/policy", "admin", nil)
	if !strings.Contains(body, `href="/tf/policy/rules/new">New rule<`) {
		t.Error("the rules page lost its New rule")
	}
}

// Why (#1143, A5-035): "confirm exactly once" (design system). The tick box and the long button were two
// confirmations; now the Apply button is the consent: its own name and value is what the handler reads. The
// server still refuses a post without it, so a hand-made form cannot skip the preview.
func TestGPIOTemplatesPreviewConfirmsOnceWithTheButton(t *testing.T) {
	f := gtFixture()
	e := gtEnv(t, f)
	_, body := e.do(t, "POST", "/devices/templates/preview", "admin", gtPreviewForm("chosen"))
	page := gtMain(t, body)
	if strings.Contains(page, `type="checkbox"`) {
		t.Error("the preview still asks for a tick")
	}
	var apply string
	for _, b := range regexp.MustCompile(`(?s)<button[^>]*>.*?</button>`).FindAllString(page, -1) {
		if strings.Contains(b, "Apply and restart") {
			apply = b
		}
	}
	if apply == "" || !strings.Contains(apply, `name="confirm"`) || !strings.Contains(apply, `value="1"`) || !strings.Contains(apply, `type="submit"`) {
		t.Fatalf("no submit button \"Apply and restart 1 device\" that carries confirm=1: %q", apply)
	}
	if !strings.Contains(apply, "Apply and restart 1 device<") && !strings.Contains(apply, "Apply and restart 1 device ") {
		t.Errorf("the button reads %q", apply)
	}
	if strings.Contains(page, "Back up, apply and restart") || strings.Contains(page, "I checked the changes") {
		t.Error("the long button or the tick text is still there")
	}
	// Without the consent nothing is applied: the answer is the preview again, 422, no checkbox, and says what to do.
	form := gtPreviewForm("chosen")
	form.Set("digest", "abc123")
	r, body := e.do(t, "POST", "/devices/templates/apply", "admin", form)
	if r.StatusCode != 422 || f.gotApply != nil {
		t.Fatalf("no consent: %d, applied=%v", r.StatusCode, f.gotApply != nil)
	}
	if !strings.Contains(body, "Confirm with the button") || strings.Contains(body, `type="checkbox"`) {
		t.Errorf("the 422 page does not ask for the button or still shows a checkbox:\n%s", shortDump(gtMain(t, body)))
	}
	// Any other value is not consent either.
	form.Set("confirm", "0")
	if r, _ = e.do(t, "POST", "/devices/templates/apply", "admin", form); r.StatusCode != 422 || f.gotApply != nil {
		t.Errorf("confirm=0: %d, applied=%v", r.StatusCode, f.gotApply != nil)
	}
}

// Why (#1143, A5-035): the banner said the relays "follow their PowerOnState" while the card named the
// device's own value ("the relays are off (PowerOnState 0)"). One power-on sentence per device: its own when the
// service could read it, otherwise the general one, never both. That relays can switch while the pins change is
// what the Apply button consents to, so it is said once, in the banner, whether or not the PowerOnState is known.
func TestGPIOTemplatesPreviewSaysOnePowerOnSentence(t *testing.T) {
	general := "After the restart the relays follow their PowerOnState."
	during := "Relays can switch while the pins change"
	f := gtFixture()
	e := gtEnv(t, f)
	_, body := e.do(t, "POST", "/devices/templates/preview", "admin", gtPreviewForm("chosen"))
	page := gtMain(t, body)
	if !strings.Contains(page, "After the restart it follows PowerOnState 1 (on).") || strings.Contains(page, general) {
		t.Errorf("known PowerOnState: want only the device's own sentence\n%s", shortDump(gtText(page)))
	}
	if n := strings.Count(page, "PowerOnState"); n != 1 {
		t.Errorf("PowerOnState named %d times, want once", n)
	}
	if n := strings.Count(page, during); n != 1 {
		t.Errorf("known PowerOnState: %q appears %d times, want once (the consent covers it)\n%s", during, n, shortDump(gtText(page)))
	}

	f.prev.Rows[0].Device.PowerOnStateText = ""
	_, body = e.do(t, "POST", "/devices/templates/preview", "admin", gtPreviewForm("chosen"))
	page = gtMain(t, body)
	if n := strings.Count(page, general); n != 1 {
		t.Errorf("unknown PowerOnState: the general sentence appears %d times, want once\n%s", n, shortDump(gtText(page)))
	}
	if n := strings.Count(page, during); n != 1 {
		t.Errorf("unknown PowerOnState: %q appears %d times, want once\n%s", during, n, shortDump(gtText(page)))
	}
	if strings.Contains(page, "PowerOnState 1") {
		t.Error("an unknown PowerOnState is stated")
	}
}

// Why (#1143, A5-029): FLAG and BASE are numbers of the firmware's template format that nobody chooses; as two
// permanent rows of every pin table they read as the page's main content. They are shown when they are the
// difference, and then they are the row that explains it.
func TestGPIOTemplatesPinTableHidesFlagAndBaseUnlessTheyDiffer(t *testing.T) {
	ref := policy.GPIOTemplate{Name: "x", GPIO: gpio8266(12), Flag: 0, Base: 45}
	same := gtPinTable("esp8266", "tv-plug", ref, policy.GPIOTemplate{Name: "x", GPIO: gpio8266(11), Flag: 0, Base: 45}, false)
	for _, r := range same.Rows {
		if r.Pin == "FLAG" || r.Pin == "BASE" {
			t.Errorf("row %q shown although it is the same on both", r.Pin)
		}
	}
	if len(same.Rows) == 0 {
		t.Fatal("no pin rows at all")
	}
	diff := gtPinTable("esp8266", "tv-plug", ref, policy.GPIOTemplate{Name: "x", GPIO: gpio8266(12), Flag: 1, Base: 18}, false)
	got := map[string]gtPinRow{}
	for _, r := range diff.Rows {
		got[r.Pin] = r
	}
	if f, b := got["FLAG"], got["BASE"]; !f.Bad || f.Ref != "0" || f.Dev != "1" || !b.Bad || b.Ref != "45" || b.Dev != "18" {
		t.Errorf("FLAG %+v, BASE %+v: want both shown, marked, with both values", f, b)
	}
	// The summary counts the entries the table can show: the pins, plus FLAG and BASE only when they are shown,
	// so "N of M different" matches what a person can count (14 pins here, not 14 + 2 hidden rows; the relay moved, so two pins differ).
	if want := "Pins · 2 of 14 different"; same.Summary != want {
		t.Errorf("summary %q, want %q", same.Summary, want)
	}
	if want := "Pins · 2 of 16 different"; diff.Summary != want {
		t.Errorf("summary %q, want %q", diff.Summary, want)
	}
}

// Why (#1143, A5-029): the tab lists three kinds of "nothing to compare" (built-in modules, a template only one
// device uses, a device with no reading to compare) as three cards with three names. They are one section, so a
// person finds what is left over in one place; the backup button of the devices without a backup stays in it.
func TestGPIOTemplatesNothingToCompareIsOneSection(t *testing.T) {
	f := gtFixture()
	f.ov.BuiltIn = []templates.GroupView{{Key: policy.GroupKey{Family: model.ChipESP8266, Name: "Sonoff Basic", BuiltIn: true}, Devices: []templates.DeviceView{tdev(20, "sonoff-1", policy.GPIOTemplate{}, true)}}}
	f.ov.Groups = append(f.ov.Groups, templates.GroupView{Key: policy.GroupKey{Family: model.ChipESP8266, Name: "Lonely"}, Devices: []templates.DeviceView{tdev(21, "lonely-plug", policy.GPIOTemplate{Name: "Lonely", GPIO: gpio8266(12)}, true)}})
	e := gtEnv(t, f)
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if n := strings.Count(body, `aria-label="Nothing to compare"`); n != 1 {
		t.Fatalf("%d \"Nothing to compare\" sections, want 1", n)
	}
	i := strings.Index(body, `aria-label="Nothing to compare"`)
	sect := body[i : i+strings.Index(body[i:], "</section>")]
	for _, want := range []string{"attic-plug", "Offline, no backup yet.", "sonoff-1", "Lonely", "lonely-plug", "Back up these 1"} {
		if !strings.Contains(sect, want) {
			t.Errorf("the section lacks %q:\n%s", want, shortDump(sect))
		}
	}
	for _, old := range []string{`aria-label="Built-in modules"`, `aria-label="Used by one device"`, `aria-label="Can’t be compared"`, "scard"} {
		if strings.Contains(body, old) {
			t.Errorf("the tab still has %q", old)
		}
	}
	if !strings.Contains(gtText(body), "3 with nothing to compare") {
		t.Errorf("the summary does not count the section's devices:\n%s", shortDump(gtText(gtMain(t, body))))
	}
}

// Why (#1143, A5-032): the tick column had no label and the boxes only a "Apply the reference to X" name that
// said nothing about what ticking does. The column is called Include, each box names its device, and the page
// draws its cards with the design system's card (ucard) and tick box (ucheck), not its own scard rows.
func TestGPIOTemplatesTickColumnIsLabelledAndEachBoxNamesItsDevice(t *testing.T) {
	e := gtEnv(t, gtFixture())
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	if !strings.Contains(body, `aria-label="Include balcony-plug"`) || !strings.Contains(body, `class="gt-colhead"`) || !strings.Contains(gtText(body), "Include") {
		t.Errorf("the Include column or the box names are missing:\n%s", shortDump(gtMain(t, body)))
	}
	if !strings.Contains(body, `class="ucheck gt-sel"`) || strings.Contains(body, `class="hit gt-sel"`) {
		t.Error("the boxes are not the design system's ucheck")
	}
	if strings.Contains(body, "scard") || !strings.Contains(body, `class="r1 ucard gt-card"`) {
		t.Error("the cards are not ui.Card")
	}
	// An operator has no boxes and so no column label.
	_, body = e.do(t, "GET", "/devices/templates", "operator", nil)
	if strings.Contains(body, `class="gt-colhead"`) {
		t.Error("an operator sees the Include column")
	}
}

// Why (#1143, A5-030): the refresh on load is a status, not a paragraph: the ring beside Read again shows that
// it is busy, and the words are for a screen reader. When the page refuses the refreshed content because the
// person changed the selection, the note must be seen: it is hidden only while the status is busy.
func TestGPIOTemplatesRefreshIsTheRingBesideReadAgain(t *testing.T) {
	e := gtEnv(t, agedFixture(3*time.Minute, templates.SourceLive))
	_, body := e.do(t, "GET", "/devices/templates", "admin", nil)
	page := gtMain(t, body)
	bar := page[strings.Index(page, `class="pol-dev-bar gt-bar"`):]
	bar = bar[:strings.Index(bar, "</form>")]
	if !strings.Contains(bar, `aria-busy="true"`) || !strings.Contains(bar, "Read again") || strings.Index(bar, `aria-busy="true"`) > strings.Index(bar, "Read again") {
		t.Errorf("the busy status is not in the bar before Read again:\n%s", bar)
	}
	if strings.Contains(page, "Showing the last readings") || strings.Contains(page, "Devices are grouped by template name") {
		t.Error("the three intro blocks are back")
	}
	if n := strings.Count(page, `class="pghead-sub"`); n != 1 || !strings.Contains(page, "Devices of the same model should have the same pin layout.") {
		t.Errorf("%d lead lines, want the header's one", n)
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil || !strings.Contains(string(css), `.gt-refresh[aria-busy="true"] [data-guard-note]`) {
		t.Errorf("app.css hides the note only while busy? %v", err)
	}
}

// followed is one request with the redirects followed (http.Client keeps the method and the body on a 308) and the
// hops it took, through the real auth and CSRF stack at /tf.
func followed(t *testing.T, e *env, a *authedUI, role, method, path string, form url.Values) (status int, hops []string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+"/tf"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(a.hdr[role]); i += 2 {
		req.Header.Set(a.hdr[role][i], a.hdr[role][i+1])
	}
	c := &http.Client{CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		hops = append(hops, r.Method+" "+r.URL.RequestURI())
		return nil
	}}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, hops
}

// Why (#1457): the page moved from /policy/templates to /devices/templates, but bookmarks and a preview form left
// open in a browser still point at the old address. Every old address answers 308 (permanent, and it keeps the
// method and the body) to the same path below /devices/templates with its query, so nothing a person saved
// breaks, and a stale Apply form still reaches the same handler. The redirect is no way around a guard: the
// CSRF check runs before it (a form without the token is refused, not redirected), and the target checks the role
// again (an operator who follows the redirect of Apply is refused, nothing is applied). The Location is built from
// the base path and the fixed new prefix, so no crafted path can send a person to another host.
func TestOldPolicyTemplatesAddressesRedirectAndKeepEveryGuard(t *testing.T) {
	a, tweak := realAuth(t)
	fake := gtFixture()
	var deps *Deps
	e0 := setupWith(t, func(d *Deps) {
		tweak(d)
		d.Policy, d.Templates, d.BackupBatch = &fakePolicy{rep: fleetReport()}, fake, &fakeBackupBatch{}
		deps = d
	})
	e0.srv.Close()
	e := guardStack(t, a, *deps)

	r, _ := e.do(t, "GET", "/policy/templates?ref=11&ref=3", "", nil, a.hdr["admin"]...)
	if r.StatusCode != http.StatusPermanentRedirect || r.Header.Get("Location") != "/tf/devices/templates?ref=11&ref=3" {
		t.Errorf("GET old page: %d to %q, want 308 to /tf/devices/templates?ref=11&ref=3", r.StatusCode, r.Header.Get("Location"))
	}
	for _, sub := range []string{"read", "preview", "apply"} {
		r, _ = e.do(t, "POST", "/policy/templates/"+sub, "", url.Values{"csrf": {a.csrfOf(t, "admin")}}, a.hdr["admin"]...)
		if r.StatusCode != http.StatusPermanentRedirect || r.Header.Get("Location") != "/tf/devices/templates/"+sub {
			t.Errorf("POST old %s: %d to %q, want 308 to /tf/devices/templates/%s", sub, r.StatusCode, r.Header.Get("Location"), sub)
		}
	}

	// CSRF first: a post without the token is refused before the redirect can send it anywhere.
	r, _ = e.do(t, "POST", "/policy/templates/apply", "", url.Values{"family": {"esp8266"}}, a.hdr["admin"]...)
	if r.StatusCode != http.StatusForbidden || r.Header.Get("Location") != "" {
		t.Errorf("old Apply without a CSRF token: %d to %q, want 403 and no Location", r.StatusCode, r.Header.Get("Location"))
	}

	// A stale form still works: the 308 keeps POST and body, the token is the session's (not the path's), the
	// admin's Apply reaches the handler. An operator is refused at the target, and nothing is applied for them.
	form := func(role string) url.Values {
		return url.Values{"csrf": {a.csrfOf(t, role)}, "family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "pick": {"12"}, "confirm": {"1"}, "digest": {"abc123"}}
	}
	if st, hops := followed(t, e, a, "operator", "POST", "/policy/templates/apply", form("operator")); st != http.StatusForbidden || fake.gotApply != nil || len(hops) != 1 || hops[0] != "POST /tf/devices/templates/apply" {
		t.Errorf("operator follows old Apply: %d via %v, applied=%v, want 403 at the new path and nothing applied", st, hops, fake.gotApply != nil)
	}
	// The admin's Apply answers with its own redirect to the job page (not wired in this environment), so the hops are
	// checked, not the final status: the first one is the 308's target, with the method kept.
	if _, hops := followed(t, e, a, "admin", "POST", "/policy/templates/apply", form("admin")); len(hops) == 0 || hops[0] != "POST /tf/devices/templates/apply" || fake.gotApply == nil || fake.gotDigest != "abc123" {
		t.Errorf("admin follows old Apply: via %v, applied=%v digest=%q, want POST kept at the new path and the form applied", hops, fake.gotApply != nil, fake.gotDigest)
	}

	// The Location of the redirect never leaves the base path, whatever the old path looks like. (A path the mux
	// itself cleans, "//" or "..", is answered by the mux before this handler: not this redirect's business.)
	for _, p := range []string{"/policy/templates//evil.example/x", "/policy/templates/%2F%2Fevil.example", "/policy/templates/..%2F..%2Fx", `/policy/templates/\evil.example`, "/policy/templates/%5Cevil.example"} {
		r, _ = e.do(t, "GET", p, "", nil, a.hdr["admin"]...)
		if loc := r.Header.Get("Location"); r.StatusCode == http.StatusPermanentRedirect && (!strings.HasPrefix(loc, "/tf/devices/templates") || strings.HasPrefix(loc, "/tf//") || strings.Contains(loc, `\`)) {
			t.Errorf("GET %s: %d to %q, which can leave the base path", p, r.StatusCode, loc)
		}
	}
}
