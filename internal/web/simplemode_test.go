package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/snapshot"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// Simple mode (#1051), part 1: the views can hide what an everyday user does not need, and nothing sets the mode
// yet. Every test here flips one switch on one running server and reads the same page in both modes, so each one
// says what Simple leaves out AND that Full is unchanged: the mode only hides, it never changes data, routes or
// permissions.

// deviating is dashFleet's policy with a second deviation: the online "desk" differs from TelePeriod 300 as well. The
// fleet's kitchen has an address change waiting, so the dashboard lists it as that, never as a policy deviation; the
// desk is a device that is listed for its policy deviation only.
func deviating(d *Deps) {
	rule := policy.Rule{Command: "TelePeriod", Want: "300"}
	d.Policy = &fakePolicy{rep: PolicyReport{Findings: []policy.Finding{{DeviceID: 1, Rule: rule, Have: "60"}, {DeviceID: 6, Rule: rule, Have: "60"}}}}
}

// simpleSwitch is the mode a test server runs in, flipped between requests.
func simpleSwitch(d *Deps, simple *atomic.Bool) { d.SimpleMode = simple.Load }

// Why (#1051): a person who never writes a policy must not meet its numbers on the dashboard. The policy tile and
// the "Differs from policy" group are gone in Simple, and so is the device that was listed only for that reason,
// so the heading count (which counts what the card lists) agrees with the card. Offline and the other groups
// stay: Simple hides policy, it does not hide trouble.
func TestSimpleDashboardHidesPolicy(t *testing.T) {
	var simple atomic.Bool
	e, _ := dashFleet(t, func(d *Deps) { deviating(d); simpleSwitch(d, &simple) })
	headCount := regexp.MustCompile(`Needs attention \((\d+)\)`)
	count := func(body string) int {
		m := headCount.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no Needs attention heading with a count:\n%s", body)
		}
		n := 0
		for _, c := range m[1] {
			n = n*10 + int(c-'0')
		}
		return n
	}

	_, full := e.do(t, "GET", "/", "admin", nil)
	for _, want := range []string{`>Differs from policy</span>`, `>Differs from policy</h3>`, `href="/tf/devices?chip=noncompliant"`} {
		if !strings.Contains(full, want) {
			t.Errorf("Full dashboard lost %q", want)
		}
	}
	simple.Store(true)
	_, got := e.do(t, "GET", "/", "admin", nil)
	for _, gone := range []string{"Differs from policy", "chip=noncompliant", "policy deviation"} {
		if strings.Contains(got, gone) {
			t.Errorf("the Simple dashboard still shows %q", gone)
		}
	}
	for _, kept := range []string{`>Offline</h3>`, `>Online</span>`, `>Update available</span>`} {
		if !strings.Contains(full, kept) || !strings.Contains(got, kept) {
			t.Errorf("Simple must keep %q (full has it: %v)", kept, strings.Contains(full, kept))
		}
	}
	if f, s := count(full), count(got); s != f-1 {
		t.Errorf("heading count: Full %d, Simple %d; Simple must drop exactly the device listed only for its policy deviation", f, s)
	}
}

// Why (#1051): the dashboard's empty text says what was checked. In Simple the policy is not shown, so a fleet whose
// only issue is a policy deviation has an empty list, and "follows the policy" would then be false while a device
// still deviates: the text must not claim it. Full keeps its sentence, and lists the deviation.
func TestSimpleDashboardEmptyTextDoesNotClaimPolicy(t *testing.T) {
	var simple atomic.Bool
	e := setupWith(t, func(d *Deps) {
		simpleSwitch(d, &simple)
		d.Policy = &fakePolicy{rep: PolicyReport{Findings: []policy.Finding{{DeviceID: 1, Rule: policy.Rule{Command: "TelePeriod", Want: "300"}, Have: "60"}}}}
	})
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOnline, LastSeen: time.Now()}

	_, full := e.do(t, "GET", "/", "admin", nil)
	if !strings.Contains(full, ">Differs from policy</h3>") || strings.Contains(full, "Nothing needs attention") {
		t.Errorf("Full: the policy deviation must be listed and the empty text absent:\n%s", full)
	}
	simple.Store(true)
	_, got := e.do(t, "GET", "/", "admin", nil)
	if !strings.Contains(got, "Nothing needs attention: every device answers.") {
		t.Errorf("Simple: want the empty text without the policy; got:\n%s", got)
	}
	if strings.Contains(got, "follows the policy") {
		t.Error("Simple claims every device follows the policy while one deviates")
	}
	e2 := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{} })
	e2.health[2] = model.Health{DeviceID: 2, State: model.HealthOnline, LastSeen: time.Now()}
	if _, okFull := e2.do(t, "GET", "/", "admin", nil); !strings.Contains(okFull, "every device answers and follows the policy.") {
		t.Error("Full lost its empty text")
	}
}

