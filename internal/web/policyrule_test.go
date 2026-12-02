package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
)

// rulePolicy is a PolicyService that judges the rules it is given the way the real one does
// (policy.Outcomes over fixed devices and values) and records what the rule pages ask of it.
type rulePolicy struct {
	mu      sync.Mutex
	values  map[model.DeviceID]map[string]string
	prov    map[model.DeviceID]map[string]ValueSource
	live    int      // Report calls with live=true
	limited bool     // Report answers like a rate-limited live check
	evals   int      // Evaluate calls
	reads   []string // ReadValue commands
	readVal string
	readSrc ValueSource
	readErr error
	variant map[model.DeviceID]string // Identity.Variant per device (#558)
	more    int                       // extra devices (no value), to exceed the rows the devices card lists
	// cooldown and judged make a live Report answer like a check the per-device cooldown held back (#989):
	// the held devices with their next read, and the outcomes that say which rules judge them.
	cooldown map[model.DeviceID]time.Time
	judged   []policy.Outcome
	backed   map[model.DeviceID]bool // devices with a stored backup of any kind, as the app reports it (#1240)
	// repRules makes Report (not live) answer with the full report of these rules, the one /policy/fix and the
	// Deviating tab plan from; unset, Report is empty as it was.
	repRules []policy.Rule
}

func (p *rulePolicy) devices() []model.Device {
	devs := p.baseDevices()
	for i := range devs {
		devs[i].Identity.Variant = p.variant[devs[i].ID]
	}
	return devs
}

func (p *rulePolicy) baseDevices() []model.Device {
	devs := []model.Device{
		{ID: 1, Name: "kitchen", Identity: model.Identity{Family: model.ChipESP8266}},
		{ID: 2, Name: "attic", Identity: model.Identity{Family: model.ChipESP32}},
		{ID: 3, Name: "shed", Identity: model.Identity{Family: model.ChipESP8266}},
	}
	for i := range p.more {
		devs = append(devs, model.Device{ID: model.DeviceID(100 + i), Name: fmt.Sprintf("extra-%02d", i), Identity: model.Identity{Family: model.ChipESP8266}})
	}
	return devs
}

func (p *rulePolicy) Report(_ context.Context, _ string, live bool) (PolicyReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if live {
		p.live++
	}
	rep := PolicyReport{LiveThrottled: live && p.limited}
	if !live && p.repRules != nil {
		// The report Make compliant plans from: the saved rules, judged like the real service does (#1241).
		devs := p.devices()
		rep = PolicyReport{Rules: p.repRules, Devices: devs, Values: p.values, Provenance: p.prov, HasBackup: p.backed,
			Outcomes: policy.Outcomes(p.repRules, devs, p.values), Findings: policy.Check(p.repRules, devs, p.values)}
	}
	if live && p.cooldown != nil {
		rep.Devices, rep.Outcomes, rep.Cooldown = p.devices(), p.judged, p.cooldown
	}
	return rep, nil
}

func (p *rulePolicy) Evaluate(_ context.Context, rules []policy.Rule) (PolicyReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.evals++
	devs := p.devices()
	return PolicyReport{Rules: rules, Devices: devs, Values: p.values, Provenance: p.prov, HasBackup: p.backed,
		Outcomes: policy.Outcomes(rules, devs, p.values)}, nil
}

func (p *rulePolicy) ReadValue(_ context.Context, _ string, _ model.DeviceID, command string) (string, ValueSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads = append(p.reads, command)
	return p.readVal, p.readSrc, p.readErr
}

// ruleEnvWith is rulesEnv with a rulePolicy as the policy service.
func ruleEnvWith(t *testing.T, rp *rulePolicy) (*env, *rulesMem) {
	t.Helper()
	e, mem, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = rp })
	return e, mem
}

// ruleIDs reads the ids of the newest stored version, in list order.
func ruleIDs(t *testing.T, mem *rulesMem) []string {
	t.Helper()
	var specs []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(mem.vs[len(mem.vs)-1].Rules), &specs); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(specs))
	for i, s := range specs {
		ids[i] = s.ID
	}
	return ids
}

// ruleSeed stores a rule through the rule page's own form (id=new) and returns its id.
func ruleSeed(t *testing.T, e *env, mem *rulesMem, extra url.Values) string {
	t.Helper()
	f := ruleForm(extra)
	f.Set("id", "new")
	f.Set("version", vstr(int64(len(mem.vs))))
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 303 {
		t.Fatalf("seed save: %d\n%s", r.StatusCode, body)
	}
	return ruleIDs(t, mem)[len(ruleIDs(t, mem))-1]
}

func defaultRP() *rulePolicy {
	now := time.Now()
	return &rulePolicy{
		values: map[model.DeviceID]map[string]string{
			1: {"savedata": "1"}, // deviates
			2: {"savedata": "0"}, // matches
			// shed: no value at all -> not judged
		},
		prov: map[model.DeviceID]map[string]ValueSource{
			1: {"savedata": {Kind: "live", At: now.Add(-6 * time.Minute)}},
			2: {"savedata": {Kind: "backup", At: now.Add(-48 * time.Hour)}},
		},
	}
}

// Why: a deep link /policy/rules/{id} must keep naming the same rule after edits, and the page
// must say what the rule does to each device: Deviate and Not judged are never "match".
func TestRulePageShowsTheRuleAndWhatItDoesToEachDevice(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	r, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if r.StatusCode != 200 {
		t.Fatalf("status %d\n%s", r.StatusCode, body)
	}
	for _, w := range []string{"Flash wear", "SaveData = 0", "version 1", `name="id" value="` + id + `"`,
		"live · 6 min", "backup · ", "no backup yet", "Saving creates a new version"} {
		if !strings.Contains(body, w) {
			t.Errorf("rule page lacks %q", w)
		}
	}
	devs := section(t, body, "dc-devs")
	k, a, s := strings.Index(devs, "kitchen"), strings.Index(devs, "attic"), strings.Index(devs, "shed")
	if k < 0 || k >= s || s >= a {
		t.Errorf("deviating first, then not judged, then matching (kitchen, shed, attic):\n%s", devs)
	}
	// #1071: a device that could not be judged says why in its Source cell; the row is not drawn at half
	// opacity, which dropped its text to 2.6 against the AA bar of 4.5 and was the only other signal.
	if strings.Contains(devs, "is-dim") {
		t.Errorf("a Not judged row must keep full-strength text:\n%s", devs)
	}
	if row := sliceBetween(devs, "shed", "</tr>"); !strings.Contains(row, "no backup yet") {
		t.Errorf("the Not judged row names its reason in the Source cell:\n%s", row)
	}
	// tiles: applies 3, match 1, deviate 1, not judged 1
	for _, w := range []string{`data-tile="applies"`, `data-tile="match"`, `data-tile="deviate"`, `data-tile="unknown"`, "required"} {
		if !strings.Contains(body, w) {
			t.Errorf("tile missing %q", w)
		}
	}
	if !strings.Contains(body, "33 % of the devices it applies to") {
		t.Errorf("match tile must say the share of the devices the rule applies to:\n%s", body)
	}
}

// Why: a link to a rule that no longer exists must end in a 404, not in somebody else's rule
// (positions shift, ids do not), on both rule routes.
func TestRulePageUnknownIDIs404(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	ruleSeed(t, e, mem, nil)
	for _, p := range []string{"/policy/rules/rzzzzzzzzzz", "/policy/rules/r9", "/policy/rules/NOPE"} {
		if r, _ := e.do(t, "GET", p, "admin", nil); r.StatusCode != 404 {
			t.Errorf("GET %s = %d, want 404", p, r.StatusCode)
		}
	}
	f := ruleForm(url.Values{"version": {"1"}})
	f.Set("id", "rzzzzzzzzzz")
	if r, _ := e.do(t, "POST", "/policy/rules/save", "admin", f); r.StatusCode != 404 {
		t.Errorf("save of an unknown id = %d, want 404", r.StatusCode)
	}
}

