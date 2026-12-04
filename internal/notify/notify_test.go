package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
)

var t0 = time.Date(2026, 10, 31, 3, 12, 7, 0, time.UTC)

func baseConfig() config.Config {
	return config.Config{NotifyUpdate: true, NotifyUpdateWhen: config.NotifyWhenAny, NotifyBackup: true, NotifySnapshot: true,
		NotifyWebhookFormat: config.NotifyFormatJSON, NotifyWebhookAuth: config.NotifyAuthNone, NotifyWebhookHeader: "Authorization",
		NotifySMTPPort: 587, NotifySMTPSecurity: config.NotifySecStartTLS, PublicURL: "http://tasmofleet.local"}
}

func newDispatcher(c *config.Config, log *bytes.Buffer) *Dispatcher {
	o := Options{Config: func() config.Config { return *c }, Now: func() time.Time { return t0 }, RetryDelay: time.Millisecond}
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	if log != nil {
		o.Log = slog.New(slog.NewTextHandler(log, nil))
	}
	return New(o)
}

// Why (#1513): the message names its devices in one whole phrase per count form, so a single device reads "1 device"
// and a translation gets complete texts rather than a noun with an "s" added.
func TestUpdateMessagesNameTheirDevicesPerCountForm(t *testing.T) {
	at := time.Date(2026, 10, 31, 3, 12, 7, 0, time.UTC)
	for _, c := range []struct {
		ok, failed, cancelled int
		target, want          string
	}{
		{1, 0, 0, "16.1.0", "1 device to 16.1.0"},
		{11, 1, 0, "16.1.0", "12 devices to 16.1.0; 1 failed"},
		{0, 1, 0, "", "1 device; 1 failed"},
		{0, 0, 2, "", "2 devices"},
	} {
		if got := UpdateFinished(baseConfig(), 1, c.ok, c.failed, c.cancelled, c.target, at).Text; got != c.want {
			t.Errorf("finished %+v: %q, want %q", c, got, c.want)
		}
	}
	if got := UpdateNotStarted(baseConfig(), 5, 3, "16.1.0", at, at).Text; !strings.HasPrefix(got, "TX-0005 (Update to Tasmota 16.1.0, 3 devices) was planned") {
		t.Errorf("not started, several devices: %q", got)
	}
}

