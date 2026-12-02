package web

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

type fakeSettings struct {
	mu      sync.Mutex
	values  map[string]string
	readErr error
	applyIn []map[string]string
	applyEr error
	saved   []string
	// block, when set, holds every Read until it is closed (a slow device); reads counts the calls.
	block chan struct{}
	reads atomic.Int32
	// last is what Last returns: a reading remembered from before (#599). A successful Read replaces it.
	last *settings.Snapshot
	// readBack is what Apply reports as read back per key (#947)
	readBack map[string]settings.Check
}

func (f *fakeSettings) Last(model.DeviceID) (settings.Snapshot, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == nil {
		return settings.Snapshot{}, false
	}
	return *f.last, true
}

func (f *fakeSettings) Read(ctx context.Context, _ model.DeviceID) (map[string]string, error) {
	f.reads.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.readErr == nil {
		f.mu.Lock()
		f.last = &settings.Snapshot{Values: f.values, At: time.Now()}
		f.mu.Unlock()
	}
	return f.values, f.readErr
}
func (f *fakeSettings) Apply(_ context.Context, _ string, _ model.DeviceID, ch map[string]string) ([]settings.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applyIn = append(f.applyIn, ch)
	if f.applyEr != nil {
		return nil, f.applyEr
	}
	var out []settings.Result
	for k, v := range ch {
		cmd := k + " " + v
		if k == "MqttPassword" {
			cmd = k + " ***"
		}
		out = append(out, settings.Result{Key: k, Command: cmd, ReadBack: f.readBack[k]})
	}
	return out, nil
}

func (f *fakeSettings) Save(_ context.Context, _ string, _ model.DeviceID, v string) (settings.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, v)
	return settings.Result{Key: "SaveData", Command: "SaveData " + v}, nil
}

func withSettings(t *testing.T, fs *fakeSettings) *env {
	return setupWith(t, func(d *Deps) { d.Settings = fs })
}

func baseForm(extra ...string) url.Values {
	f := url.Values{"csrf": {"tok"}, "TelePeriod": {"300"}, "orig.TelePeriod": {"300"}}
	for i := 0; i+1 < len(extra); i += 2 {
		f.Set(extra[i], extra[i+1])
	}
	return f
}

// Why: settings change MQTT credentials and flash; only admins may open or submit the form.
func TestSettingsRoles(t *testing.T) {
	e := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}})
	for _, c := range []struct {
		method, role string
		want         int
	}{{"GET", "", 401}, {"GET", "operator", 403}, {"GET", "admin", 200}, {"POST", "operator", 403}} {
		resp, _ := e.do(t, c.method, "/devices/1/settings", c.role, url.Values{"csrf": {"tok"}})
		if resp.StatusCode != c.want {
			t.Errorf("%s as %q: %d, want %d", c.method, c.role, resp.StatusCode, c.want)
		}
	}
	e2 := setup(t)
	if resp, _ := e2.do(t, "GET", "/devices/1/settings", "admin", nil); resp.StatusCode != 404 {
		t.Errorf("settings must be absent without a service, got %d", resp.StatusCode)
	}
}

// Why (#1120): the form is in plain words. The policy catalogue's "SetOption0 (save_state): ..." text is for the
// policy pages; here the option is only a secondary mono name after the plain label, inside the closed fold. The
// form still warns about flash writes and never pre-fills the MQTT password.
func TestSettingsFormContent(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300", "SetOption0": "0", "MqttUser": "tasmota", "MqttPassword": "must-not-appear"}}
	e := withSettings(t, fs)
	resp, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{">Remember relay state</label>", `<span class="lbl-term mono">SetOption0</span>`, "uses it after a restart", "flash", `name="orig.TelePeriod" value="300"`, "Saved to the device when you press Save.", `type="password"`, `name="csrf"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, gone := range []string{"save_state", "mqtt_enabled", "hass_discovery", "Applied immediately", "saved to the device once", "tasmofleet's"} {
		if strings.Contains(body, gone) {
			t.Errorf("the form still carries %q", gone)
		}
	}
	if strings.Contains(body, `name="confirm"`) || strings.Contains(body, `name="save"`) {
		t.Fatal("the flash checkboxes are gone: applying always saves once")
	}
	if strings.Contains(body, "must-not-appear") || strings.Contains(body, `name="orig.MqttPassword"`) {
		t.Fatal("the secret field leaked into the form")
	}
}

var (
	labelRe   = regexp.MustCompile(`<label class="ufield-label"[^>]*>([^<]*)</label>`)
	detailsRe = regexp.MustCompile(`(?s)<details.*?</details>`)
	// a full stop followed by a capital letter ends a sentence ("e.g. 0,0,3" does not)
	sentenceEnd = regexp.MustCompile(`\.\s+[A-Z]`)
)

// withoutFolds is the form with every closed or open fold taken out: what a person sees before opening anything.
func withoutFolds(body string) string { return detailsRe.ReplaceAllString(body, "") }

func labelsOf(body string) []string {
	var out []string
	for _, m := range labelRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// Why (#1120, A2-020/A2-021): a one-relay plug used to show four friendly-name fields (three empty) and
// SetOption labels in the open. It shows one name and no SetOption outside the closed "Advanced Tasmota options" fold,
// and the other three names wait in the closed "Add a name" fold, where they can still be filled in.
func TestSettingsOneRelayDeviceShowsOneNameAndNoSetOptionOutsideTheFold(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300", "FriendlyName1": "Lamp", "SetOption3": "1", "SetOption4": "0", "SetOption19": "0", "SetOption0": "1"}}
	e := withSettings(t, fs)
	_, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	open := withoutFolds(body)
	if n := strings.Count(open, `name="FriendlyName`); n != 1 || !strings.Contains(open, `name="FriendlyName1"`) {
		t.Errorf("%d friendly-name fields outside the folds, want exactly FriendlyName1", n)
	}
	for _, l := range labelsOf(open) {
		if strings.HasPrefix(l, "SetOption") {
			t.Errorf("label %q starts with SetOption outside the fold", l)
		}
	}
	if strings.Contains(open, "SetOption") {
		t.Error("a SetOption name is shown outside the Advanced fold")
	}
	for _, k := range []string{"SetOption0", "SetOption3", "SetOption4", "SetOption19"} {
		if !strings.Contains(body, `name="`+k+`"`) || !strings.Contains(body, `name="orig.`+k+`"`) {
			t.Errorf("%s is not in the form: posted keys must stay as they were", k)
		}
	}
	// all four names are still posted: the fold only hides rows, it does not drop them
	for _, k := range []string{"FriendlyName2", "FriendlyName3", "FriendlyName4"} {
		if !strings.Contains(body, `name="`+k+`"`) || !strings.Contains(body, `name="orig.`+k+`"`) {
			t.Errorf("%s is not in the form", k)
		}
	}
	if !strings.Contains(body, `<summary>Add a name</summary>`) || !strings.Contains(body, `<summary>Advanced Tasmota options</summary>`) {
		t.Error("the two folds have no summary")
	}
	if strings.Contains(body, `<details class="fold gfold" id="fold-advanced" open`) || strings.Contains(body, `<details class="fold gfold" id="fold-names" open`) {
		t.Error("a fold with nothing to say is drawn open")
	}
}

