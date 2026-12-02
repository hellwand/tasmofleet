package web

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/store"
)

// tileValue is the big number of the tile data-tile=key.
func tileValue(t *testing.T, body, key string) string {
	t.Helper()
	m := regexp.MustCompile(`data-tile="` + key + `"><div class="itile-l">[^<]*</div><div class="itile-v[^"]*">([^<]*)</div><div class="itile-s">([^<]*)</div>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no tile %q in\n%s", key, body)
	}
	return m[1] + " | " + m[2]
}

// sumLine is the text of the summary line under the Policy title ("2 of 5 compliant · 3 deviating · 1 not
// judged"), with the tags and the whitespace between them taken out. It fails the test when the page has none
// or more than one: one line, from one FleetTally.
func sumLine(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<p class="pol-sum-line" data-sum>(.*?)</p>`).FindAllStringSubmatch(body, -1)
	if len(m) != 1 {
		t.Fatalf("%d summary lines, want exactly 1 in\n%s", len(m), body)
	}
	return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(m[0][1], "")), " ")
}

// tabBadge is the number on the tab named label in the tab row of the policy pages.
func tabBadge(t *testing.T, body, label string) string {
	t.Helper()
	m := regexp.MustCompile(`class="utab"[^>]*>` + regexp.QuoteMeta(label) + ` <span class="bdg t-accent">(\d+)</span>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no badge on the tab %q in\n%s", label, body)
	}
	return m[1]
}

// fleetReport is five devices under three rules, chosen so that every tile rule of D3 has a
// device that would be counted wrongly by a naive count:
//
//	alpha   matches everything
//	bravo   deviates from the Required rule
//	charlie deviates only from the Advisory rule (still compliant: a hint is not a breach)
//	delta   cannot be judged for the Required rule (not compliant, not deviating: not judged)
//	echo    deviates from the Advisory rule and cannot be judged for the Required one (it
//	        deviates, so it is not "not judged")
//
// The third rule is disabled and has no outcomes.
func fleetReport() PolicyReport {
	rules := []policy.Rule{
		{ID: "r1", Name: "OtaUrl for ESP8266", Command: "OtaUrl", Want: "http://fw/x.bin"},
		{ID: "r2", Name: "Local timezone", Command: "Timezone", Want: "99", Severity: policy.SeverityInfo},
		{ID: "r3", Name: "Telemetry every 5 minutes", Command: "TelePeriod", Want: "300", Severity: policy.SeverityInfo, Disabled: true},
	}
	o := func(dev int, idx int, k policy.OutcomeKind) policy.Outcome {
		return policy.Outcome{DeviceID: model.DeviceID(dev), RuleIndex: idx, RuleID: rules[idx].ID, Kind: k}
	}
	return PolicyReport{
		Rules:   rules,
		Devices: []model.Device{{ID: 1, Name: "alpha"}, {ID: 2, Name: "bravo"}, {ID: 3, Name: "charlie"}, {ID: 4, Name: "delta"}, {ID: 5, Name: "echo"}},
		Outcomes: []policy.Outcome{
			o(1, 0, policy.OutcomeMatch), o(2, 0, policy.OutcomeDeviate), o(3, 0, policy.OutcomeMatch), o(4, 0, policy.OutcomeUnknown), o(5, 0, policy.OutcomeUnknown),
			o(1, 1, policy.OutcomeMatch), o(2, 1, policy.OutcomeMatch), o(3, 1, policy.OutcomeDeviate), o(4, 1, policy.OutcomeMatch), o(5, 1, policy.OutcomeDeviate),
		},
	}
}

// Why (#1086): the counts decide what an admin fixes first, so each follows its definition and not the
// obvious count: a device with only an Advisory deviation is still compliant, an unjudged device
// is not, and a device that deviates is never also "not judged". A disabled rule is not counted.
// They are one sentence under the title (the four tiles took 400 px of a phone and the Rules count
// repeated the tab badge), on Rules and on Deviating devices alike, and the number the line gives
// for the deviating devices is the one on the Deviating tab.
func TestPolicyOverviewSummaryFollowsTheDefinitions(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: fleetReport()} })
	for _, path := range []string{"/policy", "/policy/deviations"} {
		_, body := e.do(t, "GET", path, "operator", nil)
		if got, want := sumLine(t, body), "2 of 5 compliant · 3 deviating · 1 not judged"; got != want {
			t.Errorf("%s: summary = %q, want %q", path, got, want)
		}
		if got := tabBadge(t, body, "Deviating devices"); got != "3" {
			t.Errorf("%s: the Deviating tab says %s, the line 3: the page must not disagree with itself", path, got)
		}
		for _, bad := range []string{`class="itiles"`, `data-tile="rules"`, `data-tile="compliant"`, `data-tile="unjudged"`} {
			if strings.Contains(body, bad) {
				t.Errorf("%s still draws %s: the count tiles are the summary line now", path, bad)
			}
		}
		if n := strings.Count(body, `class="pol-sum"`); n != 1 {
			t.Errorf("%s: %d summary blocks, want 1", path, n)
		}
	}
	_, body := e.do(t, "GET", "/policy", "operator", nil)
	if got := tabBadge(t, body, "Rules"); got != "3" {
		t.Errorf("the Rules count lives in the tab badge: %s, want 3", got)
	}
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3", len(rows))
	}
	for i, want := range []string{"2\u00a0of\u00a05\u00a0meet\u00a0it · 1\u00a0deviates · 2\u00a0not\u00a0judged", "3\u00a0of\u00a05\u00a0meet\u00a0it · 2\u00a0deviate", "not checked while disabled"} {
		if !strings.Contains(rows[i], want) {
			t.Errorf("row %d lacks %q:\n%s", i, want, rows[i])
		}
	}
	// #1071: the state is said in words (the Disabled badge, "not checked while disabled"); a row at half
	// opacity dropped its text to 2.6 against the AA bar of 4.5.
	if !strings.Contains(rows[2], ">Disabled<") || strings.Contains(rows[0], ">Disabled<") || strings.Contains(rows[2], "health-bar") {
		t.Error("only the disabled rule says Disabled, and it draws no bar")
	}
	for i, row := range rows {
		if strings.Contains(row, "is-dim") {
			t.Errorf("row %d is dimmed: opacity on text is what #1071 removed", i)
		}
	}
	if !strings.Contains(rows[0], `aria-label="2 match, 1 deviate, 2 not judged"`) {
		t.Errorf("the bar says its numbers:\n%s", rows[0])
	}
}

// Why: the banner is the shortcut to Make compliant; it must name only devices that break a
// Required rule (charlie only has a hint) and say which rule.
func TestPolicyOverviewBannerNamesRequiredDeviationsOnly(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: fleetReport()} })
	_, body := e.do(t, "GET", "/policy", "operator", nil)
	if !strings.Contains(body, `1 device deviates from a required rule: bravo (OtaUrl for ESP8266)`) {
		t.Errorf("banner:\n%s", body)
	}
	if strings.Contains(body, "rule: charlie") || strings.Contains(body, "echo (") {
		t.Error("advisory deviations do not make the banner")
	}
	rep := fleetReport()
	rep.Outcomes = rep.Outcomes[5:] // only the Advisory rule has outcomes
	e = setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: rep} })
	if _, body = e.do(t, "GET", "/policy", "operator", nil); strings.Contains(body, "deviates from a required rule") {
		t.Error("no Required deviation, no banner")
	}
}

// Why: old bookmarks (?edit=2, ?new=1) are not redirected (no compatibility shims), but they must
// not turn the overview into an error either: unknown parameters are ignored and the overview
// renders. An unreadable ?v= is ignored too.
func TestPolicyOverviewIgnoresUnknownParameters(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: fleetReport()} })
	for _, q := range []string{"?edit=2", "?edit=x", "?new=1", "?v=abc", "?v=-4", "?foo=bar&show=all"} {
		r, body := e.do(t, "GET", "/policy"+q, "operator", nil)
		if r.StatusCode != 200 || !strings.Contains(body, `class="pol-sum"`) || strings.Contains(body, `name="command"`) {
			t.Errorf("GET /policy%s = %d, want the overview", q, r.StatusCode)
		}
	}
}

// Why: Move up and Move down are how the order changes on a phone and without JavaScript, so
// they sit in the row menu, name the rule by id, and the first rule has no Up, the last no Down.
func TestPolicyOverviewMoveEntriesWorkWithoutJavaScript(t *testing.T) {
	e, mem, _ := rulesEnv(t, "")
	threeRules(t, e)
	ids := ruleIDs(t, mem)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) != 3 {
		t.Fatalf("%d rows", len(rows))
	}
	if strings.Contains(rows[0], `value="up"`) || !strings.Contains(rows[0], `value="down"`) ||
		!strings.Contains(rows[1], `value="up"`) || !strings.Contains(rows[1], `value="down"`) ||
		!strings.Contains(rows[2], `value="up"`) || strings.Contains(rows[2], `value="down"`) {
		t.Error("the first rule cannot move up, the last cannot move down")
	}
	if !strings.Contains(rows[1], `name="id" value="`+ids[1]+`"`) {
		t.Error("the move form must name the rule by id")
	}
}

// Why (#1138): a row that is draggable all over starts a drag from its link, its text and its menu, and a keyboard or
// screen-reader user has no handle to reach. The handle is the one drag source and a real control with the rule's name,
// so a screen reader says what it moves; the row itself is not draggable and no cell of it is hidden from assistive
// technology.
func TestPolicyOverviewHandleIsANamedControlAndTheOnlyDragSource(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	threeRules(t, e)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) != 3 {
		t.Fatalf("%d rows", len(rows))
	}
	rowTag := regexp.MustCompile(`<tr [^>]*>`).FindString(rows[1])
	if strings.Contains(rowTag, "draggable") {
		t.Errorf("the row must not be draggable, only its handle: %s", rowTag)
	}
	if strings.Contains(rows[1], `<td aria-hidden`) {
		t.Error("no cell of the row may be hidden from a screen reader (the handle is a control)")
	}
	grip := regexp.MustCompile(`<summary[^>]*drag-handle[^>]*>`).FindString(rows[1])
	if !strings.Contains(grip, `aria-label="Move B"`) || !strings.Contains(grip, `draggable="true"`) {
		t.Errorf("the handle is a summary named after the rule and draggable, got %q", grip)
	}
	if !strings.Contains(rows[1], "⋮⋮") {
		t.Error("the handle shows the grip glyph")
	}
	if got := strings.Count(rows[1], `draggable="true"`); got != 1 {
		t.Errorf("%d drag sources in a row, want the handle only", got)
	}
}

// Why (#1138): the handle opens Move up / Move down; with one rule there is nothing to move, so no control that opens an
// empty menu (and no grip to drag a rule above nothing). The cell stays so the row keeps the table's column count.
func TestPolicyOverviewLoneRuleHasNoHandle(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	saveRule(t, e, url.Values{"name": {"Only"}, "version": {"0"}})
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	if strings.Contains(body, "drag-handle") || strings.Contains(body, "⋮⋮") || strings.Contains(body, "Move Only") {
		t.Error("a lone rule gets no drag handle")
	}
	row := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindString(body)
	if got, want := strings.Count(row, "<td"), 7; got != want {
		t.Errorf("%d cells in the lone rule's row, want %d (handle cell kept for the column count)", got, want)
	}
}

// Why (#1138): the visible text of Move up / Move down is the short form, but several rows each carry one, so a screen
// reader (or a voice-control list) must be told which rule a button moves. The accessible name names the rule, in the
// handle's menu and in the row menu alike.
func TestPolicyOverviewMoveEntriesNameTheirRule(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	threeRules(t, e)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) != 3 {
		t.Fatalf("%d rows", len(rows))
	}
	if got := strings.Count(rows[1], `aria-label="Move up: B"`); got != 2 {
		t.Errorf("Move up: B appears %d times in row B (handle menu and row menu), want 2", got)
	}
	if got := strings.Count(rows[1], `aria-label="Move down: B"`); got != 2 {
		t.Errorf("Move down: B appears %d times in row B, want 2", got)
	}
	if !regexp.MustCompile(`aria-label="Move up: B"[^>]*>Move up</button>`).MatchString(rows[1]) {
		t.Error("the visible text stays Move up")
	}
	if strings.Contains(rows[0], `Move up: A`) || strings.Contains(rows[2], `Move down: C`) {
		t.Error("the first rule has no Move up, the last no Move down")
	}
}

// Why (#1138): the hint tells an admin the two ways to reorder. The drag half is dropped below 45rem (CSS), because the
// handle is hidden there; the sentence the phone keeps must still say how to reorder.
func TestPolicyOverviewHintNamesTheMenuAndTheHandle(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	threeRules(t, e)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	for _, want := range []string{"The higher rule wins when rules overlap. Reorder with Move up / Move down in the row menu", `<span class="pol-drag-hint">, or drag the handle</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("hint lacks %q", want)
		}
	}
	if strings.Contains(body, "Drag ⋮⋮") {
		t.Error("the old hint names a grip that is hidden on a phone")
	}
}

