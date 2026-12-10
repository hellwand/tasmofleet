package web

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// Why: the tabs place every field by a table (sysPlace). A setting that no tab draws can never
// be changed in the UI, which breaks "env = bootstrap only, the rest in the UI"; every field
// must have an input (or its read-only form) on exactly one tab.
//
// The snapshot schedule is on System -> Snapshots (#410), so that page counts as part of the settings here.
func TestSystemSettingsEveryFieldHasOnePlace(t *testing.T) {
	s := snapSetup(t, true)
	e, svc := s.env, s.svc
	_, body := e.do(t, "GET", "/settings/system", "admin", nil)
	_, snaps := e.do(t, "GET", "/settings/system/snapshots", "admin", nil)
	_, bk := e.do(t, "GET", "/devices/backups", "admin", nil)
	body += snaps + bk
	for _, st := range svc.State() {
		name := `name="v.` + st.Key + `"`
		if st.Key == "MQTT_URL" {
			name = `name="mqtt.host"` // N18: the URL is edited as host, port and TLS
		}
		if st.Key == "MQTT_ACL_WARNING_HIDDEN" {
			name = `name="mqtt.aclhide"` // a checkbox bound to the broker in use (#880)
		}
		n := strings.Count(body, name)
		if st.Key == "AUTH_MODE" || st.Key == "LOG_LEVEL" || sysSegmentedEnum(st.Key) {
			n = min(n, 1) // radio inputs: one per choice
		}
		if len(st.Choices) > 0 {
			n = min(n, 1) // one checkbox per choice
		}
		if n != 1 {
			t.Errorf("%s: %d inputs on the page, want exactly 1", st.Key, n)
		}
	}
}

// Why (#151): the scrape token is edited on the page as a write-only field. An environment
// value (the Unraid CA template sets one) locks it read-only, and neither state may put the
// token into the HTML.
func TestSystemSettingsMetricsTokenFieldAndLock(t *testing.T) {
	e, svc, _, _ := sysEnv(t, true)
	if _, err := svc.Apply(t.Context(), sysconfig.Request{Actor: "admin", StepUp: sysconfig.StepUp{Done: true, Possible: true},
		Values: map[string]string{"METRICS_TOKEN": "fake-page-token-5"}}); err != nil {
		t.Fatal(err)
	}
	_, body := e.do(t, "GET", "/settings/system", "admin", nil)
	if !strings.Contains(body, `type="password" name="v.METRICS_TOKEN"`) {
		t.Errorf("token must be a write-only password input:\n%s", body)
	}
	if strings.Contains(body, "fake-page-token-5") {
		t.Error("stored token leaked into the page")
	}

	e, _, _, _ = sysEnvFull(t, true, nil, "TASMOFLEET_METRICS_TOKEN=fake-env-token-6")
	_, body = e.do(t, "GET", "/settings/system", "admin", nil)
	if strings.Contains(body, `name="v.METRICS_TOKEN"`) || !strings.Contains(body, "Set outside the app.") {
		t.Errorf("env token must lock the field:\n%s", body)
	}
	if strings.Contains(body, "fake-env-token-6") {
		t.Error("env token leaked into the page")
	}
}

// Why: an on/off setting is a checkbox, and a checkbox that is off sends nothing. The page
// marks each checkbox it drew (b.KEY), so "off" is saved as false instead of being ignored;
// the marker is accepted only for known on/off settings (no mass assignment).
func TestSystemSettingsCheckboxOffIsSaved(t *testing.T) {
	e, svc, _, _ := sysEnv(t, true)
	if r, _ := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "b.METRICS_DEVICE_LABELS": {"1"}, "v.METRICS_DEVICE_LABELS": {"true"}}); r.StatusCode != 303 || !svc.Snapshot().MetricsDeviceLabels {
		t.Fatalf("checked box: %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "b.METRICS_DEVICE_LABELS": {"1"}}); r.StatusCode != 303 || svc.Snapshot().MetricsDeviceLabels {
		t.Fatalf("a box that is off must store false: %d", r.StatusCode)
	}
	for _, form := range []url.Values{{"b.NO_SUCH": {"1"}}, {"b.BACKUP_KEEP": {"1"}}, {"b.METRICS_DEVICE_LABELS": {"true"}}} {
		form.Set("csrf", "tok")
		if r, _ := e.do(t, "POST", "/settings/system", "admin", form); r.StatusCode != 400 {
			t.Errorf("%v: status %d, want 400", form, r.StatusCode)
		}
	}
	// "Reset to default" with the box off resets; it is not turned into "false".
	if r, _ := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "b.METRICS_DEVICE_LABELS": {"1"}, "clear.METRICS_DEVICE_LABELS": {"1"}}); r.StatusCode != 303 {
		t.Fatalf("reset with the box off: %d", r.StatusCode)
	}
}

