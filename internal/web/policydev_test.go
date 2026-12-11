package web

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
)

// devReport: kitchen breaks a Required and an Advisory rule (both read live), attic breaks a
// Required rule only according to an old backup, pantry cannot be judged for OtaUrl (a backup
// decodes it) and cellar for LedState (only a live read tells), shed is fine.
func devReport() PolicyReport {
	rules := []policy.Rule{
		{ID: "r1", Name: "Power after outage", Command: "PowerOnState", Want: "0"},
		{ID: "r2", Name: "Local timezone", Command: "Timezone", Want: "99", Severity: policy.SeverityInfo},
		{ID: "r3", Name: "Firmware server", Command: "OtaUrl", Want: "http://fw/x.bin"},
		{ID: "r4", Name: "Status LED", Command: "LedState", Want: "0"},
	}
	live := ValueSource{Kind: "live", At: time.Now().Add(-6 * time.Minute)}
	o := func(dev, rule int, k policy.OutcomeKind, have string) policy.Outcome {
		return policy.Outcome{DeviceID: model.DeviceID(dev), RuleIndex: rule, RuleID: rules[rule].ID, Kind: k, Have: have}
	}
	dev := func(id int, name string) model.Device {
		return model.Device{ID: model.DeviceID(id), Name: name, Address: "10.0.0." + string(rune('0'+id)), Identity: model.Identity{Family: model.ChipESP8266}}
	}
	rep := PolicyReport{
		Rules:   rules,
		Devices: []model.Device{dev(1, "kitchen"), dev(2, "attic"), dev(3, "pantry"), dev(4, "cellar"), dev(5, "shed")},
		Outcomes: []policy.Outcome{
			o(1, 0, policy.OutcomeDeviate, "3"), o(1, 1, policy.OutcomeDeviate, "1"),
			o(2, 0, policy.OutcomeDeviate, "2"),
			o(3, 2, policy.OutcomeUnknown, ""), o(4, 3, policy.OutcomeUnknown, ""),
			o(5, 0, policy.OutcomeMatch, "0"),
		},
		Provenance: map[model.DeviceID]map[string]ValueSource{
			1: {"poweronstate": live, "timezone": live},
			2: {"poweronstate": {Kind: "backup", At: time.Now().Add(-48 * time.Hour)}},
		},
	}
	for _, out := range rep.Outcomes {
		if out.Kind == policy.OutcomeDeviate || out.Kind == policy.OutcomeUnknown {
			rep.Findings = append(rep.Findings, policy.Finding{DeviceID: out.DeviceID, Rule: rules[out.RuleIndex], RuleIndex: out.RuleIndex,
				Have: out.Have, Severity: rules[out.RuleIndex].Severity, Unknown: out.Kind == policy.OutcomeUnknown})
		}
	}
	return rep
}

func devPage(t *testing.T, who, query string, rep PolicyReport) string {
	t.Helper()
	e := setupWith(t, func(d *Deps) {
		d.Policy = &fakePolicy{rep: rep}
		d.PolicyFix = &fakeFix{}
		d.BackupBatch = &fakeBackupBatch{}
	})
	r, body := e.do(t, "GET", "/policy/deviations"+query, who, nil)
	if r.StatusCode != 200 {
		t.Fatalf("%d\n%s", r.StatusCode, body)
	}
	return body
}

// boxOf is the checkbox of a (device, rule) pair, or "" when the row has none.
func boxOf(body, pair string) string {
	return regexp.MustCompile(`<input type="checkbox" name="pick" value="` + pair + `"[^>]*>`).FindString(body)
}