// Why: the person chose which events they want. A message for an event they switched off (or for
// a successful update when they only want problems) is noise, and the reason they would switch
// the whole thing off.
func TestOnlySelectedEventsAreSent(t *testing.T) {
	ok, partial, failed := UpdateFinished(baseConfig(), 1, 3, 0, 0, "1", t0), UpdateFinished(baseConfig(), 2, 2, 1, 0, "1", t0), UpdateFinished(baseConfig(), 3, 0, 2, 0, "1", t0)
	cancelled := UpdateFinished(baseConfig(), 4, 0, 0, 2, "1", t0)
	bk, sn := BackupFailed(baseConfig(), 5, []FailedDevice{{Name: "a"}}, t0), SnapshotFailed(baseConfig(), "disk full", t0)
	cases := []struct {
		name string
		mod  func(*config.Config)
		ev   Event
		want bool
	}{
		{"update any: ok", func(*config.Config) {}, ok, true},
		{"update problems: ok is not sent", func(c *config.Config) { c.NotifyUpdateWhen = config.NotifyWhenProblems }, ok, false},
		{"update problems: partial", func(c *config.Config) { c.NotifyUpdateWhen = config.NotifyWhenProblems }, partial, true},
		{"update problems: failed", func(c *config.Config) { c.NotifyUpdateWhen = config.NotifyWhenProblems }, failed, true},
		{"update problems: a cancel by the person is no problem", func(c *config.Config) { c.NotifyUpdateWhen = config.NotifyWhenProblems }, cancelled, false},
		{"update off", func(c *config.Config) { c.NotifyUpdate = false }, failed, false},
		{"backup off", func(c *config.Config) { c.NotifyBackup = false }, bk, false},
		{"backup on", func(*config.Config) {}, bk, true},
		{"snapshot off", func(c *config.Config) { c.NotifySnapshot = false }, sn, false},
		{"unknown event", func(*config.Config) {}, Event{Name: "x"}, false},
	}
	for _, tc := range cases {
		c := baseConfig()
		tc.mod(&c)
		if got := Selected(c, tc.ev); got != tc.want {
			t.Errorf("%s: Selected = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Why: Emit is the one entry point of the app. It must send to the channel that is on and
// nothing when the event is not selected, so a request count is the real proof.
func TestEmitSendsOnlySelectedEventsToEnabledChannels(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := baseConfig()
	c.NotifyWebhook, c.NotifyWebhookURL, c.NotifyUpdateWhen = true, srv.URL, config.NotifyWhenProblems
	d := newDispatcher(&c, nil)
	d.Emit(UpdateFinished(c, 1, 5, 0, 0, "1", t0))
	d.Emit(UpdateFinished(c, 2, 4, 1, 0, "1", t0))
	d.Wait()
	if hits.Load() != 1 {
		t.Fatalf("webhook got %d requests, want 1 (only the partial transaction)", hits.Load())
	}
	if st := d.Status(Webhook); !st.Delivery.OK || st.Delivery.Context != "job TX-0002 (partial)" {
		t.Errorf("status = %+v, want the partial update recorded as delivered", st.Delivery)
	}
	if st := d.Status(Email); !st.Delivery.At.IsZero() {
		t.Errorf("e-mail is off but has a delivery: %+v", st.Delivery)
	}
}

// Why: the Home Assistant preset promises "the same JSON, POST to the webhook URL": an automation
// reads trigger.json.event. The generic format and the preset must not drift apart.
func TestWebhookBodyIsTheSameJSONForGenericAndHomeAssistant(t *testing.T) {
	for _, format := range []string{config.NotifyFormatJSON, config.NotifyFormatHomeAssistant} {
		var got map[string]string
		var ctype, method string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctype, method = r.Header.Get("Content-Type"), r.Method
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &got); err != nil {
				t.Errorf("%s: body is not JSON: %v", format, err)
			}
		}))
		c := baseConfig()
		c.NotifyWebhook, c.NotifyWebhookURL, c.NotifyWebhookFormat = true, srv.URL+"/api/webhook/tf-notify-9c1f", format
		d := newDispatcher(&c, nil)
		d.Emit(UpdateFinished(c, 41, 11, 1, 0, "16.1.0", t0))
		d.Wait()
		srv.Close()
		want := map[string]string{"event": "update.finished", "result": "partial", "title": "Job TX-0041: 11 ok, 1 failed",
			"text": "12 devices to 16.1.0; 1 failed", "url": "http://tasmofleet.local/transactions/41", "time": "2026-10-31T03:12:07Z"}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q", format, k, got[k], v)
			}
		}
		if method != "POST" || ctype != "application/json" {
			t.Errorf("%s: %s with %q, want POST application/json", format, method, ctype)
		}
	}
}

// Why: the secret header is the only protection of an open receiver; it must be sent when asked
// for and never when authentication is "none" (a stale stored secret must not leak).
func TestWebhookSecretHeaderOnlyWhenSelected(t *testing.T) {
	for _, auth := range []string{config.NotifyAuthHeader, config.NotifyAuthNone} {
		var hdr string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hdr = r.Header.Get("X-Token") }))
		c := baseConfig()
		c.NotifyWebhook, c.NotifyWebhookURL, c.NotifyWebhookAuth, c.NotifyWebhookHeader, c.NotifyWebhookSecret = true, srv.URL, auth, "X-Token", "s3cret-value"
		d := newDispatcher(&c, nil)
		if _, err := d.Test(t.Context(), Webhook, c); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if want := map[string]string{config.NotifyAuthHeader: "s3cret-value", config.NotifyAuthNone: ""}[auth]; hdr != want {
			t.Errorf("auth %s: header = %q, want %q", auth, hdr, want)
		}
	}
}

