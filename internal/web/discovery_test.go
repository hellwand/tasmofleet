package web

import (
	"context"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

type fakeDiscovery struct {
	mu        sync.Mutex
	props     []discovery.Proposal
	scan      discovery.ScanStatus
	started   [][]netip.Prefix
	startErr  error
	accepted  []int64
	versions  []string
	dismissed []int64
	ignored   []discovery.Proposal
	undismiss []int64
	unproven  bool // AcceptVersion demands the unverified-move confirmation
	confirmed []string
	passwords []string // discovery.DevicePassword of each AcceptVersion
	unident   []discovery.Unidentified
	consume   bool            // Accept takes the proposal off the list, like the service (the second try finds nothing)
	acceptErr map[int64]error // AcceptVersion fails for these proposals with the error (ErrNeedsPassword, ...), adding nothing

	dismissVersions, undismissVersions []string // the version each Dismiss and Undismiss carried

	explained  []string // the lookup texts of Explain (#713)
	explainOut discovery.Explanation
	explainErr error
}

func (f *fakeDiscovery) Explain(_ context.Context, query string) (discovery.Explanation, error) {
	f.explained = append(f.explained, query)
	return f.explainOut, f.explainErr
}

func (f *fakeDiscovery) Unidentified() []discovery.Unidentified { return f.unident }

func (f *fakeDiscovery) Ignored(context.Context) ([]discovery.Proposal, error) { return f.ignored, nil }
func (f *fakeDiscovery) Undismiss(_ context.Context, _ string, id int64, version string) error {
	f.undismiss, f.undismissVersions = append(f.undismiss, id), append(f.undismissVersions, version)
	for i, p := range f.ignored { // like the service: the proposal is open again
		if p.ID == id {
			f.props = append(f.props, p)
			f.ignored = append(f.ignored[:i:i], f.ignored[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeDiscovery) Proposals(context.Context) ([]discovery.Proposal, error) { return f.props, nil }
func (f *fakeDiscovery) StartScan(_ context.Context, _ string, c []netip.Prefix) (discovery.ScanID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, c)
	return "abc123", f.startErr
}
func (f *fakeDiscovery) CancelScan(context.Context, string, discovery.ScanID) error { return nil }
func (f *fakeDiscovery) Accept(_ context.Context, _ string, id int64) (model.DeviceID, error) {
	if f.consume && !f.take(id) {
		return 0, discovery.ErrNotFound
	}
	f.accepted = append(f.accepted, id)
	return 5, nil
}
func (f *fakeDiscovery) AcceptVersion(ctx context.Context, actor string, id int64, v string) (model.DeviceID, error) {
	if f.unproven {
		const target = "10.0.0.51:80"
		if !inventory.UnverifiedMoveConfirmed(ctx, target) {
			return 0, &discovery.UnprovenMoveError{Target: target, WebAuth: true, Record: strings.Repeat("a1", 32)}
		}
		f.confirmed = append(f.confirmed, target)
	}
	f.versions = append(f.versions, v)
	f.passwords = append(f.passwords, discovery.DevicePassword(ctx))
	if err := f.acceptErr[id]; err != nil {
		return 0, err
	}
	return f.Accept(ctx, actor, id)
}

// take removes proposal id from the list and says whether it was there.
func (f *fakeDiscovery) take(id int64) bool {
	for i, p := range f.props {
		if p.ID == id {
			f.props = append(f.props[:i:i], f.props[i+1:]...)
			return true
		}
	}
	return false
}

func (f *fakeDiscovery) Dismiss(_ context.Context, _ string, id int64, version string) error {
	f.dismissed, f.dismissVersions = append(f.dismissed, id), append(f.dismissVersions, version)
	return nil
}
func (f *fakeDiscovery) Scan(id discovery.ScanID) (discovery.ScanStatus, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scan, id == f.scan.ID
}
func (f *fakeDiscovery) Scans() []discovery.ScanStatus {
	if f.scan.ID == "" {
		return nil
	}
	return []discovery.ScanStatus{f.scan}
}

func setupDiscovery(t *testing.T, opts ...func(*Deps)) (*env, *fakeDiscovery) {
	t.Helper()
	fd := &fakeDiscovery{
		props: []discovery.Proposal{
			{ID: 1, Version: "v1", Kind: discovery.KindNew, Via: "mqtt", SeenAt: time.Now(), FirstSeen: time.Now(), Device: model.Device{Name: `<script>alert(1)</script>`, Address: "10.0.0.50", MAC: "aa:bb:cc:dd:ee:01"}},
			{ID: 2, Version: "v2", Kind: discovery.KindAddressChange, Via: "scan", ExistingID: 2, SeenAt: time.Now(), Device: model.Device{Name: "kitchen", Address: "10.0.0.51", MAC: "aa:bb:cc:dd:ee:02"}},
			{ID: 3, Kind: discovery.KindConflict, Via: "mqtt", ExistingID: 2, SeenAt: time.Now(), Device: model.Device{Name: "x", Address: "10.0.0.52", MAC: "aa:bb:cc:dd:ee:03"}},
		},
		scan: discovery.ScanStatus{ID: "abc123", State: discovery.ScanDone, Total: 4, Done: 4, StartedAt: time.Now(),
			Hits: []discovery.Hit{{Address: "10.0.0.50", Port: 80, MAC: "aa:bb:cc:dd:ee:01", Name: "n", Outcome: "new proposal"}}},
	}
	e := setupWith(t, func(d *Deps) {
		d.Discovery = fd
		for _, o := range opts {
			o(d)
		}
	})
	// device 2 is bound and has no credentials: its address change can be confirmed here
	d2 := e.inv.devs[2]
	d2.MAC = "aa:bb:cc:dd:ee:02"
	e.inv.devs[2] = d2
	return e, fd
}

// Why: proposals show addresses and let a user change the inventory, so
// operators must not see or use any discovery page.
func TestDiscoveryIsAdminOnly(t *testing.T) {
	e, fd := setupDiscovery(t)
	for _, c := range [][2]string{{"GET", "/devices/new"}, {"POST", "/discovery/scan"}, {"GET", "/discovery/scan/abc123"},
		{"GET", "/discovery/scan/abc123/stream"}, {"POST", "/discovery/proposals/1/accept"}, {"POST", "/discovery/proposals/1/dismiss"}, {"POST", "/discovery/proposals/1/undismiss"}} {
		if r, _ := e.do(t, c[0], c[1], "operator", url.Values{}); r.StatusCode != 403 {
			t.Errorf("%s %s as operator: %d", c[0], c[1], r.StatusCode)
		}
	}
	if len(fd.accepted)+len(fd.started) != 0 {
		t.Fatal("service was called")
	}
}

// Why: names come from the network (any host can publish them); the page
// must show them escaped.
func TestDiscoveryPageEscapesClaimedNames(t *testing.T) {
	e, _ := setupDiscovery(t)
	r, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if r.StatusCode != 200 {
		t.Fatalf("status %d", r.StatusCode)
	}
	if strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "&lt;script&gt;") {
		t.Fatal("claimed name rendered unescaped")
	}
	table := discTable(body)
	moveRow := rowWith(table, ">New address<")
	conflictRow := rowWith(table, ">Conflict<")
	if !strings.Contains(moveRow, ">Apply</button>") || !strings.Contains(body, "resolve it in the inventory") || conflictRow == "" || strings.Contains(conflictRow, ">Apply</button>") {
		t.Error("address-change needs a confirm button, a conflict must not offer accept")
	}
	if !strings.Contains(body, `name="version" value="v2"`) {
		t.Error("the confirm form must carry the shown version")
	}
}

// Why: the server probes the MAC itself at accept time, so the admin needs no
// "I checked" checkbox (over-restriction audit #13); a POST without the shown
// version (a stale form) must still do nothing.
func TestAddressChangeNeedsNoCheckbox(t *testing.T) {
	e, fd := setupDiscovery(t)
	r, _ := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{})
	if r.StatusCode != 422 || len(fd.accepted) != 0 {
		t.Fatalf("status %d, accepted %v", r.StatusCode, fd.accepted)
	}
	r, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if strings.Contains(body, `name="confirm"`) || strings.Contains(body, "I checked") {
		t.Fatalf("the checkbox is gone: %d", r.StatusCode)
	}
	r, _ = e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	if r.StatusCode != 303 || len(fd.accepted) != 1 || fd.accepted[0] != 2 {
		t.Fatalf("status %d, accepted %v", r.StatusCode, fd.accepted)
	}
	r, _ = e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{"version": {"v1"}})
	if r.StatusCode != 303 || len(fd.accepted) != 2 {
		t.Fatalf("new device: status %d, accepted %v", r.StatusCode, fd.accepted)
	}
	r, _ = e.do(t, "POST", "/discovery/proposals/1/dismiss", "admin", url.Values{"version": {"v1"}})
	if r.StatusCode != 303 || len(fd.dismissed) != 1 || fd.dismissVersions[0] != "v1" {
		t.Fatalf("dismiss: status %d, versions %v", r.StatusCode, fd.dismissVersions)
	}
}

func TestScanStartParsesRangesAndRedirects(t *testing.T) {
	e, fd := setupDiscovery(t)
	r, _ := e.do(t, "POST", "/discovery/scan", "admin", url.Values{"cidrs": {"10.0.0.0/24, 10.0.1.7\n10.0.2.0/30"}})
	if r.StatusCode != 303 || !strings.HasSuffix(r.Header.Get("Location"), "/discovery/scan/abc123") {
		t.Fatalf("status %d, location %q", r.StatusCode, r.Header.Get("Location"))
	}
	if len(fd.started) != 1 || len(fd.started[0]) != 3 || fd.started[0][1].String() != "10.0.1.7/32" {
		t.Fatalf("ranges = %v", fd.started)
	}
	r, body := e.do(t, "POST", "/discovery/scan", "admin", url.Values{"cidrs": {"not-an-ip"}})
	if r.StatusCode != 422 || !strings.Contains(body, "not a range like") || len(fd.started) != 1 {
		t.Fatalf("bad input: status %d", r.StatusCode)
	}
}

// Why: results stream over SSE; the final event must hold the finished table
// and the stream must end by itself (no reconnect loop).
func TestScanStreamSendsFinalFragmentAndEnds(t *testing.T) {
	e, _ := setupDiscovery(t)
	r, body := e.do(t, "GET", "/discovery/scan/abc123/stream", "admin", nil)
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d type %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	if !strings.Contains(body, "event: scan") || !strings.Contains(body, `<span class="bdg t-accent">New</span>`) || strings.Contains(body, "sse-connect") {
		t.Fatalf("body = %q", body)
	}
	if r, _ := e.do(t, "GET", "/discovery/scan/nope/stream", "admin", nil); r.StatusCode != 404 {
		t.Errorf("unknown scan: %d", r.StatusCode)
	}
}

// Why: without the shown version the accept cannot be tied to what the
// admin saw, so it must not reach the service.
func TestAcceptWithoutVersionIsRefused(t *testing.T) {
	e, fd := setupDiscovery(t)
	r, _ := e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{})
	if r.StatusCode != 422 || len(fd.accepted) != 0 {
		t.Fatalf("status %d, accepted %v", r.StatusCode, fd.accepted)
	}
}