// Why: deep links must survive edits. The rule page's form sends the rule's id, so saving it
// keeps the id, lands on the same URL and changes the right rule even when another rule moved
// in front of it meanwhile.
func TestRulePageSaveKeepsTheIDAndNamesItForTheOverview(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	first := ruleSeed(t, e, mem, url.Values{"name": {"First"}, "command": {"TelePeriod"}, "want": {"300"}})
	second := ruleSeed(t, e, mem, url.Values{"name": {"Second"}})
	e.do(t, "POST", "/policy/rules/order", "admin", url.Values{"csrf": {"tok"}, "version": {vstr(int64(len(mem.vs)))}, "order": {"1,0"}})
	if ids := ruleIDs(t, mem); ids[0] != second || ids[1] != first {
		t.Fatalf("reorder moved the ids with the rules: %v", ids)
	}
	f := ruleForm(url.Values{"name": {"Second renamed"}, "want": {"1"}, "version": {vstr(int64(len(mem.vs)))}})
	f.Set("id", second)
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/tf/policy?ok=saved&rule="+second {
		t.Fatalf("save: %d %q\n%s", r.StatusCode, r.Header.Get("Location"), body)
	}
	ids := ruleIDs(t, mem)
	if ids[0] != second || ids[1] != first {
		t.Errorf("ids after the edit = %v, want [%s %s]", ids, second, first)
	}
	if !strings.Contains(mem.vs[len(mem.vs)-1].Rules, "Second renamed") || strings.Count(mem.vs[len(mem.vs)-1].Rules, "First") != 1 {
		t.Errorf("the edit hit the wrong rule: %s", mem.vs[len(mem.vs)-1].Rules)
	}
}

// Why: a new rule's id exists only after it is stored; the save names that id for the overview
// to point at, and the default change note says where the rule came from.
func TestRuleNewSaveRedirectsToTheNewID(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	f := ruleForm(url.Values{"name": {"Telemetry every 5 minutes"}, "command": {"TelePeriod"}, "want": {"300"}, "origin": {"template:telemetry"}})
	f.Set("id", "new")
	f.Set("version", "0")
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if len(mem.vs) != 1 {
		t.Fatalf("versions = %d\n%s", len(mem.vs), body)
	}
	id := ruleIDs(t, mem)[0]
	if r.StatusCode != 303 || r.Header.Get("Location") != "/tf/policy?ok=saved&rule="+id {
		t.Errorf("save: %d %q (new id %s)", r.StatusCode, r.Header.Get("Location"), id)
	}
	if mem.vs[0].Note != "from template: Telemetry every 5 minutes" {
		t.Errorf("note = %q", mem.vs[0].Note)
	}
}

// Why: opening a template, a command or a copy only shows a draft; the rules change only when
// somebody presses Save. A GET that stored something would turn a mis-click into a policy change.
func TestRuleNewDraftsAreNeverSavedByGet(t *testing.T) {
	rp := defaultRP()
	rp.readVal = "+01:00"
	rp.readSrc = ValueSource{Kind: "live", At: time.Now()}
	e, mem := ruleEnvWith(t, rp)
	for _, p := range []string{"/policy/rules/new", "/policy/rules/new?template=telemetry", "/policy/rules/new?command=SetOption45", "/policy/rules/new?q=time"} {
		r, body := e.do(t, "GET", p, "admin", nil)
		if r.StatusCode != 200 {
			t.Errorf("GET %s = %d\n%s", p, r.StatusCode, body)
		}
	}
	r, body := e.do(t, "GET", "/policy/rules/new?template=telemetry", "admin", nil)
	for _, w := range []string{"TelePeriod", `value="300"`, `name="id" value="new"`, `name="origin" value="template:telemetry"`, "Nothing is saved until you press Save rule", "Draft"} {
		if !strings.Contains(body, w) {
			t.Errorf("draft lacks %q (%d)", w, r.StatusCode)
		}
	}
	if r, _ := e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}}); r.StatusCode != 200 {
		t.Errorf("copy = %d", r.StatusCode)
	}
	if len(mem.vs) != 0 {
		t.Fatalf("a draft stored %d versions", len(mem.vs))
	}
	if r, _ := e.do(t, "GET", "/policy/rules/new?template=nope", "admin", nil); r.StatusCode != 404 {
		t.Errorf("unknown template = %d, want 404", r.StatusCode)
	}
}