// Why (#1051): the device list's "off policy" badge and its "Differs from policy" chip are policy words, so Simple
// leaves them out, in the table and in the phone cards (one rule, rowsData.devs). The filter itself is data: a
// bookmarked ?chip=noncompliant keeps filtering to the same devices in both modes (the mode only hides).
func TestSimpleDeviceListHidesPolicyBadgeAndChip(t *testing.T) {
	var simple atomic.Bool
	e, _ := dashFleet(t, func(d *Deps) { deviating(d); simpleSwitch(d, &simple) })
	ids := regexp.MustCompile(`<tr data-id="(\d+)"`) // the devices the table lists, in order
	listed := func(body string) string {
		var out []string
		for _, m := range ids.FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, ",")
	}

	_, full := e.do(t, "GET", "/devices", "admin", nil)
	if n := strings.Count(full, "1 off policy"); n != 4 { // two devices, each in the table and as a phone card
		t.Errorf("Full list shows the badge %d times, want 4 (two devices, table and card)", n)
	}
	if !strings.Contains(full, `<span class="chip-l">Differs from policy</span>`) {
		t.Error("Full list lost its Differs from policy chip")
	}
	_, fullFiltered := e.do(t, "GET", "/devices?chip=noncompliant", "admin", nil)

	simple.Store(true)
	_, got := e.do(t, "GET", "/devices", "admin", nil)
	for _, gone := range []string{"off policy", "dv-devs", "Differs from policy"} {
		if strings.Contains(got, gone) {
			t.Errorf("the Simple device list still shows %q", gone)
		}
	}
	for _, kept := range []string{`<span class="chip-l">Update available</span>`, ">kitchen</a>"} {
		if !strings.Contains(got, kept) {
			t.Errorf("the Simple device list lost %q", kept)
		}
	}
	_, simpleFiltered := e.do(t, "GET", "/devices?chip=noncompliant", "admin", nil)
	if listed(simpleFiltered) != listed(fullFiltered) || listed(fullFiltered) != "6,1" {
		t.Errorf("?chip=noncompliant must list the same devices in both modes (desk and kitchen): full %q, simple %q", listed(fullFiltered), listed(simpleFiltered))
	}
	// The filter is on but the chip is not offered: a narrowed list with no reason on screen. The chip stays while it
	// is on, Current, so the person sees why the list is short; All is the way back.
	if !strings.Contains(simpleFiltered, `href="/tf/devices?chip=noncompliant&amp;dir=asc&amp;sort=name" aria-current="page"><span class="chip-l">Differs from policy</span>`) {
		t.Error("Simple with ?chip=noncompliant shows no current Differs from policy chip: the filter is invisible")
	}
}

// policyDevice is a policy report in which rule TelePeriod applies to device 1, which has 60 where 300 is wanted.
func policyDevice() *fakePolicy {
	rule := policy.Rule{Command: "TelePeriod", Want: "300"}
	return &fakePolicy{rep: PolicyReport{
		Rules:    []policy.Rule{rule},
		Findings: []policy.Finding{{DeviceID: 1, Rule: rule, Have: "60"}},
		Outcomes: []policy.Outcome{{DeviceID: 1, RuleIndex: 0, RuleID: rule.ID, Kind: policy.OutcomeDeviate, Have: "60"}},
	}}
}

// Why (#1051): the device page in Simple has no Policy tile (and so no Make compliant), no "Policy expects ..." under
// a setting, and no path folds of the Connection card, which are a network engineer's view. The card's address block
// (Address, IP, Open web UI, #1204) stays: a person must still find the device. The live refresh follows the page
// (no pathsLive), or the folds would reappear a few seconds after the page loaded.
func TestSimpleDevicePageHidesPolicyAndPaths(t *testing.T) {
	var simple atomic.Bool
	now := time.Now()
	e := setupWith(t, func(d *Deps) {
		simpleSwitch(d, &simple)
		d.Policy = policyDevice()
		d.PolicyFix = &fakeFix{}
		d.Settings = &fakeSettings{values: map[string]string{"TelePeriod": "60", "Hostname": "lamp-1"}}
		withFacts(fakeFacts{f: map[model.DeviceID]transport.Facts{1: mqttFacts(now, model.MQTTPasswordNone)}})(d)
	})
	const (
		tile  = `data-tile="policy"`
		folds = `id="devpaths-facts"`
		addr  = `id="devpaths-addr"`
		hint  = "Policy expects 300."
	)
	for _, path := range []string{"/devices/1", "/devices/1/live"} {
		_, full := e.do(t, "GET", path, "admin", nil, "HX-Request", "true")
		if !strings.Contains(full, tile) || !strings.Contains(full, folds) {
			t.Fatalf("Full %s lost the policy tile or the path folds (the test would prove nothing)", path)
		}
	}
	_, form := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if !strings.Contains(form, hint) {
		t.Fatal("Full settings form lost the policy hint (the test would prove nothing)")
	}

	simple.Store(true)
	for _, path := range []string{"/devices/1", "/devices/1/live"} {
		_, got := e.do(t, "GET", path, "admin", nil, "HX-Request", "true")
		for _, gone := range []string{tile, "Make compliant", folds, `id="devpaths-actions"`, `id="devpaths-facts-sum"`, "Differs from policy"} {
			if strings.Contains(got, gone) {
				t.Errorf("the Simple %s still shows %q", path, gone)
			}
		}
	}
	_, page := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(page, addr) || !strings.Contains(page, `<h2 id="dc-paths">Connection</h2>`) {
		t.Error("the Simple device page lost the Connection card's address block")
	}
	for _, path := range []string{"/devices/1/settings/form", "/devices/1/settings"} {
		_, got := e.do(t, "GET", path, "admin", nil)
		if strings.Contains(got, "Policy expects") {
			t.Errorf("the Simple %s still says what the policy expects", path)
		}
	}
	// The reasons the tabs and buttons give come from the real paths, not from the card: hiding the card must not
	// change what a blocked button says.
	simple.Store(false)
	_, fullPage := e.do(t, "GET", "/devices/1", "admin", nil)
	simple.Store(true)
	if btn := buttonTag(page, "Back up"); btn != buttonTag(fullPage, "Back up") {
		t.Errorf("Simple changed the Back up button:\nfull:   %s\nsimple: %s", buttonTag(fullPage, "Back up"), btn)
	}
}