// Why (#1120): the number of name fields comes from facts the app already stores, never from a guess about
// default names, and never from a request to the device. The three-state rule is in one place, so one table.
func TestRelayCount(t *testing.T) {
	power := func(keys ...string) model.Health {
		m := map[string]string{}
		for _, k := range keys {
			m[k] = "OFF"
		}
		return model.Health{Power: m}
	}
	for _, c := range []struct {
		name  string
		names []string
		hl    model.Health
		want  int
	}{
		{"never probed, no health: one field", nil, model.Health{}, 1},
		{"probe knows two names, health empty (offline)", []string{"a", "b"}, model.Health{}, 2},
		{"no probe yet, health shows POWER1 and POWER2", nil, power("POWER1", "POWER2"), 2},
		{"a lone POWER is relay 1", nil, power("POWER"), 1},
		{"health knows a higher relay than the names", []string{"a"}, power("POWER1", "POWER3"), 3},
		{"names know more than health", []string{"a", "b", "c"}, power("POWER1"), 3},
		{"more than the form has: clamped to four", []string{"a", "b", "c", "d", "e", "f"}, power("POWER1", "POWER8"), 4},
	} {
		if got := relayCount(model.Device{RelayNames: c.names}, c.hl); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

// Why (#1120): a two-relay device needs both of its names in the open, from either source: its stored names or the
// relays its health reports. Counting from one source would show one field while the overview shows POWER2.
func TestSettingsShowsOneNameFieldPerRelay(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(e *env)
	}{
		{"stored names", func(e *env) {
			d := e.inv.devs[1]
			d.RelayNames = []string{"Left", "Right"}
			e.inv.devs[1] = d
		}},
		{"health only", func(e *env) {
			e.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, Power: map[string]string{"POWER1": "ON", "POWER2": "OFF"}}
		}},
	} {
		e := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}})
		c.mutate(e)
		_, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
		open := withoutFolds(body)
		if n := strings.Count(open, `name="FriendlyName`); n != 2 {
			t.Errorf("%s: %d name fields in the open, want 2", c.name, n)
		}
		if got := labelsOf(open); !slicesContain(got, "Friendly name 1") || !slicesContain(got, "Friendly name 2") {
			t.Errorf("%s: labels %v", c.name, got)
		}
	}
}

func slicesContain(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Why: a form built from a failed read would make every field look changed.
func TestSettingsReadFailureShowsNoForm(t *testing.T) {
	e := withSettings(t, &fakeSettings{readErr: tasmota.ErrUnreachable})
	resp, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if resp.StatusCode != 502 || !strings.Contains(body, "unreachable") || strings.Contains(body, "<form class=\"stack\"") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

// Why (#662): a device on minimal firmware (an update is in progress) cannot show its MAC, so its read is
// refused. The tab must say what is going on and when it will work, not "could not be read".
func TestSettingsReadOfMinimalFirmwareSaysSo(t *testing.T) {
	e := withSettings(t, &fakeSettings{readErr: fmt.Errorf("verify: %w", settings.ErrNoMAC)})
	resp, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	want := "The device runs minimal firmware (an update is in progress); its settings can be read after the update."
	if resp.StatusCode != 502 || !strings.Contains(body, want) || strings.Contains(body, "The device could not be read") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
}

// Why: a crafted POST must not reach the device layer with a key outside the list.
func TestSettingsUnknownKeyRejected(t *testing.T) {
	fs := &fakeSettings{}
	e := withSettings(t, fs)
	for _, k := range []string{"Reset", "Backlog", "orig.Reset", "OtaUrl"} {
		resp, _ := e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "60", k, "1"))
		if resp.StatusCode != 400 {
			t.Errorf("%s: status %d", k, resp.StatusCode)
		}
	}
	if len(fs.applyIn) != 0 {
		t.Fatalf("applied %v", fs.applyIn)
	}
}

// Why: only edited fields may become commands (flash wear).
func TestSettingsApplySendsOnlyChanges(t *testing.T) {
	fs := &fakeSettings{}
	e := withSettings(t, fs)
	if resp, _ := e.do(t, "POST", "/devices/1/settings", "admin", baseForm()); resp.StatusCode != 200 || len(fs.applyIn) != 0 {
		t.Fatalf("without changes: %d %v", resp.StatusCode, fs.applyIn)
	}
	resp, body := e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "60", "MqttPassword", "distinct-fake-pw-77"))
	if resp.StatusCode != 200 || len(fs.applyIn) != 1 {
		t.Fatalf("status %d applied %v", resp.StatusCode, fs.applyIn)
	}
	got := fs.applyIn[0]
	if len(got) != 2 || got["TelePeriod"] != "60" || got["MqttPassword"] != "distinct-fake-pw-77" {
		t.Fatalf("changes %v", got)
	}
	if strings.Contains(body, "distinct-fake-pw-77") || !strings.Contains(body, "MqttPassword ***") {
		t.Fatalf("secret leaked or result missing: %s", body)
	}
}