// Why: a template whose command and scope are already a rule must say so, or the person adds a
// duplicate that the lower rule then shadows.
func TestRuleNewMarksTemplatesThatAreAlreadyRules(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	ruleSeed(t, e, mem, url.Values{"name": {"Local timezone"}, "command": {"Timezone"}, "want": {"99"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body := e.do(t, "GET", "/policy/rules/new", "admin", nil)
	tz := tplCardHTML(t, body, "timezone")
	if !strings.Contains(tz, "Already a rule") {
		t.Errorf("the timezone template is already a rule:\n%s", tz)
	}
	// muted but still usable: the card stays a link (a second rule for the same setting is the person's
	// choice, e.g. with another scope), and its muting is a class, not a lowered opacity (#1071)
	if !strings.HasPrefix(tz, "<a ") || !strings.Contains(tz, `href="/tf/policy/rules/new?template=timezone"`) || !strings.Contains(tz, "pol-tpl-done") {
		t.Errorf("an Already a rule card is a muted link:\n%s", tz)
	}
	tp := tplCardHTML(t, body, "telemetry")
	if strings.Contains(tp, "Already a rule") || strings.Contains(tp, "pol-tpl-done") {
		t.Errorf("the telemetry template is not a rule yet:\n%s", tp)
	}
	// a rule for one chip family is not the template's whole-fleet rule
	e2, mem2 := ruleEnvWith(t, defaultRP())
	ruleSeed(t, e2, mem2, url.Values{"command": {"Timezone"}, "want": {"99"}, "family": {"esp8266"}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body2 := e2.do(t, "GET", "/policy/rules/new", "admin", nil)
	tz2 := body2[strings.Index(body2, "?template=timezone"):]
	if strings.Contains(tz2[:strings.Index(tz2, "</a>")], "Already a rule") {
		t.Error("a rule with another scope is not the same rule")
	}
}

// tplCardHTML is the template card with id as its whole <a …>…</a> element.
func tplCardHTML(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, "?template="+id+`"`)
	if i < 0 {
		t.Fatalf("no card for template %s:\n%s", id, body)
	}
	start := strings.LastIndex(body[:i], "<a ")
	end := i + strings.Index(body[i:], "</a>") + len("</a>")
	return body[start:end]
}

// Why: a person who opens New rule wants a template; the other two ways to start are for the rest. So the
// page has no primary button inside the fold, never two buttons with the same label (two "Continue" made
// the person guess which one does what), and each button names what it does (A5-021, #1141).
func TestNewRulePageOneVerbPerButton(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	_, body := e.do(t, "GET", "/policy/rules/new", "admin", nil)
	page := body[strings.Index(body, `class="pol-page"`):]
	btn := regexp.MustCompile(`(?s)<(button|a)\b[^>]*class="([^"]*\bbtn\b[^"]*)"[^>]*>(.*?)</(?:button|a)>`)
	tag := regexp.MustCompile(`<[^>]*>`)
	seen := map[string]bool{}
	primary := 0
	for _, m := range btn.FindAllStringSubmatch(page, -1) {
		label := strings.TrimSpace(html.UnescapeString(tag.ReplaceAllString(m[3], "")))
		if seen[label] {
			t.Errorf("two buttons are labelled %q", label)
		}
		seen[label] = true
		if strings.Contains(m[2], "btn-primary") {
			primary++
		}
	}
	for _, want := range []string{"Set up a rule for this command", "Copy a device's setting"} {
		if !seen[want] {
			t.Errorf("no button %q (have %v)", want, seen)
		}
	}
	if primary > 1 {
		t.Errorf("%d primary buttons: the templates are the main way, a button is primary at most once", primary)
	}
	fold := newRuleFold(t, body)
	if strings.Contains(fold, "btn-primary") {
		t.Errorf("nothing inside Other ways to start is primary:\n%s", fold)
	}
	for _, id := range []string{`id="any-command"`, `id="copy-command"`} {
		if !strings.Contains(fold, id) {
			t.Errorf("the fold holds %s", id)
		}
	}
	if strings.Contains(body[:strings.Index(body, `id="other-starts"`)], `id="any-command"`) {
		t.Error("the Any command input is outside the fold")
	}
}

// inputHasAutofocus reports whether the <input id="id"> in the fold carries autofocus.
func inputHasAutofocus(fold, id string) bool {
	m := regexp.MustCompile(`(?s)<input[^>]*\sid="` + id + `"[^>]*>`).FindString(fold)
	return regexp.MustCompile(`\sautofocus[\s>=/]`).MatchString(m)
}

// newRuleFold is the fold "Other ways to start" of the New rule page, from its opening tag to its end.
func newRuleFold(t *testing.T, body string) string {
	t.Helper()
	i := strings.LastIndex(body[:strings.Index(body, `id="other-starts"`)+1], "<details")
	if i < 0 {
		t.Fatalf("no fold with id other-starts:\n%s", body)
	}
	return body[i : i+strings.Index(body[i:], "</details>")]
}

// Why: a message is never hidden in a closed fold (design system). The fold is closed on every plain visit
// (a reload, the next visit: nothing about it is stored) and opens only for the response that carries a
// refusal of Any command or Copy, so the person sees why nothing happened.
func TestNewRuleOtherStartsFoldOpensOnlyForAnError(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	open := func(fold string) bool {
		return regexp.MustCompile(`^<details[^>]*\sopen[\s>=]`).MatchString(fold)
	}
	_, body := e.do(t, "GET", "/policy/rules/new", "admin", nil)
	if f := newRuleFold(t, body); open(f) || strings.Contains(f, "autofocus") {
		t.Errorf("a plain visit starts with the fold closed and nothing focused:\n%.200s", f)
	}
	r, body := e.do(t, "GET", "/policy/rules/new?command=Status0", "admin", nil)
	f := newRuleFold(t, body)
	if r.StatusCode != 422 || !open(f) || !strings.Contains(f, `id="err-any-command"`) {
		t.Errorf("a refused command opens the fold and shows its reason inside (%d):\n%.300s", r.StatusCode, f)
	}
	// The fold sits below a full-width card of templates; focus brings the refused field (and its reason)
	// into view, so the person does not see a page that reloaded with nothing changed.
	if !inputHasAutofocus(f, "any-command") || inputHasAutofocus(f, "copy-command") {
		t.Errorf("a refused command focuses its own field, and only that one:\n%.300s", f)
	}
	r, body = e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Status0"}})
	f = newRuleFold(t, body)
	if r.StatusCode != 422 || !open(f) || !strings.Contains(f, `id="err-copy"`) {
		t.Errorf("a refused copy opens the fold and shows its reason inside (%d):\n%.300s", r.StatusCode, f)
	}
	if !inputHasAutofocus(f, "copy-command") || inputHasAutofocus(f, "any-command") {
		t.Errorf("a refused copy focuses its own field, and only that one:\n%.300s", f)
	}
	_, body = e.do(t, "GET", "/policy/rules/new?q=time", "admin", nil)
	if f := newRuleFold(t, body); open(f) {
		t.Errorf("a template search leaves the fold closed:\n%.200s", f)
	}
}

// Why: a person chooses a template by what it does for them; the command is the detail (A5-022). The
// benefit line comes right after the name and before the command, on the New rule page and in the empty
// state of the overview alike, and both show the same line, the template's Hint.
func TestTemplateCardsLeadWithTheBenefit(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	_, page := e.do(t, "GET", "/policy/rules/new", "admin", nil)
	e2, _, _ := rulesEnv(t, "")
	_, empty := e2.do(t, "GET", "/policy", "admin", nil)
	for name, body := range map[string]string{"New rule page": page, "empty overview": empty} {
		cards := regexp.MustCompile(`(?s)<a class="pol-tpl[^"]*"[^>]*>.*?</a>`).FindAllString(body, -1)
		if len(cards) == 0 {
			t.Fatalf("%s: no template cards", name)
		}
		for _, c := range cards {
			b, kv := strings.Index(c, "pol-tpl-benefit"), strings.Index(c, "pol-tpl-kv")
			if b < 0 || kv < 0 || b > kv || strings.Index(c, "pol-tpl-name") > b {
				t.Errorf("%s: a card is name, benefit, then command:\n%s", name, c)
			}
		}
	}
	for _, tp := range policyTemplates("") {
		if !strings.Contains(page, ">"+html.EscapeString(tp.Hint)+"<") {
			t.Errorf("template %s: the card shows its Hint %q", tp.ID, tp.Hint)
		}
	}
}

// Why: the template search must work without JavaScript (the server filters on ?q=).
func TestRuleNewSearchFiltersTheTemplates(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	_, body := e.do(t, "GET", "/policy/rules/new?q=timezone", "admin", nil)
	if !strings.Contains(body, "?template=timezone") || strings.Contains(body, "?template=telemetry") {
		t.Errorf("q=timezone must keep only the timezone template:\n%s", body)
	}
	_, none := e.do(t, "GET", "/policy/rules/new?q=zzzz", "admin", nil)
	if !strings.Contains(none, "No template matches") {
		t.Error("an empty search says so")
	}
}

// Why: a command that must never be sent to a device is refused with its reason before
// anything else, on both entry points, and the device is not asked.
func TestRuleNewRefusesCommandsWithTheReasonAndSendsNothing(t *testing.T) {
	rp := defaultRP()
	e, mem := ruleEnvWith(t, rp)
	for _, cmd := range []string{"Status0", "Password1", "Restart"} {
		r, body := e.do(t, "GET", "/policy/rules/new?command="+cmd, "admin", nil)
		if r.StatusCode != 422 || !strings.Contains(body, `role="alert"`) {
			t.Errorf("any command %s: %d", cmd, r.StatusCode)
		}
		r, body = e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {cmd}})
		if r.StatusCode != 422 || !strings.Contains(body, `id="err-copy"`) {
			t.Errorf("copy %s: %d\n%s", cmd, r.StatusCode, body)
		}
	}
	if len(rp.reads) != 0 {
		t.Errorf("a refused command reached ReadValue (a device read): %v", rp.reads)
	}
	if len(mem.vs) != 0 {
		t.Error("nothing is stored")
	}
}

// Why: Copy from a device proposes the device's own value as the expected value and says where
// it came from; a refusal of ReadValue (credentials, no answer) shows its reason and no draft.
func TestRuleCopyOpensADraftWithTheValueAndItsSource(t *testing.T) {
	rp := defaultRP()
	rp.readVal, rp.readSrc = "+01:00", ValueSource{Kind: "live", At: time.Now()}
	e, mem := ruleEnvWith(t, rp)
	r, body := e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}})
	if r.StatusCode != 200 {
		t.Fatalf("copy = %d\n%s", r.StatusCode, body)
	}
	for _, w := range []string{`value="+01:00"`, "Copied from kitchen · read live now", `name="origin" value="copy:1"`} {
		if !strings.Contains(body, w) {
			t.Errorf("draft lacks %q", w)
		}
	}
	rp.readSrc = ValueSource{Kind: "backup", At: time.Date(2026, 10, 28, 9, 0, 0, 0, time.Local)}
	_, body = e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}})
	if !strings.Contains(body, "Copied from kitchen · backup <time data-ts=\"month-day\" datetime=") {
		t.Errorf("a backup value says it is one:\n%s", body)
	}
	rp.readErr = &ValueRefusedError{Reason: "the value contains credentials; enter it by hand"}
	r, body = e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"MqttHost"}})
	if r.StatusCode != 422 || !strings.Contains(body, "The value contains credentials; enter it by hand.") {
		t.Errorf("refusal: %d\n%s", r.StatusCode, body)
	}
	rp.readErr = errors.New("the device did not answer")
	if r, _ := e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}}); r.StatusCode != 422 {
		t.Errorf("no answer = %d, want 422", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"99"}, "command": {"Timezone"}}); r.StatusCode != 404 {
		t.Errorf("unknown device = %d, want 404", r.StatusCode)
	}
	if len(mem.vs) != 0 {
		t.Error("nothing is stored")
	}
}