// Why: a failed delivery is recorded so the page can say why, and the record, the log and the
// error must never carry the secret or the address (a Home Assistant webhook id is a secret too).
func TestFailureIsRecordedWithoutSecrets(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close() // nothing listens there any more: connection refused
	for _, target := range []string{srv.URL, closedURL} {
		var log bytes.Buffer
		c := baseConfig()
		c.NotifyWebhook, c.NotifyWebhookURL, c.NotifyWebhookAuth, c.NotifyWebhookSecret = true, target+"/api/webhook/hook-id-123", config.NotifyAuthHeader, "s3cret-value"
		d := newDispatcher(&c, &log)
		a, err := d.Test(t.Context(), Webhook, c)
		if err != nil {
			t.Fatal(err)
		}
		if a.OK || a.Detail == "" {
			t.Fatalf("attempt = %+v, want a recorded failure with a reason", a)
		}
		st := d.Status(Webhook)
		if st.Test != a {
			t.Errorf("status test = %+v, want the attempt %+v", st.Test, a)
		}
		for _, text := range []string{a.Detail, log.String()} {
			for _, leak := range []string{"s3cret-value", "hook-id-123"} {
				if strings.Contains(text, leak) {
					t.Errorf("%q leaks %q", text, leak)
				}
			}
		}
	}
}

// Why: "one retry max" (the receiver may be restarting) but a refusal such as 404 will not get
// better, and a receiver that is down must not be hammered.
func TestWebhookRetriesOnceOnServerErrorNeverOnRefusal(t *testing.T) {
	for _, tc := range []struct {
		name     string
		codes    []int
		wantReqs int32
		wantOK   bool
	}{
		{"503 then 200 succeeds on the retry", []int{503, 200}, 2, true},
		{"503 twice stops after the retry", []int{503, 503, 200}, 2, false},
		{"404 is not retried", []int{404, 200}, 1, false},
	} {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.codes[min(int(n.Add(1))-1, len(tc.codes)-1)])
		}))
		c := baseConfig()
		c.NotifyWebhook, c.NotifyWebhookURL = true, srv.URL
		a, _ := newDispatcher(&c, nil).Test(t.Context(), Webhook, c)
		srv.Close()
		if n.Load() != tc.wantReqs || a.OK != tc.wantOK {
			t.Errorf("%s: %d requests, ok=%v (%s); want %d, %v", tc.name, n.Load(), a.OK, a.Detail, tc.wantReqs, tc.wantOK)
		}
	}
}

// Why: the secret header must not follow a redirect to another host.
func TestWebhookDoesNotFollowARedirectToAnotherHost(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	// 127.0.0.1 and "localhost" are different hosts for the redirect rule.
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1), http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	c := baseConfig()
	c.NotifyWebhook, c.NotifyWebhookURL, c.NotifyWebhookAuth, c.NotifyWebhookSecret = true, redir.URL, config.NotifyAuthHeader, "s3cret-value"
	a, _ := newDispatcher(&c, nil).Test(t.Context(), Webhook, c)
	if a.OK || leaked.Load() != 0 {
		t.Fatalf("ok=%v, other host got %d requests (%s); want a refused redirect", a.OK, leaked.Load(), a.Detail)
	}
}

// Why: a double click on "Send test" must not send twice.
func TestTestIsRateLimitedPerChannel(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n.Add(1) }))
	defer srv.Close()
	c := baseConfig()
	c.NotifyWebhook, c.NotifyWebhookURL = true, srv.URL
	d := newDispatcher(&c, nil)
	if _, err := d.Test(t.Context(), Webhook, c); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Test(t.Context(), Webhook, c); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("second test err = %v, want ErrTooSoon", err)
	}
	if n.Load() != 1 {
		t.Fatalf("%d requests, want 1", n.Load())
	}
}

// Why (#685): a name alone does not find a device and does not say whether the person must act.
// One backup message per run lists each failed device with where it is and why it failed, and it
// must stay readable when many devices fail.
func TestBackupMessageListsDevicesAndCapsTheList(t *testing.T) {
	failed := make([]FailedDevice, 13)
	for i := range failed {
		n := string(rune('a' + i))
		failed[i] = FailedDevice{Name: "dev" + n, Hostname: "tasmota-" + n, Address: "192.0.2." + string(rune('1'+i%9)), Reason: "The device did not answer"}
	}
	ev := BackupFailed(baseConfig(), 40, failed, t0)
	if ev.Title != "Scheduled backup: 13 of 40 devices failed" || !strings.HasSuffix(ev.Text, "\nand 3 more") || strings.Contains(ev.Text, "devk") {
		t.Fatalf("event = %+v", ev)
	}
	lines := strings.Split(ev.Text, "\n")
	if len(lines) != 12 || lines[0] != "Failed:" || lines[1] != "- deva (tasmota-a, 192.0.2.1): The device did not answer" {
		t.Errorf("text = %q, want a header, 10 device lines and the rest counted", ev.Text)
	}
	if ev.URL != "http://tasmofleet.local/devices/backups?filter=failed" || ev.Path != "/devices/backups?filter=failed" {
		t.Errorf("link %q, path %q: the message must open the failed devices, not the whole fleet", ev.URL, ev.Path)
	}
	if got := Link(config.Config{}, "/x"); got != "" {
		t.Errorf("link without PUBLIC_URL = %q, want empty", got)
	}
}