func TestSettingsValidationErrorsRerender(t *testing.T) {
	fs := &fakeSettings{applyEr: &settings.ValidationError{Fields: map[string]string{"TelePeriod": "0 (off) or 10 to 3600 seconds"}}}
	e := withSettings(t, fs)
	resp, body := e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "5"))
	if resp.StatusCode != 422 || !strings.Contains(body, "10 to 3600") {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `value="5"`) {
		t.Error("the typed value must survive the re-render")
	}
}

// Why: "Nothing changed." is a neutral outcome, not an error, and the form that
// comes back must still match the device. It used to render in the red error box
// and lose which fields the device did not report: the unreported selects then
// showed their first option, so the sticky bar counted changes nobody made and
// the next Apply would have sent them.
func TestSettingsNothingChangedIsNeutralAndKeepsTheDeviceState(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300", "Hostname": "lamp-1"}}
	e := withSettings(t, fs)
	// the browser posts what the form showed: unreported fields as "" with orig ""
	form := baseForm("SetOption3", "", "orig.SetOption3", "", "PowerOnState", "", "orig.PowerOnState", "")
	resp, body := e.do(t, "POST", "/devices/1/settings", "admin", form)
	if resp.StatusCode != 200 || len(fs.applyIn) != 0 {
		t.Fatalf("status %d applied %v", resp.StatusCode, fs.applyIn)
	}
	if !strings.Contains(body, `role="status"><span class="banner-dot" aria-hidden="true"></span><div class="banner-text">Nothing changed.`) || strings.Contains(body, `role="alert"><span class="banner-dot" aria-hidden="true"></span><div class="banner-text">Nothing changed`) {
		t.Errorf("Nothing changed must be the neutral notice: %s", body)
	}
	for _, name := range []string{"SetOption3", "PowerOnState"} {
		i := strings.Index(body, `name="`+name+`"`)
		if i < 0 || !strings.Contains(body[i:i+200], `<option value="" selected>(unchanged`) {
			t.Errorf("%s lost its not-reported state, so the counter would count it as changed", name)
		}
	}
	if !strings.Contains(body, `name="Hostname" value="lamp-1"`) || !strings.Contains(body, `name="orig.Hostname" value="lamp-1"`) {
		t.Error("fields show the values the device reports")
	}
}

// ---- policy ----

// noEval gives a policy fake the two methods the page tests do not exercise yet
// (the rule pages of #197 use them): Evaluate returns an empty report, ReadValue
// refuses.
type noEval struct{}

func (noEval) Evaluate(context.Context, []policy.Rule) (PolicyReport, error) {
	return PolicyReport{}, nil
}

func (noEval) ReadValue(context.Context, string, model.DeviceID, string) (string, ValueSource, error) {
	return "", ValueSource{}, &ValueRefusedError{Reason: "not available in this test"}
}

type fakePolicy struct {
	noEval
	rep  PolicyReport
	live []bool
}

func (f *fakePolicy) Report(_ context.Context, _ string, live bool) (PolicyReport, error) {
	f.live = append(f.live, live)
	return f.rep, nil
}

// Why: the view must tell drift, unknown and ok apart; "unknown" must never
// render as compliant, and the age of a value is part of the verdict.
func TestPolicyPage(t *testing.T) {
	rule := policy.Rule{ID: "r1", Command: "SetOption0", Want: "0", Note: "flash wear", Families: []model.ChipFamily{model.ChipESP8266}}
	fp := &fakePolicy{rep: PolicyReport{
		Rules:   []policy.Rule{rule},
		Devices: []model.Device{{ID: 1, Name: "kitchen"}, {ID: 2, Name: "attic"}, {ID: 3, Name: "cellar"}},
		Findings: []policy.Finding{
			{DeviceID: 1, Rule: rule, Have: "1"},
			{DeviceID: 3, Rule: rule, Unknown: true},
		},
		Outcomes: []policy.Outcome{
			{DeviceID: 1, RuleID: "r1", Kind: policy.OutcomeDeviate, Have: "1"},
			{DeviceID: 2, RuleID: "r1", Kind: policy.OutcomeMatch, Have: "0"},
			{DeviceID: 3, RuleID: "r1", Kind: policy.OutcomeUnknown},
		},
		Provenance: map[model.DeviceID]map[string]ValueSource{
			1: {"setoption0": {Kind: "live", At: time.Now().Add(-5 * time.Minute)}},
			2: {"setoption0": {Kind: "live", At: time.Now().Add(-2 * time.Hour)}},
			3: {"saveData": {Kind: "live", At: time.Now().Add(-time.Minute)}},
		},
	}}
	e := setupWith(t, func(d *Deps) { d.Policy = fp })
	resp, body := e.do(t, "GET", "/policy", "operator", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// One Required rule over three devices: kitchen deviates, attic matches, cellar cannot be
	// judged. "Unknown" must never count as compliant, so only attic is compliant.
	for _, want := range []string{"SetOption0 = 0", "Chip family: ESP8266 · 3", "1\u00a0of\u00a03\u00a0meets\u00a0it · 1\u00a0deviates · 1\u00a0not\u00a0judged", "kitchen", "1 min ago",
		`1 of 3 compliant`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, "attic") || strings.Contains(body, "cellar") {
		t.Error("only the deviating kitchen is named; the matching attic and the unjudged cellar are not")
	}
	if _, _ = e.do(t, "POST", "/policy/live", "operator", url.Values{"csrf": {"tok"}}); len(fp.live) != 2 || fp.live[0] || !fp.live[1] {
		t.Errorf("live flags %v", fp.live)
	}
	if resp, _ := e.do(t, "GET", "/policy", "", nil); resp.StatusCode != 401 {
		t.Errorf("anonymous: %d", resp.StatusCode)
	}
	if resp, _ := setup(t).do(t, "GET", "/policy", "operator", nil); resp.StatusCode != 404 {
		t.Errorf("view must be hidden without rules, got %d", resp.StatusCode)
	}
}

// Why: an unreported select would otherwise post its first option (SetOption3
// 0 turns MQTT off) and the diff against the empty original would apply it.
func TestSettingsUnreportedSelectIsUnchanged(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300"}}
	e := withSettings(t, fs)
	_, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	i := strings.Index(body, `name="SetOption3"`)
	if i < 0 || !strings.Contains(body[i:i+200], `<option value="" selected>(unchanged`) {
		t.Fatalf("SetOption3 lacks the unchanged option: %s", body[i:i+200])
	}
	// the browser now posts "" and orig "": no change, so nothing is applied
	form := baseForm("SetOption3", "", "orig.SetOption3", "", "PowerOnState", "", "orig.PowerOnState", "")
	if resp, _ := e.do(t, "POST", "/devices/1/settings", "admin", form); resp.StatusCode != 200 || len(fs.applyIn) != 0 {
		t.Fatalf("status %d applied %v", resp.StatusCode, fs.applyIn)
	}
}

// Why: with SaveData 0 nothing persists a change, so every applied batch ends
// with exactly one SaveData write (no checkbox, no choice); it is skipped only
// when a restart or SaveData itself saves anyway, or nothing was applied.
func TestSettingsAlwaysSavesOnce(t *testing.T) {
	fs := &fakeSettings{}
	e := withSettings(t, fs)
	f := baseForm("TelePeriod", "60", "orig.SaveData", "0", "SaveData", "0")
	_, body := e.do(t, "POST", "/devices/1/settings", "admin", f)
	if len(fs.saved) != 1 || fs.saved[0] != "0" || !strings.Contains(body, "Written to flash with one SaveData 0") {
		t.Fatalf("saved %v body %s", fs.saved, body)
	}
	fs.saved = nil
	e.do(t, "POST", "/devices/1/settings", "admin", baseForm("Hostname", "h-2", "orig.Hostname", "h-1", "orig.SaveData", "0", "SaveData", "0"))
	if len(fs.saved) != 0 {
		t.Fatal("a restarting change saves by itself")
	}
	fs.saved = nil
	fs.values = map[string]string{"SaveData": "5"}
	e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "60")) // form without SaveData: asked from the device
	if len(fs.saved) != 1 || fs.saved[0] != "5" {
		t.Fatalf("saved %v, want one SaveData 5 read from the device", fs.saved)
	}
	fs.saved = nil
	fs.values = map[string]string{}
	e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "60"))
	if len(fs.saved) != 0 {
		t.Fatal("must not guess the SaveData value")
	}
}

