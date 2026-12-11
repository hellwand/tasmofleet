package web

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// wordsKeys are the settings whose wording #1114 owns: General, Network (health checks), Advanced (firmware and
// updates) and the retention of the device backups. MQTT, Notifications, Discovery and Sign-in are #1115 and #1116.
var wordsKeys = []string{
	"LOG_LEVEL", "AUDIT_RETENTION", "METRICS_ENABLED", "METRICS_TOKEN", "METRICS_DEVICE_LABELS",
	"DEVICE_NETWORKS", "DEVICE_DEFAULT_PASSWORD", "POLL_INTERVAL", "POLICY_LIVE_INTERVAL", "TELEPERIOD", "CR_WARN_PERCENT",
	"FIRMWARE_BASE_URL", "FIRMWARE_SOURCES", "FIRMWARE_REFRESH_INTERVAL", "FIRMWARE_KEEP_RELEASES", "FIRMWARE_ALLOW_SINGLE_SOURCE",
	"OTA_PARALLEL", "OTA_RESTORE_OTAURL", "BACKUP_KEEP", "BACKUP_MAX_AGE",
}

// Why (#1114, A6-040): an info popover that says the help line again is a click that gives nothing. Every setting has
// a help line or an info popover, and neither repeats the other. (At the base of this change no field repeated its
// info any more, so this guard passes there; it keeps the rule from coming back as fields are added.)
func TestEverySettingHasHelpOrInfoAndNeverTheSameTextTwice(t *testing.T) {
	norm := func(s string) string {
		return strings.ToLower(strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " "))
	}
	for _, f := range sysconfig.Fields() {
		c := sysFieldCopy(f.Key)
		h, i := norm(c.Help), norm(c.Info)
		if h != "" && i != "" && (h == i || strings.Contains(i, h) || strings.Contains(h, i)) {
			t.Errorf("%s: the info repeats the help line: help %q, info %q", f.Key, c.Help, c.Info)
		}
	}
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) { d.BackupFleet = &fakeFleet{} })
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	_, backups := e.do(t, "GET", "/devices/backups", "admin", nil)
	page += backups
	for _, key := range wordsKeys {
		in := fieldHTML(t, page, key)
		if !strings.Contains(in, `class="ufield-help"`) && !strings.Contains(in, `class="uinfo"`) {
			t.Errorf("%s says nothing about itself: no help line and no info popover", key)
		}
	}
}

// Why (#1114, A6-032, A6-033, A6-034): a setting has one name. The settings page took the card's own label from
// sysCopies, the audit log took the base label from sysconfig and the Backups page kept a third copy, so one setting
// could read three ways. For the settings #1114 words, the page shows the sysconfig label (what a refused save says too; the audit log says
// the Noun instead where a Field has one for the summaries, #1698), and no label speaks Tasmota's or the code's words: poll, telemetry, the settings text area,
// OtaUrl, index, releases.
func TestWordedSettingsHaveOneNameWithoutInternals(t *testing.T) {
	internals := regexp.MustCompile(`(?i)\b(poll|telemetry|text area|otaurl|index|releases|policy check|upstream|prune|scrape|serve|retention)\b`)
	for _, key := range wordsKeys {
		f, _ := sysconfig.Lookup(key)
		if got := sysFieldCopy(key).Label; got != "" && got != f.Label {
			t.Errorf("%s: the page says %q but the audit log and refused saves say %q", key, got, f.Label)
		}
		if m := internals.FindString(f.Label); m != "" {
			t.Errorf("%s: the label %q uses %q, a word of the code or of Tasmota", key, f.Label, m)
		}
	}
	for _, c := range []struct{ key, label string }{
		{"AUDIT_RETENTION", "Keep audit entries for"},
		{"METRICS_ENABLED", "Metrics for Prometheus"},
		{"DEVICE_DEFAULT_PASSWORD", "Default web password"},
		{"POLL_INTERVAL", "Check devices over HTTP every"},
		{"POLICY_LIVE_INTERVAL", "Reread device settings every"},
		{"OTA_PARALLEL", "Devices updating at the same time"},
		{"FIRMWARE_REFRESH_INTERVAL", "Check for new firmware every"},
		{"FIRMWARE_KEEP_RELEASES", "Keep the newest firmware versions"},
		{"BACKUP_KEEP", "Backups kept per device"},
	} {
		if f, _ := sysconfig.Lookup(c.key); f.Label != c.label {
			t.Errorf("%s is %q, want %q", c.key, f.Label, c.label)
		}
	}
	if c := sysFieldCopy("METRICS_ENABLED"); c.Help != "Turns on /metrics for a Prometheus server." {
		t.Errorf("Prometheus help: %q", c.Help)
	}
}