// Why: the tab is where an admin decides what Make compliant writes. A Required row starts ticked,
// an Advisory row (a hint) never does, and a value known only from an old backup has no box at
// all: it can never be fixed, so offering a box would promise something the plan refuses.
func TestPolicyDeviationsBoxesFollowSeverityAndSource(t *testing.T) {
	body := devPage(t, "admin", "", devReport())
	if b := boxOf(body, "1:r1"); b == "" || !strings.Contains(b, " checked") {
		t.Errorf("Required, live: ticked box expected, got %q", b)
	}
	if b := boxOf(body, "1:r2"); b == "" || strings.Contains(b, " checked") {
		t.Errorf("Advisory, live: unticked box expected, got %q", b)
	}
	if b := boxOf(body, "2:r1"); b != "" {
		t.Errorf("a backup-only value gets no box, got %q", b)
	}
	for _, want := range []string{"only known from a backup, not read live", "Make compliant… (1 selected)", "kitchen", "1 required · 1 advisory"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// Why: policy.js unhides the select-all box only when a row can be ticked. When every deviation
// is known from a backup only (nothing to fix), the page still shows the header cell, but a
// select-all label there is a 28/44 px target that selects nothing and resets at once.
func TestPolicyDeviationsBackupOnlyHasNoSelectAll(t *testing.T) {
	rep := devReport()
	rep.Outcomes = rep.Outcomes[2:3] // attic: Required, backup-only value
	rep.Findings = rep.Findings[2:3]
	body := devPage(t, "admin", "", rep)
	if !strings.Contains(body, `data-dev-group`) || !strings.Contains(body, "attic") {
		t.Fatalf("the backup-only deviation must be listed:\n%s", body)
	}
	if strings.Contains(body, "data-pick-all") {
		t.Error("nothing is pickable: no select-all box")
	}
	if !strings.Contains(body, `<th class="sel"></th>`) {
		t.Error("the empty header cell stays so the columns stay aligned")
	}
	if full := devPage(t, "admin", "", devReport()); !strings.Contains(full, "data-pick-all") {
		t.Error("with a pickable row the select-all box stays")
	}
}

// Why: operators may look, not change devices: no boxes, no Make compliant, no Back up.
func TestPolicyDeviationsOperatorSeesNoActions(t *testing.T) {
	body := devPage(t, "operator", "", devReport())
	for _, bad := range []string{`name="pick"`, "Make compliant", "Back up these", `name="id"`} {
		if strings.Contains(body, bad) {
			t.Errorf("operator page contains %q", bad)
		}
	}
	if !strings.Contains(body, "Run now") || !strings.Contains(body, "Power after outage") {
		t.Error("operators still read the deviations and may run the live check")
	}
}

// Why: a backup can only tell what it decodes. "Back up these N" must hold exactly the devices
// whose unknown setting a backup decodes (OtaUrl), never one that only a live read can answer
// (LedState): a backup would run for nothing and the device would stay unjudged.
func TestPolicyDeviationsBackUpListsOnlyBackupReadableUnknowns(t *testing.T) {
	body := devPage(t, "admin", "", devReport())
	i := strings.Index(body, `id="unjudged"`)
	if i < 0 {
		t.Fatal("no fold of unjudged devices")
	}
	fold := body[i:]
	form := regexp.MustCompile(`(?s)<form[^>]*/devices/bulk/backup".*?</form>`).FindString(fold)
	if form == "" || !strings.Contains(form, `name="id" value="3"`) || strings.Contains(form, `name="id" value="4"`) || !strings.Contains(form, "Back up these 1") {
		t.Errorf("backup form must hold pantry (3) only:\n%s", form)
	}
	if !strings.Contains(fold, "Only a live read tells these") || !strings.Contains(fold, `name="back" value="deviations"`) {
		t.Error("cellar's hint and Run now are missing")
	}
	if strings.Count(fold, "cellar") != 1 || strings.Count(fold, "pantry") != 1 {
		t.Error("each unjudged device is listed once")
	}
}

// Why: the empty state must say so, and the fold of unjudged devices stays even then.
func TestPolicyDeviationsEmptyStateKeepsTheFold(t *testing.T) {
	rep := devReport()
	rep.Outcomes = rep.Outcomes[3:]
	body := devPage(t, "admin", "", rep)
	if !strings.Contains(body, "No device deviates from a rule.") || !strings.Contains(body, "cannot be judged") {
		t.Errorf("empty state:\n%s", body)
	}
	if strings.Contains(body, `id="dev-pick"`) || strings.Contains(body, "Make compliant") {
		t.Error("nothing to pick, no Make compliant")
	}
}

// Why: the filters narrow the table only; the numbers on the chips stay the whole report's.
func TestPolicyDeviationsFilters(t *testing.T) {
	adv := devPage(t, "admin", "?show=advisory", devReport())
	if strings.Contains(adv, "Power after outage") || !strings.Contains(adv, "Local timezone") {
		t.Error("show=advisory lists Advisory rows only")
	}
	if !strings.Contains(squash(adv), `<span class="chip-l">All</span><span class="chip-n">3</span>`) {
		t.Error("the All chip keeps counting every row")
	}
	q := devPage(t, "admin", "?q=attic", devReport())
	if strings.Contains(q, ">kitchen<") || !strings.Contains(q, ">attic<") {
		t.Error("q narrows by device name")
	}
	// #1142: Not judged is a section below the list, no longer a view. An old link ?show=unknown is a value like any
	// other that is not a view: the page shows All (no redirect, no shim).
	unk := devPage(t, "admin", "?show=unknown", devReport())
	if !strings.Contains(unk, `id="deviations"`) || !strings.Contains(unk, "Power after outage") || !strings.Contains(unk, "Local timezone") {
		t.Error("show=unknown is not a view: the table of every deviation is drawn")
	}
	if !regexp.MustCompile(`<a class="chip" href="/tf/policy/deviations" aria-current="page"`).MatchString(unk) {
		t.Error("show=unknown falls back to All: the All chip is the current one")
	}
	if strings.Contains(unk, `name="show"`) {
		t.Error("show=unknown must not be carried on by the filter form")
	}
	if strings.Contains(devPage(t, "admin", "?show=<script>", devReport()), "<script>") {
		t.Error("an unknown show value is ignored")
	}
}

type devFailingPolicy struct{ fakePolicy }

func (devFailingPolicy) Report(context.Context, string, bool) (PolicyReport, error) {
	return PolicyReport{}, errors.New("probe failed")
}

// Why: a failed live check must not look like "no deviations".
func TestPolicyDeviationsFailedReportSaysSo(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &devFailingPolicy{} })
	_, body := e.do(t, "GET", "/policy/deviations", "admin", nil)
	if !strings.Contains(body, "No deviations can be shown") || strings.Contains(body, "No device deviates") {
		t.Errorf("%s", body)
	}
}