// Why (#1051): the mode hides menu entries, it does not close pages. A bookmarked or typed address must work in
// Simple exactly as in Full, with the same permission (an operator still gets 403 on the audit log): if the mode
// ever answered 404 or 403 itself, a person who switched back and forth would lose pages and an attacker could
// not tell the mode from the role. The menu is the only difference.
func TestSimpleHiddenPagesStillOpen(t *testing.T) {
	var simple atomic.Bool
	dir := t.TempDir()
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) {
		simpleSwitch(d, &simple)
		d.Policy = policyDevice()
		d.Snapshots, d.BackupFleet = snapshot.New(snapSource{}, dir), &fakeFleet{}
	})
	pages := []struct{ path, role string }{
		{"/policy", "admin"}, {"/policy", "operator"}, {"/audit", "admin"}, {"/audit", "operator"}, {"/settings/system/snapshots", "admin"},
	}
	statusOf := func() []int {
		var out []int
		for _, p := range pages {
			r, _ := e.do(t, "GET", p.path, p.role, nil)
			out = append(out, r.StatusCode)
		}
		return out
	}
	full := statusOf()
	simple.Store(true)
	got := statusOf()
	for i, p := range pages {
		if got[i] != full[i] {
			t.Errorf("GET %s as %s: Simple answers %d, Full %d", p.path, p.role, got[i], full[i])
		}
	}
	if want := []int{200, 200, 200, 403, 200}; !slices.Equal(full, want) {
		t.Errorf("Full statuses %v, want %v (the test would prove nothing)", full, want)
	}
	// ... while the menu on those very pages no longer offers them.
	_, body := e.do(t, "GET", "/audit", "admin", nil)
	for _, link := range []string{`href="/tf/policy"`, `href="/tf/audit"`, `href="/tf/settings/system/snapshots"`} {
		if strings.Contains(body, link) {
			t.Errorf("the Simple menu offers %s", link)
		}
	}
}

// Simple mode (#1051), part 2: the setting UI_MODE, its Mode card on Settings, General, and what it hides on the
// Settings, About and Users pages. The server reads the stored setting the way internal/app wires it (app_test.go
// checks that wiring), so every switch below goes through the real save.

// modeFromSettings sets Deps.SimpleMode from the stored UI_MODE of the test's settings service, as internal/app does.
func modeFromSettings(d *Deps) {
	sys := d.SysConfig.(*sysconfig.Service)
	d.SimpleMode = func() bool { return sys.Snapshot().UIMode == config.UIModeSimple }
}