// Why (audit row 14, 2026-10-21): the admin can use "Update address" for a
// credentialed device, and the page says that the stored password goes to the
// new address. A device without a password gets no such note.
func TestAddressChangeOfCredentialedDeviceIsOfferedWithANote(t *testing.T) {
	e, fd := setupDiscovery(t)
	_, plain := e.do(t, "GET", "/devices/new", "admin", nil)
	if strings.Contains(plain, "sends the password to the new address") {
		t.Fatalf("no password, no note:\n%s", plain)
	}
	d := e.inv.devs[2]
	d.HTTPPassword = "pw"
	e.inv.devs[2] = d
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if !strings.Contains(body, ">Apply</button>") || !strings.Contains(body, "Apply sends the password to the new address.") {
		t.Fatalf("credentialed address change lacks the button or the note:\n%s", body)
	}
	r, _ := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	if r.StatusCode == 409 || len(fd.accepted) != 1 {
		t.Fatalf("status %d, accepted %v", r.StatusCode, fd.accepted)
	}
}

// Why (F8): only proposals that are listed (not dismissed) can be accepted,
// so the confirmation check cannot be skipped through a hidden one.
func TestAcceptOfUnlistedProposalIsNotFound(t *testing.T) {
	e, fd := setupDiscovery(t)
	r, _ := e.do(t, "POST", "/discovery/proposals/99/accept", "admin", url.Values{"version": {"x"}})
	if r.StatusCode != 404 || len(fd.accepted) != 0 {
		t.Fatalf("status %d", r.StatusCode)
	}
}

