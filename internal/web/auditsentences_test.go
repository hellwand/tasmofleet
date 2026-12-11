package web

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// Tests of #1118: the audit log and the user page's Recent activity say what happened in words.

// Why: a Summary cell that reads "create=4 merge=2 rows=8 skip=2" is a dump of internal field names; the
// person reading the log cannot tell what happened. The cell is a sentence or "-", for every action the
// code records (the scan finds them), with realistic details and with details of a shape the page does not
// know (the old fallback printed those as key=value).
func TestAuditSummaryColumnHasNoKeyValue(t *testing.T) {
	keys := loadAuditKeyScan(t).recordedKeys()
	var evs []model.AuditEvent
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	details := []string{
		`{"create":4,"merge":2,"rows":8,"skip":2,"files":{"devices":"d.csv"}}`,
		`{"source":"ota_download","state":"yes","mode":"broker","reason":"x","result":"accepted","user":"ann"}`,
		`{"changes":[{"key":"DEVICE_DEFAULT_PASSWORD","old":"***","new":"***"}]}`,
		`{"unheard_of":"yes","count":3}`,
	}
	// Every key also gets the two shapes #1359 is about: a role and a list of changed field names, as the
	// code records them. Without them the scan never feeds the role or the device words a realistic detail.
	for i, k := range names {
		evs = append(evs,
			model.AuditEvent{ID: int64(3*i + 1), At: at, Actor: "adam", Action: k, Target: "device:1", Result: "ok", Detail: details[i%len(details)]},
			model.AuditEvent{ID: int64(3*i + 2), At: at, Actor: "adam", Action: k, Target: "device:1", Result: "ok", Detail: `{"role":"admin","user":"ann"}`},
			model.AuditEvent{ID: int64(3*i + 3), At: at, Actor: "adam", Action: k, Target: "device:1", Result: "ok", Detail: `{"changed":["full_topic","name","ota_excluded"]}`})
	}
	evs = append(evs, model.AuditEvent{ID: 9000, At: at, Actor: "adam", Action: "thing.unheard_of", Result: "ok", Detail: details[3]})
	e := auditEnvWith(t, evs...)
	kv := regexp.MustCompile(`\b[A-Za-z_]+=[A-Za-z0-9_]`)
	cell := regexp.MustCompile(`data-label="Summary"[^>]*>([^<]*)<`)
	// #1359: "role admin" and "name, full topic" are internal words, not a sentence. A bare role is the
	// word role and one more word; a bare field list has only stored field names as its parts.
	bareRole := regexp.MustCompile(`^role [a-z]+$`)
	fieldNames := map[string]bool{"name": true, "address": true, "port": true, "mac": true, "topic": true,
		"full topic": true, "tags": true, "notes": true, "credentials": true, "ota excluded": true, "mqtt": true}
	bareFieldList := func(s string) bool {
		for _, part := range strings.Split(s, ", ") {
			if !fieldNames[part] {
				return false
			}
		}
		return s != ""
	}
	seen := 0
	for page := 1; page <= (len(evs)+99)/100; page++ {
		_, body := e.do(t, "GET", "/audit?since=all&per=100&page="+strconv.Itoa(page), "admin", nil)
		for _, m := range cell.FindAllStringSubmatch(body, -1) {
			seen++
			if kv.MatchString(m[1]) {
				t.Errorf("a Summary cell shows a key=value dump: %q", m[1])
			}
			if bareRole.MatchString(m[1]) {
				t.Errorf("a Summary cell is a bare role, not a sentence: %q", m[1])
			}
			if bareFieldList(m[1]) {
				t.Errorf("a Summary cell is a bare list of field names, not a sentence: %q", m[1])
			}
		}
	}
	if seen != len(evs) {
		t.Fatalf("the test read %d Summary cells for %d events", seen, len(evs))
	}
}