// Why (#685): a line says what the person can use. An empty hostname, or one that repeats the
// address or the name, is noise; a device without a reason still gets its line.
func TestBackupMessageLeavesOutRedundantParts(t *testing.T) {
	ev := BackupFailed(baseConfig(), 5, []FailedDevice{
		{Name: "a", Hostname: "a-host", Address: "192.0.2.1", Reason: "r1"},
		{Name: "b", Address: "192.0.2.2", Reason: "r2"},
		{Name: "c", Hostname: "192.0.2.3", Address: "192.0.2.3", Reason: "r3"},
		{Name: "d", Hostname: "d", Address: "192.0.2.4:8080", Reason: "r4"},
		{Name: "e", Hostname: "e-host", Address: "192.0.2.5"},
	}, t0)
	want := "Failed:\n- a (a-host, 192.0.2.1): r1\n- b (192.0.2.2): r2\n- c (192.0.2.3): r3\n- d (192.0.2.4:8080): r4\n- e (e-host, 192.0.2.5)"
	if ev.Text != want {
		t.Errorf("text =\n%s\nwant\n%s", ev.Text, want)
	}
}

// Why (#685): every channel carries the same words. The ntfy headline stays the one-line title
// (a line break in a header makes the request fail); the lines go in the body.
func TestBackupMessageIsTheSameOnEveryChannel(t *testing.T) {
	ev := BackupFailed(baseConfig(), 2, []FailedDevice{{Name: "a", Hostname: "a-host", Address: "192.0.2.1", Reason: "The device did not answer"}}, t0)
	r := ntfyRequest(ev)
	var title string
	for _, h := range r.headers {
		if h[0] == "Title" {
			title = h[1]
		}
	}
	if title != "Scheduled backup: 1 of 2 devices failed" || string(r.body) != ev.Text {
		t.Errorf("ntfy title %q body %q", title, r.body)
	}
	if g := gotifyRequest(ev); !strings.Contains(string(g.body), "192.0.2.1") || !strings.Contains(string(g.body), "The device did not answer") {
		t.Errorf("gotify body %s", g.body)
	}
	if j := WebhookJSON(ev, false); !strings.Contains(j, "192.0.2.1") || !strings.Contains(j, "The device did not answer") {
		t.Errorf("webhook json %s", j)
	}
	if m := string(buildMessage(&mail.Address{Address: "tf@example.test"}, []*mail.Address{{Address: "me@example.test"}}, ev)); !strings.Contains(m, "192.0.2.1") {
		t.Errorf("mail has no address: %s", m)
	}
}

// Why (review): a secret header sent to an https address must not follow a redirect to http on the
// same host, where it would travel in clear text.
func TestWebhookRefusesARedirectFromHTTPSToPlainHTTP(t *testing.T) {
	cl := newWebhookClient()
	mk := func(u string) *http.Request { r, _ := http.NewRequest("POST", u, nil); return r }
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"https://hass.lan/h", "http://hass.lan/h", false},
		{"https://hass.lan/h", "https://hass.lan/other", true},
		{"http://hass.lan/h", "https://hass.lan/h", true},
		{"http://hass.lan/h", "http://elsewhere.lan/h", false},
	} {
		err := cl.CheckRedirect(mk(tc.to), []*http.Request{mk(tc.from)})
		if (err == nil) != tc.ok {
			t.Errorf("%s -> %s: err=%v, want ok=%v", tc.from, tc.to, err, tc.ok)
		}
	}
}

