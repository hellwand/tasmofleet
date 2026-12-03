package web

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
)

// The rule editor's flow (#1140, #1076): one place to enable a rule, a short Applies to, a save bar that stays in
// view, one polite status line.

// Why (#1140): the header Enable and Disable were separate posts that duplicated the Enabled switch of the form and
// threw away every unsaved edit when pressed. The form's switch is the one way to change the state from this page
// (the rules list keeps its own routes). A rule that is enabled and one that is disabled must both lose the buttons,
// and the switch must still be there to take their place.
func TestRulePageHasNoHeaderEnableOrDisable(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	check := func(label string) {
		t.Helper()
		_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
		for _, bad := range []string{"/policy/rules/enable", "/policy/rules/disable"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: the rule page still posts to %s", label, bad)
			}
		}
		if !strings.Contains(body, `name="state" value="enabled"`) {
			t.Errorf("%s: the Enabled switch of the form is gone", label)
		}
	}
	check("enabled rule")
	if r, body := e.do(t, "POST", "/policy/rules/disable", "admin", url.Values{"csrf": {"tok"}, "version": {"1"}, "id": {id}}); r.StatusCode != 303 {
		t.Fatalf("disable: %d\n%s", r.StatusCode, body)
	}
	check("disabled rule")
}

// Why (#1140): saving with Delete one click away invites losing edits, so Delete says why it cannot be used while the
// form has unsaved edits. The reason is words on the page (a title tooltip is invisible on touch), and the blocked
// button is the real disabled variant, hidden until the form is dirty.
func TestRulePageDeleteHasAVisibleReasonForWhileTheFormIsDirty(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	blocked := between(body, `data-delete-blocked`, `</span></span>`)
	if !strings.Contains(blocked, "hidden") || !strings.Contains(blocked, "disabled") || !strings.Contains(blocked, "Save or cancel your changes first") {
		t.Errorf("Delete lacks its blocked variant with a visible reason:\n%.1500s", body)
	}
	if !strings.Contains(body, `data-dialog="dlg-rule-delete"`) {
		t.Error("the normal Delete button must stay")
	}
}

var liveLineRe = regexp.MustCompile(`role="status"`)