// Why: a firmware URL fits one chip family; copying OtaUrl from an ESP8266 must not propose it
// for the whole fleet (other commands default to all devices).
func TestRuleCopyOtaUrlDefaultsToTheSourceChipFamily(t *testing.T) {
	rp := defaultRP()
	rp.readVal, rp.readSrc = "http://ota.example/tasmota.bin", ValueSource{Kind: "live", At: time.Now()}
	e, _ := ruleEnvWith(t, rp)
	_, body := e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"OtaUrl"}})
	if !strings.Contains(body, `name="family" value="esp8266" checked`) || !strings.Contains(body, "OtaUrl = http://ota.example/tasmota.bin · ESP8266") {
		t.Errorf("OtaUrl copied from an ESP8266 applies to that family:\n%s", body)
	}
	rp.readVal = "+01:00"
	_, body = e.do(t, "POST", "/policy/rules/new/copy", "admin", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}})
	if !strings.Contains(body, "All devices") {
		t.Errorf("another command applies to all devices:\n%s", body)
	}
}

// Why: two admins editing at once. A save made on an old version must not overwrite the newer
// rules; the person sees the rule as it is now, with the reason.
func TestRulePageStaleVersionShowsTheRuleWithABanner(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	f := ruleForm(url.Values{"name": {"Late edit"}, "version": {"0"}})
	f.Set("id", id)
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 409 || !strings.Contains(body, "Nothing was saved. The rules were changed by someone else") {
		t.Fatalf("stale save: %d\n%s", r.StatusCode, body)
	}
	if !strings.Contains(body, "Flash wear") || strings.Contains(body, "Late edit") {
		t.Error("the page shows the saved rule, not the refused draft")
	}
	if len(mem.vs) != 1 {
		t.Errorf("stale save stored a version: %d", len(mem.vs))
	}
}

// Why: a refused draft opens again with the problem at its field and the person's input kept.
func TestRulePageInvalidDraftShowsTheProblemAtTheField(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	f := ruleForm(url.Values{"name": {"Edited"}, "command": {"Status0"}, "version": {"1"}})
	f.Set("id", id)
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 422 || !strings.Contains(body, `id="err-command"`) || !strings.Contains(body, `value="Edited"`) {
		t.Errorf("status %d\n%s", r.StatusCode, body)
	}
	if len(mem.vs) != 1 {
		t.Error("nothing is stored")
	}
}

// Why: a rule is named by its id only. The position field of the old editor is gone: a form that
// still sends it is refused (a position names whatever rule sits there now), and so is a bad origin.
func TestRuleSaveRefusesTheOldIdxField(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	f := ruleForm(url.Values{"version": {"1"}, "idx": {"0"}})
	f.Set("id", id)
	if r, _ := e.do(t, "POST", "/policy/rules/save", "admin", f); r.StatusCode != 400 {
		t.Errorf("id and idx = %d, want 400", r.StatusCode)
	}
	f = ruleForm(url.Values{"version": {"1"}, "origin": {"javascript:x"}})
	f.Set("id", id)
	if r, _ := e.do(t, "POST", "/policy/rules/save", "admin", f); r.StatusCode != 400 {
		t.Errorf("bad origin = %d, want 400", r.StatusCode)
	}
}

// Why: the devices card re-draws from the draft while it is edited, without a device read and
// without storing anything: that is what makes "updates as you edit" safe.
func TestRulePreviewJudgesTheDraftFromCachedValuesOnly(t *testing.T) {
	rp := defaultRP()
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	f := ruleForm(url.Values{"want": {"1"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	f.Set("id", id)
	rp.live, rp.reads = 0, nil
	r, body := e.do(t, "POST", "/policy/rules/preview?show=deviate", "admin", f, "HX-Request", "true")
	if r.StatusCode != 200 || !strings.Contains(body, `id="rule-devices"`) {
		t.Fatalf("preview: %d\n%s", r.StatusCode, body)
	}
	// the draft expects 1: attic (0) now deviates, kitchen (1) matches
	if !strings.Contains(body, "attic") || strings.Contains(body, "kitchen") {
		t.Errorf("filter deviate with the draft want=1 lists attic only:\n%s", body)
	}
	if rp.live != 0 || len(rp.reads) != 0 {
		t.Errorf("preview talked to devices: live=%d reads=%v", rp.live, rp.reads)
	}
	if len(mem.vs) != 1 {
		t.Error("preview stored a version")
	}
	// an incomplete draft says what is missing instead of failing
	f.Set("want", "")
	_, body = e.do(t, "POST", "/policy/rules/preview", "admin", f, "HX-Request", "true")
	if !strings.Contains(body, "Enter a command and an expected value") {
		t.Errorf("incomplete draft:\n%s", body)
	}
}

// Why: Check now is the fleet's live check; the rule page asks for it and comes back to itself
// so the numbers it shows are the fresh ones. Operators may run it (as on the policy page).
func TestRuleCheckNowRunsTheLiveCheckAndComesBack(t *testing.T) {
	rp := defaultRP()
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, nil)
	rp.live = 0
	for _, role := range []string{"operator", "admin"} {
		r, _ := e.do(t, "POST", "/policy/live", role, url.Values{"csrf": {"tok"}, "rule": {id}})
		if r.StatusCode != 303 || r.Header.Get("Location") != "/tf/policy/rules/"+id+"?ok=checked" {
			t.Errorf("%s: %d %q", role, r.StatusCode, r.Header.Get("Location"))
		}
	}
	if rp.live != 2 {
		t.Errorf("live checks = %d, want 2", rp.live)
	}
	if r, _ := e.do(t, "POST", "/policy/live", "admin", url.Values{"csrf": {"tok"}, "rule": {"bad id"}}); r.StatusCode != 400 {
		t.Errorf("bad rule = %d, want 400", r.StatusCode)
	}
	_, body := e.do(t, "GET", "/policy/rules/"+id+"?ok=checked", "operator", nil)
	if !strings.Contains(body, "Live check finished") {
		t.Error("the page confirms the check")
	}
}

// Why: a disabled rule is not checked, so Check now is off and says why; the numbers still show
// what it would judge, marked as such.
func TestRulePageDisabledRuleChecksNothing(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	r, body := e.do(t, "POST", "/policy/rules/disable", "admin", url.Values{"csrf": {"tok"}, "version": {"1"}, "id": {id}, "back": {"rule"}})
	if r.StatusCode != 303 || r.Header.Get("Location") != "/tf/policy/rules/"+id+"?ok=disabled" {
		t.Fatalf("disable with back=rule: %d %q\n%s", r.StatusCode, r.Header.Get("Location"), body)
	}
	_, body = e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	for _, w := range []string{"Disabled", `disabled aria-describedby="chk-why"`, "Not checked while the rule is disabled", "if it were enabled", ">Enable<"} {
		if !strings.Contains(body, w) {
			t.Errorf("disabled rule page lacks %q", w)
		}
	}
}

// Why: operators look but never change: the page is the rule as read-only rows, with Check now
// as the only action, and the admin-only routes answer 403.
func TestRulePageOperatorIsReadOnly(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, nil)
	r, body := e.do(t, "GET", "/policy/rules/"+id, "operator", nil)
	if r.StatusCode != 200 {
		t.Fatalf("status %d", r.StatusCode)
	}
	for _, bad := range []string{`name="want"`, `name="command"`, "/policy/rules/save", "/policy/rules/delete", "/policy/rules/duplicate", "/policy/rules/disable", "Delete…", "Save rule", "hx-post"} {
		if strings.Contains(body, bad) {
			t.Errorf("operator page renders a write control: %q", bad)
		}
	}
	for _, w := range []string{"Check now", "Flash wear", "SaveData"} {
		if !strings.Contains(body, w) {
			t.Errorf("operator page lacks %q", w)
		}
	}
	for _, p := range []string{"/policy/rules/new", "/policy/rules/new?template=telemetry"} {
		if r, _ := e.do(t, "GET", p, "operator", nil); r.StatusCode != 403 {
			t.Errorf("GET %s as operator = %d, want 403", p, r.StatusCode)
		}
	}
	if r, _ := e.do(t, "POST", "/policy/rules/new/copy", "operator", url.Values{"csrf": {"tok"}, "device": {"1"}, "command": {"Timezone"}}); r.StatusCode != 403 {
		t.Errorf("copy as operator = %d, want 403", r.StatusCode)
	}
}

// Why: a rule that applies to no device, and a fleet without devices, are different situations
// and must not both show an empty table.
func TestRulePageEmptyStates(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {"esp32c3"}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if !strings.Contains(body, "This rule applies to no device") {
		t.Errorf("a rule for a chip family nobody has:\n%s", section(t, body, "dc-devs"))
	}
	empty := &rulePolicy{}
	e2, mem2, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = &noDevices{rulePolicy: empty} })
	id2 := ruleSeed(t, e2, mem2, nil)
	_, body = e2.do(t, "GET", "/policy/rules/"+id2, "admin", nil)
	if !strings.Contains(body, "No devices yet") {
		t.Errorf("a fleet without devices:\n%s", section(t, body, "dc-devs"))
	}
}