// Why: the log's wording is the product here. Each sentence is built from the stored detail, names no
// internal key, and a setting is named as the settings page names it (sysconfig.Lookup, one source; except where a Field has a Noun for the summaries, #1698), never
// with its value: a secret setting shows its label only (safety rule 4: nothing the page hides today).
func TestAuditSentencesAreBuiltFromTheDetails(t *testing.T) {
	ev := func(action, result, detail string) model.AuditEvent {
		return model.AuditEvent{Action: action, Target: "x:1", Result: result, Detail: detail}
	}
	cases := []struct {
		name string
		e    model.AuditEvent
		want string
	}{
		{"import", ev("import.tasmoadmin", "ok", `{"rows":30,"created":27,"updated":3,"failed":0,"unprobed":0,"skipped":0,"probe":true}`), "Imported 30 devices: 27 new, 3 updated"},
		{"import one", ev("import.tasmoadmin", "ok", `{"rows":1,"created":1,"updated":0,"failed":0}`), "Imported 1 device: 1 new"},
		{"import with failures", ev("import.tasmoadmin", "ok", `{"rows":5,"created":2,"updated":1,"failed":2,"skipped":1}`), "Imported 3 devices: 2 new, 1 updated, 2 failed, 1 skipped"},
		{"import plan", ev("import.tasmoadmin.plan", "ok", `{"rows":8,"create":4,"merge":2,"skip":2,"files":{"devices":"secret-name.csv"}}`), "Checked 8 devices: 4 new, 2 to merge, 2 skipped"},
		{"setting", ev("sysconfig.update", "ok", `{"changes":[{"key":"DEVICE_DEFAULT_PASSWORD","old":"***","new":"***"}]}`), "Changed setting: Default web password"},
		{"settings", ev("sysconfig.update", "ok", `{"changes":[{"key":"DEVICE_NETWORKS","old":"a","new":"b"},{"key":"DEVICE_DEFAULT_PASSWORD"}]}`), "Changed settings: Device networks, Default web password"},
		{"removed setting keeps its key", ev("sysconfig.update", "ok", `{"changes":[{"key":"OLD_REMOVED_KEY"}]}`), "Changed setting: OLD_REMOVED_KEY"},
		{"reset", ev("sysconfig.reset", "ok", `{"changes":[{"key":"DEVICE_NETWORKS"}]}`), "Changed setting: Device networks"},
		{"reset nothing", ev("sysconfig.reset", "ok", `{"changes":[]}`), ""},
		{"firmware reach yes", ev("device.fwreach", "ok", `{"source":"ota_download","state":"yes"}`), "Device reaches the firmware server"},
		{"firmware reach no", ev("device.fwreach", "ok", `{"source":"probe","state":"no"}`), "Device cannot reach the firmware server"},
		{"mqtt password test", ev("device.mqtt_password_test", "ok", `{"result":"accepted","run":"bulk"}`), "Password accepted"},
		{"mqtt password test refused", ev("device.mqtt_password_test", "failed", `{"result":"refused","run":"device page"}`), "Password refused"},
		{"mqtt password mode", ev("device.mqtt_password", "ok", `{"mode":"broker","was":"","source":"backup"}`), "Uses the broker password · from the backup"},
		{"mqtt password retried", ev("device.mqtt_password", "ok", `{"mode":"own","was":"own","kept":true,"cleared_refused_mark":true}`), "Refused mark cleared, password unchanged"},
		{"mqtt password bulk", ev("device.mqtt_password_bulk", "ok", `{"mode":"broker","applied":[1,2,3],"skipped":[4],"test":false}`), "3 devices · 1 skipped"},
		{"failure that repeats the badge", ev("backup.create", "failed", ""), ""},
		{"refusal that repeats the badge", ev("firmware.delete", "refused", ""), ""},
		{"a key with no sentence", ev("device.name_kept", "ok", `{"device_name":"x","name":"y"}`), ""},
		{"address change shares the device wording", ev("device.address_changed", "ok", `{"address_from":"10.0.0.1","address_to":"10.0.0.2"}`), "10.0.0.1 → 10.0.0.2"},
		{"keep backup", ev("backup.keep", "ok", `{"device":1,"files":3}`), "3 files"},
		{"user of a one-time password", ev("account.otp", "ok", `{"user":"ann"}`), "ann"},
		{"admin command: add user", ev("user.add", "ok", `{"role":"admin"}`), "Added as admin"},
		{"admin command: role", ev("user.role", "ok", `{"role":"operator"}`), "Role changed to operator"},
		{"admin command: role without a recorded role", ev("user.role", "ok", `{}`), ""},
		{"admin command: one session", ev("sessions.revoke_user", "ok", `{"sessions":1}`), "1 session"},
		{"admin command: all sessions", ev("sessions.revoke_all", "ok", `{"sessions":3}`), "3 sessions"},
		{"admin command: password has no detail", ev("user.passwd", "ok", ""), ""},
		{"scan done with hits", ev("discovery.scan_end", "ok", `{"state":"done","hits":2}`), "Found 2 devices"},
		{"scan done with one hit", ev("discovery.scan_end", "ok", `{"state":"done","hits":1}`), "Found 1 device"},
		{"scan done without hits is a sentence, not the badge word", ev("discovery.scan_end", "ok", `{"state":"done","hits":0}`), "No devices found"},
		{"scan cancelled keeps the state", ev("discovery.scan_end", "ok", `{"state":"cancelled","hits":2}`), "Cancelled · 2 found"},
		{"unknown action with details", ev("thing.unheard_of", "ok", `{"b":2,"a":"x"}`), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := auditSummary(c.e); got != c.want {
				t.Errorf("summary = %q, want %q", got, c.want)
			}
		})
	}
	for _, leak := range []string{"secret-name.csv", `"***"`} {
		if got := auditSummary(ev("import.tasmoadmin.plan", "ok", `{"rows":8,"create":4,"merge":2,"skip":2,"files":{"devices":"secret-name.csv"}}`)); strings.Contains(got, leak) {
			t.Errorf("a sentence shows %q: %q", leak, got)
		}
	}
}