// modeCard is the markup of the Mode card on Settings, General.
func modeCard(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="card-uimode"`)
	if i < 0 {
		t.Fatal("no Mode card on the page")
	}
	j := strings.Index(page[i:], "</section>")
	return page[i : i+j]
}

// switchMode presses the Mode card's button: the POST the card's own form sends.
func switchMode(t *testing.T, e *env, to string) *result {
	t.Helper()
	r, _ := e.do(t, "POST", "/settings/system/mode?tab=general", "admin", url.Values{"csrf": {"tok"}, "v.UI_MODE": {to}})
	return r
}

// Why (#1051): switching is one click on Settings, General, saved at once by its own form (not mixed into the save of
// the other settings), audited like every settings change and without the step-up (it only hides, so it changes no
// right and no secret). Only admins may switch, only the mode is accepted, and a mode the container configuration
// fixes shows no button and cannot be switched from the page.
func TestModeCardSwitches(t *testing.T) {
	var rec *fakeAudit
	e, svc, _, _ := sysEnvFull(t, false, func(d *Deps) { modeFromSettings(d); rec = d.Recorder.(*fakeAudit) })
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	card := modeCard(t, page)
	if !strings.Contains(card, `form="ui-mode"`) || !strings.Contains(card, ">Switch to Simple mode</button>") || !strings.Contains(card, "Full mode") {
		t.Fatalf("Full: the card must name the mode and offer Switch to Simple mode on its own form:\n%s", card)
	}
	if strings.Contains(formBody(t, page), `id="ui-mode"`) || !strings.Contains(page, `<form id="ui-mode" method="post" action="/tf/settings/system/mode?tab=general">`) ||
		!strings.Contains(page, `<input type="hidden" name="v.UI_MODE" value="simple">`) {
		t.Fatal("the switch must be its own form outside the settings form, posting the other mode")
	}
	if strings.Contains(formBody(t, page), `name="v.UI_MODE"`) {
		t.Fatal("the settings form must not carry UI_MODE: a save of the other settings would switch the mode too")
	}

	if r, _ := e.do(t, "POST", "/settings/system/mode?tab=general", "operator", url.Values{"csrf": {"tok"}, "v.UI_MODE": {"simple"}}); r.StatusCode != 403 || svc.Snapshot().UIMode != "full" {
		t.Fatalf("operator: %d, mode %q; only admins switch", r.StatusCode, svc.Snapshot().UIMode)
	}
	if r, _ := e.do(t, "POST", "/settings/system/mode?tab=general", "admin", url.Values{"csrf": {"tok"}, "v.UI_MODE": {"simple"}, "v.LOG_LEVEL": {"debug"}}); r.StatusCode != 400 || svc.Snapshot().UIMode != "full" || svc.Snapshot().LogLevel != "info" {
		t.Fatalf("another setting next to the mode: %d; the switch saves the mode only", r.StatusCode)
	}

	before := len(rec.events)
	r := switchMode(t, e, "simple")
	if r.StatusCode != 303 || r.Header.Get("Location") != "/tf/settings/system?tab=general&ok=simple" || svc.Snapshot().UIMode != "simple" {
		t.Fatalf("switch: %d %q, mode %q", r.StatusCode, r.Header.Get("Location"), svc.Snapshot().UIMode)
	}
	if len(rec.events) != before+1 || rec.events[before].Action != "sysconfig.update" || !strings.Contains(rec.events[before].Detail, `"key":"UI_MODE"`) || rec.events[before].Result != "ok" {
		t.Fatalf("the switch must be audited as a setting change: %+v", rec.events[before:])
	}
	_, page = e.do(t, "GET", "/settings/system?tab=general&ok=simple", "admin", nil)
	if card := modeCard(t, page); !strings.Contains(card, ">Switch to Full mode</button>") || !strings.Contains(page, `name="v.UI_MODE" value="full"`) {
		t.Fatalf("Simple: the card must offer the way back:\n%s", card)
	}
	if !strings.Contains(page, "Simple mode is on.") {
		t.Error("the page does not say that the switch happened")
	}
	if r := switchMode(t, e, "full"); r.StatusCode != 303 || svc.Snapshot().UIMode != "full" {
		t.Fatalf("back to Full: %d, mode %q", r.StatusCode, svc.Snapshot().UIMode)
	}

	locked, lsvc, _, _ := sysEnvFull(t, true, modeFromSettings, "TASMOFLEET_UI_MODE=full")
	_, page = locked.do(t, "GET", "/settings/system", "admin", nil)
	if card := modeCard(t, page); strings.Contains(card, "<button") || !strings.Contains(card, "TASMOFLEET_UI_MODE") || strings.Contains(page, `id="ui-mode"`) {
		t.Fatalf("locked: no button and no form, the card names the variable that fixes it:\n%s", card)
	}
	if r := switchMode(t, locked, "simple"); r.StatusCode != 403 || lsvc.Snapshot().UIMode != "full" {
		t.Fatalf("locked: a forged switch answers %d, mode %q; the environment wins", r.StatusCode, lsvc.Snapshot().UIMode)
	}
}

// settingsTabs lists the tab bar and the phone picker of the Settings page as slugs.
func settingsTabs(t *testing.T, page string) (bar, picker []string) {
	t.Helper()
	i := strings.Index(page, `<nav class="utabs" aria-label="Settings sections">`)
	if i < 0 {
		t.Fatal("no Settings sections nav")
	}
	nav := page[i : i+strings.Index(page[i:], "</nav>")]
	for _, m := range regexp.MustCompile(`href="/tf/settings/system\?tab=([a-z]+)"`).FindAllStringSubmatch(nav, -1) {
		bar = append(bar, m[1])
	}
	j := strings.Index(page, `<label class="sys-picker"`)
	sel := page[j : j+strings.Index(page[j:], "</select>")]
	for _, m := range regexp.MustCompile(`<option value="([a-z]+)"`).FindAllStringSubmatch(sel, -1) {
		picker = append(picker, m[1])
	}
	return bar, picker
}

// Why (#1051): Simple shows the four tabs an everyday user needs; Sign-in and Advanced are not offered. They are still
// in the form, so a save posts and validates every setting exactly as in Full, ?tab=signin still opens its tab (and
// the bar then shows it, or no tab would be current), and a refused setting on a hidden tab shows its tab with the
// refusal instead of hiding the message behind a tab nobody can open.
func TestSimpleSettingsTabs(t *testing.T) {
	e, _, _, _ := sysEnvFull(t, true, modeFromSettings)
	all := []string{"general", "network", "mqtt", "notifications", "signin", "advanced"}
	refuse := url.Values{"csrf": {"tok"}, "v.OTA_PARALLEL": {"0"}}
	_, full := e.do(t, "GET", "/settings/system", "admin", nil)
	if bar, picker := settingsTabs(t, full); !slices.Equal(bar, all) || !slices.Equal(picker, all) {
		t.Fatalf("Full: bar %v picker %v, want %v", bar, picker, all)
	}
	fullRefused, fullBody := e.do(t, "POST", "/settings/system?tab=general", "admin", refuse)

	switchMode(t, e, "simple")
	_, got := e.do(t, "GET", "/settings/system", "admin", nil)
	want := []string{"general", "network", "mqtt", "notifications"}
	if bar, picker := settingsTabs(t, got); !slices.Equal(bar, want) || !slices.Equal(picker, want) {
		t.Errorf("Simple: bar %v picker %v, want %v", bar, picker, want)
	}
	form := formBody(t, got)
	for _, in := range []string{`data-sys-tab="signin"`, `data-sys-tab="advanced"`, `name="v.AUTH_MODE"`, `name="v.OTA_PARALLEL"`} {
		if !strings.Contains(form, in) {
			t.Errorf("Simple: the form lost %s; a save must post every setting as in Full", in)
		}
	}
	_, signin := e.do(t, "GET", "/settings/system?tab=signin", "admin", nil)
	if bar, _ := settingsTabs(t, signin); !slices.Contains(bar, "signin") || !strings.Contains(signin, `<a class="utab" href="/tf/settings/system?tab=signin" aria-current="page">Sign-in</a>`) {
		t.Errorf("Simple ?tab=signin: bar %v, the opened tab must be current in the bar", bar)
	}
	if strings.Contains(signin, `data-sys-tab="signin" hidden`) {
		t.Error("Simple ?tab=signin: the Sign-in panel is hidden")
	}
	r, body := e.do(t, "POST", "/settings/system?tab=general", "admin", refuse)
	if r.StatusCode != fullRefused.StatusCode || r.StatusCode != 422 || !strings.Contains(body, `id="err-v.OTA_PARALLEL"`) {
		t.Fatalf("Simple refused save: %d (Full %d), the refusal must be the same", r.StatusCode, fullRefused.StatusCode)
	}
	if fieldHTML(t, body, "OTA_PARALLEL") != fieldHTML(t, fullBody, "OTA_PARALLEL") {
		t.Error("the refused field reads differently in Simple and Full")
	}
	if bar, _ := settingsTabs(t, body); !slices.Contains(bar, "advanced") {
		t.Errorf("Simple refused save: bar %v; the tab with the refusal must be shown", bar)
	}
}

// Why (#1051): a page in Simple must not send the person to a place Simple hides. General's "Also here" line keeps
// the device backups schedule but drops the TasmoFleet backup one, About drops its pointer to Advanced's container
// table, and Users drops the Roles card. The pages Simple keeps that end in a button or link to the Audit log (the
// result of a bulk action, of a bulk power switch, and a user's detail page) drop it too. Activity stays, so a Make
// compliant or GPIO template run started earlier in Full opens in Simple: its page (and its live refresh, which
// replaces the body) must not lead back into Policy, and gets "Back to activity" as its way out. Full keeps all of them.
func TestSimpleHidesLinksToFullPlaces(t *testing.T) {
	pages := NewPages()
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) { modeFromSettings(d); d.Pages = pages })
	const snapLink, envLink, roles = `href="/tf/settings/system/snapshots#card-snapshots"`, `href="/tf/settings/system?tab=advanced#card-container"`, `aria-labelledby="users-roles-h"`
	users := func() string {
		return renderAccountPage(t, pages, func(w http.ResponseWriter, r *http.Request) { pages.Users(w, r, http.StatusOK, usersFixture()) })
	}
	_, general := e.do(t, "GET", "/settings/system", "admin", nil)
	_, about := e.do(t, "GET", "/about", "admin", nil)
	if !strings.Contains(general, snapLink) || !strings.Contains(about, envLink) || !strings.Contains(users(), roles) {
		t.Fatal("Full lost a link or the Roles card (the test would prove nothing)")
	}
	if !strings.Contains(general, `>Device backups schedule</a>, <a href=`) {
		t.Error("Full General's Also here line must read \"schedule, TasmoFleet ...\" with no space before the comma")
	}
	switchMode(t, e, "simple")
	_, general = e.do(t, "GET", "/settings/system", "admin", nil)
	_, about = e.do(t, "GET", "/about", "admin", nil)
	if strings.Contains(general, snapLink) || strings.Contains(general, "TasmoFleet backup schedule") {
		t.Error("Simple General still links the TasmoFleet backup page")
	}
	if !strings.Contains(general, `href="/tf/devices/backups#card-schedule"`) {
		t.Error("Simple General lost the device backups schedule link")
	}
	if strings.Contains(about, envLink) || strings.Contains(about, "Settings, Advanced") {
		t.Error("Simple About still links Advanced's container table")
	}
	if strings.Contains(users(), roles) {
		t.Error("Simple Users still shows the Roles card")
	}

	var simple atomic.Bool
	now := time.Now()
	bulk := resultEnvWith(t, func(d *Deps) { simpleSwitch(d, &simple) },
		model.Job{ID: 1, BatchID: 7, DeviceID: 1, Kind: model.KindCommand, Commands: "Status 0", State: model.JobSucceeded, CreatedAt: now, UpdatedAt: now})
	bulkResult := func() string {
		_, body := bulk.do(t, "GET", "/devices/bulk/result/7", "admin", nil)
		return body
	}
	cmd := &fakeCmd{state: "ON"}
	power := setupWith(t, func(d *Deps) { d.DeviceCmd = cmd; simpleSwitch(d, &simple) })
	power.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, Power: map[string]string{"POWER1": "OFF"}}
	powerResult := func() string {
		_, body := power.do(t, "POST", "/devices/bulk/power", "admin", url.Values{"csrf": {"tok"}, "action": {"ON"}, "id": {"1"}, "confirm": {"1"}, "relay": {"all"}})
		return body
	}
	userPages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = userPages; d.Principals = &memPrincipals{}; simpleSwitch(d, &simple) })
	userDetail := func() string {
		return renderAccountPage(t, userPages, func(w http.ResponseWriter, r *http.Request) {
			userPages.UserDetail(w, r, http.StatusOK, auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin",
				User: auth.UserRow{Subject: "local:ops", Name: "ops", Method: auth.MethodLocal, Role: "operator"}, Guards: allowed})
		})
	}
	auditLinks := []struct {
		page, link string
		body       func() string
	}{
		{"bulk result", `href="/tf/audit"`, bulkResult},
		{"bulk power result", `href="/tf/audit"`, powerResult},
		{"user detail", `href="/tf/audit?since=all&amp;actor=local%3Aops"`, userDetail},
	}
	for _, x := range auditLinks {
		simple.Store(false)
		body := x.body()
		if !strings.Contains(body, x.link) || !strings.Contains(mainOf(body), ">Audit log<") {
			t.Errorf("Full %s lost its Audit log link (the Simple check would prove nothing)", x.page)
		}
		simple.Store(true)
		body = x.body()
		if strings.Contains(body, `href="/tf/audit`) {
			t.Errorf("Simple %s still links the Audit log", x.page)
		}
	}

	// A failed Make compliant run (batch 8) and a failed GPIO template run without its start record (batch 9, so
	// "Check again…" is a link to the GPIO templates page).
	txn := resultEnvWith(t, func(d *Deps) { simpleSwitch(d, &simple) },
		model.Job{ID: 2, BatchID: 8, DeviceID: 1, Kind: model.KindPolicy, Commands: "TelePeriod 300", State: model.JobFailed, CreatedBy: "adam", CreatedAt: now},
		model.Job{ID: 3, BatchID: 9, DeviceID: 1, Kind: model.KindTemplate, Commands: `Template {"NAME":"x","GPIO":[1],"FLAG":0,"BASE":45}`, State: model.JobFailed, CreatedBy: "adam", CreatedAt: now})
	for _, x := range []struct{ page, path, link, back string }{
		{"policy transaction", "/transactions/8", `href="/tf/policy"`, "Back to policy"},
		{"policy transaction's live body", "/transactions/8/live", `href="/tf/policy"`, "Back to policy"},
		{"template transaction", "/transactions/9", `href="/tf/devices/templates"`, "Back to GPIO templates"},
		{"template transaction's live body", "/transactions/9/live", `href="/tf/devices/templates"`, "Back to GPIO templates"},
	} {
		simple.Store(false)
		_, body := txn.do(t, "GET", x.path, "admin", nil)
		if !strings.Contains(body, x.link) || !strings.Contains(body, x.back) || strings.Contains(body, "Back to activity") {
			t.Errorf("Full %s lost its %s link (the Simple check would prove nothing): %.300s", x.page, x.back, mainOf(body))
		}
		simple.Store(true)
		_, body = txn.do(t, "GET", x.path, "admin", nil)
		if strings.Contains(body, `"/tf/policy`) || strings.Contains(body, `"/tf/devices/templates`) || strings.Contains(body, x.back) || strings.Contains(body, "Check again") {
			t.Errorf("Simple %s still leads into Policy or the GPIO templates", x.page)
		}
		if !strings.Contains(body, `href="/tf/transactions"`) || !strings.Contains(body, "Back to activity") {
			t.Errorf("Simple %s has no way back to Activity in place of %s", x.page, x.back)
		}
	}
}