// Why: a refused sign-in change opens "Confirm it's you" over the tab the person was on. A
// local account confirms with its password (field "current", the route's contract) and comes
// back to that tab with its typed values (restore=1); nothing was saved before that.
func TestSystemSettingsStepUpDialogLocal(t *testing.T) {
	e, svc, _, _ := sysEnv(t, false)
	r, body := e.do(t, "POST", "/settings/system?tab=signin", "admin", url.Values{"csrf": {"tok"}, "v.ADMIN_GROUPS": {"root"}})
	if r.StatusCode != 403 || svc.Snapshot().AdminGroups != nil && strings.Join(svc.Snapshot().AdminGroups, ",") == "root" {
		t.Fatalf("status %d; nothing may be saved", r.StatusCode)
	}
	for _, want := range []string{`<dialog id="stepup" class="udlg stepup"`, `data-autoopen`, `action="/tf/settings/system/stepup?tab=signin"`, `name="current"`, "To change"} {
		if !strings.Contains(body, want) {
			t.Errorf("dialog lacks %q", want)
		}
	}
	if !strings.Contains(body, `id="sec-signin"`) || strings.Contains(body, `id="sec-signin" hidden`) {
		t.Error("the dialog must sit over the tab of the refused save")
	}
	r, body = e.do(t, "POST", "/settings/system/stepup?tab=signin", "admin", url.Values{"csrf": {"tok"}, "current": {"wrong"}})
	if r.StatusCode != 403 || !strings.Contains(body, "The password is wrong.") || !strings.Contains(body, `data-autoopen`) {
		t.Fatalf("wrong password: %d; the dialog must say why and stay open", r.StatusCode)
	}
	// The retry no longer carries the refused keys; the dialog must still name what is confirmed.
	if !strings.Contains(body, "To <b>change the sign-in settings</b>, TasmoFleet") {
		t.Error("after a wrong password the dialog must still say what the confirmation is for")
	}
	r, _ = e.do(t, "POST", "/settings/system/stepup?tab=signin", "admin", url.Values{"csrf": {"tok"}, "current": {"right"}})
	if loc := r.Header.Get("Location"); r.StatusCode != 303 || !strings.Contains(loc, "tab=signin") || !strings.Contains(loc, "restore=1") {
		t.Fatalf("right password: %d %q", r.StatusCode, loc)
	}
}

// Why (#1113): all tabs are one form, so a save from General can be refused for fields on other tabs. The page
// must open the tab of the FIRST problem in tab order and focus that field: opening the last one (as before) hides
// the first message, and the focus goes to a field further down the list. The broker is posted as the plain URL
// field (the MQTT tab's field for a URL its host and port fields cannot hold), the one MQTT setting that is
// validated together with the other tabs' settings.
func TestRefusedSaveOpensTheFirstProblemTab(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	r, body := e.do(t, "POST", "/settings/system?tab=general", "admin", url.Values{"csrf": {"tok"},
		"v.MQTT_URL": {"ftp://broker.lan:1883"}, "v.NOTIFY_SMTP_PORT": {"not-a-port"}})
	if r.StatusCode != 422 {
		t.Fatalf("status %d, want a refusal", r.StatusCode)
	}
	for _, slug := range []string{"mqtt", "notifications"} {
		if !regexp.MustCompile(`href="/tf/settings/system\?tab=` + slug + `"[^>]*>[^<]* <span class="bdg`).MatchString(body) {
			t.Fatalf("the %s tab holds no refusal; the test needs one on both", slug)
		}
	}
	if !strings.Contains(body, `href="/tf/settings/system?tab=mqtt" aria-current="page">`) {
		t.Error("the MQTT tab (the first problem in tab order) must be open")
	}
	if !strings.Contains(body, `id="sec-mqtt" data-sys-tab="mqtt">`) || !strings.Contains(body, `id="sec-notifications" data-sys-tab="notifications" hidden`) {
		t.Error("the MQTT panel must be shown and the Notifications panel hidden")
	}
	if n := strings.Count(body, "autofocus"); n != 1 || !strings.Contains(inputTag(t, body, "v.MQTT_URL"), "autofocus") {
		t.Errorf("%d autofocus, want one on the broker URL", n)
	}
}

// Why (#1113): a save from General can need a confirmation because of a sign-in field the person changed on the
// Sign-in tab. The dialog must sit over that tab and bring the person back to it, not to General, where nothing
// protected is to be seen.
func TestStepUpOpensTheTabOfTheProtectedField(t *testing.T) {
	e, _, _, _ := sysEnv(t, false)
	r, body := e.do(t, "POST", "/settings/system?tab=general", "admin", url.Values{"csrf": {"tok"}, "v.OIDC_GROUPS_CLAIM": {"roles"}})
	if r.StatusCode != 403 || !strings.Contains(body, `<dialog id="stepup"`) {
		t.Fatalf("status %d; want the confirmation", r.StatusCode)
	}
	if !strings.Contains(body, `href="/tf/settings/system?tab=signin" aria-current="page">`) {
		t.Error("the Sign-in tab must be open behind the dialog")
	}
	if !strings.Contains(body, `action="/tf/settings/system/stepup?tab=signin"`) {
		t.Error("the password confirmation must come back to the Sign-in tab")
	}
	_, body = e.do(t, "POST", "/settings/system?tab=general", "admin", url.Values{"csrf": {"tok"}, "v.OIDC_GROUPS_CLAIM": {"roles"}}, "X-Test-Method", "oidc")
	if !strings.Contains(body, `name="next" value="/settings/system?tab=signin&amp;restore=1"`) {
		t.Error("the identity provider must send the person back to the Sign-in tab")
	}
}