type noDevices struct{ *rulePolicy }

func (n *noDevices) Evaluate(_ context.Context, rules []policy.Rule) (PolicyReport, error) {
	return PolicyReport{Rules: rules}, nil
}

// Why: a refused save of a new rule must not lose where the draft came from, or the default
// change note ("from template: X") silently disappears on the retry.
func TestRuleNewRefusedSaveKeepsTheOrigin(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	f := ruleForm(url.Values{"command": {"Status0"}, "origin": {"template:telemetry"}})
	f.Set("id", "new")
	f.Set("version", "0")
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 422 || !strings.Contains(body, `name="origin" value="template:telemetry"`) {
		t.Errorf("status %d, origin lost:\n%s", r.StatusCode, body)
	}
}

// Why: a rate-limited live check ran nothing new; saying "finished" would pass old numbers off
// as fresh ones.
func TestRuleCheckNowSaysWhenTheCheckWasRateLimited(t *testing.T) {
	rp := defaultRP()
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, nil)
	rp.limited = true
	r, _ := e.do(t, "POST", "/policy/live", "admin", url.Values{"csrf": {"tok"}, "rule": {id}})
	if r.Header.Get("Location") != "/tf/policy/rules/"+id+"?ok=throttled" {
		t.Fatalf("location %q", r.Header.Get("Location"))
	}
	_, body := e.do(t, "GET", "/policy/rules/"+id+"?ok=throttled", "admin", nil)
	if !strings.Contains(body, "Live check rate-limited, try again in a moment") {
		t.Error("the page says the check was rate-limited")
	}
}

// Why: a new rule exists only in the form; a stale save must show the typed draft again (on the
// current version) instead of throwing it away.
func TestRuleNewStaleSaveKeepsTheTypedDraft(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	ruleSeed(t, e, mem, nil)
	f := ruleForm(url.Values{"name": {"Typed by hand"}, "command": {"TelePeriod"}, "want": {"60"}})
	f.Set("id", "new")
	f.Set("version", "0")
	r, body := e.do(t, "POST", "/policy/rules/save", "admin", f)
	if r.StatusCode != 409 || !strings.Contains(body, "The rules were changed by someone else") {
		t.Fatalf("status %d", r.StatusCode)
	}
	for _, w := range []string{`value="Typed by hand"`, `value="60"`, `name="version" value="1"`} {
		if !strings.Contains(body, w) {
			t.Errorf("stale draft lacks %q", w)
		}
	}
	if len(mem.vs) != 1 {
		t.Error("nothing is stored")
	}
}

// Why: Cancel ends the editor. The rule page always shows the editor to admins, so a Cancel
// that pointed at the rule page itself only reloaded it, and a draft's Cancel led to the
// template picker; both now go back to the policy overview, where the user came from.
func TestRuleEditorCancelGoesBackToTheOverview(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	for _, p := range []string{"/policy/rules/" + id, "/policy/rules/new?template=telemetry"} {
		_, body := e.do(t, "GET", p, "admin", nil)
		if !strings.Contains(body, `href="/tf/policy">Cancel</a>`) {
			t.Errorf("%s: Cancel does not lead to the overview", p)
		}
	}
}

// Why: Save ends the editor like Cancel does (product owner, 2026-10-30): the overview says which
// rule was saved and marks its row, so its compliance bar is the first thing the user sees.
func TestRuleSaveLandsOnTheOverviewWithTheRuleMarked(t *testing.T) {
	e, mem := ruleEnvWith(t, defaultRP())
	id := ruleSeed(t, e, mem, url.Values{"name": {"Flash wear"}})
	_, body := e.do(t, "GET", "/policy?ok=saved&rule="+id, "admin", nil)
	if !strings.Contains(body, "Rule “Flash wear” saved") {
		t.Error("the flash does not name the saved rule")
	}
	if strings.Count(body, `class="is-saved"`) != 1 {
		t.Error("the saved rule's row is not marked exactly once")
	}
	_, body = e.do(t, "GET", "/policy?ok=saved&rule=rnope", "admin", nil)
	if !strings.Contains(body, "Rule saved") || strings.Contains(body, `class="is-saved"`) {
		t.Error("an unknown rule id must fall back to the plain flash and mark nothing")
	}
}

// Why (#558): on the rule page a device on safeboot or minimal firmware is not judged for a reason
// nobody can fix by backing up or waiting for a read, and the row must say which firmware it is.
func TestRulePageNamesTheFirmwareOfANotJudgedDevice(t *testing.T) {
	rp := defaultRP()
	rp.variant = map[model.DeviceID]string{3: "safeboot"}
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	if !strings.Contains(body, "runs safeboot firmware; checked again about once an hour") || strings.Contains(body, "no backup yet") {
		t.Errorf("the shed row must name the firmware instead of waiting for a backup:\n%s", section(t, body, "dc-devs"))
	}
}