// Why: a failed scheduled snapshot must lead to the page that shows it, System, Snapshots. The link
// pointed at the Settings Backups tab (the device backups) since 0.27.0, where the snapshot schedule had
// already moved to its own page.
func TestSnapshotFailedLinksToTheSnapshotsPage(t *testing.T) {
	ev := SnapshotFailed(baseConfig(), "disk full", t0)
	if ev.URL != "http://tasmofleet.local/settings/system/snapshots" {
		t.Errorf("snapshot failure links to %q", ev.URL)
	}
}

// Why (#540): the browser tabs get the events the person chose, once, even when no webhook or
// e-mail is switched on (the browser is its own opt-in, per browser). The test event of the
// "Send test" buttons is meant for one channel and must never pop up in every open tab.
func TestBrowserHookGetsSelectedEventsOnceWithoutAnyChannel(t *testing.T) {
	c := baseConfig()
	c.NotifyUpdateWhen = config.NotifyWhenProblems
	c.NotifySnapshot = false
	var got []Event
	o := Options{Config: func() config.Config { return c }, Now: func() time.Time { return t0 }, Browser: func(ev Event) { got = append(got, ev) }}
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	d := New(o)
	d.Emit(UpdateFinished(c, 1, 5, 0, 0, "1", t0))              // ok, the person wants problems only
	d.Emit(UpdateFinished(c, 2, 4, 1, 0, "1", t0))              // partial
	d.Emit(BackupFailed(c, 3, []FailedDevice{{Name: "a"}}, t0)) // on
	d.Emit(SnapshotFailed(c, "disk full", t0))                  // switched off
	if _, err := d.Test(t.Context(), Webhook, c); err != nil {  // no URL: fails, but must not reach the browser
		t.Fatal(err)
	}
	d.Wait()
	if len(got) != 2 || got[0].Name != EventUpdateFinished || got[1].Name != EventBackupFailed {
		t.Fatalf("browser hook got %+v, want the partial update and the backup failure", got)
	}
	if got[0].Path != "/transactions/2" || got[1].Path != "/devices/backups?filter=failed" {
		t.Errorf("paths = %q, %q: a click on the notification must open the page the message links to", got[0].Path, got[1].Path)
	}
}

// Why (#601): a skipped scheduled backup is a scheduled backup that did not happen, so it travels
// as the existing scheduled-backup event under the existing setting; it must say which time was
// skipped and where to look, and switching scheduled-backup notifications off must silence it.
func TestBackupMissedIsTheScheduledBackupEventWithTheSkippedTime(t *testing.T) {
	c := baseConfig()
	slot := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)
	ev := BackupMissed(c, slot, slot.Add(2*time.Hour))
	if ev.Name != EventBackupFailed || !Selected(c, ev) {
		t.Fatalf("event %q selected=%v; want the scheduled-backup event, on by default", ev.Name, Selected(c, ev))
	}
	for _, want := range []string{"Tue 3 Nov 03:00", "05:00", "60 minutes"} {
		if !strings.Contains(ev.Text, want) {
			t.Errorf("text %q lacks %q", ev.Text, want)
		}
	}
	if !strings.HasSuffix(ev.URL, "/devices/backups") || ev.Path != "/devices/backups" {
		t.Errorf("link %q, path %q: both should open the Backups page", ev.URL, ev.Path)
	}
	c.NotifyBackup = false
	if Selected(c, ev) {
		t.Error("with scheduled-backup notifications off the skipped run must stay silent")
	}
}

// Why (#602): a skipped scheduled snapshot is a snapshot that did not happen, so it travels as the
// existing snapshot failure event under the existing setting, names the skipped time, and opens
// System, Snapshots (where the schedule and the skip are shown).
func TestSnapshotMissedIsTheSnapshotFailureEventWithTheSkippedTime(t *testing.T) {
	c := baseConfig()
	slot := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)
	ev := SnapshotMissed(c, slot, slot.Add(2*time.Hour))
	if ev.Name != EventSnapshotFailed || !Selected(c, ev) {
		t.Fatalf("event %q selected=%v; want the snapshot failure event, on by default", ev.Name, Selected(c, ev))
	}
	for _, want := range []string{"Tue 3 Nov 03:00", "05:00", "60 minutes", "skipped"} {
		if !strings.Contains(ev.Text, want) {
			t.Errorf("text %q lacks %q", ev.Text, want)
		}
	}
	if !strings.HasSuffix(ev.URL, "/settings/system/snapshots") || ev.Path != "/settings/system/snapshots" {
		t.Errorf("link %q, path %q: both should open the Snapshots page", ev.URL, ev.Path)
	}
	c.NotifySnapshot = false
	if Selected(c, ev) {
		t.Error("with snapshot notifications off the skipped snapshot must stay silent")
	}
}