// Why (#1113, A6-042): two schedules live on pages of their own, and a person looking for "how often is it backed up"
// opens Settings first. General names both and links straight to their cards.
func TestGeneralLinksTheSchedulesKeptElsewhere(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	general := sysPanel(t, page, "general")
	for _, want := range []string{"Also here:", `<a href="/tf/devices/backups#card-schedule">Device backups schedule</a>`,
		`<a href="/tf/settings/system/snapshots#card-snapshots">TasmoFleet backup schedule</a>`} {
		if !strings.Contains(general, want) {
			t.Errorf("General lacks %s", want)
		}
	}
}

// Why: a single sign-on admin confirms at the identity provider (POST /oidc/stepup with next),
// never with a password field the server would refuse for them.
func TestSystemSettingsStepUpDialogOIDC(t *testing.T) {
	e, _, _, _ := sysEnv(t, false)
	_, body := e.do(t, "POST", "/settings/system?tab=signin", "admin", url.Values{"csrf": {"tok"}, "v.ADMIN_GROUPS": {"root"}}, "X-Test-Method", "oidc")
	if !strings.Contains(body, `formaction="/tf/oidc/stepup"`) || !strings.Contains(body, `name="next" value="/settings/system?tab=signin&amp;restore=1"`) {
		t.Error("the identity provider button must post to /oidc/stepup and come back to the tab")
	}
	if strings.Contains(body, `name="current"`) {
		t.Error("an OIDC account gets no password field")
	}
}

// Why: the Network & discovery tab tells whether MQTT discovery can find devices right now; "listening"
// while the broker is down would send the admin looking for devices that cannot arrive.
func TestSystemSettingsDiscoveryStatus(t *testing.T) {
	for _, c := range []struct {
		mqtt, on, want string
	}{
		{"connected", "true", "MQTT discovery is listening"},
		{"disconnected", "true", "MQTT discovery is waiting for the broker"},
		{"disabled", "true", "MQTT discovery needs a broker"},
		{"connected", "false", "MQTT discovery is off"},
	} {
		e, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { state := c.mqtt; d.MQTT = func() string { return state } })
		e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "b.DISCOVERY_MQTT": {"1"}, "v.DISCOVERY_MQTT": {c.on}})
		_, body := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
		if !strings.Contains(body, "<b>"+c.want+"</b>") {
			t.Errorf("MQTT %s, discovery %s: want %q", c.mqtt, c.on, c.want)
		}
	}
}

// Why: an on/off setting posts "true" when it is on; a checkbox without a value posts "on", which
// the server refuses ("strconv.ParseBool"), so saving any tab failed while the switch was on.
func TestSystemSettingsCheckboxesPostTrue(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	_, body := e.do(t, "GET", "/settings/system", "admin", nil)
	boxes := regexp.MustCompile(`<input type="checkbox" role="switch"[^>]*name="v\.[A-Z_]+"[^>]*>`).FindAllString(body, -1)
	if len(boxes) == 0 {
		t.Fatal("no on/off setting drawn as a checkbox")
	}
	for _, b := range boxes {
		if !strings.Contains(b, `value="true"`) {
			t.Errorf("checkbox without value=\"true\": %s", b)
		}
	}
}

// storageBackups is the backup service with the N9 storage summary and orphans on top of
// deleting and keeping (newAdminEnv's fake).
type storageBackups struct {
	*keepBackups
	usage   []store.BackupUsage
	orphans []model.Backup
	gone    map[model.BackupID]bool // rows whose file does not exist
}

// FileMissing and Open model rows whose file was deleted by hand (#205).
func (s *storageBackups) FileMissing(b model.Backup) bool { return s.gone[b.ID] }
func (s *storageBackups) Open(ctx context.Context, id model.BackupID) ([]byte, model.Backup, error) {
	if s.gone[id] {
		for _, b := range append(append([]model.Backup{}, s.list...), s.orphans...) {
			if b.ID == id {
				return nil, b, backup.ErrFileMissing
			}
		}
	}
	return s.keepBackups.Open(ctx, id)
}

func (s *storageBackups) Usage(context.Context) ([]store.BackupUsage, error) { return s.usage, nil }
func (s *storageBackups) Orphans(context.Context) ([]model.Backup, error)    { return s.orphans, nil }

// DeleteRun of an orphan answers with device 0, like the manager does.
func (s *storageBackups) DeleteRun(ctx context.Context, actor string, id model.BackupID) (backup.Deletion, error) {
	d, err := s.keepBackups.DeleteRun(ctx, actor, id)
	for _, o := range s.orphans {
		if o.ID == id {
			d.Device = 0
		}
	}
	return d, err
}

// usageFleet is the BackupFleet of a fake backup service: one row per live device of its usage.
func usageFleet(usage []store.BackupUsage) *fakeFleet {
	f := &fakeFleet{}
	for _, u := range usage {
		if u.Device != 0 {
			f.rows = append(f.rows, model.BackupDeviceRow{DeviceID: u.Device, Name: u.Name, NewestAt: u.Last, Runs: u.Runs, Kept: u.Kept, Bytes: u.Bytes})
		}
	}
	return f
}