func TestTooManyRangesRefused(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 40; i++ {
		sb.WriteString("10.0.0.0/30\n")
	}
	if _, err := parseCIDRs(sb.String()); err == nil {
		t.Fatal("40 ranges accepted")
	}
}

// Why: "Ignore" must be reversible. The page offers "Show ignored" and each
// ignored device a "Show again" that reaches the service; only admins may use it.
func TestIgnoredDevicesCanBeShownAndUnignored(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.ignored = []discovery.Proposal{{ID: 9, Version: "v9", Kind: discovery.KindNew, SeenAt: time.Now(), Device: model.Device{Name: "hidden-lamp", Address: "10.0.0.60", MAC: "aa:bb:cc:dd:ee:09"}}}
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if !strings.Contains(body, "Show ignored") || strings.Contains(body, "hidden-lamp") {
		t.Fatal("the ignored list must be offered but not shown by default")
	}
	_, body = e.do(t, "GET", "/devices/new?ignored=1", "admin", nil)
	if !strings.Contains(body, "hidden-lamp") || !strings.Contains(body, `formaction="/tf/discovery/proposals/9/undismiss" name="version" value="v9">Show again</button>`) {
		t.Fatal("ignored devices are not listed with a Show again button")
	}
	r, _ := e.do(t, "POST", "/discovery/proposals/9/undismiss", "admin", url.Values{"version": {"v9"}})
	if r.StatusCode != 303 || len(fd.undismiss) != 1 || fd.undismiss[0] != 9 || fd.undismissVersions[0] != "v9" {
		t.Fatalf("status %d, undismissed %v", r.StatusCode, fd.undismiss)
	}
}