// Why (#308): clicking Settings used to show nothing until the device had answered (a slow read
// holds the whole page). The tab must come at once, with a loading state that fetches the form
// into it, and the device must be read by that fetch, not by the page.
func TestSettingsTabAnswersAtOnceAndLoadsTheFormSeparately(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300"}, block: make(chan struct{})}
	defer close(fs.block)
	e := withSettings(t, fs)
	resp, body := e.do(t, "GET", "/devices/1/settings", "admin", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{`aria-current="page">Settings</a>`, `hx-get="/tf/devices/1/settings/form"`, `hx-trigger="load"`, `aria-busy="true"`, "Reading the settings from the device"} {
		if !strings.Contains(body, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	if strings.Contains(body, `name="TelePeriod"`) {
		t.Error("the form is part of the page again, so the page waits for the device")
	}
	if n := fs.reads.Load(); n != 0 {
		t.Errorf("the page read the device %d times, want 0", n)
	}
}

// Why (#308): the fetched part is only the body: the header and tabs are already on the page and
// must not be drawn twice. A failed read keeps its reason text and status (swapped by htmx).
func TestSettingsFormPartHasNoHeaderAndKeepsTheReadError(t *testing.T) {
	e := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}})
	_, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if strings.Contains(body, "<html") || strings.Contains(body, `id="devhd"`) || !strings.Contains(body, `name="TelePeriod"`) {
		t.Errorf("part is not just the form:\n%s", shortDump(body))
	}
	e = withSettings(t, &fakeSettings{readErr: tasmota.ErrTimeout})
	resp, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if resp.StatusCode != 502 || !strings.Contains(body, "The device did not answer in time.") || !strings.Contains(body, "Try again") {
		t.Errorf("status %d:\n%s", resp.StatusCode, shortDump(body))
	}
	if resp, _ := e.do(t, "GET", "/devices/1/settings/form", "operator", nil); resp.StatusCode != 403 {
		t.Errorf("operators must not read the settings form: %d", resp.StatusCode)
	}
}

// A field that no card of the device form names would silently vanish from the form (#367 moved
// the fields into hand-listed cards), so every editable field must be in exactly one card.
func TestSettingsCardsCoverEveryField(t *testing.T) {
	seen := map[string]int{}
	for _, c := range settingsCards {
		for _, k := range append(append([]string{}, c.Keys...), c.FoldKeys...) {
			seen[k]++
		}
	}
	for _, f := range settings.Fields {
		if f.PolicyOnly {
			if seen[f.Key] != 0 {
				t.Errorf("policy-only %s must not be in the device form", f.Key)
			}
			continue
		}
		if seen[f.Key] != 1 {
			t.Errorf("%s is in %d cards of the device form, want 1", f.Key, seen[f.Key])
		}
	}
	for k := range seen {
		if _, ok := settings.Lookup(k); !ok {
			t.Errorf("card names unknown field %s", k)
		}
	}
}

// Why (#1120): the plain words live in this package, not in internal/settings (the policy pages read those). A field
// added there without an entry here would show an empty label, so every field of the device form has a plain label
// (no catalogue name, no internal "save_state") and one sentence of help in the markup, and the policy-only field is not there.
func TestSettingsEveryFieldHasPlainWords(t *testing.T) {
	_, body := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	body = html.UnescapeString(body)
	labels := labelsOf(body)
	helps := regexp.MustCompile(`<span class="ufield-help">([^<]*)</span>`).FindAllStringSubmatch(body, -1)
	shown := 0
	for _, f := range settings.Fields {
		if f.PolicyOnly {
			if strings.Contains(body, `name="`+f.Key+`"`) {
				t.Errorf("policy-only %s is in the device form", f.Key)
			}
			continue
		}
		shown++
		if n := strings.Count(body, `name="`+f.Key+`"`); n != 1 {
			t.Errorf("%s is in the form %d times, want 1", f.Key, n)
		}
	}
	if len(labels) != shown || len(helps) != shown {
		t.Fatalf("%d labels and %d helps for %d fields", len(labels), len(helps), shown)
	}
	for _, l := range labels {
		if l == "" || strings.HasPrefix(l, "SetOption") || strings.Contains(l, "_") {
			t.Errorf("label %q is empty or the catalogue's, not plain words", l)
		}
	}
	for _, h := range helps {
		if sentenceEnd.MatchString(h[1]) || !strings.HasSuffix(h[1], ".") {
			t.Errorf("help %q is not one sentence", h[1])
		}
	}
}