// Why (#1698): a summary names settings as a noun phrase. A form label that starts a sentence ("Keep audit entries
// for", "Send when") reads as a broken sentence when it is listed alone or in front of "and N more": "Changed
// settings: Keep audit entries for and 2 more". The summary names such a setting by its noun instead; the list rule
// stays the one in listSentence.
func TestAuditSettingsSummaryNamesNounsNotSentenceStarts(t *testing.T) {
	ev := func(detail string) model.AuditEvent {
		return model.AuditEvent{Action: "sysconfig.update", Target: "settings:system", Result: "ok", Detail: detail}
	}
	three := ev(`{"changes":[{"key":"AUDIT_RETENTION"},{"key":"FIRMWARE_REFRESH_INTERVAL"},{"key":"POLICY_LIVE_INTERVAL"}]}`)
	if got, want := auditShort(three), "Changed settings: Audit entry age limit and 2 more"; got != want {
		t.Errorf("short summary = %q, want %q", got, want)
	}
	if got, want := auditSummary(three), "Changed settings: Audit entry age limit, Firmware check interval, Device settings reread interval"; got != want {
		t.Errorf("whole summary = %q, want %q", got, want)
	}
	if got, want := auditSummary(ev(`{"changes":[{"key":"AUDIT_RETENTION"}]}`)), "Changed setting: Audit entry age limit"; got != want {
		t.Errorf("single summary = %q, want %q", got, want)
	}
	for key, want := range map[string]string{
		"CR_WARN_PERCENT": "Changed setting: Settings memory warning level",
		"BACKUP_MAX_AGE":  "Changed setting: Minimum backup age",
	} {
		if got := auditSummary(ev(`{"changes":[{"key":"` + key + `"}]}`)); got != want {
			t.Errorf("%s summary = %q, want %q", key, got, want)
		}
	}
	if got, want := auditSummary(ev(`{"changes":[{"key":"NOTIFY_UPDATE_WHEN"},{"key":"NOTIFY_SMTP_TO"}]}`)), "Changed settings: Update notice filter, E-mail recipients"; got != want {
		t.Errorf("notification summary = %q, want %q", got, want)
	}
}

// Why (#1698): every setting a summary can name must end in a word, not in a preposition or "when". The check goes
// through settingLabels (the one place that names a setting), so a new label that starts a sentence without a noun
// for the summary fails here instead of reading badly in the audit log. The list holds prepositions, "when" and the
// verbs/adverbs that ended the labels of CR_WARN_PERCENT ("are") and BACKUP_MAX_AGE ("at least").
func TestAuditSettingNamesDoNotEndInAPreposition(t *testing.T) {
	dangling := map[string]bool{}
	for _, w := range strings.Fields("every for to when at in on of by from with after before are is least") {
		dangling[w] = true
	}
	for _, f := range sysconfig.Fields() {
		names := settingLabels(map[string]any{"keys": []any{f.Key}}, "keys")
		if len(names) != 1 {
			t.Fatalf("%s: settingLabels returned %v", f.Key, names)
		}
		words := strings.Fields(strings.ToLower(names[0]))
		if len(words) > 0 && dangling[words[len(words)-1]] {
			t.Errorf("%s: a summary would name it %q, which ends in %q; give the field a Noun", f.Key, names[0], words[len(words)-1])
		}
	}
}