// Why (#714): Ignore is offered on an address change and on a conflict, so Show again must be too.
// Before, "Show ignored" skipped every dismissed proposal that was not a new device: it neither
// counted nor listed them, and as the device keeps announcing the same data the 30-day expiry
// never removed them either, so the dismissal was permanent. Each is a row of the table (marked
// Ignored, never counted among the new devices) with Show again as its only action, and Show
// again puts it back among the open rows.
func TestDismissedAddressChangeAndConflictCanBeRestored(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.ignored, fd.props = fd.props[1:], fd.props[:1] // the address change (2) and the conflict (3) are ignored

	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if !strings.Contains(body, "Show ignored (2)") || !strings.Contains(body, "Waiting for a decision (1)") {
		t.Fatal("the switch counts every ignored kind, the heading what waits for a decision")
	}
	if strings.Contains(body, ">New address<") || strings.Contains(body, ">Conflict<") {
		t.Fatal("ignored proposals stay hidden until the switch is on (D11)")
	}

	_, body = e.do(t, "GET", "/devices/new?ignored=1", "admin", nil)
	table := discTable(body)
	for _, c := range []struct{ name, badge, id string }{{"address change", ">New address<", "2"}, {"conflict", ">Conflict<", "3"}} {
		row := rowWith(table, c.badge)
		if row == "" {
			t.Errorf("%s: no row", c.name)
			continue
		}
		if !strings.Contains(row, `formaction="/tf/discovery/proposals/`+c.id+`/undismiss" name="version" value="`) || !strings.Contains(row, `>Show again</button>`) {
			t.Errorf("%s: no Show again", c.name)
		}
		if !strings.Contains(row, ">Ignored<") {
			t.Errorf("%s: not marked as ignored", c.name)
		}
		if strings.Contains(row, ">Apply</button>") || strings.Contains(row, ">Ignore</button>") {
			t.Errorf("%s: an ignored proposal's only action is Show again", c.name)
		}
	}
	if !strings.Contains(body, `<input type="hidden" name="ignored" value="1">`) {
		t.Error("Show again must return to the list with the switch on")
	}
	if !strings.Contains(body, "Waiting for a decision (1)") {
		t.Error("ignored rows of other kinds do not count as new devices")
	}

	for _, id := range []string{"2", "3"} {
		if r, _ := e.do(t, "POST", "/discovery/proposals/"+id+"/undismiss", "admin", url.Values{"version": {"v" + id}}); r.StatusCode != 303 {
			t.Fatalf("show again %s: status %d", id, r.StatusCode)
		}
	}
	_, body = e.do(t, "GET", "/devices/new", "admin", nil)
	table = discTable(body)
	if !strings.Contains(rowWith(table, ">New address<"), ">Apply</button>") || !strings.Contains(table, ">Conflict<") || !strings.Contains(body, "Show ignored (0)") {
		t.Error("restored rows are not back, or lack Apply, or the switch still counts them")
	}
}

// Why: the suggestion for a known device must be recognisable as such, not as a new one: it is a row
// marked New address with the stored device's name and both addresses, and it does not count as a new device.
func TestAddressChangeIsLabelledAsKnownDevice(t *testing.T) {
	e, _ := setupDiscovery(t)
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	moves := rowWith(discTable(body), ">New address<")
	if moves == "" {
		t.Fatal("no New address row")
	}
	if !strings.Contains(moves, `href="/tf/devices/2"`) || !strings.Contains(moves, "<b>10.0.0.51</b>") || !strings.Contains(moves, "was 10.0.0.2") {
		t.Errorf("address change: %s", moves)
	}
	if !strings.Contains(body, "Waiting for a decision (3)") {
		t.Error("the heading must count the new device, the address change and the conflict the table lists")
	}
}