// Why (#1120, reverses #367): all four SetOptions sit in the closed Advanced card at the end of the second stack,
// SetOption0 too: the options are what people rarely change, and a card of its own keeps them out of the way.
func TestSettingsSetOptionsSitInTheAdvancedCard(t *testing.T) {
	_, body := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	i := strings.Index(body, `id="card-advanced"`)
	if i < 0 {
		t.Fatal("no Advanced card")
	}
	card := body[i:]
	if j := strings.Index(card, "</section>"); j > 0 {
		card = card[:j]
	}
	for _, k := range []string{"SetOption0", "SetOption3", "SetOption4", "SetOption19"} {
		if !strings.Contains(card, `name="`+k+`"`) || strings.Index(body, `name="`+k+`"`) < i {
			t.Errorf("%s is not in the Advanced card", k)
		}
	}
	if !strings.Contains(card, "<details") || strings.Contains(card, "<h2") {
		t.Error("the Advanced card is only its fold: the summary is the title")
	}
}

// Why (#1120, A2-025): the cards are in the order a person reads them (Names, MQTT, Network, Time, Power, then the
// Advanced fold), and that is the order of the markup: the first stack holds the first three, the second the rest,
// so the DOM order, the desktop order and the phone order are one order (a phone rank is what made the phone differ).
func TestSettingsCardsAreInReadingOrderAndTheMarkupFollowsIt(t *testing.T) {
	_, body := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	var ids []string
	for _, m := range regexp.MustCompile(`<section class="[^"]*gcard[^"]*" id="card-([a-z]+)"`).FindAllStringSubmatch(body, -1) {
		ids = append(ids, m[1])
	}
	if got := strings.Join(ids, ","); got != "names,mqtt,network,time,power,advanced" {
		t.Fatalf("card order in the markup: %s", got)
	}
	stacks := strings.Split(body, `class="cstack"`)
	if len(stacks) != 3 || !strings.Contains(stacks[1], `id="card-network"`) || strings.Contains(stacks[1], `id="card-time"`) || !strings.Contains(stacks[2], `id="card-advanced"`) {
		t.Errorf("want two stacks, Names, MQTT and Network in the first")
	}
	if regexp.MustCompile(`class="[^"]*\br[1-8]\b`).MatchString(body) {
		t.Error("a phone rank would make the phone order differ from the markup")
	}
}

// Why (#1120): a message must never sit in a closed fold. A refused value in the fold opens it, a policy deviation
// in it opens it (Full mode), and a clean form leaves it closed.
func TestSettingsFoldOpensForAnErrorOrAPolicyDeviation(t *testing.T) {
	fs := &fakeSettings{applyEr: &settings.ValidationError{Fields: map[string]string{"SetOption3": "must be 0 or 1"}},
		values: map[string]string{"TelePeriod": "300", "SetOption0": "1"}}
	e := withSettings(t, fs)
	_, body := e.do(t, "POST", "/devices/1/settings", "admin", baseForm("SetOption3", "7", "orig.SetOption3", "1"))
	if !strings.Contains(body, `id="fold-advanced" open`) || !strings.Contains(body, "must be 0 or 1") {
		t.Errorf("a refused value in the fold must open it:\n%s", shortDump(body))
	}
	if strings.Contains(body, `id="fold-names" open`) {
		t.Error("the names fold has no message and stays closed")
	}

	rule := policy.Rule{ID: "r1", Command: "SetOption0", Want: "0", Note: "flash wear", Families: []model.ChipFamily{model.ChipESP8266}}
	fp := &fakePolicy{rep: PolicyReport{Rules: []policy.Rule{rule}, Findings: []policy.Finding{{DeviceID: 1, Rule: rule, Have: "1"}}}}
	pe := setupWith(t, func(d *Deps) {
		d.Settings = &fakeSettings{values: map[string]string{"TelePeriod": "300", "SetOption0": "1"}}
		d.Policy = fp
	})
	_, body = pe.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if !strings.Contains(body, `id="fold-advanced" open`) || !strings.Contains(body, "Policy expects 0.") {
		t.Errorf("a policy deviation in the fold must open it:\n%s", shortDump(body))
	}

	_, body = e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if strings.Contains(body, `id="fold-advanced" open`) {
		t.Error("a clean form draws the fold closed")
	}
}

// Why (#1120): the form has no confirmation step, so a change the person made in a fold must stay in sight after a
// refused save. Otherwise a second save, once the other field is fixed, would switch MQTT off or add a name from
// a control nobody can see.
func TestSettingsFoldOpensForAPendingChangeAfterARefusedSave(t *testing.T) {
	fs := &fakeSettings{applyEr: &settings.ValidationError{Fields: map[string]string{"TelePeriod": "must be 0 or 10 to 3600"}},
		values: map[string]string{"TelePeriod": "300", "SetOption3": "1", "FriendlyName1": "Lamp"}}
	e := withSettings(t, fs)
	for _, c := range []struct{ fold, key, val, orig, other string }{
		{"fold-advanced", "SetOption3", "0", "1", "fold-names"},
		{"fold-names", "FriendlyName2", "Second", "", "fold-advanced"},
	} {
		_, body := e.do(t, "POST", "/devices/1/settings", "admin",
			baseForm("TelePeriod", "5", "SetOption3", "1", "orig.SetOption3", "1", "FriendlyName1", "Lamp", "orig.FriendlyName1", "Lamp",
				c.key, c.val, "orig."+c.key, c.orig))
		if !strings.Contains(body, `id="`+c.fold+`" open`) {
			t.Errorf("%s: a changed value in the fold must open it:\n%s", c.key, shortDump(body))
		}
		if strings.Contains(body, `id="`+c.other+`" open`) {
			t.Errorf("%s: the other fold has no change and stays closed", c.key)
		}
	}
}