func storageEnv(t *testing.T) (*env, *storageBackups, *sysMem, *atomic.Bool) {
	t.Helper()
	t0 := time.Date(2026, 10, 18, 3, 0, 0, 0, time.UTC)
	sb := &storageBackups{keepBackups: &keepBackups{adminBackups: &adminBackups{}, deviceOf: 1}}
	// 12 devices with backups (sizes 1..12 KiB, device 12 the largest), two without, and the
	// deleted devices' row.
	for i := 1; i <= 12; i++ {
		sb.usage = append(sb.usage, store.BackupUsage{Device: model.DeviceID(i), Name: fmt.Sprintf("plug-%02d", i),
			Runs: 3, Kept: i % 2, Bytes: int64(i) * 1024, Last: t0})
	}
	sb.usage = append(sb.usage, store.BackupUsage{Device: 13, Name: "fresh"}, store.BackupUsage{Device: 14, Name: "new"},
		store.BackupUsage{Device: 0, Runs: 2, Kept: 2, Bytes: 2048, Last: t0})
	sb.orphans = []model.Backup{
		{ID: 70, DeviceName: `garage <b>plug</b>`, DeviceMAC: "AA:BB:CC:00:00:70", Kind: model.BackupConfigDump, TakenAt: t0, Size: 1024, Kept: true},
		{ID: 71, DeviceName: `garage <b>plug</b>`, DeviceMAC: "AA:BB:CC:00:00:70", Kind: model.BackupSnapshot, TakenAt: t0, Size: 100, Kept: true},
		{ID: 72, DeviceName: "", DeviceMAC: "", Kind: model.BackupConfigDump, TakenAt: t0.Add(-time.Hour), Size: 1024},
	}
	sb.list = sb.orphans
	e, _, mem, st := sysEnvWithDeps(t, func(d *Deps) { d.Backups = sb; d.BackupFleet = usageFleet(sb.usage) })
	return e, sb, mem, st
}

// Why (N9, #409): the Backups page answers "how much space do the backups take, and which devices
// have none". The totals include the deleted devices' backups (they are on disk) and the link that
// counts the devices without a backup opens exactly those on the same page.
func TestBackupsPageStorageSummary(t *testing.T) {
	e, _, _, _ := storageEnv(t)
	r, body := e.do(t, "GET", "/devices/backups", "admin", nil)
	if r.StatusCode != 200 {
		t.Fatalf("status %d", r.StatusCode)
	}
	// #1127: one line of totals replaced the four tiles; the same four numbers are in it
	st := cardOf(t, body, "storage")
	for _, want := range []string{"38 backups · 80.0 KiB · 8 kept (never pruned)", `>2 devices without a backup</a>`} {
		if !strings.Contains(st, want) {
			t.Errorf("the Storage line lacks %q: %s", want, st)
		}
	}
	if strings.Contains(st, "sys-sum") {
		t.Error("the Storage card still shows the four tiles")
	}
	if !strings.Contains(body, `href="/tf/devices/12/backups"`) {
		t.Error("a row opens the device's Backups tab")
	}
	if !strings.Contains(body, `href="/tf/devices/backups?filter=none"`) {
		t.Error("the link opens the devices without a backup")
	}
	if strings.Index(body, "Storage</h2>") > strings.Index(body, `id="card-schedule"`) {
		t.Error("the storage summary comes before the schedule, as in the mockup")
	}
}