// Why (#1378, #1051): refusing the retry of a GPIO template job told the person to use "Check again…", which
// Simple hides together with the GPIO templates, so the text pointed at something that is not on the page. In
// Simple the text names the one step Simple offers (the mode button of the Settings page); in Full it names Check again. The refusal itself is the
// same in both modes (409, nothing started): Simple only changes the words, never what is allowed.
func TestTemplateRetryRefusalNamesOnlyWhatTheModeShows(t *testing.T) {
	var simple atomic.Bool
	txn := resultEnvWith(t, func(d *Deps) { simpleSwitch(d, &simple) },
		model.Job{ID: 3, BatchID: 9, DeviceID: 1, Kind: model.KindTemplate, Commands: `Template {"NAME":"x","GPIO":[1],"FLAG":0,"BASE":45}`, State: model.JobFailed, CreatedBy: "adam", CreatedAt: time.Now()})
	var status [2]int
	for i, isSimple := range []bool{false, true} {
		simple.Store(isSimple)
		r, body := txn.do(t, "GET", "/transactions/9/retry", "admin", nil)
		status[i] = r.StatusCode
		text := pageText(between(body, `<main id="main" tabindex="-1">`, "</main>"))
		if !strings.Contains(text, "A GPIO template is not re-run: the devices may have changed since the preview.") {
			t.Errorf("simple=%v: the reason is missing: %s", isSimple, text)
		}
		if got := strings.Contains(text, "Switch to Full mode"); got != isSimple {
			t.Errorf("simple=%v: names the switch to Full mode = %v; only Simple, which cannot reach Check again, needs it: %s", isSimple, got, text)
		}
		if got := strings.Contains(text, "Check again"); got == isSimple {
			t.Errorf("simple=%v: names \"Check again…\" = %v; Full must name it, Simple must not: %s", isSimple, got, text)
		}
	}
	if status[0] != 409 || status[1] != 409 {
		t.Errorf("the refusal must be the same in both modes: %v", status)
	}
}