// Why (#1120, A2-024): the failed read says what happened and what to do, not why the form is withheld, and the way
// out ("Back to the overview") is the primary button: for a device whose HTTP API refuses TasmoFleet, "Try again" changes
// nothing until the person has done the fix. The API-off cause and fix are the one wording of the rest of the app
// (reasonAPIOff, from tasmota.APIOffName/APIOffFix); the other causes keep their class sentence.
func TestSettingsReadFailureSaysWhatToDoAndLeadsBack(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"API off", fmt.Errorf("%w", tasmota.ErrHTTPAPIRefused), reasonAPIOff},
		{"unreachable", tasmota.ErrUnreachable, "The device is unreachable."},
	} {
		resp, body := withSettings(t, &fakeSettings{readErr: c.err}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
		if resp.StatusCode != 502 || !strings.Contains(body, html.EscapeString(c.want)) {
			t.Errorf("%s: status %d, want %q in %s", c.name, resp.StatusCode, c.want, shortDump(body))
		}
		if strings.Contains(body, "partial read") || strings.Contains(body, "Nothing is shown to edit") {
			t.Errorf("%s: the page explains a design decision instead of the next step", c.name)
		}
		back := strings.Index(body, `class="btn btn-primary"`)
		if back < 0 || !strings.Contains(body[back:min(back+300, len(body))], ">Back to the overview<") {
			t.Errorf("%s: Back to the overview is not the primary button:\n%s", c.name, shortDump(body))
		}
		if !strings.Contains(body, ">Try again</a>") {
			t.Errorf("%s: Try again is gone", c.name)
		}
	}
}

// Why (#1120): the form has no confirmation step, so shorter help must not lose the consequence that makes a setting
// risky: MQTT off cuts TasmoFleet's own way to the device, Topic moves the device, an empty password keeps the stored
// one, state 3 needs the saved state, and SetOption19 is inverted (1 stops the announcement to Home Assistant).
func TestSettingsHelpKeepsTheConsequences(t *testing.T) {
	_, body := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	body = html.UnescapeString(body)
	for _, want := range []string{
		"no longer reach the device over MQTT",       // SetOption3
		"moves the device to other MQTT topics",      // Topic
		"leave it empty to keep the stored password", // MqttPassword
		"3 restores the last saved state",            // PowerOnState
		"written to flash",                           // SaveData
		"relay state 3 after power loss",             // SetOption0
		"stops the announcement to Home Assistant",   // SetOption19
		"named after the command",                    // SetOption4
		"10 to 3600",                                 // TelePeriod
		"0,0,3,1,2,120",                              // TimeDst
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lost %q", want)
		}
	}
}

// Why (#1120, #1051): Simple mode shows no policy at all, so a deviating SetOption0 must not open the fold (the
// fold would be the one trace of a rule the person never wrote) and the summary carries no count or badge.
func TestSettingsSimpleModeKeepsTheFoldClosedForAPolicyDeviation(t *testing.T) {
	var simple atomic.Bool
	rule := policy.Rule{ID: "r1", Command: "SetOption0", Want: "0", Families: []model.ChipFamily{model.ChipESP8266}}
	fp := &fakePolicy{rep: PolicyReport{Rules: []policy.Rule{rule}, Findings: []policy.Finding{{DeviceID: 1, Rule: rule, Have: "1"}}}}
	e := setupWith(t, func(d *Deps) {
		simpleSwitch(d, &simple)
		d.Settings = &fakeSettings{values: map[string]string{"TelePeriod": "300", "SetOption0": "1"}}
		d.Policy = fp
	})
	_, full := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if !strings.Contains(full, `id="fold-advanced" open`) {
		t.Fatal("Full mode did not open the fold for the deviation (the test would prove nothing)")
	}
	simple.Store(true)
	_, got := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if strings.Contains(got, `id="fold-advanced" open`) || strings.Contains(got, "Policy expects") {
		t.Errorf("Simple mode leaks the policy through the fold:\n%s", shortDump(got))
	}
	if !strings.Contains(got, "<summary>Advanced Tasmota options</summary>") {
		t.Error("the summary is a bare title: no count, no badge")
	}
}

// Why (#599): with values remembered from an earlier read, opening the tab shows them at once with
// their age, even when the device is slow, and the fresh ones are fetched by the page itself. A page
// that waited for the device again would be the #308 problem back.
func TestSettingsTabShowsRememberedValuesAtOnceWithTheirAge(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "999"}, block: make(chan struct{}),
		last: &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: time.Now().Add(-3*time.Minute - 20*time.Second)}}
	defer close(fs.block)
	e := withSettings(t, fs)
	resp, body := e.do(t, "GET", "/devices/1/settings", "admin", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{`name="TelePeriod" value="300"`, "3m ago", `hx-get="/tf/devices/1/settings/form"`, `hx-trigger="load"`, `aria-busy="true"`, "Refreshing from the device"} {
		if !strings.Contains(body, want) {
			t.Errorf("tab lacks %q\n%s", want, shortDump(body))
		}
	}
	if strings.Contains(body, "Stale") {
		t.Error("a 3 minute old reading carries the stale marker")
	}
	if n := fs.reads.Load(); n != 0 {
		t.Errorf("the page read the device %d times, want 0: the refresh is the page's own request", n)
	}
}

// Why (#599): an old value must not look current. Past the hour the line says so in words (a badge
// and a sentence, not only a colour).
func TestSettingsTabMarksOldValuesStale(t *testing.T) {
	for _, tc := range []struct {
		age   time.Duration
		stale bool
	}{{59 * time.Minute, false}, {61 * time.Minute, true}} {
		fs := &fakeSettings{last: &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: time.Now().Add(-tc.age)}}
		_, body := withSettings(t, fs).do(t, "GET", "/devices/1/settings", "admin", nil)
		if got := strings.Contains(body, ">Stale<") && strings.Contains(body, "may be out of date"); got != tc.stale {
			t.Errorf("age %v: stale marker = %v, want %v", tc.age, got, tc.stale)
		}
	}
}