// Why (#603, #604): a scheduled update that did not start because TasmoFleet was down is something the
// person planned and nobody sees otherwise. It follows the update setting (no switch of its own), is sent
// under "only problems" too, ranks as a problem on ntfy and Gotify, words the mockup's message and opens the
// transaction.
func TestUpdateNotStartedFollowsTheUpdateSettingAndIsAProblem(t *testing.T) {
	c := baseConfig()
	// The start comes from the store, which reads times back in UTC; the text must read on the server's clock.
	start := time.Date(2026, 11, 5, 3, 0, 0, 0, time.Local).UTC()
	ev := UpdateNotStarted(c, 8, 12, "16.1.0", start, start.Add(72*time.Minute))
	if ev.Name != EventUpdateNotStarted || ev.Result != ResultNotStarted || ev.Title != "Scheduled update not started" {
		t.Fatalf("event %q result %q title %q", ev.Name, ev.Result, ev.Title)
	}
	want := "TX-0008 (Update to Tasmota 16.1.0, 12 devices) was planned for Thu, Nov 5 at 03:00. TasmoFleet was down and was not back within 60 minutes, " +
		"so the update was not started and no device was changed. Plan it again to run it."
	if ev.Text != want {
		t.Fatalf("text\n%q\nwant\n%q", ev.Text, want)
	}
	if ev.Path != "/transactions/8" || !strings.HasSuffix(ev.URL, "/transactions/8") || !ev.Time.Equal(start.Add(72*time.Minute)) {
		t.Fatalf("path %q url %q time %v: the transaction page, at the time TasmoFleet was back", ev.Path, ev.URL, ev.Time)
	}
	for _, tc := range []struct {
		name string
		mod  func(*config.Config)
		want bool
	}{
		{"any", func(*config.Config) {}, true},
		{"only problems", func(c *config.Config) { c.NotifyUpdateWhen = config.NotifyWhenProblems }, true},
		{"update notifications off", func(c *config.Config) { c.NotifyUpdate = false }, false},
	} {
		c := baseConfig()
		tc.mod(&c)
		if got := Selected(c, ev); got != tc.want {
			t.Errorf("%s: Selected = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !problem(ev) {
		t.Error("a planned update that did not start must rank as a problem (ntfy, Gotify priority)")
	}
	if one := UpdateNotStarted(c, 9, 1, "", start, start); !strings.HasPrefix(one.Text, "TX-0009 (Update, 1 device) was planned") {
		t.Errorf("without one target release: %q", one.Text)
	}
}

// Why (#1107, A6-025): a message names the job the way the Activity page does ("TX-0041"); "Update job #41" matched
// nothing a person could look up, and a webhook filter or a message in the phone must show the same id as the page.
func TestUpdateEventsNameTheJobLikeTheActivityPage(t *testing.T) {
	at := time.Date(2026, 10, 31, 3, 12, 7, 0, time.UTC)
	fin := UpdateFinished(baseConfig(), 41, 11, 1, 0, "16.1.0", at)
	if fin.Title != "Job TX-0041: 11 ok, 1 failed" || fin.Context != "job TX-0041 (partial)" {
		t.Errorf("finished: title %q, context %q", fin.Title, fin.Context)
	}
	not := UpdateNotStarted(baseConfig(), 41, 2, "16.1.0", at, at)
	if !strings.Contains(not.Text, "TX-0041 (Update to Tasmota 16.1.0, 2 devices)") || not.Context != "job TX-0041 (not_started)" {
		t.Errorf("not started: text %q, context %q", not.Text, not.Context)
	}
	if fin.Path != "/transactions/41" {
		t.Errorf("the link keeps the bare number, got %q", fin.Path)
	}
}