// Why (N2/N9): a device deleted with "keep the backups" leaves backups no device page lists;
// Devices -> Backups is their only home. Each run appears once (not once per file), with the
// device's name escaped and its MAC, and the same Download / Keep / Delete as on a device.
func TestBackupsPageListsOrphansWithTheirActions(t *testing.T) {
	e, _, _, _ := storageEnv(t)
	_, body := e.do(t, "GET", "/devices/backups", "admin", nil)
	if strings.Contains(body, "<b>plug</b>") || !strings.Contains(body, "garage &lt;b&gt;plug&lt;/b&gt;") {
		t.Fatal("the deleted device's name must be escaped")
	}
	if n := strings.Count(cardOf(t, body, "orphans"), `class="bk-row"`); n != 2 {
		t.Errorf("%d orphan rows, want 2 runs (dump and snapshot of one run are one row)", n)
	}
	for _, want := range []string{
		"AA:BB:CC:00:00:70", "Deleted device",
		`href="/tf/backups/70"`, `form="bk-orph" formaction="/tf/backups/70/keep" name="kept" value="0"`,
		`formaction="/tf/backups/72/keep" name="kept" value="1"`,
		`data-dlg-action="/tf/backups/70/delete"`, `<dialog id="dlg-bkdel"`, `<form id="bk-orph" method="post"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("orphans lack %q", want)
		}
	}
	// The keep form must not sit inside the settings form (nested forms are dropped by the parser).
	if strings.Index(body, `<form id="bk-orph"`) < strings.Index(body, "</form>") {
		t.Error("the keep form is nested in the settings form")
	}
}

// Why (N9): deleting a backup of a deleted device used to send the admin to
// /devices/0/backups, a page that does not exist. Both the no-JS confirmation (its Cancel and
// trail) and the delete itself must lead back to Devices -> Backups, with the notice.
func TestOrphanDeleteGoesBackToTheBackupsPage(t *testing.T) {
	e, sb, _, _ := storageEnv(t)
	_, body := e.do(t, "GET", "/backups/70/delete", "admin", nil)
	if strings.Contains(body, "/devices/0") || strings.Contains(between(body, `id="crumbs"`, `</nav>`), "Settings") || !strings.Contains(body, `href="/tf/devices/backups"`) {
		t.Fatalf("the confirmation must link back to the settings:\n%s", body)
	}
	r, _ := e.do(t, "POST", "/backups/70/delete", "admin", url.Values{"csrf": {"tok"}})
	if loc := r.Header.Get("Location"); r.StatusCode != 303 || !strings.HasSuffix(loc, "/devices/backups?ok=deleted&n=1") {
		t.Fatalf("orphan delete: %d %q", r.StatusCode, loc)
	}
	if len(sb.deleted) != 1 || sb.deleted[0] != 70 {
		t.Fatalf("deleted %v", sb.deleted)
	}
	if _, body := e.do(t, "GET", "/devices/backups?ok=deleted&n=1", "admin", nil); !strings.Contains(body, "Backup deleted.") {
		t.Error("the settings page must confirm the delete")
	}
	// A device's own backup still goes back to the device.
	r, _ = e.do(t, "POST", "/backups/4/delete", "admin", url.Values{"csrf": {"tok"}})
	if loc := r.Header.Get("Location"); !strings.HasSuffix(loc, "/devices/1/backups?ok=deleted&n=1") {
		t.Errorf("device backup delete: %q", loc)
	}
}

// Why (N9): "Reset settings…" changes the sign-in method, the broker and the device networks
// at once. Without a fresh confirmation it opens "Confirm it's you" naming the reset and
// changes nothing; after it, every field row goes, but the internal rows stay: the setup
// marker (or the first-run setup would start again) and the live check pause (only Resume ends
// a pause). The reset is audited.
func TestSettingsResetNeedsStepUpAndKeepsInternalRows(t *testing.T) {
	var aud *fakeAudit
	e, svc, mem, st := sysEnvFull(t, false, func(d *Deps) { aud = d.Recorder.(*fakeAudit) })
	if r, _ := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.BACKUP_KEEP": {"4"}}); r.StatusCode != 303 {
		t.Fatalf("save: %d", r.StatusCode)
	}
	mem.rows["_setup_done"] = store.SystemSetting{Key: "_setup_done", Value: "1"}
	mem.rows[sysconfig.LivePausedKey] = store.SystemSetting{Key: sysconfig.LivePausedKey, Value: "1"}
	r, body := e.do(t, "POST", "/settings/system/reset", "admin", url.Values{"csrf": {"tok"}})
	if r.StatusCode != 403 || !strings.Contains(body, "To <b>reset all settings</b>, TasmoFleet") || !strings.Contains(body, `action="/tf/settings/system/stepup?tab=advanced"`) {
		t.Fatalf("without step-up: %d; the dialog must name the reset and come back to Advanced", r.StatusCode)
	}
	if _, ok := mem.rows["MQTT_URL"]; !ok {
		t.Fatal("a refused reset removed settings")
	}
	st.Store(true)
	r, _ = e.do(t, "POST", "/settings/system/reset", "admin", url.Values{"csrf": {"tok"}})
	if loc := r.Header.Get("Location"); r.StatusCode != 303 || !strings.HasSuffix(loc, "/settings/system?tab=advanced&ok=reset") {
		t.Fatalf("reset: %d %q", r.StatusCode, loc)
	}
	for _, k := range []string{"MQTT_URL", "MQTT_PASSWORD", "BACKUP_KEEP"} {
		if _, ok := mem.rows[k]; ok {
			t.Errorf("%s still stored", k)
		}
	}
	for _, k := range []string{"_setup_done", sysconfig.LivePausedKey} {
		if _, ok := mem.rows[k]; !ok {
			t.Errorf("internal row %s removed", k)
		}
	}
	if svc.Snapshot().MQTTURL != "" || svc.Snapshot().BackupKeep != 10 {
		t.Errorf("not at the defaults: %q keep=%d", svc.Snapshot().MQTTURL, svc.Snapshot().BackupKeep)
	}
	if ev := aud.events[len(aud.events)-1]; ev.Action != "sysconfig.reset" || ev.Result != "ok" || ev.Actor == "" || !strings.Contains(ev.Detail, "BACKUP_KEEP") {
		t.Errorf("audit %+v", ev)
	}
	if _, body := e.do(t, "GET", "/settings/system?tab=advanced&ok=reset", "admin", nil); !strings.Contains(body, "All settings are back at their defaults.") {
		t.Error("the page must confirm the reset")
	}
}

// Why: header principals cannot confirm (the proxy is their only authority), so they cannot
// reset; operators never reach the route.
func TestSettingsResetRefusedForHeaderPrincipalsAndOperators(t *testing.T) {
	e, _, mem, _ := sysEnv(t, true)
	r, body := e.do(t, "POST", "/settings/system/reset", "admin", url.Values{"csrf": {"tok"}}, "X-Test-Method", "header")
	if r.StatusCode != 403 || !strings.Contains(body, "Nothing was reset.") || len(mem.rows) == 0 {
		t.Fatalf("header principal: %d", r.StatusCode)
	}
	for _, m := range []string{"GET", "POST"} {
		if r, _ := e.do(t, m, "/settings/system/reset", "operator", url.Values{"csrf": {"tok"}}); r.StatusCode != 403 {
			t.Errorf("%s as operator: %d", m, r.StatusCode)
		}
	}
}

// Why: the Advanced tab carries the prototype's "Reset all settings" box; the button opens the
// dialog, and without JavaScript its link leads to a confirmation page that posts the reset.
func TestSettingsAdvancedOffersResetWithDialogAndPage(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	_, body := e.do(t, "GET", "/settings/system?tab=advanced", "admin", nil)
	for _, want := range []string{"Reset all settings", "Devices, backups and users are kept.",
		`href="/tf/settings/system/reset" data-dialog="dlg-reset"`, `<dialog id="dlg-reset"`, `action="/tf/settings/system/reset"`} {
		if !strings.Contains(body, want) {
			t.Errorf("advanced tab lacks %q", want)
		}
	}
	r, body := e.do(t, "GET", "/settings/system/reset", "admin", nil)
	if r.StatusCode != 200 || !strings.Contains(body, `action="/tf/settings/system/reset"`) || !strings.Contains(body, `href="/tf/settings/system?tab=advanced"`) {
		t.Fatalf("confirmation page: %d", r.StatusCode)
	}
}

// Why (#205): a user who deleted a backup directory by hand is left with rows that point
// nowhere. They must be recognisable in both lists, offer no Download or Restore (which can
// only fail), stay deletable so the entry can be removed, and the direct URLs must answer
// with a reason instead of an internal error.
func TestMissingFileRowsAreMarkedRefusedAndDeletable(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 3, 0, 0, 0, time.UTC)
	sb := &storageBackups{keepBackups: &keepBackups{adminBackups: &adminBackups{}, deviceOf: 1}, gone: map[model.BackupID]bool{70: true, 5: true}}
	sb.orphans = []model.Backup{
		{ID: 70, DeviceName: "gone plug", Kind: model.BackupConfigDump, TakenAt: t0, Size: 1024},
		{ID: 72, DeviceName: "fine plug", Kind: model.BackupConfigDump, TakenAt: t0.Add(-time.Hour), Size: 1024},
	}
	sb.list = []model.Backup{
		{ID: 5, DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: t0, Size: 4096},
		{ID: 6, DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: t0.Add(-time.Hour), Size: 4096},
	}
	e, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { d.Backups = sb; d.Restore = &fakeRestore{}; d.BackupFleet = &fakeFleet{} })

	_, body := e.do(t, "GET", "/devices/backups", "admin", nil)
	if n := strings.Count(body, "File missing"); n != 1 {
		t.Errorf("kept-backups list: %d File missing badges, want 1", n)
	}
	if strings.Contains(body, `href="/tf/backups/70"`) || !strings.Contains(body, `href="/tf/backups/72"`) {
		t.Error("only the present file may offer a Download")
	}
	if !strings.Contains(body, `data-dlg-action="/tf/backups/70/delete"`) {
		t.Error("the missing row must stay deletable")
	}

	_, body = e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if n := strings.Count(body, "File missing"); n != 1 {
		t.Errorf("device list: %d File missing badges, want 1", n)
	}
	if strings.Contains(body, `/backups/5/restore`) || strings.Contains(body, `href="/tf/backups/5"`) || !strings.Contains(body, `/backups/6/restore`) {
		t.Error("restore and download are offered for the present file only")
	}
	if !strings.Contains(body, `data-dlg-action="/tf/backups/5/delete"`) {
		t.Error("the missing row must stay deletable on the device")
	}

	for _, p := range []string{"/backups/5", "/backups/70", "/backups/5/restore"} {
		resp, b := e.do(t, "GET", p, "admin", nil)
		if resp.StatusCode == 500 || !strings.Contains(b, "missing") {
			t.Errorf("%s: %d, want a page that says the file is missing", p, resp.StatusCode)
		}
	}
	if resp, b := e.do(t, "GET", "/backups/70/delete", "admin", nil); resp.StatusCode != 200 || strings.Contains(b, "internal error") {
		t.Errorf("delete confirmation of a missing row: %d", resp.StatusCode)
	}
}

// unrefStorage adds the optional unreferenced-files list to the storage fake.
type unrefStorage struct {
	*storageBackups
	files []backup.UnreferencedFile
}

func (u *unrefStorage) Unreferenced(context.Context) ([]backup.UnreferencedFile, error) {
	return u.files, nil
}

// Why (#205): files in old backup folders that no backup entry points to used to be
// invisible, which looked like a half-finished migration. Settings -> Backups lists them
// (without the bulk delete of #622 the list is read-only: no delete or keep control, and it says
// so); with none, the section does not exist.
func TestSettingsBackupsListsUnreferencedFilesReadOnly(t *testing.T) {
	_, sb, _, _ := storageEnv(t)
	f := []backup.UnreferencedFile{{Path: "backups/85/20261027T104345Z-dmp.dmp", Size: 2048, ModTime: time.Date(2026, 10, 27, 10, 43, 45, 0, time.UTC)}}
	e, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { d.Backups = &unrefStorage{storageBackups: sb, files: f}; d.BackupFleet = &fakeFleet{} })
	_, body := e.do(t, "GET", "/devices/backups", "admin", nil)
	for _, want := range []string{"Unreferenced files", "backups/85/20261027T104345Z-dmp.dmp", "2.0 KiB", "admins can delete them"} {
		if !strings.Contains(body, want) {
			t.Errorf("section lacks %q", want)
		}
	}
	section := body[strings.Index(body, "Unreferenced files"):]
	if strings.Contains(section, "/delete") || strings.Contains(section, "bk-keep") {
		t.Error("the section is read-only: no delete or keep control")
	}
	e2, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { d.Backups = &unrefStorage{storageBackups: sb}; d.BackupFleet = &fakeFleet{} })
	if _, body := e2.do(t, "GET", "/devices/backups", "admin", nil); strings.Contains(body, "Unreferenced files") {
		t.Error("no section without files")
	}
}

// Why (#381, #409, #1127): the "N devices without a backup" link in the Storage line of the Backups page must open
// exactly the devices it counts. Link, chip and table rows come from one predicate; if any of them drifts the
// numbers stop agreeing and the click leads to a list that does not match the count.
func TestBackupsTileOpensTheListOfDevicesWithoutABackup(t *testing.T) {
	sb := &storageBackups{keepBackups: &keepBackups{adminBackups: &adminBackups{}, deviceOf: 1}}
	sb.usage = []store.BackupUsage{
		{Device: 1, Name: "kitchen", Runs: 2, Bytes: 10, Last: time.Now()}, // has backups
		{Device: 2, Name: "attic"},                       // none
		{Device: 0, Runs: 3, Bytes: 5, Last: time.Now()}, // deleted devices' backups: not a device
	}
	e, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { d.Backups = sb; d.BackupFleet = usageFleet(sb.usage) })

	_, page := e.do(t, "GET", "/devices/backups", "admin", nil)
	m := regexp.MustCompile(`<a class="bk-without" href="([^"]+)">(\d+) devices? without a backup</a>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the count is not a link: %s", page)
	}
	if m[1] != "/tf/devices/backups?filter=none" {
		t.Errorf("link href %q", m[1])
	}
	_, list := e.do(t, "GET", strings.TrimPrefix(m[1], "/tf"), "admin", nil)
	rows := regexp.MustCompile(`form="picker" name="id" value="(\d+)"`).FindAllStringSubmatch(list, -1)
	if len(rows) != 1 || rows[0][1] != "2" {
		t.Fatalf("list shows %v, want only device 2 (attic)", rows)
	}
	if strconv.Itoa(len(rows)) != m[2] {
		t.Errorf("the link counts %s, list shows %d", m[2], len(rows))
	}
	chip := regexp.MustCompile(`<a class="chip"[^>]*aria-current="page"[^>]*><span class="chip-l">No backup</span><span class="chip-n">(\d+)</span>`).FindStringSubmatch(squash(list))
	if chip == nil || chip[1] != m[2] {
		t.Errorf("the active chip must say No backup with the link's count %s, got %v", m[2], chip)
	}
}