// Why (security review, 2026-10-21): when the new address cannot prove the MAC,
// "Update address" first shows a stronger warning naming the address, sends
// nothing, and only a repeat with the server-held token (tied to that proposal,
// version and address) moves the device. A forged or foreign token does not.
func TestUpdateAddressOfCredentialedDeviceAsksAgainWhenMACIsUnproven(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.unproven = true
	d := e.inv.devs[2]
	d.HTTPPassword = "pw"
	e.inv.devs[2] = d
	r, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	if r.StatusCode != 200 || !strings.Contains(body, "Could not confirm the new address 10.0.0.51.") || !strings.Contains(body, "The stored web password of attic will be sent to <code>10.0.0.51:80</code>") || len(fd.accepted) != 0 {
		t.Fatalf("status %d accepted %v: %s", r.StatusCode, fd.accepted, body)
	}
	// Why (#1091, DS-009): the confirmation is one danger banner inside the form that posts it, with one action (the
	// submit); the way back is a link in the text, not a second button, and the hidden fields travel with the submit.
	i := strings.Index(body, `<form method="post" action="/tf/discovery/proposals/2/accept">`)
	j := strings.Index(body[max(i, 0):], "</form>")
	if i < 0 || j < 0 {
		t.Fatalf("no confirmation form: %s", body)
	}
	form := body[i : i+j]
	for _, want := range []string{`name="csrf"`, `name="version" value="v2"`, `name="token"`, `<div class="banner t-danger add-confirm" role="alert">`, `<button type="submit" class="banner-btn">Apply without proof</button>`, `<a href="/tf/devices/new">go back</a>`} {
		if !strings.Contains(form, want) {
			t.Errorf("the confirmation lacks %q:\n%s", want, form)
		}
	}
	if strings.Count(form, "<button")+strings.Count(form, `class="btn`) != 1 {
		t.Errorf("the confirmation has more than the one action:\n%s", form)
	}
	token := confirmToken(t, body)
	if r, _ := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"other"}, "token": {token}}); r.StatusCode != 409 || len(fd.accepted) != 0 {
		t.Fatalf("a token for another version must not work: %d", r.StatusCode)
	}
	_, body = e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	token = confirmToken(t, body)
	if r, _ := e.do(t, "POST", "/discovery/proposals/2/accept", "operator", url.Values{"version": {"v2"}, "token": {token}}); r.StatusCode != 403 {
		t.Fatalf("operator: %d", r.StatusCode)
	}
	r, _ = e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}, "token": {token}})
	if r.StatusCode != 303 || len(fd.accepted) != 1 || len(fd.confirmed) != 1 {
		t.Fatalf("confirmed move: %d accepted %v confirmed %v", r.StatusCode, fd.accepted, fd.confirmed)
	}
}

// Why: the device edit form behaves the same: an unproven move of a device with
// a stored password is refused until the admin saves again with the token for
// that address; typing a new password needs no proof.
func TestDeviceEditToUnprovenAddressNeedsTheStrongerConfirmation(t *testing.T) {
	e := cmdEnv(t, &fakeCmd{})
	e.inv.unproven = true
	form := url.Values{"name": {"kitchen"}, "address": {"10.0.0.99"}, "port": {"80"}}
	r, body := e.do(t, "POST", "/devices/1", "admin", form)
	if r.StatusCode != 409 || !strings.Contains(body, "Could not verify that") || !strings.Contains(body, "10.0.0.99:80") || e.inv.confirmedMoves != 0 {
		t.Fatalf("%d: %s", r.StatusCode, body)
	}
	form.Set("token", confirmToken(t, body))
	if r, body := e.do(t, "POST", "/devices/1", "admin", form); r.StatusCode != 303 || e.inv.confirmedMoves != 1 {
		t.Fatalf("confirmed save: %d %s", r.StatusCode, body)
	}
}

// Why: on a phone the card is the only place to tell which device you are
// adding: it carries the name, the address and where and when it was seen
// (the prototype's card; the MAC and topic stay on the desktop table).
func TestDiscoveryProposalFactsStayVisibleOnPhones(t *testing.T) {
	e, _ := setupDiscovery(t)
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	i := strings.Index(body, `<div class="add-cards">`)
	if i < 0 {
		t.Fatal("no phone cards")
	}
	card := body[i:]
	for _, want := range []string{"&lt;script&gt;", "10.0.0.50", "MQTT discovery · last seen", `<time datetime=`, `value="1:v1"`, `formaction="/tf/discovery/proposals/1/accept" name="version" value="v1">Add</button>`} {
		if !strings.Contains(card, want) {
			t.Errorf("phone card lacks %q", want)
		}
	}
}

