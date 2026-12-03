package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// dialogFormOf reads the fields of the first form of a dialog fragment the way the browser would post them
// when the person presses the verb: hidden inputs, the selected option of each select, and the ticked boxes.
// It is what lets a test run the fragment's own form through the real route, csrf included.
func dialogFormOf(t *testing.T, body string) (action string, form url.Values) {
	t.Helper()
	m := regexp.MustCompile(`<form[^>]*action="([^"]*)"[^>]*>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no form in the dialog: %s", body)
	}
	form = url.Values{}
	for _, in := range regexp.MustCompile(`<input[^>]*type="hidden"[^>]*>`).FindAllString(body, -1) {
		name := regexp.MustCompile(`name="([^"]*)"`).FindStringSubmatch(in)
		val := regexp.MustCompile(`value="([^"]*)"`).FindStringSubmatch(in)
		if name != nil && val != nil {
			form.Add(name[1], val[1])
		}
	}
	for _, sel := range regexp.MustCompile(`(?s)<select[^>]*name="([^"]*)"[^>]*>(.*?)</select>`).FindAllStringSubmatch(body, -1) {
		if o := regexp.MustCompile(`<option value="([^"]*)" selected`).FindStringSubmatch(sel[2]); o != nil {
			form.Set(sel[1], o[1])
		}
	}
	for _, in := range regexp.MustCompile(`<input[^>]*type="checkbox"[^>]*>`).FindAllString(body, -1) {
		name := regexp.MustCompile(`name="([^"]*)"`).FindStringSubmatch(in)
		if name != nil && strings.Contains(in, " checked") && !strings.Contains(in, "disabled") {
			form.Set(name[1], "1")
		}
	}
	return m[1], form
}