// guardStack serves the UI of deps the way internal/app does, with the checks that live outside internal/web: the real
// auth service resolves the principal (auth.Service.Middleware), the CSRF middleware refuses an unsafe request without
// the session's token, and the account routes (/users) answer next to the UI.
func guardStack(t *testing.T, a *authedUI, deps Deps) *env {
	t.Helper()
	ui, err := Handler(deps)
	if err != nil {
		t.Fatal(err)
	}
	csrf, err := httpx.NewCSRF(a.svc)
	if err != nil {
		t.Fatal(err)
	}
	inner := http.NewServeMux()
	routes := a.svc.Routes()
	for _, p := range a.svc.MountPaths() {
		inner.Handle(p, routes)
	}
	inner.Handle("/", ui)
	mux := http.NewServeMux()
	mux.Handle("/tf/", httpx.Proxy{BasePath: "/tf"}.Middleware(a.svc.Middleware(csrf.Middleware(inner))))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &env{srv: srv}
}

// csrfOf is the CSRF token the auth service gives the role's principal.
func (a *authedUI) csrfOf(t *testing.T, role string) string {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tf/", nil)
	req.RemoteAddr = "127.0.0.1:1"
	for i := 0; i+1 < len(a.hdr[role]); i += 2 {
		req.Header.Set(a.hdr[role][i], a.hdr[role][i+1])
	}
	return a.svc.CSRFToken(req)
}