// Why (#1076): a screen reader heard nothing when the preview swapped the numbers, and announcing the title, the four
// tiles and the card on every keystroke would be noise. One polite line says the one thing that changed ("Applies to
// 2 devices"): it lives in the save bar, which the swap never replaces, and the answer only carries the text for it.
func TestRulePreviewSaysAppliesToInOnePoliteLine(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, page := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	bar := between(page, `class="savebar`, `</form>`)
	if n := len(liveLineRe.FindAllString(bar, -1)); n != 1 {
		t.Fatalf("the save bar has %d status lines, want exactly 1:\n%.1500s", n, bar)
	}
	f := ruleForm(url.Values{"want": {"0"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	f.Set("id", id)
	_, ans := e.do(t, "POST", "/policy/rules/preview", "admin", f, "HX-Request", "true")
	if !strings.Contains(ans, `data-applies="Applies to 3 devices"`) {
		t.Errorf("the card does not carry the line's text (3 devices in the fleet):\n%.1500s", ans)
	}
	for _, quiet := range []string{`role="status"`, `aria-live`} {
		if strings.Contains(ans, quiet) {
			t.Errorf("the answer announces itself (%s): the title and the tiles must swap silently", quiet)
		}
	}
	// a draft that cannot be judged has nothing to say: the text is empty, so the line is emptied
	f.Set("want", "")
	_, ans = e.do(t, "POST", "/policy/rules/preview", "admin", f, "HX-Request", "true")
	if !strings.Contains(ans, `data-applies=""`) {
		t.Errorf("an unjudged draft must carry an empty text:\n%.1500s", ans)
	}
}

// Why (#1140): "A copy of" read like a saved fact; the page must say the copy does not exist yet, on the first view
// and again after a refused save. One helper words it, so the two callers cannot drift.
func TestRuleDuplicateBannerSaysTheCopyIsUnsaved(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	const want = "This is an unsaved copy of Flash wear. Save to create it."
	_, body := e.do(t, "GET", "/policy/rules/duplicate?id="+id, "admin", nil)
	if !strings.Contains(body, want) {
		t.Errorf("duplicate page lacks %q:\n%.1500s", want, between(body, `id="rule-source"`, `</div>`))
	}
	f := ruleForm(url.Values{"command": {"Status0"}, "version": {"1"}})
	f.Set("id", "new")
	f.Set("origin", "duplicate:"+id)
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 422 || !strings.Contains(body, want) {
		t.Errorf("refused save of the copy (%d) lacks %q", r.StatusCode, want)
	}
	if strings.Contains(body, "A copy of") {
		t.Error("the old wording is still there")
	}
}

// Why (#1140): "Chip families" with "ESP32 (all variants)" next to "esp32" made people ask which one to tick. The
// field is "Device type", empty means all, and the variants hang under one "ESP32 (any)" choice, so the wildcard is
// the group and the variants are its children.
func TestRuleEditorOffersDeviceTypeWithTheEsp32Group(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	scope := between(body, `data-scope`, `data-tag-chips`)
	for _, w := range []string{"Device type", "Leave empty for all types", "ESP8266", "ESP32 (any)", `value="esp32*"`, "ESP32-S3"} {
		if !strings.Contains(scope, w) {
			t.Errorf("Applies to lacks %q", w)
		}
	}
	for _, gone := range []string{"Chip families", "none: every family"} {
		if strings.Contains(scope, gone) {
			t.Errorf("Applies to still says %q", gone)
		}
	}
	if n := strings.Count(scope, `value="esp32*"`); n != 1 {
		t.Errorf("the group choice (esp32*) is drawn %d times, want once: it is not also one of its own variants", n)
	}
	if i, j := strings.Index(scope, `value="esp32*"`), strings.Index(scope, `value="esp32s3"`); i < 0 || j < i {
		t.Errorf("the variants must follow their group (esp32* at %d, esp32s3 at %d)", i, j)
	}
}

// Why (#1140): "Applies to" was always open and pushed Save far down. It is a closed fold whose summary keeps the
// answer ("Now: applies to 2 of 3 devices · ..."), with one help line instead of the two logic labels.
func TestRuleEditorAppliesToIsAClosedFoldWithItsSummary(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if !strings.Contains(body, `<details class="fold pol-scope"`) {
		t.Fatalf("Applies to is not a details element")
	}
	tag := between(body, `<details class="fold pol-scope"`, `>`)
	if strings.Contains(tag, "open") {
		t.Errorf("Applies to starts open: %q", tag)
	}
	sum := between(body, `<details class="fold pol-scope"`, `</summary>`)
	if !strings.Contains(sum, `id="scope-summary"`) || !strings.Contains(sum, "Applies to") {
		t.Errorf("the summary must hold the title and the scope line:\n%s", sum)
	}
	if !strings.Contains(body, "A device is included if it matches any tag or is picked below.") {
		t.Error("the one help line is missing")
	}
	for _, gone := range []string{"a device with any of them", "tags and devices together mean either"} {
		if strings.Contains(body, gone) {
			t.Errorf("the logic label %q is still there", gone)
		}
	}
}

// Why (#1140): the devices card sits beside the form from 75rem and was as long as the fleet; the editor shows the
// first 5 and "Show all N" (a hidden row can never be ticked for Make compliant, because the server never draws it),
// while the read-only page of an operator keeps its 25.
func TestRuleEditorCutsTheDevicesCardShortButTheOperatorPageDoesNot(t *testing.T) {
	rp := defaultRP()
	rp.more = ruleRows
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	card := section(t, body, "dc-devs")
	if n := strings.Count(card, `href="/tf/devices/`); n != ruleEditRows {
		t.Errorf("the editor lists %d devices, want %d", n, ruleEditRows)
	}
	total := rp.more + 3
	if !strings.Contains(card, "Show all "+itoa(total)) {
		t.Errorf("Show all %d is missing:\n%.1500s", total, card)
	}
	_, op := e.do(t, "GET", "/policy/rules/"+id, "operator", nil)
	card = section(t, op, "dc-devs")
	if n := strings.Count(card, `href="/tf/devices/`); n != ruleRows {
		t.Errorf("the operator page lists %d devices, want %d", n, ruleRows)
	}
}

// Why (#1140, #1241): the 5-row cut belongs to the default In scope view beside the form. The Deviate view exists to
// fix devices: Make compliant can only post the rows that are drawn, so a cut there would let an admin press
// "Make compliant (N selected)" believing it covers every deviating device when it covers five.
func TestRuleEditorDeviateViewDrawsAndTicksEveryRowUpToTheNormalLimit(t *testing.T) {
	rp := fixFleet()
	rp.more = 8
	now := time.Now()
	for i := 0; i < rp.more; i++ {
		id := model.DeviceID(100 + i)
		rp.values[id] = map[string]string{"savedata": "1"}
		rp.prov[id] = map[string]ValueSource{"savedata": {Kind: "live", At: now.Add(-time.Minute)}}
	}
	fix := &fakeFix{}
	e, mem, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = rp; d.PolicyFix = fix })
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"warn"}})
	rp.repRules = []policy.Rule{{ID: id, Command: "SaveData", Want: "0", Severity: "warn"}}
	_, body := e.do(t, "GET", "/policy/rules/"+id+"?show=deviate", "admin", nil)
	devs := section(t, body, "dc-devs")
	want := rp.more + 1 // the extras and kitchen; attic is known from a backup only and has no box
	if n := strings.Count(devs, `name="pick"`); n != want {
		t.Errorf("the Deviate view draws %d boxes, want %d (more than the editor's %d):\n%.1500s", n, want, ruleEditRows, devs)
	}
	if !strings.Contains(devs, "("+itoa(want)+" selected)") {
		t.Errorf("Make compliant must say %d selected:\n%.1500s", want, devs)
	}
	_, def := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if n := strings.Count(section(t, def, "dc-devs"), `href="/tf/devices/`); n != ruleEditRows {
		t.Errorf("the default view lists %d devices, want %d", n, ruleEditRows)
	}
}

// Why (#1140, #1358): a refused save keeps what was typed, and the person has not saved it. The page says so (the
// form starts dirty), so leaving it warns and Delete stays blocked, instead of the page looking like a clean load.
func TestRuleRefusedSaveMarksTheFormUnsaved(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	_, clean := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if strings.Contains(between(clean, `id="rule-form"`, `>`), "data-unsaved") {
		t.Error("a clean page is not unsaved")
	}
	f := ruleForm(url.Values{"command": {"Status0"}, "version": {"1"}})
	f.Set("id", id)
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 422 {
		t.Fatalf("status %d", r.StatusCode)
	}
	tag := between(body, `id="rule-form"`, `>`)
	if !strings.Contains(tag, "data-unsaved") || !strings.Contains(tag, "data-warn-leave") {
		t.Errorf("the refused page's form is not marked unsaved: %q", tag)
	}
	if !strings.Contains(between(clean, `id="rule-form"`, `>`), "data-warn-leave") {
		t.Error("the form must ask for the leave warning")
	}
}