// Why (#1106, A1-003): the Devices list's one Add devices button tells an admin that discovered devices wait for
// them: new devices to add and known devices at a new address to confirm. The count is in words, because a bare
// number does not say what it counts, and it is on the button because the menu has no Add entry any more; a
// conflict is no such device. Scan network opened the same page, so it left the header. Operators cannot open the
// page, so they get no button.
func TestAddDevicesButtonCountsNewDevices(t *testing.T) {
	e, _ := setupDiscovery(t)
	_, body := e.do(t, "GET", "/devices", "admin", nil)
	head := body[strings.Index(body, "<h1>Devices</h1>"):]
	head = head[:strings.Index(head, `id="list-notice"`)]
	if !strings.Contains(head, `href="/tf/devices/new">Add devices · 2 new</a>`) {
		t.Errorf("admin: the header's Add devices does not count the new device and the address change: %s", head)
	}
	if n := strings.Count(head, `href="/tf/devices/new`); n != 1 {
		t.Errorf("the header has %d ways to the Add devices page, want 1: %s", n, head)
	}
	if strings.Contains(head, "Scan network") || strings.Contains(body, `class="nav-badge"`) {
		t.Errorf("Scan network or a menu badge is still there")
	}
	if _, body := e.do(t, "GET", "/devices", "operator", nil); strings.Contains(body, "Add devices") {
		t.Errorf("operator sees Add devices")
	}
}

// Why (#1106, #1050): with no device yet, the empty list's card carries the way to add the first ones; buttons in the
// header to the same page would be the same choice twice on one screen.
func TestEmptyDeviceListHasNoHeaderButtons(t *testing.T) {
	e := setupWith(t, func(d *Deps) {
		d.Inventory = newInv()
		d.Discovery = &fakeDiscovery{}
	})
	_, body := e.do(t, "GET", "/devices", "admin", nil)
	i := strings.Index(body, "<h1>Devices</h1>")
	if i < 0 {
		t.Fatalf("no Devices heading: %.300s", body)
	}
	head := body[i:]
	head = head[:strings.Index(head, `id="list-notice"`)]
	if strings.Contains(head, `class="btn`) {
		t.Errorf("the empty list's header has buttons: %s", head)
	}
	if !strings.Contains(body, "No devices yet") || !strings.Contains(body, ">Add devices</a>") {
		t.Errorf("the empty card lost its ways to add devices")
	}
}

// Why (N20): accepting a proposal uses the fleet default device password only
// when the form asks for it, and the value comes from the server, never from
// the browser (it is not in the form at all).
func TestDiscoveryAcceptUsesTheDefaultPasswordOnlyWhenAsked(t *testing.T) {
	_, fd := setupDiscovery(t)
	e := setupWith(t, func(d *Deps) {
		d.Discovery = fd
		d.DefaultDevicePassword = func() string { return "fleet-fake-pw" }
	})
	if r, _ := e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{"version": {"v1"}}); r.StatusCode != 303 {
		t.Fatalf("status %d", r.StatusCode)
	}
	if r, _ := e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{"version": {"v1"}, "use_default_password": {"1"}}); r.StatusCode != 303 {
		t.Fatalf("status %d", r.StatusCode)
	}
	if len(fd.passwords) != 2 || fd.passwords[0] != "" || fd.passwords[1] != "fleet-fake-pw" {
		t.Fatalf("passwords handed to accept: %q", fd.passwords)
	}
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	if strings.Contains(body, "fleet-fake-pw") {
		t.Fatal("the default password must never reach the browser")
	}
}

// Why: #45, a device seen on MQTT must be addable as seen (MAC and topic kept)
// without an HTTP probe; the row's "Add" accepts the shown version directly,
// and an offline device says so.
func TestDiscoveredRowAddsDirectlyAndShowsOffline(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.props[0].Device.Name, fd.props[0].Device.Topic, fd.props[0].LWT = "Attic fan", "attic-fan", "Offline"
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	for _, want := range []string{`formaction="/tf/discovery/proposals/1/accept"`, `name="version" value="v1"`, ">Offline<"} {
		if !strings.Contains(body, want) {
			t.Errorf("Discovered tab lacks %q", want)
		}
	}
	r, _ := e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{"version": {"v1"}, "id": {"1:v1", "7:v7"}})
	if r.StatusCode != 303 || len(fd.accepted) != 1 || fd.accepted[0] != 1 || fd.versions[0] != "v1" {
		t.Fatalf("direct add: status %d, accepted %v %v", r.StatusCode, fd.accepted, fd.versions)
	}
}