// Why (#1051, the issue's rule): the mode only hides. Every protection answers the same in Simple and in Full: the
// update lock and the chip-family check of an update, the CSRF check, the sign-in, an operator who tries to create
// an account or switch the mode, the masking of a stored secret on the Settings page and of a device's password on
// its page; and the pages Simple leaves out of the menu (Policy, Templates, Audit log, TasmoFleet backup, the Sign-in tab) open
// by their address with the same status for the same role. The server is switched to Simple by the real switch, and
// the test checks that the menu did change, so a run in which nothing switched cannot pass as "the same".
func TestSimpleModeKeepsEveryGuard(t *testing.T) {
	a, tweak := realAuth(t)
	o := &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	var deps *Deps
	e0, svc, _, _ := sysEnvFull(t, true, func(d *Deps) {
		d.OTA, d.Jobs, d.Firmware, d.Batches = o, &fakeJobs{}, &fakeFW{}, fakeBatches{}
		tweak(d)
		modeFromSettings(d)
		d.Policy, d.Templates, d.Locations = policyDevice(), gtFixture(), locSeed()
		d.Snapshots, d.BackupFleet = snapshot.New(snapSource{}, t.TempDir()), &fakeFleet{}
		deps = d
	})
	e0.srv.Close()
	e := guardStack(t, a, *deps)
	const deviceSecret, settingsSecret = "s3cret-pw", "fake-stored-pw"
	update := url.Values{"id": {"1"}, "release": {"16.1.0"}, "policy": {"reinstall"}, "skip_backup": {"1"}}
	type row struct {
		name, method, path, role string
		form                     url.Values
		token                    bool   // the form carries the role's CSRF token
		submitErr                error  // what the update engine answers (the app's lock and fwselect refusals)
		secret                   string // must not be in the answer
		page                     bool   // a page that Simple draws differently (menu, tabs): only the status must match
		want                     int
		to                       string // the start of the Location the refusal sends to (the sign-in page)
	}
	rows := []row{
		{name: "update lock", method: "POST", path: "/updates", role: "operator", form: update, token: true,
			submitErr: devlock.BusyError{Holder: "firmware update"}, want: http.StatusConflict},
		{name: "chip-family and image check", method: "POST", path: "/updates", role: "operator", form: update, token: true,
			submitErr: &ota.RefusedError{Refused: []ota.Refusal{{DeviceID: 1, Reason: fwselect.ErrFamilyMismatch.Error()}}}, want: http.StatusConflict},
		{name: "missing CSRF token on a settings save", method: "POST", path: "/settings/system?tab=general", role: "admin", form: url.Values{"v.LOG_LEVEL": {"debug"}}, want: http.StatusForbidden},
		{name: "missing CSRF token on the mode switch", method: "POST", path: "/settings/system/mode?tab=general", role: "admin", form: url.Values{"v.UI_MODE": {"full"}}, want: http.StatusForbidden},
		{name: "unauthenticated page", method: "GET", path: "/settings/system", role: "none-at-all", want: http.StatusSeeOther, to: "/tf/login?next="},
		{name: "unauthenticated switch", method: "POST", path: "/settings/system/mode?tab=general", role: "none-at-all", form: url.Values{"v.UI_MODE": {"full"}}, want: http.StatusForbidden}, // no session, so no CSRF token
		{name: "operator creates a user", method: "POST", path: "/users", role: "operator", form: url.Values{"name": {"mallory"}, "role": {"admin"}, "password": {"fake-pass-123456"}, "confirm": {"fake-pass-123456"}}, token: true, want: http.StatusForbidden},
		{name: "operator switches the mode", method: "POST", path: "/settings/system/mode?tab=general", role: "operator", form: url.Values{"v.UI_MODE": {"full"}}, token: true, want: http.StatusForbidden},
		{name: "secret masking on Settings", method: "GET", path: "/settings/system?tab=mqtt", role: "admin", secret: settingsSecret, page: true, want: http.StatusOK},
		{name: "secret masking on a device page", method: "GET", path: "/devices/1", role: "admin", secret: deviceSecret, page: true, want: http.StatusOK},
		{name: "hidden page Policy (admin)", method: "GET", path: "/policy", role: "admin", page: true, want: http.StatusOK},
		{name: "hidden page Policy (operator)", method: "GET", path: "/policy", role: "operator", page: true, want: http.StatusOK},
		{name: "hidden page Templates (admin)", method: "GET", path: "/devices/templates", role: "admin", page: true, want: http.StatusOK},
		{name: "hidden page Templates (operator)", method: "GET", path: "/devices/templates", role: "operator", page: true, want: http.StatusOK},
		{name: "hidden page Locations (admin)", method: "GET", path: "/devices/locations", role: "admin", page: true, want: http.StatusOK},
		{name: "hidden Apply of Templates (operator)", method: "POST", path: "/devices/templates/apply", role: "operator", form: url.Values{"family": {"esp8266"}, "name": {"Gosund SP111"}, "ref": {"10"}, "pick": {"12"}, "confirm": {"1"}, "digest": {"abc123"}}, token: true, want: http.StatusForbidden},
		{name: "hidden page Audit log (admin)", method: "GET", path: "/audit", role: "admin", page: true, want: http.StatusOK},
		{name: "hidden page Audit log (operator)", method: "GET", path: "/audit", role: "operator", want: http.StatusForbidden},
		{name: "hidden page TasmoFleet backup", method: "GET", path: "/settings/system/snapshots", role: "admin", page: true, want: http.StatusOK},
		{name: "hidden tab Sign-in", method: "GET", path: "/settings/system?tab=signin", role: "admin", page: true, want: http.StatusOK},
	}
	type answer struct {
		status  int
		refusal string
	}
	ask := func(x row) answer {
		o.submitErr = x.submitErr
		form := url.Values{}
		for k, v := range x.form {
			form[k] = slices.Clone(v)
		}
		if x.token {
			form.Set("csrf", a.csrfOf(t, x.role))
		}
		var f url.Values
		if x.method == "POST" {
			f = form
		}
		r, body := e.do(t, x.method, x.path, "", f, a.hdr[x.role]...)
		if x.secret != "" && strings.Contains(body, x.secret) {
			t.Errorf("%s: the answer shows the secret", x.name)
		}
		if x.path == "/settings/system?tab=signin" && strings.Contains(body, `data-sys-tab="signin" hidden`) {
			t.Errorf("%s: the Sign-in tab does not open", x.name)
		}
		if x.to != "" && !strings.HasPrefix(r.Header.Get("Location"), x.to) {
			t.Errorf("%s: sent to %q, want the sign-in page %s...", x.name, r.Header.Get("Location"), x.to)
		}
		got := answer{status: r.StatusCode}
		if !x.page {
			got.refusal = mainOf(body) + r.Header.Get("Location")
		}
		return got
	}
	full := map[string]answer{}
	for _, x := range rows {
		full[x.name] = ask(x)
		if x.want != 0 && full[x.name].status != x.want {
			t.Errorf("Full %s: status %d, want %d (the row would prove nothing)", x.name, full[x.name].status, x.want)
		}
	}
	if svc.Snapshot().UIMode != "full" || svc.Snapshot().LogLevel != "info" {
		t.Fatal("a refused request changed a setting")
	}

	_, before := e.do(t, "GET", "/", "", nil, a.hdr["admin"]...)
	r, _ := e.do(t, "POST", "/settings/system/mode?tab=general", "", url.Values{"csrf": {a.csrfOf(t, "admin")}, "v.UI_MODE": {"simple"}}, a.hdr["admin"]...)
	_, after := e.do(t, "GET", "/", "", nil, a.hdr["admin"]...)
	if r.StatusCode != http.StatusSeeOther || svc.Snapshot().UIMode != "simple" || !strings.Contains(before, `href="/tf/policy"`) || strings.Contains(after, `href="/tf/policy"`) {
		t.Fatalf("the switch to Simple did not take (status %d, mode %q): the comparison below would prove nothing", r.StatusCode, svc.Snapshot().UIMode)
	}
	for _, x := range rows {
		if got := ask(x); got != full[x.name] {
			t.Errorf("%s: Simple answers %d, Full %d\nSimple: %s\nFull:   %s", x.name, got.status, full[x.name].status, got.refusal, full[x.name].refusal)
		}
	}
	if svc.Snapshot().UIMode != "simple" || svc.Snapshot().LogLevel != "info" {
		t.Fatal("a refused request changed a setting in Simple")
	}
}