// Why (#1357): a person who types "abc" into Audit retention must read what to enter, not the Go parser's
// `time: invalid duration "abc"`. A days field takes whole days, so its sentence names days; a duration field
// that is not a days field keeps the duration sentence from config. The message is the same at the input,
// in the summary and on the tab badge (one text, three places), and nothing Go-like reaches the browser.
func TestRefusedParseErrorsReadAsPlainSentences(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	post := func(key, val string) string {
		t.Helper()
		r, body := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, key: {val}})
		if r.StatusCode != 422 {
			t.Fatalf("%s=%q: status %d, want a refusal", key, val, r.StatusCode)
		}
		for _, bad := range []string{"strconv", "time:", "invalid duration", "invalid syntax", "ParseAddr", "ParsePrefix", "netip"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s=%q: the page carries Go text %q", key, val, bad)
			}
		}
		return body
	}

	const days = "Enter a whole number of days, such as 30."
	body := post("v.AUDIT_RETENTION", "abc")
	wantFieldError(t, body, "v.AUDIT_RETENTION", days)
	if got := fieldHTML(t, body, "AUDIT_RETENTION"); !strings.Contains(got, days) {
		t.Errorf("the message is not at the field: %.400s", got)
	}

	// A value that is a duration keeps config's own range text: only a value that is no duration at all gets the days sentence.
	if body := post("v.AUDIT_RETENTION", "1h"); strings.Contains(body, days) {
		t.Error("a duration below the minimum must keep the range message, not be told to enter days")
	}

	// A duration that is not a days field says what a duration looks like.
	if body := post("v.TELEPERIOD", "abc"); !strings.Contains(body, "Enter a duration such as 720h (30 days).") {
		t.Error("a duration field must say what a duration looks like")
	}
	if body := post("v.DEVICE_NETWORKS", "10.0.0.300/24"); !strings.Contains(body, "10.0.0.300/24 is not a network. Enter networks such as 192.168.1.0/24, separated by commas.") {
		t.Error("a network list must name the item and what to enter")
	}
}