// Why: a reader sees the same words for one action on the Audit log and on a user's page; the labels carry
// no internal name and "(local)" is left to the actor tag that already says it.
func TestAuditLabelsAreWordsNotKeys(t *testing.T) {
	for key, want := range map[string]string{
		"auth.login.local":       "Signed in",
		"auth.login.oidc":        "Signed in with SSO",
		"auth.logout":            "Signed out",
		"device.fwreach":         "Firmware reachability check",
		"import.tasmoadmin.plan": "TasmoAdmin import check",
	} {
		if got := auditLabel(key); got != want {
			t.Errorf("auditLabel(%q) = %q, want %q", key, got, want)
		}
	}
}

// Why: the Details row is where the raw key lives now; the Action cell must not carry it as a tooltip any
// more (its tooltip is the full label, which a narrow column can cut). An empty Target or Summary cell stays
// empty in the HTML: the table's own rule draws its "-" in every table (#51, kept by #1118).
func TestAuditRowKeepsTheKeyInDetails(t *testing.T) {
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	e := auditEnvWith(t, model.AuditEvent{ID: 1, At: at, Actor: "adam", Action: "device.name_kept", Result: "ok"})
	_, body := e.do(t, "GET", "/audit?since=all", "admin", nil)
	if !strings.Contains(body, "<strong>Action</strong> device.name_kept") {
		t.Error("the Details row does not name the action key")
	}
	if strings.Contains(body, `title="device.name_kept"`) {
		t.Error("the Action cell still carries the raw key as its tooltip")
	}
	if !strings.Contains(body, `title="Keep device name"`) {
		t.Error("the Action cell lacks its full label as the tooltip")
	}
	for _, label := range []string{"Target", "Summary"} {
		if !regexp.MustCompile(`data-label="` + label + `"[^>]*></td>`).MatchString(body) {
			t.Errorf("an empty %s cell is not empty (the \"-\" comes from the table's CSS)", label)
		}
	}
}

// Why: Recent activity is the same history in a smaller frame. It shows the phrase and the sentence, not
// "sysconfig.mqtt_test" in monospace, and a summary that only repeats the badge ("Failed") is not drawn.
func TestRecentActivityUsesThePhrases(t *testing.T) {
	now := time.Now()
	body := userDetailBody(t, auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin",
		User:   auth.UserRow{Subject: "local:ops", Name: "ops", Method: auth.MethodLocal, Role: "operator"},
		Guards: allowed,
		Audit: []model.AuditEvent{
			{ID: 1, At: now, Actor: "ops", Action: "sysconfig.mqtt_test", Target: "settings:system", Result: "failed"},
			{ID: 2, At: now, Actor: "ops", Action: "import.tasmoadmin.plan", Target: "inventory", Result: "ok", Detail: `{"rows":8,"create":4,"merge":2,"skip":2}`},
			{ID: 3, At: now, Actor: "ops", Action: "device.fwreach", Target: "device:1", Result: "ok", Detail: `{"source":"x","state":"yes"}`},
		}})
	act := between(body, `id="ud-activity-h"`, "</section>")
	for _, want := range []string{"MQTT test", "TasmoAdmin import check", "Checked 8 devices: 4 new, 2 to merge, 2 skipped", "Firmware reachability check"} {
		if !strings.Contains(act, want) {
			t.Errorf("Recent activity lacks %q: %s", want, act)
		}
	}
	for _, raw := range []string{"sysconfig.mqtt_test", "import.tasmoadmin.plan", "device.fwreach", "create=4", `class="ud-act-what mono"`} {
		if strings.Contains(act, raw) {
			t.Errorf("Recent activity shows %q", raw)
		}
	}
	if strings.Contains(act, `ud-act-sum">Failed<`) {
		t.Error("Recent activity repeats the Failed badge as text")
	}
}