// Why (#1145): Restart from the bulk bar was a full scope page plus a second click. The bar now asks the
// server for a dialog (the server alone knows who is skipped, and it holds the token that makes the run
// restart exactly what the dialog showed, #826), so the answer is a fragment, not a page; it names the skipped
// device once, and its own form (csrf and token included) runs through the real run route without a scope page.
func TestBulkRestartDialogCarriesTheSkipNoteOnceAndRunsWithItsToken(t *testing.T) {
	e, _, fb := actionEnv(t)
	resp, body := e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "1", "id", "2", "dialog", "1"), "HX-Request", "true")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dialog: %d %s", resp.StatusCode, body)
	}
	if !strings.HasPrefix(strings.TrimSpace(body), "<dialog") || strings.Contains(body, "<html") || strings.Contains(body, "<main") {
		t.Fatalf("the answer is the dialog alone, not a page: %s", body)
	}
	if n := strings.Count(body, "1 device is skipped: not reachable now."); n != 1 {
		t.Errorf("the skip note stands once, got %d: %s", n, body)
	}
	if strings.Contains(body, "Will be skipped") || strings.Contains(body, "offline or unknown") {
		t.Errorf("the scope page's repeated statements must not come back: %s", body)
	}
	for _, want := range []string{`id="dlg-bulk"`, `data-autoopen`, `<option value="3" selected>`, "Relays switch off for a few seconds", ">Restart 1 device<", `id="dlg-bulk-h"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the dialog lacks %q: %s", want, body)
		}
	}
	if len(fb.reqs) != 0 {
		t.Fatal("opening the dialog must send nothing")
	}

	action, form := dialogFormOf(t, body)
	if action != "/tf/devices/bulk/restart/run" || form.Get("token") == "" || form.Get("csrf") != "tok" || form.Get("parallel") != "3" {
		t.Fatalf("the dialog's form: %s %v", action, form)
	}
	// The same form without its token is the forged run: refused, nothing sent (#826).
	forged := url.Values{}
	for k, v := range form {
		if k != "token" {
			forged[k] = v
		}
	}
	if r, _ := e.do(t, "POST", "/devices/bulk/restart/run", "admin", forged); r.StatusCode != http.StatusConflict || len(fb.reqs) != 0 {
		t.Fatalf("a run without the token must be refused: %d %v", r.StatusCode, fb.reqs)
	}
	r, _ := e.do(t, "POST", "/devices/bulk/restart/run", "admin", form)
	if r.StatusCode != http.StatusSeeOther || len(fb.reqs) != 1 || len(fb.reqs[0]) != 1 || fb.reqs[0][0].DeviceID != 1 || fb.reqs[0][0].Commands[0] != "Restart 1" {
		t.Fatalf("the dialog's own form restarts the online device: %d %v", r.StatusCode, fb.reqs)
	}
	if loc := r.Header.Get("Location"); !strings.HasPrefix(loc, "/tf/devices/bulk/result/") {
		t.Errorf("the run leads straight to the result: %q", loc)
	}
	if r, _ := e.do(t, "POST", "/devices/bulk/restart/run", "admin", form); r.StatusCode != http.StatusConflict || len(fb.reqs) != 1 {
		t.Fatalf("a dialog token works once: %d", r.StatusCode)
	}
}

// Why (#1145): a dialog that finds nothing to run (every selected device is offline) must say so and have no
// token and a disabled verb, like the scope page; and a post without the dialog flag still answers the scope
// page, which is what the bar does without JavaScript.
func TestBulkRestartDialogWithNothingOnlineHasNoToken(t *testing.T) {
	e, _, fb := actionEnv(t)
	resp, body := e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "2", "dialog", "1"), "HX-Request", "true")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, `name="token"`) || !strings.Contains(body, "None of the devices is online.") || !strings.Contains(body, "disabled") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	_, page := e.do(t, "POST", "/devices/bulk/restart", "admin", bulkForm("id", "1"))
	if !strings.Contains(page, "<html") || strings.Contains(page, `data-autoopen`) {
		t.Errorf("without the flag the answer is the scope page: %s", page)
	}
	if len(fb.reqs) != 0 {
		t.Fatal("nothing may be sent")
	}
}

// Why (#1145): the dialog is only the question. A post that carries the dialog flag never switches anything,
// even when it also carries confirm=1 (a stale or forged form), and with or without the htmx header. The dialog's
// own form is what switches: it posts confirm=1 and not the flag, with the options preset (stagger for power on).
func TestBulkPowerDialogNeverSwitchesAndItsOwnFormDoes(t *testing.T) {
	f := &fakeCmd{state: "ON"}
	e := cmdEnv(t, f)
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, Power: map[string]string{"POWER1": "OFF"}}
	e.health[2] = model.Health{DeviceID: 2, State: model.HealthOffline}
	for _, hx := range [][]string{{"HX-Request", "true"}, nil} {
		form := url.Values{"csrf": {"tok"}, "action": {"ON"}, "id": {"1"}, "confirm": {"1"}, "opts": {"1"}, "relay": {"all"}, "dialog": {"1"}}
		if resp, _ := e.do(t, "POST", "/devices/bulk/power", "operator", form, hx...); resp.StatusCode != http.StatusOK || len(f.powers) != 0 {
			t.Fatalf("hx=%v: the dialog flag must switch nothing: %d %v", hx, resp.StatusCode, f.powers)
		}
	}
	resp, body := e.do(t, "POST", "/devices/bulk/power", "operator", url.Values{"csrf": {"tok"}, "action": {"ON"}, "id": {"1", "2"}, "dialog": {"1"}}, "HX-Request", "true")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(body), "<dialog") || strings.Contains(body, "<html") {
		t.Fatalf("dialog: %d %s", resp.StatusCode, body)
	}
	if n := strings.Count(body, "1 device is skipped: not reachable now."); n != 1 || !strings.Contains(body, ">Switch on 1 device<") {
		t.Errorf("skip note once, verb counts the online device: %s", body)
	}
	if len(f.powers) != 0 {
		t.Fatalf("opening the dialog switched: %v", f.powers)
	}
	action, form := dialogFormOf(t, body)
	if action != "/tf/devices/bulk/power" || form.Get("confirm") != "1" || form.Get("dialog") != "" || form.Get("stagger") != "1" || form.Get("action") != "ON" || form.Get("relay") != "all" {
		t.Fatalf("the dialog's form: %s %v", action, form)
	}
	if resp, body := e.do(t, "POST", action[len("/tf"):], "operator", form); resp.StatusCode != http.StatusOK || len(f.powers) != 1 || !strings.Contains(body, "Power on finished") {
		t.Fatalf("the dialog's own form switches: %d %v", resp.StatusCode, f.powers)
	}
}

// Why (#1145): Power is offered to operators, but the shared dialog of the list was drawn only for admins
// (inside the IsAdmin block), so the bar's dialog needs its own place for every role that sees the bar. Each
// role gets the placeholder the answer replaces, and the buttons it may press ask for the dialog.
func TestBulkBarDialogPlaceholderIsDrawnForEveryRoleWithTheBar(t *testing.T) {
	e, _, _ := actionEnv(t)
	for role, restart := range map[string]bool{"admin": true, "operator": false} {
		_, body := e.do(t, "GET", "/devices", role, nil)
		if strings.Count(body, `id="dlg-bulk"`) != 1 {
			t.Errorf("%s: want one dialog#dlg-bulk", role)
		}
		if !strings.Contains(body, `hx-post="/tf/devices/bulk/power"`) {
			t.Errorf("%s: Power on/off must ask the server for the dialog", role)
		}
		if got := strings.Contains(body, `hx-post="/tf/devices/bulk/restart"`); got != restart {
			t.Errorf("%s: Restart offered %v, want %v", role, got, restart)
		}
	}
}

// Why (#1145 A1-034): "Audit log" is an admin page (/audit answers 403 to an operator), and Power is an operator
// action, so the power result must not end on a button that dead-ends. Admins keep the link.
func TestBulkPowerResultOffersTheAuditLogToAdminsOnly(t *testing.T) {
	f := &fakeCmd{state: "ON"}
	e := cmdEnv(t, f)
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, Power: map[string]string{"POWER1": "OFF"}}
	post := func(role string) string {
		_, body := e.do(t, "POST", "/devices/bulk/power", role, url.Values{"csrf": {"tok"}, "action": {"ON"}, "id": {"1"}, "confirm": {"1"}, "relay": {"all"}})
		return body
	}
	if body := post("operator"); !strings.Contains(body, "Power on finished") || strings.Contains(body, `href="/tf/audit`) {
		t.Errorf("the operator's result has no Audit log link: %s", body)
	}
	if body := post("admin"); !strings.Contains(body, `href="/tf/audit"`) {
		t.Errorf("the admin's result keeps the Audit log link: %s", body)
	}
}