// Why (#1114, A6-034): "Never prune younger than" read as if the setting expired backups. It protects young ones: a
// backup younger than this is never deleted, even above the count per device. "Keep backups for 30 days" would say
// the opposite of what the setting does, so the label says "at least", on the form, on the read-only schedule an
// operator sees; the audit sentence says "Minimum backup age" (a Noun, #1698: "at least" would dangle at the end of a
// list), which keeps the meaning that young backups are protected.
func TestBackupMaxAgeSaysAtLeastEverywhere(t *testing.T) {
	e, _, _, _ := sysEnvFull(t, true, func(d *Deps) { d.BackupFleet = &fakeFleet{} })
	const label = "Keep every backup at least"
	for role, page := range map[string]string{"admin": "/devices/backups", "operator": "/devices/backups"} {
		_, body := e.do(t, "GET", page, role, nil)
		if role == "admin" {
			if in := fieldHTML(t, body, "BACKUP_MAX_AGE"); !strings.Contains(in, ">"+label+"</label>") {
				t.Errorf("%s: the form says %.200s", role, in)
			}
		}
		if role == "operator" {
			if !strings.Contains(body, ">"+label+"</span>") || !strings.Contains(body, "30 days") {
				t.Errorf("the read-only schedule lacks %q and 30 days", label)
			}
		}
		if role == "admin" && !strings.Contains(body, "backups younger than 30 days are never deleted") {
			t.Error("the schedule line under the status does not say it either")
		}
		if strings.Contains(body, "Never prune") || strings.Contains(body, "never pruned younger") {
			t.Errorf("%s: the old wording is back", role)
		}
	}
	names := settingLabels(map[string]any{"changes": []any{map[string]any{"key": "BACKUP_MAX_AGE"}}}, "changes")
	if len(names) != 1 || !strings.Contains(names[0], "Minimum") {
		t.Errorf("the audit log names it %v", names)
	}
	if h := sysFieldCopy("BACKUP_MAX_AGE").Help; h != "Younger backups are never deleted, even above the count per device." {
		t.Errorf("help: %q", h)
	}
}