// Why: a header principal's page showed two blue banners that said nearly the same ("View only. Behind a
// header-authenticating proxy ..." and "Signed in by the authenticating proxy ..."); one banner holds both,
// and keeps the id that the disabled buttons point to.
func TestUserDetailOfAHeaderPrincipalHasOneBanner(t *testing.T) {
	body := userDetailBody(t, auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin", ViewOnly: true,
		User:   auth.UserRow{Subject: "header:boss", Name: "boss", Method: auth.MethodHeader, Role: "admin"},
		Guards: allowed})
	if n := strings.Count(body, `class="banner `); n != 1 {
		t.Errorf("the page draws %d banners, want 1: %s", n, body[strings.Index(body, `class="banner `):])
	}
	if !strings.Contains(body, `id="ud-info"`) || !strings.Contains(body, "View only.") || !strings.Contains(body, "Signed in by the authenticating proxy") {
		t.Error("the one banner lacks the id or one of its two messages")
	}
}

// Why: "from the command line" means nothing to someone who installed through a container template; the
// command is a thing the admin ran, and the page says so (#1118).
func TestCreatedByTheAdminCommand(t *testing.T) {
	nameOf := func(s string) string { return s }
	if got := createdBy(auth.CreatedByCLI, nameOf); got != " by the admin command" {
		t.Errorf("createdBy(CLI) = %q", got)
	}
}

// Why: "Set a password instead" competes with Reset password; it is the secondary way of the same job, so
// it sits right under the action buttons and not inside the Details card.
func TestSetPasswordIsASecondaryActionUnderResetPassword(t *testing.T) {
	body := userDetailBody(t, auth.UserDetailData{BasePath: "/tf", CSRFToken: "tok", Self: "local:admin",
		User:   auth.UserRow{Subject: "local:ops", Name: "ops", Method: auth.MethodLocal, Role: "operator"},
		Guards: allowed})
	acts := strings.Index(body, `class="btn-row ud-acts"`)
	pw := strings.Index(body, "Set a password instead")
	details := strings.Index(body, `id="ud-details-h"`)
	if acts < 0 || pw < acts || pw > details {
		t.Errorf("Set a password instead is not between the action row and the Details card (%d, %d, %d)", acts, pw, details)
	}
}

// Why: the two rules on the Users page are what an admin needs to know, in the words the step-up asks in; an
// SSO admin confirms with the provider, not with a password, and must not be told otherwise.
func TestUsersSafeguardsWords(t *testing.T) {
	d := usersFixture()
	d.StepUpKind = auth.StepUpPassword
	body := renderUsersPage(t, d)
	for _, want := range []string{"Admins can’t remove their own admin role.", "You’ll confirm your password once every 5 minutes."} {
		if !strings.Contains(body, want) {
			t.Errorf("Safeguards lack %q", want)
		}
	}
	d.StepUpKind = auth.StepUpOIDC
	if sso := renderUsersPage(t, d); !strings.Contains(sso, "You’ll confirm it’s you once every 5 minutes.") || strings.Contains(sso, "confirm your password") {
		t.Error("an SSO admin is told to confirm a password")
	}
	// A header-proxy viewer has no password and cannot confirm anything: the line would be untrue for them.
	d.StepUpKind = ""
	hdr := renderUsersPage(t, d)
	if strings.Contains(hdr, "once every 5 minutes") {
		t.Error("a viewer who cannot confirm is told they will confirm every 5 minutes")
	}
	if !strings.Contains(hdr, "Admins can’t remove their own admin role.") {
		t.Error("the other Safeguards line is gone")
	}
}

// Why: the Account page had two unequal cards and a closed fold for the only editable thing; the name is a
// field on the page, and the password form follows in the same card (#1118, A7-032).
func TestAccountPageIsOneCard(t *testing.T) {
	pages := NewPages()
	setupWith(t, func(d *Deps) { d.Pages = pages })
	body := renderAccountPage(t, pages, func(w http.ResponseWriter, r *http.Request) {
		pages.ChangePassword(w, r, http.StatusOK, auth.PasswordPageData{BasePath: "/tf", CSRFToken: "tok", Local: true, DisplayName: "Ada Admin", Email: "ada@example.org"})
	})
	if n := len(regexp.MustCompile(`class="[^"]*\bucard\b`).FindAllString(body, -1)); n != 1 {
		t.Errorf("the account page draws %d cards, want 1", n)
	}
	if strings.Contains(body, `<details class="fold`) || strings.Contains(body, "Edit name and email") {
		t.Error("the name is still behind a fold")
	}
	name := strings.Index(body, `name="display_name"`)
	pw := strings.Index(body, `name="current"`)
	if name < 0 || pw < name {
		t.Errorf("the display name field (%d) must come before the password form (%d)", name, pw)
	}
}