// Why (#1358): the save bar compares a field with what is STORED. After a refused save the page draws the typed
// value (so the person can fix it), and the script used to take that as the baseline: the bar read "No unsaved
// changes" next to a rejected value. The server therefore draws the stored value next to the typed one, on every
// render, in the form the control posts it. A secret has nothing to compare (it is never rendered back), and a
// setting the environment fixes has no control.
func TestEveryRenderCarriesTheStoredValueNextToThePostedOne(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	stored := func(body, key string) (string, bool) {
		m := regexp.MustCompile(`data-key="` + key + `"( data-sys-stored="([^"]*)")?`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no wrapper for %s", key)
		}
		return m[2], m[1] != ""
	}
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	for key, want := range map[string]string{
		"AUDIT_RETENTION":       "365",   // a days field: days, as the input shows them
		"METRICS_DEVICE_LABELS": "false", // a switch: what the toggle posts
		"LOG_LEVEL":             "info",  // a segmented choice: the checked option
	} {
		if got, has := stored(page, key); !has || got != want {
			t.Errorf("fresh page: %s stored = %q (present %v), want %q", key, got, has, want)
		}
	}
	if got, has := stored(page, "METRICS_TOKEN"); has {
		t.Errorf("a secret carries a stored value %q: it is never rendered back", got)
	}
	e2, _, _, _ := sysEnvFull(t, true, nil, "TASMOFLEET_METRICS_TOKEN=fake-env-token-6")
	_, locked := e2.do(t, "GET", "/settings/system", "admin", nil)
	if got, has := stored(locked, "METRICS_TOKEN"); has {
		t.Errorf("a setting the environment fixes carries a stored value %q: it has no control", got)
	}

	r, body := e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.AUDIT_RETENTION": {"abc"},
		"b.METRICS_DEVICE_LABELS": {"1"}, "v.METRICS_DEVICE_LABELS": {"true"}})
	if r.StatusCode != 422 {
		t.Fatalf("status %d, want a refusal", r.StatusCode)
	}
	if got, _ := stored(body, "AUDIT_RETENTION"); got != "365" {
		t.Errorf("a refused save: stored = %q, want the stored 365 (not the typed value)", got)
	}
	if in := inputTag(t, body, "v.AUDIT_RETENTION"); !strings.Contains(in, `value="abc"`) {
		t.Errorf("the input must still show what was typed: %s", in)
	}
	if got, _ := stored(body, "METRICS_DEVICE_LABELS"); got != "false" {
		t.Errorf("a switch turned on in a refused save: stored = %q, want false", got)
	}
	if !strings.Contains(inputTag(t, body, "v.METRICS_DEVICE_LABELS"), "checked") {
		t.Error("the switch must still show what was posted")
	}
}