// Why (#1114, A6-030): "8760h" is a number nobody reads as a year. The two retentions are typed and shown in days;
// the stored value and the environment keep their duration form, config stays the only validator, and a value that
// is not whole days is shown as stored, never rounded (36h must not turn into 1 day on the next save).
func TestRetentionFieldsShowAndTakeWholeDays(t *testing.T) {
	e, svc, mem, _ := sysEnvFull(t, true, func(d *Deps) { d.BackupFleet = &fakeFleet{} })
	field := func(key string) string {
		_, page := e.do(t, "GET", "/settings/system", "admin", nil)
		_, backups := e.do(t, "GET", "/devices/backups", "admin", nil)
		return fieldHTML(t, page+backups, key)
	}
	if in := field("AUDIT_RETENTION"); !strings.Contains(in, `value="365"`) || !strings.Contains(in, `>days</span>`) || strings.Contains(in, "8760h") {
		t.Errorf("the default 8760h must read 365 days: %.500s", in)
	}
	if in := field("BACKUP_MAX_AGE"); !strings.Contains(in, `value="30"`) {
		t.Errorf("the default 720h must read 30: %.500s", in)
	}
	// Why (WCAG 1.3.1): the labels are sentence fragments ("Warn when device settings are ... % full") that only
	// make sense with the unit, so the unit is part of the input's description, not only drawn next to it.
	for _, key := range []string{"AUDIT_RETENTION", "CR_WARN_PERCENT"} {
		in := field(key)
		if !strings.Contains(in, `id="unit-`+key+`"`) || !strings.Contains(in, `aria-describedby="unit-`+key+` help-`+key+`"`) {
			t.Errorf("%s: the unit is not in the input's description: %.600s", key, in)
		}
	}

	// 400 days are stored as the duration config parses
	post := func(vals url.Values) (int, string) {
		vals.Set("csrf", "tok")
		r, body := e.do(t, "POST", "/settings/system", "admin", vals)
		return r.StatusCode, body
	}
	if code, body := post(url.Values{"v.AUDIT_RETENTION": {"400"}}); code >= 400 {
		t.Fatalf("400 days refused: %d %.300s", code, body)
	}
	if got := mem.rows["AUDIT_RETENTION"].Value; got != "9600h" {
		t.Errorf("400 days are stored as %q, want 9600h (the environment's own form)", got)
	}
	if svc.Snapshot().AuditKeep.Hours() != 9600 {
		t.Errorf("the service runs with %v", svc.Snapshot().AuditKeep)
	}
	if in := field("AUDIT_RETENTION"); !strings.Contains(in, `value="400"`) {
		t.Errorf("9600h must read 400 days: %.300s", in)
	}

	// a value with a unit still goes through config unchanged; one that is not whole days is not rounded
	if code, body := post(url.Values{"v.AUDIT_RETENTION": {"36h"}}); code >= 400 {
		t.Fatalf("36h refused: %d %.300s", code, body)
	}
	if got := mem.rows["AUDIT_RETENTION"].Value; got != "36h" {
		t.Errorf("36h is stored as %q", got)
	}
	in := field("AUDIT_RETENTION")
	if !strings.Contains(in, `value="36h"`) || strings.Contains(in, ">days</span>") {
		t.Errorf("36h must show as stored, without a days unit: %.500s", in)
	}
	// saving the page as it is changes nothing: no row is rewritten, nothing is audited
	before := len(mem.rows)
	if code, body := post(url.Values{"v.AUDIT_RETENTION": {"36h"}}); code >= 400 {
		t.Fatalf("unchanged save refused: %d %.300s", code, body)
	}
	if mem.rows["AUDIT_RETENTION"].Value != "36h" || len(mem.rows) != before {
		t.Error("an unchanged save rewrote a row")
	}

	// the default, posted as 365, equals the default: no override row appears
	e2, _, mem2, _ := sysEnvFull(t, true, nil)
	e2.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.AUDIT_RETENTION": {"365"}})
	if _, stored := mem2.rows["AUDIT_RETENTION"]; stored {
		t.Error("365 days is the default 8760h, so saving it stores nothing")
	}

	// 0 is refused by config, in words that fit a field in days
	code, body := post(url.Values{"v.AUDIT_RETENTION": {"0"}})
	if code != 422 || !strings.Contains(body, "must be at least 24h (1 day)") {
		t.Errorf("0 days: %d, want config's refusal naming the day: %.300s", code, body)
	}
	if in := field("AUDIT_RETENTION"); strings.Contains(in, `value="0"`) {
		t.Error("a refused value was stored")
	}
	if !regexp.MustCompile(`value="0"[^>]*>`).MatchString(fieldHTML(t, body, "AUDIT_RETENTION")) {
		t.Error("the refused save shows what was typed (0), not an hour count")
	}
}