// validOnlyPolicy reports on the rules that validate (A = r1, C = r3), as the app does: the broken
// stored rule (r2) never reaches the evaluation.
type validOnlyPolicy struct{ noEval }

func (validOnlyPolicy) Report(context.Context, string, bool) (PolicyReport, error) {
	rules := []policy.Rule{{ID: "r1", Name: "A", Command: "SaveData", Want: "0"}, {ID: "r3", Name: "C", Command: "Timezone", Want: "99"}}
	return PolicyReport{
		Rules:   rules,
		Devices: []model.Device{{ID: 1, Name: "alpha"}, {ID: 2, Name: "bravo"}},
		Outcomes: []policy.Outcome{
			{DeviceID: 1, RuleIndex: 0, RuleID: "r1", Kind: policy.OutcomeMatch}, {DeviceID: 2, RuleIndex: 0, RuleID: "r1", Kind: policy.OutcomeMatch},
			{DeviceID: 1, RuleIndex: 1, RuleID: "r3", Kind: policy.OutcomeMatch}, {DeviceID: 2, RuleIndex: 1, RuleID: "r3", Kind: policy.OutcomeDeviate},
		},
	}, nil
}

// Why: one bad rule must not make the fleet look compliant. A legacy list holds PowerOnState = 7
// (the editor's value check refuses it) between two valid rules. The overview flags that row and
// counts the valid rules only; the pages of the valid rules still show their numbers instead of
// refusing because "another saved rule is invalid".
func TestPolicyOverviewOneBrokenRuleDoesNotHideTheOthers(t *testing.T) {
	e, mem, _ := rulesEnvDeps(t, func(d *Deps) { d.Policy = validOnlyPolicy{} })
	mem.vs = append(mem.vs, store.PolicyRuleVersion{ID: 1, Actor: "old",
		Rules: `[{"name":"A","command":"SaveData","want":"0"},{"name":"Broken","command":"PowerOnState","want":"7"},{"name":"C","command":"Timezone","want":"99"}]`})
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	if got := sumLine(t, body); !strings.HasPrefix(got, "1 of 2 compliant") {
		t.Errorf("summary = %q: bravo deviates from C", got)
	}
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) != 3 || !strings.Contains(rows[1], "invalid: ") || strings.Contains(rows[1], "health-bar") ||
		!strings.Contains(rows[0], "2\u00a0of\u00a02\u00a0meet\u00a0it") || !strings.Contains(rows[2], "1\u00a0of\u00a02\u00a0meets\u00a0it · 1\u00a0deviates") {
		t.Fatalf("rows (the broken one flagged, the others counted):\n%s", strings.Join(rows, "\n---\n"))
	}
	for _, id := range []string{"r1", "r3"} {
		_, page := e.do(t, "GET", "/policy/rules/"+id, "admin", nil)
		if strings.Contains(page, "Another saved rule is invalid") || !strings.Contains(page, `data-tile="applies"`) {
			t.Errorf("rule page %s must still judge its devices:\n%s", id, page)
		}
		if v := tileValue(t, page, "applies"); strings.HasPrefix(v, "–") {
			t.Errorf("rule page %s shows no numbers: %q", id, v)
		}
	}
	_, page := e.do(t, "GET", "/policy/rules/r2", "admin", nil)
	if !strings.Contains(page, "one of 0, 1, 2, 3, 4, 5") {
		t.Errorf("the broken rule's own page says why:\n%s", page)
	}
}