// Why: the tab is linked from the shared header on the overview, with the number of deviating devices.
func TestPolicyTabsLinkTheDeviationsTab(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: devReport()} })
	_, body := e.do(t, "GET", "/policy", "operator", nil)
	if !regexp.MustCompile(`href="/tf/policy/deviations">Deviating devices <span class="bdg t-accent">2</span>`).MatchString(body) {
		t.Error("the shared header links the Deviating devices tab with its badge")
	}
}

// Why (#558): a device on safeboot or minimal firmware is not judged because it cannot answer, not
// because nobody looked. "Back up these" or "Run now" would promise something that cannot happen,
// so it gets its own list that names the firmware and says what ends the state.
func TestPolicyDeviationsNamesFirmwareThatCannotBeJudged(t *testing.T) {
	rep := devReport()
	rep.Devices[2].Identity.Variant = "safeboot" // pantry: its OtaUrl would be backup-readable
	rep.Devices[3].Identity.Variant = "minimal"  // cellar
	body := devPage(t, "admin", "", rep)
	fold := body[strings.Index(body, `id="unjudged"`):]
	if !strings.Contains(fold, "run safeboot or minimal firmware") || !strings.Contains(fold, "checked again about once an hour") {
		t.Errorf("the reason is missing:\n%s", fold)
	}
	// the reason is words on the page: a phone has no hover for a title (#1073, #1142)
	text := visibleText(fold)
	for _, c := range []string{"pantry runs safeboot firmware", "cellar runs minimal firmware"} {
		if !strings.Contains(text, c) {
			t.Errorf("the reason is not visible text, missing %q in: %s", c, text)
		}
	}
	if strings.Contains(fold, "Back up these") || strings.Contains(fold, "Run now") {
		t.Error("neither a backup nor a live read can judge these devices")
	}
}

// Why (#558): the grey note of the fold says what is missing. A fold that holds devices on safeboot
// or minimal firmware must not claim "no backup or recent reading" for them, and one without them
// keeps the old note.
func TestPolicyDeviationsUnjudgedNoteNamesFirmware(t *testing.T) {
	note := func(rep PolicyReport) string {
		body := devPage(t, "admin", "", rep)
		m := regexp.MustCompile(`<p class="ucard-sub">([^<]*)</p>`).FindStringSubmatch(body[strings.Index(body, `id="unjudged"`):])
		if m == nil {
			t.Fatal("the Not judged section has no sub line")
		}
		return strings.TrimPrefix(m[1], "2 devices · ")
	}
	if got := note(devReport()); got != "no backup or recent reading" {
		t.Errorf("plain fold: %q", got)
	}
	rep := devReport()
	rep.Devices[2].Identity.Variant, rep.Devices[3].Identity.Variant = "safeboot", "minimal"
	if got := note(rep); got != "safeboot or minimal firmware" {
		t.Errorf("only firmware devices: %q", got)
	}
	rep = devReport()
	rep.Devices[2].Identity.Variant = "safeboot" // cellar still waits for a live read
	if got := note(rep); got != "no backup or recent reading, or safeboot or minimal firmware" {
		t.Errorf("mixed: %q", got)
	}
}