// Why (#1114): the days conversion lives in one place; its edges are numbers, not pages.
func TestDaysPostedAndShown(t *testing.T) {
	// 106751 days is the last count whose hours (2562024h) a time.Duration holds; the next one is posted as typed
	for in, want := range map[string]string{"365": "8760h", "0": "0h", "1": "24h", "36h": "36h", "1.5": "1.5", "": "", "abc": "abc", "-1": "-1", "99999999999": "99999999999", "106751": "2562024h", "106752": "106752", "4294967295": "4294967295"} {
		if got := sysDaysPosted(in); got != want {
			t.Errorf("sysDaysPosted(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"8760h": "365", "720h": "30", "24h": "1", "0s": "0", "36h": "", "90m": "", "x": "", "-24h": ""} {
		if got, ok := sysDaysOf(in); got != want || ok != (want != "") {
			t.Errorf("sysDaysOf(%q) = %q, %v", in, got, ok)
		}
	}
	if sysValueText("BACKUP_MAX_AGE", "24h") != "1 day" || sysValueText("BACKUP_MAX_AGE", "720h") != "30 days" || sysValueText("BACKUP_MAX_AGE", "36h") != "36h" {
		t.Error("a read-only days value reads in days, an odd one as stored")
	}
	if sysValueText("POLL_INTERVAL", "720h") != "720h" {
		t.Error("a duration that is not a days field keeps its form")
	}
	// the stored form stays the environment's: whatever the page posts must parse with config
	var c config.Config
	if err := config.Set(&c, "AUDIT_RETENTION", sysDaysPosted("400")); err != nil || c.AuditKeep.Hours() != 9600 {
		t.Errorf("400 days do not parse as config's duration: %v %v", err, c.AuditKeep)
	}
}

// Why (#1114, A6-023): "Restart" sat on 5 of 8 fields in three places (beside the label, at a group, in a card
// header) and meant "restart the container" without saying so. It is one badge, "Needs restart", in the label row
// of every setting that applies after a restart, and in no card header.
func TestNeedsRestartIsInTheLabelRowOnly(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	for _, tab := range []string{"advanced", "signin"} {
		_, page := e.do(t, "GET", "/settings/system?tab="+tab, "admin", nil)
		for _, hd := range regexp.MustCompile(`<div class="sch">.*?</div></div>`).FindAllString(page, -1) {
			if strings.Contains(hd, "estart") {
				t.Errorf("%s: a card header carries a restart badge: %s", tab, hd)
			}
		}
		if strings.Contains(page, ">Restart<") || strings.Contains(page, "Restart required<") {
			t.Errorf("%s: the old badge words are back", tab)
		}
	}
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	for _, f := range sysconfig.Fields() {
		if f.Apply != sysconfig.Restart || !strings.Contains(page, `data-key="`+f.Key+`"`) {
			continue
		}
		if n := strings.Count(fieldHTML(t, page, f.Key), ">Needs restart<"); n != 1 {
			t.Errorf("%s needs a restart and says so %d times, want once, in its label row", f.Key, n)
		}
	}
	for _, f := range sysconfig.Fields() {
		if f.Apply == sysconfig.Live && strings.Contains(page, `data-key="`+f.Key+`"`) && strings.Contains(fieldHTML(t, page, f.Key), "Needs restart") {
			t.Errorf("%s applies at once and says it needs a restart", f.Key)
		}
	}
}

// Why (#1114, A6-023): the old banner said "Restart required. The stored value of X applies after the next restart
// of the container": no action, no values. It says what to restart and, per setting, what the running process has
// and what is stored, so the admin knows what the restart will change. A secret says only that a new value is stored.
func TestRestartBannerNamesTheContainerAndBothValues(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	r, body := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"},
		"v.FIRMWARE_BASE_URL": {"http://192.168.1.10"}, "v.OIDC_ISSUER": {"https://idp.example.test/o/tf/"}, "v.OIDC_CLIENT_SECRET": {"fake-oidc-secret-1114"},
		"b.FIRMWARE_ALLOW_SINGLE_SOURCE": {"1"}, "v.FIRMWARE_ALLOW_SINGLE_SOURCE": {"true"}})
	if r.StatusCode >= 400 {
		t.Fatalf("save refused: %d %.400s", r.StatusCode, body)
	}
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	i := strings.Index(page, "Restart the TasmoFleet container")
	if i < 0 {
		t.Fatalf("the banner does not name the container: %.300s", page)
	}
	banner := page[i : i+strings.Index(page[i:], "</ul>")]
	for _, want := range []string{
		"Firmware base URL: running not set, stored http://192.168.1.10",
		"Sign-in provider address: running not set, stored https://idp.example.test/o/tf/",
		"Client secret: a new value is stored",
		// the page shows this setting as a switch, so the banner says on and off, never Go's false and true
		"Accept single-source files: running off, stored on",
	} {
		if !strings.Contains(banner, want) {
			t.Errorf("the banner lacks %q: %s", want, banner)
		}
	}
	if strings.Contains(page, "fake-oidc-secret-1114") || strings.Contains(banner, "Client secret: running") {
		t.Error("a secret reached the banner")
	}
	if strings.Contains(page, "Restart required.") {
		t.Error("the old banner title is back")
	}
}