// Why: "40 on the broker, 24 in TasmoFleet" must be explainable on the page:
// topics MQTT saw but discovery could not turn into a proposal are listed
// with the reason.
func TestDiscoveredTabListsUnidentifiedTopics(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.unident = []discovery.Unidentified{{Topic: "attic-fan", LWT: "Offline", SeenAt: time.Now(), Reason: "offline: it cannot be asked for its MAC until it comes online"}}
	_, body := e.do(t, "GET", "/devices/new", "admin", nil)
	for _, want := range []string{"Seen on MQTT, not identified yet (1)", "attic-fan", "Offline: it cannot be asked for its MAC until it comes online."} {
		if !strings.Contains(body, want) {
			t.Errorf("Discovered tab lacks %q", want)
		}
	}
	fd.unident = nil
	if _, body := e.do(t, "GET", "/devices/new", "admin", nil); strings.Contains(body, "not identified yet") {
		t.Error("the section must be left out when every topic is identified")
	}
}

// Why (#144): the stream used to replace the whole tab on every progress tick, Stop scan included,
// so a click on it was lost to the re-render, the bulk bar flickered and ticked rows were cleared.
// While a scan runs the progress is swapped on every tick ("scan-progress", nothing to click in it)
// and the results (chips, bulk bar, table) only when a device was found ("scan"); the scan bar is
// never swapped. Only the end replaces the whole body ("scan-done").
func TestRunningScanStreamSwapsResultsOnlyWhenDevicesAreFound(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.mu.Lock()
	fd.scan.State = discovery.ScanRunning
	fd.scan.Done = 1
	fd.mu.Unlock()
	set := func(f func(s *discovery.ScanStatus)) {
		fd.mu.Lock()
		defer fd.mu.Unlock()
		f(&fd.scan)
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		set(func(s *discovery.ScanStatus) { s.Done = 2 }) // progress only
		time.Sleep(700 * time.Millisecond)
		set(func(s *discovery.ScanStatus) { s.Done = 3 }) // progress only
		time.Sleep(700 * time.Millisecond)
		set(func(s *discovery.ScanStatus) {
			s.Done = 4
			s.Hits = append(s.Hits, discovery.Hit{Address: "10.0.0.60", Port: 80, MAC: "aa:bb:cc:dd:ee:09", Name: "m", Outcome: "new proposal"})
		})
		time.Sleep(700 * time.Millisecond)
		set(func(s *discovery.ScanStatus) { s.State = discovery.ScanDone })
	}()
	_, body := e.do(t, "GET", "/discovery/scan/abc123/stream", "admin", nil)
	running, done, ok := strings.Cut(body, "event: scan-done")
	if !ok {
		t.Fatalf("want a final scan-done event: %q", body)
	}
	if n := strings.Count(running, "event: scan\n"); n != 2 {
		t.Errorf("results are sent at the start and once for the new device, not on every tick: %d times", n)
	}
	if n := strings.Count(running, "event: scan-progress\n"); n != 4 {
		t.Errorf("progress is sent on every change: %d times", n)
	}
	if strings.Contains(running, "Stop scan") || strings.Contains(running, "add-scanbar") {
		t.Errorf("a running event must not replace the scan bar (Stop scan): %q", running)
	}
	if !strings.Contains(running, "add-progress") || !strings.Contains(running, "data-bulkbar") {
		t.Errorf("progress and the bulk bar are streamed, so found rows can be selected: %q", running)
	}
	// the progress events hold nothing to click
	for _, ev := range strings.Split(running, "\n\n") {
		if strings.HasPrefix(ev, "event: scan-progress") && (strings.Contains(ev, "<button") || strings.Contains(ev, "<input") || strings.Contains(ev, "<a ")) {
			t.Errorf("a progress event must not hold controls: %q", ev)
		}
	}
	if !strings.Contains(done, "add-scanbar") || strings.Contains(done, "sse-connect") {
		t.Errorf("the final event is the whole body without stream attributes: %q", done)
	}
}