// Why (#1142, A5-026): "Not judged" was a chip with a count that switched the view to an empty table and opened a fold,
// so the devices it counted were never where the chip took you. It is a section below the list now: the devices and
// the reason each cannot be judged are on the page that lists the deviations, and the chips only filter the rows.
func TestPolicyDeviationsNotJudgedIsASectionNotAChip(t *testing.T) {
	body := devPage(t, "admin", "", devReport())
	bar := between(body, `class="pol-dev-bar"`, "</form>")
	if strings.Contains(bar, "Not judged") || strings.Contains(body, "show=unknown") {
		t.Errorf("the chips filter the table: no Not judged chip, no show=unknown link:\n%s", bar)
	}
	i := strings.Index(body, `id="unjudged"`)
	if i < 0 {
		t.Fatal("no Not judged section")
	}
	if strings.Contains(between(body, `class="pol-page"`, `id="unjudged"`), "<details") {
		t.Error("the section is open on the page, not a fold")
	}
	if tableAt := strings.Index(body, `id="deviations"`); tableAt < 0 || tableAt > i {
		t.Error("the section sits below the list")
	}
	sec := visibleText(between(body, `id="unjudged"`, "</section>"))
	for _, want := range []string{"Not judged", "2 devices", "pantry", "cellar", "A backup of these would tell their settings.", "Only a live read tells these"} {
		if !strings.Contains(sec, want) {
			t.Errorf("the section lacks %q: %s", want, sec)
		}
	}
}

// Why (#907, #1142): a host name is one word to the browser, so at 375 px it was cut inside "readinglamp". ui.Soft gives
// it break points at the dots and dashes only. "Device →" sits once on the group header: a row of the same device
// repeated the link, and the long list of rows was a column of the same words.
func TestPolicyDeviationsGroupHeaderBreaksNamesAtDotsAndLinksOnce(t *testing.T) {
	rep := devReport()
	rep.Devices[0].Name = "kitchen-lamp.example.internal"
	body := devPage(t, "admin", "", rep)
	if !strings.Contains(body, "kitchen-<wbr>lamp.<wbr>example.<wbr>internal") {
		t.Errorf("the group header must hold the name with break points at its dashes and dots:\n%s", between(body, `class="pol-grp"`, "</tr>"))
	}
	groups := regexp.MustCompile(`(?s)<tr class="pol-grp">.*?</tr>`).FindAllString(body, -1)
	if len(groups) != 2 {
		t.Fatalf("two devices deviate, got %d group headers", len(groups))
	}
	for _, g := range groups {
		if n := strings.Count(g, "Device →"); n != 1 {
			t.Errorf("the group header links the device once, got %d: %s", n, g)
		}
		if !strings.Contains(g, `class="sr-only"`) {
			t.Errorf("every link says whose device it opens, for a screen reader: %s", g)
		}
	}
	if n := strings.Count(body, "Device →"); n != 2 {
		t.Errorf("Device → once per group (2), not once per row: %d", n)
	}
}

// Why (#1142, A5-028): Expected and Actual were two columns, and on a phone two labelled lines per row. One line says it
// ("0, now 3"), the amber tint is no longer the only thing that marks the actual value, and no cell asks a title for
// what the page must say.
func TestPolicyDeviationsValueReadsOnOneLine(t *testing.T) {
	body := devPage(t, "admin", "", devReport())
	if strings.Contains(body, `data-label="Expected"`) || strings.Contains(body, `data-label="Actual"`) {
		t.Error("Expected and Actual are one cell, not two labelled ones")
	}
	row := between(body, `value="1:r1"`, "</tr>")
	if !strings.Contains(joinedText(row), "0, now 3") {
		t.Errorf("the row reads Expected, now Actual on one line: %s", joinedText(row))
	}
}

// joinedText is html as the words run together on screen: the tags go without a space, so "<b>0</b>, now" reads "0, now".
func joinedText(html string) string {
	return strings.Join(strings.Fields(tagRe.ReplaceAllString(html, "")), " ")
}