// Why (#1145): "Back to devices" leaves the list as it was left (filter, sort), like the crumb of a device page
// does; listback.js finds the link by its marker, so the result pages must carry it.
func TestBulkResultBackLinkKeepsTheListQuery(t *testing.T) {
	f := &fakeCmd{state: "ON"}
	e := cmdEnv(t, f)
	e.health[1] = model.Health{DeviceID: 1, State: model.HealthOnline, Power: map[string]string{"POWER1": "OFF"}}
	_, body := e.do(t, "POST", "/devices/bulk/power", "operator", url.Values{"csrf": {"tok"}, "action": {"ON"}, "id": {"1"}, "confirm": {"1"}, "relay": {"all"}})
	m := regexp.MustCompile(`<a[^>]*>Back to devices</a>`).FindString(body)
	if !strings.Contains(m, `data-keep-query`) || !strings.Contains(m, `href="/tf/devices"`) {
		t.Errorf("Back to devices must be marked for listback.js: %q", m)
	}
}

// Why (#1076 A1-030): the selected count of the bulk bar must be announced when it changes, and the bar is hidden
// at zero, so a live region inside it is unhidden by the first change and not reliably read. The region is a
// persistent element beside the bar, and every action has one accessible name at both widths (the visible text
// may shorten to "Update" on a phone).
func TestBulkBarAnnouncesTheCountAndNamesEveryActionOnce(t *testing.T) {
	e := setupWith(t, func(d *Deps) {
		d.DeviceCmd = &fakeCmd{}
		d.CommandBatch = &fakeBatch{}
		d.BackupBatch = &fakeBackupBatch{}
		d.OTA = &fakeOTA{}
		d.Firmware = &fakeFW{}
	})
	_, body := e.do(t, "GET", "/devices", "admin", nil)
	i := strings.Index(body, `data-bar-live`)
	if i < 0 {
		t.Fatal("no live region for the selected count")
	}
	tag := body[strings.LastIndex(body[:i], "<"):]
	tag = tag[:strings.Index(tag, ">")]
	if !strings.Contains(tag, `aria-live="polite"`) || !strings.Contains(tag, "sr-only") {
		t.Errorf("the count region is polite and visually hidden: %s", tag)
	}
	bar := body[strings.Index(body, `data-bulkbar`):]
	if strings.Contains(bar[:strings.Index(bar, `bulk-sep`)], `data-bar-live`) {
		t.Error("the live region must not sit inside the bar, which is hidden at zero")
	}
	for _, name := range []string{"Update firmware", "Send command"} {
		if !strings.Contains(body, `aria-label="`+name+`"`) {
			t.Errorf("the button %q has no fixed accessible name", name)
		}
	}
}