// Why (#1114, A6-011): the bootstrap settings were two unequal tables whose key column broke "TASMOFLEET_FIRMWARE_LISTE
// / N" mid-word and whose values said "empty" where About said "not set". There is one table: key, value and where
// the value comes from. The source is decided on the raw values, so a masked secret or URL cannot look like a default.
func TestAdvancedHasOneEnvironmentTableWithASource(t *testing.T) {
	e, _, _, _ := sysEnvWith(t, true, "TASMOFLEET_PUBLIC_URL=https://tf.example.test", "TASMOFLEET_TOKEN_KEY_FILE=/dev/null")
	_, page := e.do(t, "GET", "/settings/system?tab=advanced", "admin", nil)
	card := page[strings.Index(page, `id="card-container"`):]
	card = card[:strings.Index(card, "</section>")]
	if n := strings.Count(card, "<table "); n != 1 {
		t.Fatalf("%d tables, want 1", n)
	}
	if !regexp.MustCompile(`<th>Key</th><th>Value</th><th>Source</th>`).MatchString(card) {
		t.Errorf("the table lacks its Key, Value and Source columns")
	}
	row := func(key string) string {
		i := strings.Index(card, "<code>TASMOFLEET_"+key+"</code>")
		if i < 0 {
			t.Fatalf("no row for %s", key)
		}
		return card[i : i+strings.Index(card[i:], "</tr>")]
	}
	if r := row("PUBLIC_URL"); !strings.Contains(r, "https://tf.example.test") || !strings.Contains(r, ">Container</td>") {
		t.Errorf("a value the container set: %s", r)
	}
	if r := row("LISTEN"); !strings.Contains(r, ">Default</td>") {
		t.Errorf("a value nobody set: %s", r)
	}
	// Why: stacked on a phone, a cell without its label makes "Default" read as part of the value; the lab class
	// keeps Value and Source as labelled lines of their own.
	if r := row("LISTEN"); !strings.Contains(r, `data-label="Source" class="s lab"`) || !strings.Contains(r, `data-label="Value" class="s lab`) {
		t.Errorf("Value and Source lose their label on a phone: %s", r)
	}
	if strings.Contains(card, ">empty<") {
		t.Error("an unset value says empty; About and Advanced use one word, not set")
	}
}

// Why (#1114): the source column must not weaken the masking of the table: a URL keeps losing its user information.
// (A set secret shows *** and its source in internal/sysconfig: TestReadOnlyRowsSaySetByTheContainerOrDefault.)
func TestEnvironmentTableKeepsSecretsAndUserInfoOut(t *testing.T) {
	e, _, _, _ := sysEnvWith(t, true, "TASMOFLEET_PUBLIC_URL=https://user:pw-1114@tf.example.test")
	_, page := e.do(t, "GET", "/settings/system?tab=advanced", "admin", nil)
	if strings.Contains(page, "pw-1114") {
		t.Error("user information of a URL reached the page")
	}
}

// Why (#1375): the unit belongs to the field, not to the value in it. A refused "abc" in Audit retention used to be
// drawn without "days", so the person fixing it saw a bare box. A refused value keeps the unit; a stored value that
// is not whole days (36h, no refusal) still shows as stored without it, because "36h days" would be wrong.
func TestRefusedDaysFieldKeepsItsUnit(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	r, body := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.AUDIT_RETENTION": {"abc"}})
	if r.StatusCode != 422 {
		t.Fatalf("status %d, want a refusal", r.StatusCode)
	}
	in := fieldHTML(t, body, "AUDIT_RETENTION")
	if !strings.Contains(in, `value="abc"`) || !strings.Contains(in, `id="unit-AUDIT_RETENTION"`) || !strings.Contains(in, ">days</span>") {
		t.Errorf("a refused days field must keep the typed value and its unit: %.600s", in)
	}
}