// Why (#144): the page of a running scan puts the swapped parts in their own elements, apart from the scan bar.
func TestRunningScanPageSwapsOnlyTheLiveParts(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.mu.Lock()
	fd.scan.State = discovery.ScanRunning
	fd.mu.Unlock()
	_, body := e.do(t, "GET", "/discovery/scan/abc123", "admin", nil)
	prog := strings.Index(body, `id="scan-progress"`)
	live := strings.Index(body, `id="scan-live"`)
	stop := strings.Index(body, "Stop scan")
	if prog < 0 || live < 0 || stop < 0 || stop > prog || stop > live {
		t.Fatalf("the Stop button must sit before, not inside, the swapped parts: progress=%d live=%d stop=%d", prog, live, stop)
	}
	for _, want := range []string{`sse-swap="scan-progress"`, `sse-swap="scan"`, `sse-swap="scan-done"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// Why (#144): the chips filter the results while the scan runs; the stream must keep the chosen
// filter, or its first event resets the table to "All".
func TestRunningScanStreamKeepsTheChosenFilter(t *testing.T) {
	e, fd := setupDiscovery(t)
	fd.mu.Lock()
	fd.scan.State = discovery.ScanRunning
	fd.mu.Unlock()
	_, body := e.do(t, "GET", "/discovery/scan/abc123?f=new", "admin", nil)
	if !strings.Contains(body, `sse-connect="/tf/discovery/scan/abc123/stream?f=new"`) {
		t.Error("the stream URL must carry the filter")
	}
	_, body = e.do(t, "GET", "/discovery/scan/abc123", "admin", nil)
	if !strings.Contains(body, `sse-connect="/tf/discovery/scan/abc123/stream"`) {
		t.Error("no filter, no query")
	}
}

func networksState(v string) []sysconfig.FieldState {
	return []sysconfig.FieldState{{Field: sysconfig.Field{Key: "DEVICE_NETWORKS"}, Value: v}}
}

// Why: the person already told TasmoFleet which networks hold their devices (#270). The scan field
// starts with those ranges so typing them again is not a step, but a range one scan refuses must
// not be prefilled (Scan now would fail at once) and must not vanish unexplained.
func TestScanPrefillTakesOnlyRangesAScanAcceptsAndSaysWhatItLeftOut(t *testing.T) {
	for _, tc := range []struct {
		name, networks, want, noteHas string
	}{
		{"two small ranges are both prefilled", "172.27.13.0/24, 172.27.23.0/24", "172.27.13.0/24, 172.27.23.0/24", ""},
		{"a /16 is left out and named with the limit", "172.27.13.0/24,10.1.0.0/16", "172.27.13.0/24", "10.1.0.0/16 spans more than 1024 addresses"},
		{"ranges that together pass the limit: the later one is named", "10.0.0.0/22,10.0.8.0/24", "10.0.0.0/22", "10.0.8.0/24 would take one scan past 1024 addresses"},
		{"no device networks keeps the field empty", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, note := scanPrefill(networksState(tc.networks))
			if got != tc.want {
				t.Errorf("prefill %q, want %q", got, tc.want)
			}
			if tc.noteHas == "" && note != "" || !strings.Contains(note, tc.noteHas) {
				t.Errorf("note %q, want it to contain %q", note, tc.noteHas)
			}
		})
	}
}

// Why: the prefill is for the first look only. Once a scan exists the field shows what that scan
// covered, and a refused entry comes back as typed (scanpage.go), so the person's own text wins.
func TestScanTabPrefillsFromDeviceNetworksOnlyBeforeAnyScan(t *testing.T) {
	fd := &fakeDiscovery{}
	e, _, _, _ := sysEnvWithDeps(t, func(d *Deps) { d.Discovery = fd })
	_, body := e.do(t, "GET", "/discovery/scan", "admin", nil)
	if !strings.Contains(body, `value="172.31.13.0/24"`) {
		t.Fatalf("scan field is not prefilled with the device network:\n%s", body)
	}
	_, body = e.do(t, "POST", "/discovery/scan", "admin", url.Values{"cidrs": {"not-an-ip"}})
	if !strings.Contains(body, `value="not-an-ip"`) {
		t.Fatal("a refused entry was replaced by the prefill")
	}
	fd.scan = discovery.ScanStatus{ID: "abc123", State: discovery.ScanDone, CIDRs: []netip.Prefix{netip.MustParsePrefix("172.31.13.0/28")}}
	_, body = e.do(t, "GET", "/discovery/scan", "admin", nil)
	if !strings.Contains(body, `value="172.31.13.0/28"`) {
		t.Fatal("after a scan the field shows what was scanned")
	}
}