// Why (#1094): a screen reader that lands in the rule table has no heading to go by (the page names the
// list "Rules" only in an aria-label of the card), so the table carries its own caption, and every header
// cell says it heads a column (scope=col). The table is an ordered list, not a registry table: it must not
// carry data-table, which would put it under the Columns chooser and the column resizer. The drag script
// and the order form still find the body by the same attributes.
func TestPolicyRuleTableHasCaptionAndColumnScope(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	threeRules(t, e)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	i := strings.Index(body, `<table`)
	if i < 0 {
		t.Fatal("no table on the policy page")
	}
	tbl := body[i : i+strings.Index(body[i:], "</table>")]
	if !strings.Contains(tbl, `<caption class="sr-only">Policy rules, highest first</caption>`) {
		t.Errorf("the rule table has no caption:\n%.400s", tbl)
	}
	if first := tbl[strings.Index(tbl, ">")+1:]; !strings.HasPrefix(first, "<caption") {
		t.Errorf("the caption must be the first child of the table: %.200s", first)
	}
	head := tbl[strings.Index(tbl, "<thead"):strings.Index(tbl, "</thead>")]
	if n, cols := len(regexp.MustCompile(`<th\b`).FindAllString(head, -1)), strings.Count(head, `<th scope="col"`); n != cols || n != 7 {
		t.Errorf("%d header cells, %d with scope=col, want 7 of 7:\n%s", n, cols, head)
	}
	if strings.Contains(tbl, "data-table") {
		t.Error("the ordered rule list has no column registry entry: no data-table")
	}
	if tb := regexp.MustCompile(`<tbody[^>]*>`).FindString(tbl); !strings.Contains(tb, ` data-rule-list`) || !strings.Contains(tb, `data-order-form="rule-order"`) {
		t.Errorf("the drag script finds the rule list by data-rule-list and its form by data-order-form: %s", tb)
	}
}