// Why (#599): the device stopped answering after the page was drawn from memory. The person keeps
// the values they were looking at, with their age, and is told why they are old; a blank error page
// would take away the one thing the page could still show.
func TestSettingsRefreshFailureKeepsTheRememberedValues(t *testing.T) {
	fs := &fakeSettings{readErr: tasmota.ErrUnreachable,
		last: &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: time.Now().Add(-5 * time.Minute)}}
	resp, body := withSettings(t, fs).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	for _, want := range []string{`name="TelePeriod" value="300"`, "Refresh failed.", "The device is unreachable.", "5m ago"} {
		if !strings.Contains(body, want) {
			t.Errorf("part lacks %q\n%s", want, shortDump(body))
		}
	}
	if resp.StatusCode != 200 || strings.Contains(body, "could not be read") {
		t.Errorf("status %d: the remembered form was replaced by the error page", resp.StatusCode)
	}
}

// Why (#599): the fresh form says it was just read, and is not busy any more (no second refresh is
// fetched into it).
func TestSettingsRefreshedFormSaysItIsFresh(t *testing.T) {
	_, body := withSettings(t, &fakeSettings{values: map[string]string{"TelePeriod": "300"}}).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if !strings.Contains(body, "just now") || strings.Contains(body, `hx-trigger="load"`) || strings.Contains(body, `aria-busy`) {
		t.Errorf("fresh form:\n%s", shortDump(body))
	}
}

// Why (#599): without JavaScript nothing fetches the fresh values, so the line offers the read.
func TestSettingsNoScriptOffersTheReadInsteadOfPromisingARefresh(t *testing.T) {
	fs := &fakeSettings{last: &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: time.Now().Add(-time.Minute)}}
	_, body := withSettings(t, fs).do(t, "GET", "/devices/1/settings", "admin", nil)
	if !strings.Contains(body, `<noscript><span>This page needs JavaScript to refresh by itself. <a href="/tf/devices/1/settings/form">Read the device now</a>`) {
		t.Errorf("no <noscript> read link:\n%s", shortDump(body))
	}
}

// logSettingsReads runs a failing Settings read and returns the page body and what the handler logged.
func logSettingsReads(t *testing.T, readErr error) (body, logs string) {
	t.Helper()
	var buf strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	e := withSettings(t, &fakeSettings{readErr: readErr})
	resp, body := e.do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if resp.StatusCode != 502 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	return body, buf.String()
}

// Why (#712): the page shows one of six fixed sentences, so a user who reports "the device could not be
// read" gave us nothing to look for. One warn line must name the device, the query that failed and why,
// and the page text must stay as it is.
func TestFailedSettingsReadIsLoggedOnceWithDeviceCommandAndReason(t *testing.T) {
	body, logs := logSettingsReads(t, &settings.ReadError{Cmd: "MqttUser", Err: tasmota.ErrTimeout})
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	var hits []string
	for _, l := range lines {
		if strings.Contains(l, "level=WARN") && strings.Contains(l, "settings") {
			hits = append(hits, l)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("%d warn lines about the read, want exactly one:\n%s", len(hits), logs)
	}
	for _, want := range []string{"device=1", "cmd=MqttUser", "reason=timeout"} {
		if !strings.Contains(hits[0], want) {
			t.Errorf("log line lacks %q: %s", want, hits[0])
		}
	}
	if !strings.Contains(body, "The device did not answer in time.") {
		t.Errorf("the page text changed:\n%s", shortDump(body))
	}
}

// Why (#712, safety rule 4): a device error can carry what the device answered, and a settings reply
// holds the MQTT user name and the Wi-Fi and MQTT settings. Whatever the error text contains, the log
// line holds the command and the error class and nothing else of it.
func TestFailedSettingsReadLogsNoReplyValue(t *testing.T) {
	const secret = "s3cr3t-reply-Qx7"
	err := &settings.ReadError{Cmd: "MqttUser", Err: fmt.Errorf("%w: device said {\"MqttUser\":\"%s\"} for http://admin:%s@10.0.0.9/cm", tasmota.ErrBadResponse, secret, secret)}
	body, logs := logSettingsReads(t, err)
	if strings.Contains(logs, secret) {
		t.Errorf("a reply value reached the log:\n%s", logs)
	}
	if strings.Contains(body, secret) {
		t.Errorf("a reply value reached the page:\n%s", shortDump(body))
	}
	if !strings.Contains(logs, "cmd=MqttUser") || !strings.Contains(logs, "reason=bad-response") {
		t.Errorf("the line lost the command or the class:\n%s", logs)
	}
}

// Why (#712): closing the tab while a slow read runs cancels the request. That is the person leaving,
// not a device that failed, and must not fill the log with warnings.
func TestCancelledSettingsReadIsNotLogged(t *testing.T) {
	_, logs := logSettingsReads(t, context.Canceled)
	if strings.Contains(logs, "level=WARN") {
		t.Errorf("a cancelled read was logged as a failure:\n%s", logs)
	}
}

// bgFailEnv is a Settings tab with a remembered reading of 30 minutes ago and a background-refresh outcome.
func bgFailEnv(t *testing.T, now time.Time, fs *fakeSettings, f *RefreshFailure) *env {
	t.Helper()
	fs.last = &settings.Snapshot{Values: map[string]string{"TelePeriod": "300"}, At: now.Add(-30 * time.Minute)}
	return setupWith(t, func(d *Deps) {
		d.Settings = fs
		d.Clock = noonClock{now}
		if f != nil {
			d.RefreshFailure = func(model.DeviceID) (RefreshFailure, bool) { return *f, true }
		}
	})
}

// Why (#818): with the data only "Read 30m ago" a person cannot tell a quiet device from one the refresh was
// refused for. The page names the reason of the last failed background refresh and when the next try is due, in
// fixed sentences: no answer, device offline and identity refused each read differently, in both states the tab
// is in (the page drawn from memory, and the form after a failed live read, where both reasons stand side by side).
func TestSettingsTabNamesWhyTheLastBackgroundRefreshFailed(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	next := time.Date(2026, 11, 16, 13, 45, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		reason settings.FailReason
		want   string
	}{
		{"no answer", settings.FailTimeout, "the device did not answer"},
		{"device offline", settings.FailWentOffline, "the device went offline before it answered"},
		{"identity refused", settings.FailOtherDevice, "another device answered where this one was asked, so nothing was read"},
	} {
		f := &RefreshFailure{At: now.Add(-12 * time.Minute), Next: next, Reason: tc.reason}
		fs := &fakeSettings{values: map[string]string{"TelePeriod": "300"}}
		_, page := bgFailEnv(t, now, fs, f).do(t, "GET", "/devices/1/settings", "admin", nil)
		for _, want := range []string{"Refreshing from the device", "Last background refresh failed", "12m ago", ": " + tc.want + ".", "Next try", ui.StampRelativeText(now, next)} {
			if !strings.Contains(page, want) {
				t.Errorf("%s, refreshing: page lacks %q\n%s", tc.name, want, shortDump(page))
			}
		}
		// the live read failed too: its own sentence and the background reason are both on the page
		fs2 := &fakeSettings{readErr: tasmota.ErrUnreachable}
		_, form := bgFailEnv(t, now, fs2, f).do(t, "GET", "/devices/1/settings/form", "admin", nil)
		for _, want := range []string{"Refresh failed.", "The device is unreachable.", "Last background refresh failed", tc.want, "Next try"} {
			if !strings.Contains(form, want) {
				t.Errorf("%s, failed: form lacks %q\n%s", tc.name, want, shortDump(form))
			}
		}
	}
}

// Why (#818): a failure that is older than the values on the page says nothing about them: a person's read or the
// next try worked after it. Showing it would claim the page is stale for a reason that no longer holds.
func TestSettingsTabHidesAFailureThatIsOlderThanTheValues(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := &RefreshFailure{At: now.Add(-45 * time.Minute), Next: now.Add(time.Hour), Reason: settings.FailTimeout} // the values are from -30m
	_, page := bgFailEnv(t, now, &fakeSettings{}, f).do(t, "GET", "/devices/1/settings", "admin", nil)
	if strings.Contains(page, "background refresh") || !strings.Contains(page, "30m ago") {
		t.Errorf("an older failure is shown or the age line is gone\n%s", shortDump(page))
	}
	// nothing wired (the app without the reader): the plain line
	_, page = bgFailEnv(t, now, &fakeSettings{}, nil).do(t, "GET", "/devices/1/settings", "admin", nil)
	if strings.Contains(page, "background refresh") {
		t.Errorf("a failure without a source\n%s", shortDump(page))
	}
}

// Why (#818): the next try is the reader's own schedule, so the page never invents one: unknown says nothing, one
// that has passed says it is due (not an old clock time), and one on another day carries its date, not only a time.
func TestSettingsTabNextTryFollowsTheSchedule(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	at := now.Add(-12 * time.Minute)
	for _, tc := range []struct {
		name string
		next time.Time
		want []string
		not  []string
	}{
		{"unknown", time.Time{}, nil, []string{"Next try", "next try"}},
		{"passed", now.Add(-time.Minute), []string{"The next try is due."}, []string{"Next try"}},
		{"tomorrow", now.Add(24 * time.Hour), []string{"Next try", "17 Nov, 12:00"}, nil},
	} {
		f := &RefreshFailure{At: at, Next: tc.next, Reason: settings.FailTimeout}
		_, page := bgFailEnv(t, now, &fakeSettings{}, f).do(t, "GET", "/devices/1/settings", "admin", nil)
		for _, w := range tc.want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: page lacks %q\n%s", tc.name, w, shortDump(page))
			}
		}
		for _, w := range tc.not {
			if strings.Contains(page, w) {
				t.Errorf("%s: page has %q\n%s", tc.name, w, shortDump(page))
			}
		}
	}
}