// Why (#1051, #1637): the Mode card is where an admin decides whether to switch, so both of its texts must name every
// page Simple takes away. The pages come from the real menu (an admin with every feature on, Simple off and on) and
// the tabs from the Settings tab table, so the next page Simple hides fails this test until the card names it.
func TestModeCardNamesEverythingSimpleHides(t *testing.T) {
	full := ui.ShellData{IsAdmin: true, Transactions: true, Firmware: true, Policy: true, Templates: true, Discovery: true,
		SysConfig: true, Snapshots: true, Backups: true, Builder: true}
	simple := full
	simple.Simple = true
	shown := map[string]bool{}
	for _, g := range simple.Groups() {
		for _, it := range g.Items {
			shown[it.Label] = true
		}
	}
	var hidden []string
	for _, g := range full.Groups() {
		for _, it := range g.Items {
			if !shown[it.Label] {
				hidden = append(hidden, it.Label)
			}
		}
	}
	if len(hidden) == 0 {
		t.Fatal("Simple hides no menu entry: the comparison below would prove nothing")
	}
	for _, slug := range sysFullTabs {
		i := slices.IndexFunc(sysLayout, func(d sysTabDef) bool { return d.Slug == slug })
		if i < 0 {
			t.Fatalf("Simple hides the tab %q, which the Settings tab table does not have", slug)
		}
		hidden = append(hidden, sysLayout[i].Label)
	}
	for _, mode := range []string{config.UIModeSimple, config.UIModeFull} {
		title, text := sysModeWords(mode)
		for _, name := range hidden {
			if !strings.Contains(strings.ToLower(text), strings.ToLower(name)) {
				t.Errorf("%s card does not name %q, which Simple hides: %q", title, name, text)
			}
		}
	}
}