// Why (#1137, A5-003): a bare "?" in the compliance cell asks the reader to know what it stands for. The count of
// devices the check could not judge is said in words, and the cell reads as one sentence that the bar's
// accessible name repeats, so a screen reader hears it once. The parts are joined by no-break spaces: the fixed
// 230 px column wraps the sentence under the bar, and it must break between the parts, never inside "2 not judged".
func TestComplianceTextSaysNotJudgedInWords(t *testing.T) {
	for _, c := range []struct {
		t    policy.RuleTally
		want string
	}{
		{policy.RuleTally{Match: 48, Deviate: 2, Unknown: 6}, "48\u00a0of\u00a056\u00a0meet\u00a0it · 2\u00a0deviate · 6\u00a0not\u00a0judged"},
		{policy.RuleTally{Match: 3, Deviate: 2}, "3\u00a0of\u00a05\u00a0meet\u00a0it · 2\u00a0deviate"},
		{policy.RuleTally{Match: 1, Deviate: 1, Unknown: 3}, "1\u00a0of\u00a05\u00a0meets\u00a0it · 1\u00a0deviates · 3\u00a0not\u00a0judged"},
		{policy.RuleTally{Match: 4}, "4\u00a0of\u00a04\u00a0meet\u00a0it"},
		{policy.RuleTally{Match: 0, Unknown: 2}, "0\u00a0of\u00a02\u00a0meet\u00a0it · 2\u00a0not\u00a0judged"},
	} {
		got := complianceText(c.t)
		if got != c.want {
			t.Errorf("complianceText(%+v) = %q, want %q", c.t, got, c.want)
		}
		if strings.Contains(got, "?") {
			t.Errorf("%q still has a bare question mark", got)
		}
	}
}