// Why (#1358): the broker is three controls (host, port, TLS) that post as mqtt.*, not as v.MQTT_URL, so they carry
// the stored broker on their own group. A refused save that changed the broker draws the typed host; the stored one
// must still be on the page for the save bar to compare with.
func TestBrokerGroupCarriesTheStoredBrokerAfterARefusedSave(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	const stored = `data-sys-stored-host="broker.lan" data-sys-stored-port="1883" data-sys-stored-tls="0"`
	if _, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil); !strings.Contains(page, stored) {
		t.Errorf("a fresh page lacks the stored broker %s", stored)
	}
	r, body := e.do(t, "POST", "/settings/system?tab=mqtt", "admin", url.Values{"csrf": {"tok"}, "mqtt.host": {"other.lan"}, "mqtt.port": {"1884"},
		"v.AUDIT_RETENTION": {"abc"}})
	if r.StatusCode != 422 {
		t.Fatalf("status %d, want a refusal", r.StatusCode)
	}
	if !strings.Contains(body, stored) {
		t.Errorf("a refused save lacks the stored broker %s", stored)
	}
	if in := inputTag(t, body, "mqtt.host"); !strings.Contains(in, `value="other.lan"`) {
		t.Errorf("the host input must show what was typed: %s", in)
	}
}

// Why (#1378, #1358): a broker host that cannot be parsed is refused before the broker URL is composed, so the page
// was drawn from the stored URL: the host input came back with the stored host, or empty on a fresh install, and
// the person could not see what they typed to fix it. A refused broker edit shows the typed host, port and TLS; the
// save bar still compares with the stored broker (data-sys-stored-*), so the unsaved edit reads as unsaved; nothing is
// stored; and the typed parts live only in that one answer (a reload draws the stored broker again).
func TestRefusedBrokerHostShowsWhatWasTyped(t *testing.T) {
	e, svc, mem, _ := sysEnv(t, true)
	before, rowBefore := svc.Snapshot().MQTTURL, mem.rows["MQTT_URL"]
	r, body := e.do(t, "POST", "/settings/system?tab=mqtt", "admin", url.Values{"csrf": {"tok"}, "mqtt.host": {"bad host"}, "mqtt.port": {"1884"}, "mqtt.tls": {"1"}})
	if r.StatusCode != 422 {
		t.Fatalf("status %d, want a refusal", r.StatusCode)
	}
	in := inputTag(t, body, "mqtt.host")
	if !strings.Contains(in, `value="bad host"`) {
		t.Errorf("the host input must show what was typed: %s", in)
	}
	if port := inputTag(t, body, "mqtt.port"); !strings.Contains(port, `value="1884"`) {
		t.Errorf("the port input must show what was typed: %s", port)
	}
	if tls := inputTag(t, body, "mqtt.tls"); !strings.Contains(tls, "checked") {
		t.Errorf("the TLS switch must show what was typed: %s", tls)
	}
	if !strings.Contains(body, `data-sys-stored-host="broker.lan" data-sys-stored-port="1883" data-sys-stored-tls="0"`) {
		t.Error("the stored broker must stay on the page for the save bar to compare with")
	}
	if mem.rows["MQTT_URL"] != rowBefore || svc.Snapshot().MQTTURL != before {
		t.Error("a refused broker edit changed the stored broker")
	}
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	if in := inputTag(t, page, "mqtt.host"); !strings.Contains(in, `value="broker.lan"`) {
		t.Errorf("a reload must draw the stored broker again: %s", in)
	}
}