// Why (#512): the rule pages must work without JavaScript, and a person must not lose the rule
// they are writing. "Show all" under the devices card of an unsaved draft used to be a link to
// /policy/rules/new?all=1, which dropped the draft and answered a plain-text 400.
func TestRuleDraftShowAllWithoutJavaScriptKeepsTheDraftAndListsEveryDevice(t *testing.T) {
	rp := defaultRP()
	rp.more = ruleRows
	e, mem := ruleEnvWith(t, rp)
	f := ruleForm(url.Values{"name": {"My unsaved draft"}, "want": {"7"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, card := e.do(t, "POST", "/policy/rules/preview", "admin", f, "HX-Request", "true") // the card as the draft's page shows it
	// the control is a submit button of the rule form, not a link to a GET that cannot carry the draft
	btn := between(card, `<button type="submit" class="btn btn-link" form="rule-form"`, "</button>")
	action := between(btn, `formaction="`, `"`)
	if action == "" || !strings.Contains(btn, "Show all ") || strings.Contains(card, "new?all=1") {
		t.Fatalf("draft Show all is not a form submit button:\n%.2000s", card)
	}
	action = strings.ReplaceAll(strings.TrimPrefix(action, "/tf"), "&amp;", "&")
	r, body := e.do(t, "POST", action, "admin", f) // no HX-Request header: a browser without JavaScript
	if r.StatusCode != 200 || !strings.Contains(body, "<html") {
		t.Fatalf("show all without htmx: %d, want the whole page:\n%.2000s", r.StatusCode, body)
	}
	if !strings.Contains(body, `value="My unsaved draft"`) || !strings.Contains(body, `value="7"`) {
		t.Errorf("the draft was lost:\n%.2000s", body)
	}
	if want := rp.more + 3; strings.Count(body, `href="/tf/devices/`) < want {
		t.Errorf("show all lists %d device links, want at least %d", strings.Count(body, `href="/tf/devices/`), want)
	}
	if strings.Contains(body, "Show all ") {
		t.Error("everything is listed: the Show all control must be gone")
	}
	if len(mem.vs) != 0 {
		t.Error("show all stored a version")
	}
}

// Why (#660): the form's own previews (the change that blurring a field fires, the debounced input) carry no
// ?all=1, so a late one put the short list back over "Show all". The card of the whole list therefore carries a
// field in the form that says so, and such a preview keeps the whole list. A filter chip still sets its own list.
func TestRuleDraftPreviewKeepsShowAll(t *testing.T) {
	rp := defaultRP()
	rp.more = ruleRows
	e, _ := ruleEnvWith(t, rp)
	base := url.Values{"want": {"7"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}}
	links := func(path string, f url.Values) (int, string) {
		_, body := e.do(t, "POST", path, "admin", ruleForm(f), "HX-Request", "true")
		return strings.Count(body, `href="/tf/devices/`), body
	}
	short, body := links("/policy/rules/preview", base)
	if short > ruleRows || strings.Contains(body, `name="show_all"`) {
		t.Fatalf("the short list lists %d devices or already carries show_all", short)
	}
	all, body := links("/policy/rules/preview?show=all&all=1", base)
	if all <= short || !strings.Contains(body, `name="show_all" value="1" form="rule-form"`) {
		t.Fatalf("Show all: %d device links (short list %d), field missing:\n%.1500s", all, short, body)
	}
	withField := url.Values{"show_all": {"1"}}
	for k, v := range base {
		withField[k] = v
	}
	if n, _ := links("/policy/rules/preview", withField); n != all {
		t.Errorf("a form preview after Show all lists %d devices, want all %d", n, all)
	}
	if n, _ := links("/policy/rules/preview?show=all", withField); n > ruleRows {
		t.Errorf("a filter chip lists %d devices, want its own short list", n)
	}
}

// Why (#512): Go error text never reaches the browser; an unknown query field on the New rule
// page gets the error page, not a bare text/plain answer.
func TestRuleNewUnknownQueryFieldAnswersWithTheErrorPage(t *testing.T) {
	e, _ := ruleEnvWith(t, defaultRP())
	for _, p := range []string{"/policy/rules/new?all=1", "/policy/rules/duplicate?x=1"} {
		r, body := e.do(t, "GET", p, "admin", nil)
		if strings.Contains(body, "unknown form field") || !strings.Contains(r.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "<html") {
			t.Errorf("%s: %d %q, want the HTML error page:\n%s", p, r.StatusCode, r.Header.Get("Content-Type"), body)
		}
	}
}

// Why (#512 review): without JavaScript, Show all draws the draft again from the posted form. A draft
// whose Enabled switch is off (a duplicate of a disabled rule starts so) must stay off, or the next
// Save switches the rule on although nobody asked for it.
func TestRuleDraftShowAllWithoutJavaScriptKeepsTheEnabledSwitch(t *testing.T) {
	rp := defaultRP()
	rp.more = ruleRows
	e, mem := ruleEnvWith(t, rp)
	for _, c := range []struct {
		state []string
		on    bool
	}{
		{[]string{"disabled"}, false},           // the box is not ticked: only the hidden field is sent
		{[]string{"disabled", "enabled"}, true}, // ticked: the last one wins
	} {
		f := ruleForm(url.Values{"want": {"7"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "state": c.state})
		r, body := e.do(t, "POST", "/policy/rules/preview?show=all&all=1", "admin", f) // no HX-Request: a browser without JavaScript
		if r.StatusCode != 200 || !strings.Contains(body, "<html") {
			t.Fatalf("state %v: %d, want the whole page", c.state, r.StatusCode)
		}
		if on := strings.Contains(between(body, `type="checkbox" role="switch" name="state" value="enabled"`, ">"), "checked"); on != c.on {
			t.Errorf("state %v: the Enabled switch is on=%v after Show all, want %v", c.state, on, c.on)
		}
		// a switched-off draft still shows what it would judge: every device, nothing left to show
		if n := strings.Count(body, `href="/tf/devices/`); n < rp.more+3 || strings.Contains(body, "Show all ") {
			t.Errorf("state %v: %d device links (want at least %d), Show all left: %v", c.state, n, rp.more+3, strings.Contains(body, "Show all "))
		}
	}
	if len(mem.vs) != 0 {
		t.Error("show all stored a version")
	}
}

// Why (#512 review): a draft drawn again (Show all without JavaScript, a refused save) must still say
// where it came from and that nothing is saved yet; the form carries only the origin.
func TestRuleDraftRedrawnKeepsItsSourceLine(t *testing.T) {
	rp := defaultRP()
	rp.more = ruleRows
	e, _ := ruleEnvWith(t, rp)
	for origin, want := range map[string]string{
		"template:timezone": "Started from the template “Local timezone”. Nothing is saved until you press Save rule.",
		"command":           "A new rule for SaveData. Nothing is saved until you press Save rule.",
	} {
		f := ruleForm(url.Values{"want": {"7"}, "origin": {origin}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
		_, body := e.do(t, "POST", "/policy/rules/preview?show=all&all=1", "admin", f) // Show all, no HX-Request
		if !strings.Contains(body, want) {
			t.Errorf("%s: Show all lost the source line %q", origin, want)
		}
		f.Set("want", "") // a refused save: the expected value is missing
		_, body = e.do(t, "POST", "/policy/rules/save", "admin", f)
		if !strings.Contains(body, want) {
			t.Errorf("%s: a refused save lost the source line %q", origin, want)
		}
	}
}

// Why (#1086): the rule page counted its devices three ways without saying which: the Applies to tile 56, the
// scope line 56 and the Devices card's "All" chip 59, because the card also lists the devices a higher rule
// judges instead. The reader saw 56 and 59 for the same rule and could not tell which to trust. The numbers
// now come from one tally and add up: In scope = Applies to + covered by a higher rule, and the tile, the
// scope line and the chip say which they are.
func TestRulePageDeviceCountsComeFromOneTallyAndAddUp(t *testing.T) {
	rp := defaultRP() // kitchen and shed are ESP8266, attic is ESP32
	rp.values = map[model.DeviceID]map[string]string{1: {"savedata": "0"}, 2: {"savedata": "1"}, 3: {"savedata": "0"}}
	e, mem := ruleEnvWith(t, rp)
	ruleSeed(t, e, mem, url.Values{"name": {"ESP8266 first"}, "family": {"esp8266"}, "tag": {}, "tags_extra": {""}, "except": {}, "want": {"0"}})
	id := ruleSeed(t, e, mem, url.Values{"name": {"Everyone"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "want": {"0"}})
	_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
	// the second rule applies to the ESP32 attic only: the two ESP8266 devices are judged by the rule above it
	if v := tileValue(t, body, "applies"); !strings.HasPrefix(v, "1 | ") || !strings.Contains(v, "2 covered by a higher rule") {
		t.Errorf("Applies to tile = %q, want 1 and the 2 covered devices named", v)
	}
	scope := sliceBetween(body, `id="scope-summary"`, "</span>")
	if !strings.Contains(scope, "applies to 1 of 3 devices") || !strings.Contains(scope, "2 covered by a higher rule") {
		t.Errorf("the scope line must give the tile's number and what it is out of:\n%s", scope)
	}
	devs := section(t, body, "dc-devs")
	if !strings.Contains(squash(devs), `<span class="chip-l">In scope</span><span class="chip-n">3</span>`) || strings.Contains(devs, ">All<") {
		t.Errorf("the chip counts what it lists (1 applies + 2 covered) and says so:\n%s", devs)
	}
}

// Why (#1240): the Source cell of a device that could not be judged must name the real reason. It said
// "no backup yet" for a device that has backups but whose backup cannot answer the setting, which sent the
// user to debug a backup job that was fine; and it never said that the device is offline.
func TestRuleSourceNamesWhyADeviceIsNotJudged(t *testing.T) {
	rp := &rulePolicy{backed: map[model.DeviceID]bool{2: true}} // attic has a backup, kitchen and shed have none
	e, mem := ruleEnvWith(t, rp)
	id := ruleSeed(t, e, mem, url.Values{"command": {"SetOption55"}, "want": {"1"}, "family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	rows := func() map[string]string {
		_, body := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
		devs := section(t, body, "dc-devs")
		out := map[string]string{}
		for _, n := range []string{"kitchen", "attic", "shed"} {
			out[n] = sliceBetween(devs, n, "</tr>")
		}
		return out
	}
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOffline}
	e.health[3] = model.Health{DeviceID: 3, State: model.HealthOffline}
	got := rows()
	for name, want := range map[string]string{"kitchen": "no backup yet", "attic": "offline · not in backup", "shed": "offline · no backup yet"} {
		if !strings.Contains(got[name], want) {
			t.Errorf("%s: Source cell lacks %q:\n%s", name, want, got[name])
		}
	}
	if strings.Contains(got["attic"], "no backup yet") || strings.Contains(got["kitchen"], "offline") {
		t.Errorf("a device with a backup is not \"no backup yet\", an online one is not offline:\nattic: %s\nkitchen: %s", got["attic"], got["kitchen"])
	}
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOnline}
	if row := rows()["attic"]; !strings.Contains(row, "not in backup") || strings.Contains(row, "offline") {
		t.Errorf("online again: the cell says only the backup reason:\n%s", row)
	}
}

// fixRuleEnv saves the rule "SaveData = 0" at the given level through the rule page's own form and returns a fleet
// in which kitchen deviates (read live just now), attic deviates too but is known from a backup only, and shed has no
// value. The policy service answers Make compliant's report for the saved rule, as the real one does.
func fixRuleEnv(t *testing.T, severity string) (e *env, id string, fix *fakeFix) {
	t.Helper()
	rp := fixFleet()
	fix = &fakeFix{}
	e, mem, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = rp; d.PolicyFix = fix })
	id = ruleSeed(t, e, mem, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {severity}})
	rp.repRules = []policy.Rule{{ID: id, Command: "SaveData", Want: "0", Severity: severity}}
	return e, id, fix
}

// fixFleet is the fleet of fixRuleEnv: kitchen deviates (read live), attic deviates (backup only), shed has no value.
func fixFleet() *rulePolicy {
	now := time.Now()
	return &rulePolicy{
		values: map[model.DeviceID]map[string]string{1: {"savedata": "1"}, 2: {"savedata": "1"}},
		prov: map[model.DeviceID]map[string]ValueSource{
			1: {"savedata": {Kind: "live", At: now.Add(-2 * time.Minute)}},
			2: {"savedata": {Kind: "backup", At: now.Add(-48 * time.Hour)}},
		},
	}
}

// pickBox finds the Make compliant box of one pair on the rule page.
func pickBox(body, pair string) string {
	return regexp.MustCompile(`<input type="checkbox"[^>]*name="pick" value="` + regexp.QuoteMeta(pair) + `"[^>]*>`).FindString(body)
}

// Why (#1241): the rule page is where a person looks at one rule's deviations; the fix flow lived only on the Deviating
// tab, which covers every rule at once and is easy to miss. An Advisory rule is a hint, so its rows start unticked
// (nothing is written unless the person ticks it), a Required rule's rows start ticked, and a device that was not read
// live has no box: the plan would never write a value that may be stale.
func TestRuleDeviateViewOffersMakeCompliant(t *testing.T) {
	for _, tc := range []struct {
		severity string
		checked  bool
		count    string
	}{{"info", false, "(0 selected)"}, {"warn", true, "(1 selected)"}} {
		e, id, _ := fixRuleEnv(t, tc.severity)
		r, body := e.do(t, "GET", "/policy/rules/"+id+"?show=deviate", "admin", nil)
		if r.StatusCode != 200 {
			t.Fatalf("%s: status %d", tc.severity, r.StatusCode)
		}
		devs := section(t, body, "dc-devs")
		if !strings.Contains(devs, `id="dev-pick"`) || !strings.Contains(devs, `action="/tf/policy/fix"`) {
			t.Fatalf("%s: the Deviate view posts the picks to /policy/fix:\n%s", tc.severity, devs)
		}
		for _, w := range []string{`name="csrf"`, `name="from" value="rule"`, `name="rule" value="` + id + `"`, "data-pick-all", "Make compliant", tc.count} {
			if !strings.Contains(devs, w) {
				t.Errorf("%s: the card lacks %q:\n%s", tc.severity, w, devs)
			}
		}
		box := pickBox(devs, "1:"+id)
		if box == "" || strings.Contains(box, "checked") != tc.checked {
			t.Errorf("%s: kitchen's box = %q, ticked want %v", tc.severity, box, tc.checked)
		}
		if pickBox(devs, "2:"+id) != "" {
			t.Errorf("%s: attic is known from a backup only, it gets no box:\n%s", tc.severity, devs)
		}
		if !strings.Contains(devs, "attic") {
			t.Errorf("%s: attic still deviates and stays listed", tc.severity)
		}
	}
}

// Why (#1241): the boxes are a write path, so they exist only where the plan can be built from what the page shows:
// an admin, a saved and enabled rule, the Deviate view, and the card showing the rule as saved. A card that shows a
// changed or unsaved draft, a disabled rule or another view would offer to fix devices against a rule the fix flow
// does not know (it plans from the saved, enabled rules). A rule whose deviating devices were all read from a backup
// gets no form at all: a button that can never do anything is worse than none.
func TestRulePageOffersNoBoxesWhereThePlanCannotBeBuilt(t *testing.T) {
	e, id, _ := fixRuleEnv(t, "info")
	same := ruleForm(url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"info"}})
	same.Set("id", id)
	changed := ruleForm(url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"warn"}}) // saved: Advisory
	changed.Set("id", id)
	off := ruleForm(url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"info"}, "state": {"disabled"}})
	off.Set("id", id)
	refused := ruleForm(url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"info"}, "change_note": {strings.Repeat("x", 201)}, "version": {"1"}})
	refused.Set("id", id)
	fresh := ruleForm(url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}, "severity": {"info"}})
	fresh.Set("id", "new")
	// a draft of its own: with the saved rule on the same command it would be covered by that rule and judge nothing
	eNew, _, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = fixFleet(); d.PolicyFix = &fakeFix{} })

	// the unchanged form is the saved rule: the JavaScript chip click (a swap of the card) keeps the boxes
	_, body := e.do(t, "POST", "/policy/rules/preview?show=deviate", "admin", same, "HX-Request", "true")
	if pickBox(body, "1:"+id) == "" || !strings.Contains(body, `id="dev-pick"`) {
		t.Errorf("a preview of the form as saved keeps the boxes:\n%s", body)
	}

	for name, tc := range map[string]struct {
		env                *env
		method, path, role string
		form               url.Values
		hx                 bool
	}{
		"an operator":                   {e, "GET", "/policy/rules/" + id + "?show=deviate", "operator", nil, false},
		"the In scope view":             {e, "GET", "/policy/rules/" + id, "admin", nil, false},
		"a preview of a changed form":   {e, "POST", "/policy/rules/preview?show=deviate", "admin", changed, true},
		"a preview with the rule off":   {e, "POST", "/policy/rules/preview?show=deviate", "admin", off, true},
		"a changed form redrawn no JS":  {e, "POST", "/policy/rules/preview?show=deviate", "admin", changed, false},
		"a refused save":                {e, "POST", "/policy/rules/save?show=deviate", "admin", refused, false},
		"a preview of a new rule":       {eNew, "POST", "/policy/rules/preview?show=deviate", "admin", fresh, true},
		"a new rule redrawn without JS": {eNew, "POST", "/policy/rules/preview?show=deviate", "admin", fresh, false},
	} {
		hdr := []string{}
		if tc.hx {
			hdr = []string{"HX-Request", "true"}
		}
		_, body := tc.env.do(t, tc.method, tc.path, tc.role, tc.form, hdr...)
		if !strings.Contains(body, "kitchen") {
			t.Errorf("%s: the card should list the deviating kitchen, or the check proves nothing:\n%s", name, body)
		}
		if strings.Contains(body, `id="dev-pick"`) || strings.Contains(body, `name="pick"`) || strings.Contains(body, "data-pick-label") {
			t.Errorf("%s: no boxes expected:\n%s", name, body)
		}
	}
	// the In scope and Not judged views of an admin on the saved rule list rows but offer no boxes
	_, body = e.do(t, "GET", "/policy/rules/"+id+"?show=unknown", "admin", nil)
	if strings.Contains(body, `name="pick"`) {
		t.Errorf("the Not judged view has no boxes:\n%s", body)
	}

	// a disabled rule: the fix flow plans from enabled rules only
	if r, out := e.do(t, "POST", "/policy/rules/disable", "admin", url.Values{"csrf": {"tok"}, "version": {"1"}, "id": {id}, "back": {"rule"}}); r.StatusCode != 303 {
		t.Fatalf("disable: %d\n%s", r.StatusCode, out)
	}
	_, body = e.do(t, "GET", "/policy/rules/"+id+"?show=deviate", "admin", nil)
	if strings.Contains(body, `id="dev-pick"`) || strings.Contains(body, `name="pick"`) {
		t.Errorf("a disabled rule has no boxes:\n%s", body)
	}

	// nothing read live: no form, not an empty one
	now := time.Now()
	rp := &rulePolicy{
		values: map[model.DeviceID]map[string]string{2: {"savedata": "1"}},
		prov:   map[model.DeviceID]map[string]ValueSource{2: {"savedata": {Kind: "backup", At: now.Add(-48 * time.Hour)}}},
	}
	e2, mem2, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = rp; d.PolicyFix = &fakeFix{} })
	id2 := ruleSeed(t, e2, mem2, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body = e2.do(t, "GET", "/policy/rules/"+id2+"?show=deviate", "admin", nil)
	if !strings.Contains(body, "attic") || strings.Contains(body, `id="dev-pick"`) || strings.Contains(body, "data-pick-label") {
		t.Errorf("only a backup knows the deviation: the device is listed, with no form and no button:\n%s", section(t, body, "dc-devs"))
	}

	// the fix service is the switch: without it the flow does not exist
	e3, mem3, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = defaultRP() })
	id3 := ruleSeed(t, e3, mem3, url.Values{"family": {}, "tag": {}, "tags_extra": {""}, "except": {}})
	_, body = e3.do(t, "GET", "/policy/rules/"+id3+"?show=deviate", "admin", nil)
	if strings.Contains(body, `id="dev-pick"`) || strings.Contains(body, "data-pick-label") {
		t.Errorf("without the fix service there is no Make compliant:\n%s", body)
	}
}