// Why (#1545): the builder address takes plain http:// for a Docker service name and for a private, loopback or
// link-local IP address (builderapi.PlainHTTPHost); any other host needs https://. The card's info text said only
// the Docker name and sent a builder on another machine of the LAN behind a TLS proxy, so an admin with a builder
// at a private IP read that it was refused. Every http:// example in the card and in the field's help must be one
// the rule accepts, and both allowed forms must be shown, so the words cannot drift from the check again.
func TestBuilderAddressWordsNameEveryPlainHTTPForm(t *testing.T) {
	f, ok := sysconfig.Lookup("BUILDER_URL")
	if !ok {
		t.Fatal("BUILDER_URL is not a setting")
	}
	card := sysFieldCopy("BUILDER_URL")
	plain := regexp.MustCompile(`http://[^\s,;()]+`)
	for name, text := range map[string]string{"card": card.Help + " " + card.Info, "field help": f.Help} {
		var ip, label bool
		for _, raw := range plain.FindAllString(text, -1) {
			u, err := url.Parse(strings.TrimRight(raw, "."))
			if err != nil {
				t.Fatalf("%s: %q is not a URL: %v", name, raw, err)
			}
			host := u.Hostname()
			if !builderapi.PlainHTTPHost(host) {
				t.Errorf("%s: the example %s is refused for plain http://", name, raw)
			}
			if _, err := netip.ParseAddr(host); err == nil {
				ip = true
			} else {
				label = true
			}
		}
		if !ip || !label {
			t.Errorf("%s must show a plain http:// example with an IP address (%v) and with a Docker service name (%v): %q", name, ip, label, text)
		}
		if !strings.Contains(text, "https://") {
			t.Errorf("%s must say that any other host needs https://: %q", name, text)
		}
	}
}

// Why (#1369): a days field turned n days into n*24 hours before config judged it, so a count whose hours no
// time.Duration holds came back from config as a refusal of a number the person never typed (200000 days
// became 4800000h) and the field redrew that. Above the cap the value is posted as it was typed, so config
// refuses it with the field's normal sentence, the field shows what was typed, and nothing is stored.
func TestDaysAboveTheCapAreRefusedAsTyped(t *testing.T) {
	e, _, mem, _ := sysEnvFull(t, true, func(d *Deps) { d.BackupFleet = &fakeFleet{} })
	for key, path := range map[string]string{"AUDIT_RETENTION": "/settings/system", "BACKUP_MAX_AGE": "/devices/backups"} { // each field posts on its own page
		r, body := e.do(t, "POST", path, "admin", url.Values{"csrf": {"tok"}, "v." + key: {"200000"}})
		if r.StatusCode != 422 {
			t.Fatalf("%s: 200000 days gave %d, want a refusal", key, r.StatusCode)
		}
		wantFieldError(t, body, "v."+key, "Enter a whole number of days, such as 30.")
		if in := fieldHTML(t, body, key); !strings.Contains(in, `value="200000"`) || strings.Contains(in, "4800000h") {
			t.Errorf("%s: the refused field must show what was typed: %.400s", key, in)
		}
		if _, stored := mem.rows[key]; stored {
			t.Errorf("%s: a refused value was stored", key)
		}
	}
}

// Why (#1357, #1369): the days sentence is only for a posted days field that holds no duration. A days key
// that was not posted (its message comes from another check) and a posted key that is no days field keep the
// message they came with; and a posted duration below the minimum keeps config's range text, which tells the
// person the smallest value, where the days sentence would not. Guard test: the behaviour is already right.
func TestDaysSentenceOnlyReplacesAMessageOfAPostedDaysField(t *testing.T) {
	const days = "Enter a whole number of days, such as 30."
	fields := map[string]string{"AUDIT_RETENTION": "kept as it came", "TELEPERIOD": "not a days field"}
	got := sysDaysSentences(fields, map[string]string{"TELEPERIOD": "abc"})
	if got["AUDIT_RETENTION"] != "kept as it came" {
		t.Errorf("a days key that was not posted lost its message: %q", got["AUDIT_RETENTION"])
	}
	if got["TELEPERIOD"] != "not a days field" {
		t.Errorf("a posted key that is no days field got the days sentence: %q", got["TELEPERIOD"])
	}
	if got := sysDaysSentences(fields, map[string]string{"AUDIT_RETENTION": "abc"}); got["AUDIT_RETENTION"] != days {
		t.Errorf("a posted days field with no duration must read in days: %q", got["AUDIT_RETENTION"])
	}

	e, _, _, _ := sysEnv(t, true)
	r, body := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.AUDIT_RETENTION": {"1h"}})
	if r.StatusCode != 422 || !strings.Contains(body, "must be at least 24h (1 day)") || strings.Contains(body, days) {
		t.Errorf("1h must keep config's range text: %d %.300s", r.StatusCode, pageText(body))
	}
}