// Why (#818, safety rule 4): the reason is a class with fixed words. What the device answered, which a read error can
// hold, must reach neither the line of the background failure nor the one of the live failure.
func TestSettingsTabNeverQuotesTheDeviceInTheFailureLines(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := &RefreshFailure{At: now.Add(-time.Minute), Next: now.Add(time.Hour), Reason: settings.FailOther}
	fs := &fakeSettings{readErr: fmt.Errorf("device said password=hunter2: %w", tasmota.ErrBadResponse)}
	_, form := bgFailEnv(t, now, fs, f).do(t, "GET", "/devices/1/settings/form", "admin", nil)
	if strings.Contains(form, "hunter2") || !strings.Contains(form, "the device could not be read") {
		t.Errorf("failure lines\n%s", shortDump(form))
	}
}

// Why (#947): "Succeeded" says the device took the command; the person also needs to see that it now holds the value.
// The result says per setting "Verified", or "Differs" with the device's own answer, and for a secret only that it
// was set: its value is never shown.
func TestTheSettingsResultSaysVerifiedOrShowsTheDevicesAnswer(t *testing.T) {
	fs := &fakeSettings{values: map[string]string{"TelePeriod": "300", "FriendlyName1": "a"}, readBack: map[string]settings.Check{
		"FriendlyName1": {Key: "FriendlyName1", State: settings.CheckVerified},
		"TelePeriod":    {Key: "TelePeriod", State: settings.CheckDiffers, Have: "10"},
		"MqttPassword":  {Key: "MqttPassword", State: settings.CheckNotReadBack, Why: settings.WhySecret},
	}}
	e := withSettings(t, fs)
	_, body := e.do(t, "POST", "/devices/1/settings", "admin", baseForm("TelePeriod", "60", "FriendlyName1", "Lamp", "orig.FriendlyName1", "a", "MqttPassword", "fake-pw-947"))
	for _, want := range []string{">Read back</th>", ">Succeeded<", ">Verified<", ">Differs<", "device has <code>10</code>", ">Set<", "secret, not read back"} {
		if !strings.Contains(body, want) {
			t.Errorf("the result lacks %q", want)
		}
	}
	if strings.Contains(body, "fake-pw-947") {
		t.Fatal("the secret reached the page")
	}
	if strings.Contains(body, ">Done<") {
		t.Error("a setting that took is a result, and a result is Succeeded; Done is the word of a step of a job (#1105)")
	}
}