// Why (#1137, A5-003): the bar is a picture. Its wrapper is the one element a screen reader names, with the same
// sentence the cell prints; role=img is what makes the name count (a label on a plain div is ignored) and keeps the
// SVG and the text under it from being read a second time.
func TestRuleRowBarNamedByTheSentence(t *testing.T) {
	e := setupWith(t, func(d *Deps) { d.Policy = &fakePolicy{rep: fleetReport()} })
	_, body := e.do(t, "GET", "/policy", "operator", nil)
	rows := regexp.MustCompile(`(?s)<tr class[^>]*>.*?</tr>`).FindAllString(body, -1)
	if len(rows) < 1 {
		t.Fatalf("no rows:\n%s", body)
	}
	if !strings.Contains(rows[0], `<div role="img" aria-label="`+"2\u00a0of\u00a05\u00a0meet\u00a0it · 1\u00a0deviates · 2\u00a0not\u00a0judged"+`">`) {
		t.Errorf("the bar's wrapper is not an image named by the sentence:\n%s", rows[0])
	}
}

// Why (#1137, A5-004, A5-005): the empty page lost its tab row and grew Import and Export buttons next to two New rule
// buttons. The tab row is the way to Import / export, so it is always drawn, and the empty card's New rule is the one
// primary action of the page (the dashboard's rule, #1109). A viewer sees the tabs and no way to add.
func TestEmptyPolicyPageKeepsTabsAndOneNewRule(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	newRule := `href="/tf/policy/rules/new">New rule<`
	for _, path := range []string{"/policy", "/policy/deviations", "/policy/history"} {
		_, body := e.do(t, "GET", path, "admin", nil)
		if !strings.Contains(body, `aria-label="Policy views"`) {
			t.Errorf("%s: the empty page has no tab row", path)
		}
		for _, bad := range []string{">Export<", "Import…"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: the empty page still has %q in the header: Import / export is a tab", path, bad)
			}
		}
		if n := strings.Count(body, newRule); n != 1 {
			t.Errorf("%s: %d New rule buttons, want exactly one", path, n)
		}
	}
	_, body := e.do(t, "GET", "/policy", "operator", nil)
	if !strings.Contains(body, `aria-label="Policy views"`) || strings.Contains(body, "New rule") || strings.Contains(body, "Import…") {
		t.Errorf("a viewer sees the tabs and no way to add:\n%s", body)
	}
}