var pickValRe = regexp.MustCompile(`name="pick" value="([^"]+)"`)

// Why (#1241): the rule page is a second way into the one fix flow, not a second fix flow. What it posts must plan
// exactly what the same rows on the Deviating tab plan (same commands, same digest), or the two entry points could
// drift into writing different things for the same click.
func TestRulePagePicksBuildTheDeviatingTabPlan(t *testing.T) {
	e, id, fix := fixRuleEnv(t, "warn")
	_, rulePage := e.do(t, "GET", "/policy/rules/"+id+"?show=deviate", "admin", nil)
	_, tab := e.do(t, "GET", "/policy/deviations", "admin", nil)
	fromRule, fromTab := pickValRe.FindStringSubmatch(section(t, rulePage, "dc-devs")), pickValRe.FindStringSubmatch(tab)
	if fromRule == nil {
		t.Fatalf("the rule page carries no pick:\n%s", section(t, rulePage, "dc-devs"))
	}
	if fromTab == nil || fromRule[1] != fromTab[1] {
		t.Fatalf("the rule page and the tab name the same deviation: %v vs %v", fromRule, fromTab)
	}
	plan := func(form url.Values) (digest string) {
		form.Set("csrf", "tok")
		r, body := e.do(t, "POST", "/policy/fix", "admin", form)
		if r.StatusCode != 200 || !strings.Contains(body, cmdHTML("SaveData 0")) {
			t.Fatalf("plan: %d\n%s", r.StatusCode, body)
		}
		return digestRe.FindStringSubmatch(body)[1]
	}
	if a, b := plan(url.Values{"pick": {fromRule[1]}, "from": {"rule"}, "rule": {id}}), plan(url.Values{"pick": {fromTab[1]}}); a != b {
		t.Errorf("the plans differ: %s vs %s", a, b)
	}
	// and it applies as the same transaction
	m := digestRe.FindStringSubmatch(func() string {
		_, b := e.do(t, "POST", "/policy/fix", "admin", url.Values{"csrf": {"tok"}, "pick": {fromRule[1]}, "from": {"rule"}, "rule": {id}})
		return b
	}())
	if r, out := e.do(t, "POST", "/policy/fix/apply", "admin", url.Values{"csrf": {"tok"}, "digest": {m[1]}, "pick": {fromRule[1]}, "from": {"rule"}, "rule": {id}}); r.StatusCode != 303 {
		t.Fatalf("apply: %d\n%s", r.StatusCode, out)
	}
	if len(fix.reqs) != 1 || fix.reqs[0].DeviceID != 1 || strings.Join(fix.reqs[0].Commands, "|") != "SaveData 0" {
		t.Errorf("submitted %+v", fix.reqs)
	}
}