// Why (#1137, A5-005): the page header's New rule is hidden only while the page's own empty card draws it. With
// rules, the header keeps it: it is the only way to add one.
func TestPolicyHeaderKeepsNewRuleWhenThereAreRules(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	saveRule(t, e, nil)
	_, body := e.do(t, "GET", "/policy", "admin", nil)
	if n := strings.Count(body, `href="/tf/policy/rules/new">New rule<`); n != 1 {
		t.Errorf("%d New rule buttons with rules, want the header's one", n)
	}
}

// Why (#1137, A5-009): the deviation banner is the urgent message of the page. Under the table it came after a screen of
// rows; it stands above the table, under the tabs.
func TestRequiredAlertStandsAboveRuleTable(t *testing.T) {
	e := fixEnv(t, &fakeFix{}, nil)
	_, page := e.do(t, "GET", "/policy", "admin", nil)
	alert, table := strings.Index(page, "deviate from a required rule"), strings.Index(page, `id="rules"`)
	tabs := strings.Index(page, `aria-label="Policy views"`)
	if alert < 0 || table < 0 || tabs < 0 {
		t.Fatalf("alert %d, table %d, tabs %d:\n%s", alert, table, tabs, page)
	}
	if tabs >= alert || alert >= table {
		t.Errorf("order: tabs %d, banner %d, table %d; want tabs, banner, table", tabs, alert, table)
	}
}

// Why (#1137, A5-041): the level of a rule is one word everywhere: the column, the editor's group and the read-only
// page say Level; the options are Advisory and Required, and what each means is said under the control, not packed
// into the label of the option.
func TestRuleLevelWording(t *testing.T) {
	e, _, _ := rulesEnv(t, "")
	saveRule(t, e, nil)
	_, list := e.do(t, "GET", "/policy", "operator", nil)
	if !strings.Contains(list, `<th scope="col">Level</th>`) && !strings.Contains(list, ">Level<") {
		t.Errorf("the column is not called Level:\n%s", list)
	}
	if !strings.Contains(list, `data-label="Level"`) || strings.Contains(list, "When it deviates") {
		t.Error("the row's data-label is not Level, or the old name is left")
	}
	_, ed := e.do(t, "GET", "/policy/rules/new?command=SetOption0", "admin", nil)
	for _, want := range []string{`aria-label="Level"`, `>Level</span>`, `<span>Advisory</span>`, `<span>Required</span>`,
		"Advisory: only a hint.", "Required: counted, and preselected in Make compliant.", "Nothing is ever written to devices automatically."} {
		if !strings.Contains(ed, want) {
			t.Errorf("the editor lacks %q", want)
		}
	}
	for _, bad := range []string{"When a device deviates", "hint only", "Advisory ·", "Required ·"} {
		if strings.Contains(ed, bad) {
			t.Errorf("the editor still says %q", bad)
		}
	}
	_, one := e.do(t, "GET", "/policy/rules/"+firstRuleID(t, list), "operator", nil)
	if strings.Contains(one, "When it deviates") || !strings.Contains(one, ">Level<") {
		t.Errorf("the read-only rule page does not say Level:\n%s", one)
	}
}

func firstRuleID(t *testing.T, list string) string {
	t.Helper()
	m := regexp.MustCompile(`href="/tf/policy/rules/([^"/]+)"`).FindStringSubmatch(list)
	if m == nil {
		t.Fatalf("no rule link in\n%s", list)
	}
	return m[1]
}
