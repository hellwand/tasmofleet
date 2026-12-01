package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
)

// The answer to Apply of a New address row that HTTP does not prove (#1338).

// confirmForm is the confirmation of proposal 2 on the Add page, "" without one.
func confirmForm(body string) string {
	i := strings.Index(body, `<form method="post" action="/tf/discovery/proposals/2/accept">`)
	if i < 0 {
		return ""
	}
	return between(body[i:], "<form", "</form>")
}

// Why (#1338): the reported message was a chain of error texts that named neither the reason nor a way on. The question
// says what was found at the address, over HTTP and over MQTT, and what an Apply means: a stored web password goes
// there, or, without one, what is written over HTTP later. It always names the device: more than one row can have the
// same new address. "Could not confirm" would be wrong where a host answered with the MAC or the device proved itself,
// and "only reachable over MQTT" is no explanation where a host answered. Only a proof over MQTT gets the plain "Apply":
// an answer without the stored password is what another host would give, not the device.
func TestTheQuestionAboutANewAddressSaysWhatWasFoundAndWhatApplyMeans(t *testing.T) {
	const onlyMQTT = "this is expected if it is now only reachable over MQTT."
	const later = "Settings and passwords that TasmoFleet writes over HTTP to attic later go to <code>10.0.0.51:80</code>"
	const password = "The stored web password of attic will be sent to <code>10.0.0.51:80</code>"
	const asksForNone = "A host there answers with the MAC of attic and asks for no password, although one is stored."
	for _, c := range []struct {
		name  string
		q     discovery.UnprovenMoveError
		title string
		apply string
		want  []string
		not   []string
	}{
		{"the reported case, no proof", discovery.UnprovenMoveError{HTTP: discovery.HTTPTimeout}, "Could not confirm the new address 10.0.0.51.", "Apply without proof",
			[]string{"TasmoFleet cannot reach the device over HTTP there (timeout); " + onlyMQTT, "There is no proof over MQTT either.", later}, []string{"web password"}},
		{"no connection, no proof", discovery.UnprovenMoveError{HTTP: discovery.HTTPNoConnection}, "Could not confirm the new address 10.0.0.51.", "Apply without proof",
			[]string{"over HTTP there (no connection); " + onlyMQTT}, nil},
		{"proven over MQTT", discovery.UnprovenMoveError{HTTP: discovery.HTTPTimeout, MQTT: true}, "Apply the new address 10.0.0.51 to attic?", "Apply",
			[]string{"attic proved its MAC over MQTT and reports this address.", "(timeout); " + onlyMQTT, later}, []string{"Could not confirm", "no proof"}},
		{"proven over MQTT, with a password", discovery.UnprovenMoveError{HTTP: discovery.HTTPNeedsPassword, MQTT: true, WebAuth: true}, "Apply the new address 10.0.0.51 to attic?", "Apply",
			[]string{"attic proved its MAC over MQTT", "The host there asks for a web password", password}, []string{onlyMQTT, "Could not confirm", "Settings and passwords"}},
		{"answers over HTTP, with a password", discovery.UnprovenMoveError{HTTP: discovery.HTTPMatched, WebAuth: true}, "The new address 10.0.0.51 may be another host.", "Apply without proof",
			[]string{asksForNone, "There is no proof over MQTT.", password}, []string{onlyMQTT, "Could not confirm", "Apply the new address", "no usable answer", "proved its MAC"}},
		{"answers over HTTP, with a password, and proven over MQTT", discovery.UnprovenMoveError{HTTP: discovery.HTTPMatched, WebAuth: true, MQTT: true}, "Apply the new address 10.0.0.51 to attic?", "Apply",
			[]string{"attic proved its MAC over MQTT and reports this address.", asksForNone, password}, []string{onlyMQTT, "no usable answer", "Could not confirm", "no proof"}},
		{"401", discovery.UnprovenMoveError{HTTP: discovery.HTTPNeedsPassword}, "Could not confirm the new address 10.0.0.51.", "Apply without proof",
			[]string{"The host there asks for a web password"}, []string{onlyMQTT}},
		{"commands off", discovery.UnprovenMoveError{HTTP: discovery.HTTPCommandsOff}, "Could not confirm the new address 10.0.0.51.", "Apply without proof",
			[]string{"The host there refuses commands over HTTP"}, []string{onlyMQTT}},
		{"anything else", discovery.UnprovenMoveError{}, "Could not confirm the new address 10.0.0.51.", "Apply without proof",
			[]string{"TasmoFleet got no usable answer over HTTP there."}, []string{onlyMQTT}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, fd := setupDiscovery(t)
			c.q.Target = "10.0.0.51:80"
			fd.acceptErr = map[int64]error{2: &c.q}
			r, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
			form := confirmForm(body)
			if r.StatusCode != 200 || form == "" {
				t.Fatalf("status %d, no confirmation", r.StatusCode)
			}
			for _, want := range append(c.want, "attic", "<b>"+c.title+"</b>", `<button type="submit" class="banner-btn">`+c.apply+`</button>`, "possibly to a different host", "use Ignore in its row", `>go back</a>`) {
				if !strings.Contains(form, want) {
					t.Errorf("the question lacks %q:\n%s", want, form)
				}
			}
			for _, not := range append(c.not, "tasmota:", "discovery:", "inventory") {
				if strings.Contains(form, not) {
					t.Errorf("the question must not say %q:\n%s", not, form)
				}
			}
			if !strings.Contains(rowWith(discTable(body), ">New address<"), ">Ignore</button>") {
				t.Error("Ignore is not offered in the row below the question")
			}
		})
	}
}

// Why: the name of a device is network text in a proposal and free text in the inventory, and what a device reports over
// MQTT is untrusted: neither may become markup in the question or the refusal.
func TestTheQuestionAndTheRefusalShowNamesAsText(t *testing.T) {
	for name, err := range map[string]error{
		"question": &discovery.UnprovenMoveError{Target: "10.0.0.51:80", MQTT: true},
		"refusal":  discovery.ErrTopicShared,
	} {
		e, fd := setupDiscovery(t)
		d := e.inv.devs[2]
		d.Name = `<b id="x">attic`
		e.inv.devs[2] = d
		fd.acceptErr = map[int64]error{2: err}
		_, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
		if strings.Contains(body, `<b id="x">`) || !strings.Contains(body, `&lt;b id=`) {
			t.Errorf("%s: the stored name is rendered as markup or missing", name)
		}
	}
}

// Why (#1338): "resolve it in the inventory" named no place. Every refusal of an address change says what was found and
// links the device's Edit page, where the admin can still set the address: a reply on the topic, which anyone who may
// publish there can forge, must not leave them without a way. Nothing in it is an internal error text, it offers no
// confirmation, and it does not claim two devices on a topic where one with another MAC looks the same.
func TestARefusedNewAddressNamesTheReasonAndTheWayOut(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"another device on the topic", discovery.ErrTopicShared, "Another device answers on the MQTT topic stored for attic"},
		{"another address", &discovery.OtherAddressError{Reported: []netip.Addr{netip.MustParseAddr("10.0.0.66"), netip.MustParseAddr("10.0.0.67")}}, "attic reports 10.0.0.66, 10.0.0.67 over MQTT, not this address."},
		{"another MAC", discovery.ErrOtherMAC, "Another device answers there: its MAC is not the one of attic."},
		{"it cannot be checked", fmt.Errorf("%w: no verifier configured", discovery.ErrNotAcceptable), "TasmoFleet cannot check the address of attic from here."},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, fd := setupDiscovery(t)
			fd.acceptErr = map[int64]error{2: c.err}
			r, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
			if r.StatusCode != 409 {
				t.Errorf("status %d", r.StatusCode)
			}
			for _, want := range []string{"<b>The new address 10.0.0.51 was not applied.</b>", c.want, "Ignore it in its row, or, if you know the address is right, change it on the device’s Edit page.",
				`<a class="banner-btn" href="/tf/devices/2/edit">Edit device</a>`} {
				if !strings.Contains(body, want) {
					t.Errorf("the refusal lacks %q", want)
				}
			}
			if confirmForm(body) != "" {
				t.Error("a refusal offers a confirmation")
			}
			for _, not := range []string{"discovery:", "tasmota:", "no verifier configured"} {
				if strings.Contains(body, not) {
					t.Errorf("the page shows the internal text %q", not)
				}
			}
		})
	}
	// a proposal or device that changed is none of them (reloading is the way on, not editing), and an error that is none
	// of the known answers turns into neither a refusal nor a question; its text stays in the log
	e, fd := setupDiscovery(t)
	fd.acceptErr = map[int64]error{2: fmt.Errorf("%w: the device changed meanwhile", discovery.ErrStale)}
	r, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	if r.StatusCode != 409 || !strings.Contains(body, "The proposal no longer matches the device or the network: the device changed meanwhile.") || strings.Contains(body, "Edit device") {
		t.Errorf("stale: status %d, page without the message or with the edit link", r.StatusCode)
	}
	fd.acceptErr = map[int64]error{2: errors.New("disk gone")}
	if r, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}}); r.StatusCode != 500 || strings.Contains(body, "disk gone") {
		t.Errorf("unknown error: status %d: %s", r.StatusCode, body)
	}
}

// moved is the stored device and its New address proposal in the real inventory and manager; nothing answers at either
// address.
func (w *whyEnv) moved(t *testing.T, password string) (model.DeviceID, discovery.Proposal) {
	t.Helper()
	id, err := w.inv.Create(t.Context(), "t", model.Device{Name: "lamp", Address: "10.0.0.60", MAC: "02:00:5e:00:00:07", Topic: "lamp", HTTPPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	w.mgr.HandleMQTT(w.discoveryConfig("02:00:5e:00:00:07", "10.0.0.61", "lamp", "Lamp"))
	var p discovery.Proposal
	waitFor(t, "the address change to be proposed", func() bool {
		props, _ := w.mgr.Proposals(t.Context())
		for _, x := range props {
			if x.Kind == discovery.KindAddressChange && x.ExistingID == id {
				p = x
			}
		}
		return p.ID != 0
	})
	return id, p
}

func (w *whyEnv) apply(t *testing.T, p discovery.Proposal, token string) (int, string) {
	t.Helper()
	r, body := w.do(t, "POST", "/discovery/proposals/"+strconv.FormatInt(p.ID, 10)+"/accept", "admin", url.Values{"version": {p.Version}, "token": {token}})
	return r.StatusCode, body
}

func (w *whyEnv) addr(t *testing.T, id model.DeviceID) string {
	t.Helper()
	d, err := w.inv.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Address
}

// Why (#1338): for a device without a web password this was a dead end. The real manager asks, and the repeat with the
// server's token, and only that, applies it.
func TestADeviceWithoutAPasswordMovesOnTheConfirmation(t *testing.T) {
	w := newWhyEnv(t)
	id, p := w.moved(t, "")
	status, body := w.apply(t, p, "")
	if status != 200 || !strings.Contains(body, "Could not confirm the new address 10.0.0.61.") {
		t.Fatalf("status %d: no question", status)
	}
	token := confirmToken(t, body)
	if status, _ := w.apply(t, p, "forged"); status != 200 || w.addr(t, id) != "10.0.0.60" {
		t.Fatalf("a forged token: status %d, address %s", status, w.addr(t, id))
	}
	if status, _ := w.apply(t, p, token); status != 303 || w.addr(t, id) != "10.0.0.61" {
		t.Fatalf("confirmed: status %d, address %s", status, w.addr(t, id))
	}
	if status, _ := w.apply(t, p, token); status != 404 {
		t.Errorf("the token worked twice: status %d", status)
	}
}

// Why: the two questions name different risks. A token of the question without the web password must not send a password
// that was stored meanwhile, nor the other way round: the kind is fixed in the token, so the device as it is now cannot
// turn one confirmation into the other.
func TestATokenCountsOnlyForTheKindOfDeviceItWasAskedFor(t *testing.T) {
	for _, c := range []struct{ name, before, after, want string }{
		{"a password was stored meanwhile", "", "secret", "The stored web password of lamp will be sent to"},
		{"the password was removed meanwhile", "secret", "", "Settings and passwords that TasmoFleet writes over HTTP to lamp later go to"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWhyEnv(t)
			id, p := w.moved(t, c.before)
			_, body := w.apply(t, p, "")
			token := confirmToken(t, body)
			d, err := w.inv.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			d.HTTPPassword = c.after
			if err := w.inv.Update(t.Context(), "t", d); err != nil {
				t.Fatal(err)
			}
			status, body := w.apply(t, p, token)
			if got := w.addr(t, id); got != "10.0.0.60" {
				t.Fatalf("the token of the other question moved the device to %s", got)
			}
			if status != 200 || !strings.Contains(body, c.want) {
				t.Errorf("status %d, want the question again, with the risk it has now", status)
			}
		})
	}
}

// Why: the part of the token before the target is compared as a whole. The target holds ":" itself (a port, IPv6), so a
// token that is split there could be read as another proposal, version or kind.
func TestAMoveTokenIsReadAsAWhole(t *testing.T) {
	record := strings.Repeat("0a", 32)
	for _, target := range []string{"10.0.0.51:80", "2001:db8::1:80", "plain:10.0.0.51:80", record + ":10.0.0.51:80"} {
		for _, proof := range []string{confirmProven, confirmUnproven} {
			if ctx, ok := confirmMove(context.Background(), movePrefix(2, "v2", confirmWithPassword, proof)+record+":"+target, 2, "v2"); !ok || !inventory.UnverifiedMoveConfirmed(ctx, target) {
				t.Errorf("the token of a device with a password (%s) did not confirm %q", proof, target)
			}
			ctx, ok := confirmMove(context.Background(), movePrefix(2, "v2", confirmPlain, proof)+record+":"+target, 2, "v2")
			if !ok || inventory.UnverifiedMoveConfirmed(ctx, target) {
				t.Errorf("the token of a device without a password (%s): ok %v, or it confirms inventory's question for %q", proof, ok, target)
			}
		}
	}
	for _, cmd := range []string{"", "accept:2:v2:R:T", "accept:2:v2:other:proven:R:T", "accept:2:v:plain:proven:R:T", "accept:22:v2:plain:proven:R:T",
		"accept:2:v2:plain:R:T", "accept:2:v2:password:R:T", "accept:2:v2:plain:other:R:T", "accept:2:v2:plain:Proven:R:T", "accept:2:v2:proven:plain:R:T",
		"edit:2:T", "xaccept:2:v2:plain:proven:R:T", "accept:2:v2:Plain:proven:R:T",
		// without the stored device it was asked about, whole, a token is no confirmation
		"accept:2:v2:plain:proven:T", "accept:2:v2:password:unproven:T", "accept:2:v2:plain:proven::T", "accept:2:v2:password:proven::T", "accept:2:v2:plain:proven:R",
		"accept:2:v2:plain:proven:" + record[:62] + ":T", "accept:2:v2:plain:proven:" + record[:63] + ":T", "accept:2:v2:password:proven:R0a:T",
		"accept:2:v2:plain:proven:" + strings.Repeat("xy", 32) + ":T", "accept:2:v2:plain:proven: R:T"} {
		cmd = strings.NewReplacer("R", record, "T", "10.0.0.51:80").Replace(cmd)
		if ctx, ok := confirmMove(context.Background(), cmd, 2, "v2"); ok || ctx != context.Background() {
			t.Errorf("%q counts as a confirmation of proposal 2 v2", cmd)
		}
	}
}

// Why (security review): "Apply" answers "it proved its MAC over MQTT and reports this address". When nothing is proven
// any more in the confirmed request, the admin gets the other question ("Apply without proof") instead of the move, and
// its own token applies it. Through the real manager and the token the page carries, for both kinds of device.
func TestApplyOfAProvenQuestionAsksAgainWhenTheProofIsGone(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		t.Run(fmt.Sprintf("password %v", password != ""), func(t *testing.T) {
			w := newWhyEnv(t)
			at := netip.MustParseAddr("10.0.0.61")
			w.net.onTopic.Store(&at)
			id, p := w.moved(t, password)
			status, body := w.apply(t, p, "")
			if status != 200 || !strings.Contains(body, "Apply the new address 10.0.0.61 to lamp?") {
				t.Fatalf("status %d: not the question with the proof", status)
			}
			w.net.onTopic.Store(nil)
			status, body = w.apply(t, p, confirmToken(t, body))
			if got := w.addr(t, id); got != "10.0.0.60" {
				t.Fatalf("the answer to the question with the proof moved the device to %s without it", got)
			}
			if status != 200 || !strings.Contains(body, `class="banner-btn">Apply without proof</button>`) {
				t.Fatalf("status %d: not the question without the proof", status)
			}
			if status, _ := w.apply(t, p, confirmToken(t, body)); status != 303 || w.addr(t, id) != "10.0.0.61" {
				t.Errorf("confirmed without proof: status %d, address %s", status, w.addr(t, id))
			}
		})
	}
}

// Why (security review): the question and the refusal describe the proposal the handler read before the accept. A
// posted version that is not that proposal's is another one (announcements can alternate while the lock is held, and
// proposal numbers are reused): the page would name one address and ask about another, and an answer for a New address
// under the number of a new device had no handler at all. It is refused before anything is asked.
func TestAnAcceptOfAnotherVersionThanTheListedOneIsOutOfDate(t *testing.T) {
	for id, version := range map[int64]string{2: "OTHER", 1: "v2"} {
		for name, err := range map[string]error{"question": &discovery.UnprovenMoveError{Target: "10.0.0.66:80", MQTT: true}, "refusal": discovery.ErrTopicShared, "applied": nil} {
			e, fd := setupDiscovery(t)
			fd.acceptErr = map[int64]error{id: err}
			r, body := e.do(t, "POST", "/discovery/proposals/"+strconv.FormatInt(id, 10)+"/accept", "admin", url.Values{"version": {version}})
			if r.StatusCode != 409 || !strings.Contains(body, outOfDate) {
				t.Errorf("proposal %d, %s: status %d, want 409 and the form out of date", id, name, r.StatusCode)
			}
			if confirmForm(body) != "" || strings.Contains(body, "was not applied") || len(fd.accepted)+len(fd.versions) != 0 {
				t.Errorf("proposal %d, %s: a question or a refusal about another proposal, or the accept ran (%v)", id, name, fd.versions)
			}
		}
	}
}

// Why (security review): another MAC is the same refusal when only the write's own check over HTTP sees it, with the
// way out and not as an internal error.
func TestAnotherMACAtTheNewAddressIsRefusedWithTheWayOut(t *testing.T) {
	w := newWhyEnv(t)
	id, p := w.moved(t, "")
	_, body := w.apply(t, p, "")
	token := confirmToken(t, body)
	w.net.mu.Lock()
	w.net.macs["10.0.0.61"] = "02:00:5e:00:00:66"
	w.net.mu.Unlock()
	status, body := w.apply(t, p, token)
	if status != 409 || !strings.Contains(body, "Another device answers there") || !strings.Contains(body, "/devices/"+strconv.FormatInt(int64(id), 10)+"/edit") {
		t.Errorf("status %d, want the refusal with the link", status)
	}
	if got := w.addr(t, id); got != "10.0.0.60" {
		t.Errorf("the device moved to %s", got)
	}
}

// Why (#1338): "Last seen 6h ago" on the row of a device that is online right now was the moment of the sighting. A New
// address row says when the device was last heard, by the same rule as the Devices list (lastContact), and the source
// keeps its own moment: "MQTT discovery" did not see the device two minutes ago. The rows are sorted by what they show.
func TestANewAddressRowShowsWhenTheDeviceWasLastHeard(t *testing.T) {
	e, fd := moveFixture(t) // device 2 by proposal 2, device 1 by proposal 4
	now := time.Now()
	for i := range fd.props {
		fd.props[i].SeenAt = now.Add(-6 * time.Hour)
	}
	e.health[2] = model.Health{State: model.HealthOnline, LastSeen: now.Add(-2 * time.Minute)}
	e.health[1] = model.Health{State: model.HealthOffline} // not heard in this run: the stored identity says when
	d := e.inv.devs[1]
	d.Identity.DetectedAt = now.Add(-30 * time.Minute)
	e.inv.devs[1] = d

	rows := func(query string) (string, []string) {
		_, body := e.do(t, "GET", "/devices/new"+query, "admin", nil)
		var out []string
		for _, r := range strings.Split(discTable(body), "<tr")[1:] {
			if strings.Contains(r, ">New address<") {
				out = append(out, r)
			}
		}
		if len(out) != 2 {
			t.Fatalf("%d New address rows", len(out))
		}
		return body, out
	}
	body, got := rows("")
	if !strings.Contains(got[0], "10.0.0.51") || !strings.Contains(got[0], ">2m ago</time>") || !strings.Contains(got[0], now.Add(-2*time.Minute).UTC().Format("2006-01-02T15:04")) {
		t.Errorf("first row, want device 2, heard 2 min ago: %s", got[0])
	}
	if !strings.Contains(got[1], "10.0.0.61") || !strings.Contains(got[1], ">30m ago</time>") {
		t.Errorf("second row, want device 1 by its last identity read: %s", got[1])
	}
	if _, got := rows("?sort=last&dir=asc"); !strings.Contains(got[0], "10.0.0.61") {
		t.Error("the rows do not follow the order of Last seen")
	}
	card := between(body[strings.Index(body, `<div class="add-cards">`):], "10.0.0.61", "add-card-acts")
	if !strings.Contains(card, "last seen <time") || !strings.Contains(card, ">30m ago</time> · MQTT discovery <time") || !strings.Contains(card, ">6h ago</time>") {
		t.Errorf("the phone card ties the source to the wrong moment: %s", card)
	}
	// a conflict is another device: it keeps the sighting, with its source
	if c := rowWith(discTable(body), ">Conflict<"); !strings.Contains(c, ">6h ago</time>") {
		t.Errorf("the conflict's row: %s", c)
	}

	// never heard: the sighting is all there is
	e.health[1], d.Identity.DetectedAt = model.Health{}, time.Time{}
	e.inv.devs[1] = d
	if _, got := rows(""); !strings.Contains(got[1], "10.0.0.61") || !strings.Contains(got[1], ">6h ago</time>") {
		t.Errorf("a device that was never heard: %s", got[1])
	}
}

// changed stores the device after change, as another admin would with the edit form.
func (w *whyEnv) changed(t *testing.T, id model.DeviceID, change func(*model.Device)) {
	t.Helper()
	d, err := w.inv.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	change(&d)
	ctx := inventory.WithUnverifiedMoveConfirmed(t.Context(), inventory.MoveTarget(d.Address, d.Port))
	if err := w.inv.Update(ctx, "other admin", d); err != nil {
		t.Fatal(err)
	}
}

const askedAgain = "Nothing was applied."

// Why (security check H1): the question names a stored device, its topic, the address it leaves and the password that
// goes along. An answer given after another admin changed one of them agreed to something else: the old answer moved a
// device that was just set right by hand, and sent a password nobody was asked about. It asks again and moves nothing,
// and the answer to that second question applies.
func TestAnAnswerDoesNotCoverADeviceEditedSinceTheQuestion(t *testing.T) {
	address := func(d *model.Device) { d.Address = "10.0.0.62" }
	topic := func(d *model.Device) { d.Topic = "lamp2" }
	name := func(d *model.Device) { d.Name = "lantern" }
	for _, c := range []struct {
		name, password string
		change         func(*model.Device)
	}{
		{"address", "", address},
		{"topic", "", topic},
		{"name", "", name},
		{"address", "secret", address},
		{"topic", "secret", topic},
		{"password", "secret", func(d *model.Device) { d.HTTPPassword = "replaced" }},
		{"name", "secret", name},
		// where the topic is asked: a proof heard under another pattern is another proof
		{"full topic", "", func(d *model.Device) { d.FullTopic = "home/%topic%/%prefix%/" }},
		{"user", "secret", func(d *model.Device) { d.HTTPUser = "root" }},
		{"port", "", func(d *model.Device) { d.Port = 81 }},
	} {
		for _, proven := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s edited, password %v, proven over MQTT %v", c.name, c.password != "", proven), func(t *testing.T) {
				w := newWhyEnv(t)
				if at := netip.MustParseAddr("10.0.0.61"); proven {
					w.net.onTopic.Store(&at)
				}
				id, p := w.moved(t, c.password)
				_, body := w.apply(t, p, "")
				token := confirmToken(t, body)
				w.changed(t, id, c.change)
				before := w.addr(t, id)
				status, body := w.apply(t, p, token)
				if got := w.addr(t, id); got != before || got == "10.0.0.61" {
					t.Fatalf("the old answer moved the edited device from %s to %s", before, got)
				}
				if status != 200 || !strings.Contains(confirmFormOf(body, p), askedAgain) {
					t.Fatalf("status %d: it must ask again and say so", status)
				}
				if status, _ := w.apply(t, p, confirmToken(t, body)); status != 303 || w.addr(t, id) != "10.0.0.61" {
					t.Errorf("the answer to the second question: status %d, address %s", status, w.addr(t, id))
				}
			})
		}
	}
}

// confirmFormOf is the confirmation of proposal p on the Add page, "" without one.
func confirmFormOf(body string, p discovery.Proposal) string {
	_, after, ok := strings.Cut(body, `<form method="post" action="/tf/discovery/proposals/`+strconv.FormatInt(p.ID, 10)+`/accept">`)
	if !ok {
		return ""
	}
	form, _, _ := strings.Cut(after, "</form>")
	return form
}

// Why (security check H1, no second admin needed): discovery moves a device without a password to an address that
// proves its MAC over HTTP. The answer to the older question about another address must not overwrite the proven one.
func TestAnAnswerDoesNotOverwriteAnAddressProvenSinceTheQuestion(t *testing.T) {
	for _, proven := range []bool{false, true} {
		w := newWhyEnv(t)
		if at := netip.MustParseAddr("10.0.0.61"); proven {
			w.net.onTopic.Store(&at)
		}
		id, p := w.moved(t, "")
		_, body := w.apply(t, p, "")
		w.net.mu.Lock()
		w.net.macs["10.0.0.70"] = "02:00:5e:00:00:07"
		w.net.mu.Unlock()
		// what discovery does on a sighting; the proposal for .61 is still listed, as after another announcement of it
		if _, _, err := w.inv.UpsertExisting(t.Context(), "discovery", id, model.Device{Name: "lamp", Address: "10.0.0.70", Port: 80, MAC: "02:00:5e:00:00:07"}); err != nil {
			t.Fatal(err)
		}
		status, body := w.apply(t, p, confirmToken(t, body))
		if got := w.addr(t, id); got != "10.0.0.70" {
			t.Fatalf("proven over MQTT %v: the old answer moved the device from its proven address to %s", proven, got)
		}
		if status != 200 || !strings.Contains(confirmFormOf(body, p), askedAgain) {
			t.Errorf("proven over MQTT %v: status %d, it must ask again", proven, status)
		}
	}
}

// Why: a question does not survive a restart (the token and the key are gone), nor its ten minutes. That is nobody's
// mistake: the admin gets the question again with the reason instead of an error, and nothing moved on the way. An
// unknown token is no confirmation, so a forged one gets no further than that either.
func TestAnAnswerToALostQuestionAsksAgain(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		w := newWhyEnv(t)
		id, p := w.moved(t, password)
		_, body := w.apply(t, p, "")
		token := confirmToken(t, body)
		e := w.restarted(t)
		for _, posted := range []string{token, "forged"} {
			status, body := e.apply(t, p, posted)
			if got := e.addr(t, id); got != "10.0.0.60" {
				t.Fatalf("token %q of before the restart moved the device to %s", posted, got)
			}
			if form := confirmFormOf(body, p); status != 200 || !strings.Contains(form, "The earlier question is no longer valid") || !strings.Contains(form, askedAgain) {
				t.Fatalf("token %q: status %d, want the question again with the reason:\n%s", posted, status, form)
			}
			token = confirmToken(t, body)
		}
		if status, _ := e.apply(t, p, token); status != 303 || e.addr(t, id) != "10.0.0.61" {
			t.Errorf("the new answer: status %d, address %s", status, e.addr(t, id))
		}
	}
}

// Why: the binding must not cost the normal case. Nothing changed between question and answer: the answer applies, and
// the first question does not claim that there was an earlier one.
func TestAnAnswerForTheUnchangedDeviceApplies(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		for _, proof := range []string{"none", "MQTT", "HTTP", "both"} {
			t.Run(fmt.Sprintf("password %v, proof %s", password != "", proof), func(t *testing.T) {
				w := newWhyEnv(t)
				if at := netip.MustParseAddr("10.0.0.61"); proof == "MQTT" || proof == "both" {
					w.net.onTopic.Store(&at)
				}
				id, p := w.moved(t, password)
				if proof == "HTTP" || proof == "both" {
					w.net.mu.Lock()
					w.net.macs["10.0.0.61"] = "02:00:5e:00:00:07"
					w.net.mu.Unlock()
				}
				status, body := w.apply(t, p, "")
				if password != "" || proof == "none" || proof == "MQTT" {
					if status != 200 || w.addr(t, id) != "10.0.0.60" || strings.Contains(body, askedAgain) {
						t.Fatalf("status %d, address %s: want the first question", status, w.addr(t, id))
					}
					status, _ = w.apply(t, p, confirmToken(t, body))
				}
				if status != 303 || w.addr(t, id) != "10.0.0.61" {
					t.Errorf("status %d, address %s", status, w.addr(t, id))
				}
			})
		}
	}
}

// Why: the server holds the tokens of every question. One of another question, or of a new device's Add, says nothing
// about this device: it is asked about, and not moved.
func TestTheTokenOfAnotherQuestionConfirmsNothing(t *testing.T) {
	e, fd := moveFixture(t)
	fd.unproven = true
	_, body := e.do(t, "POST", "/discovery/proposals/2/accept", "admin", url.Values{"version": {"v2"}})
	token := confirmToken(t, body)
	for _, p := range fd.props {
		if p.ID != 4 {
			continue
		}
		r, body := e.do(t, "POST", "/discovery/proposals/4/accept", "admin", url.Values{"version": {p.Version}, "token": {token}})
		if r.StatusCode != 200 || !strings.Contains(body, "The earlier question is no longer valid") || len(fd.accepted)+len(fd.confirmed) != 0 {
			t.Errorf("status %d, accepted %v, confirmed %v: want the question about this device", r.StatusCode, fd.accepted, fd.confirmed)
		}
	}
	for _, posted := range []string{token, "forged"} { // a new device has no question: nothing to ask again
		fd.unproven = false
		if r, _ := e.do(t, "POST", "/discovery/proposals/1/accept", "admin", url.Values{"version": {"v1"}, "token": {posted}}); r.StatusCode != 409 || len(fd.accepted) != 0 {
			t.Errorf("a new device with a token: status %d, accepted %v", r.StatusCode, fd.accepted)
		}
	}
}

// sessionGuard has login sessions, as the real one does.
type sessionGuard struct{ fakeGuard }

func (sessionGuard) SessionKey(r *http.Request) string { return r.Header.Get("X-Test-Session") }

// Why: the answer belongs to the login session that was asked. Another admin who posts its token gets the question
// themselves and moves nothing, and does not use it up. It counts once: after the device went back to where it was and
// was announced again, proposal, version and stored device all fit, and only that is left to refuse it.
func TestATokenBelongsToTheSessionThatWasAskedAndCountsOnce(t *testing.T) {
	w := newWhyEnvWith(t, func(d *Deps) { d.Guard = sessionGuard{} })
	id, p := w.moved(t, "")
	stored, err := w.inv.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	row, err := w.st.GetProposal(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	post := func(session, token string) (int, string) {
		t.Helper()
		r, body := w.do(t, "POST", "/discovery/proposals/"+strconv.FormatInt(p.ID, 10)+"/accept", "admin",
			url.Values{"version": {p.Version}, "token": {token}}, "X-Test-Session", session)
		return r.StatusCode, body
	}
	asksAgain := func(session, token string) {
		t.Helper()
		status, body := post(session, token)
		if got := w.addr(t, id); got != "10.0.0.60" {
			t.Fatalf("session %s moved the device to %s", session, got)
		}
		if status != 200 || !strings.Contains(confirmFormOf(body, p), "The earlier question is no longer valid") {
			t.Fatalf("session %s: status %d, want the question again", session, status)
		}
	}
	_, body := post("a", "")
	token := confirmToken(t, body)
	asksAgain("b", token)
	if status, _ := post("a", token); status != 303 || w.addr(t, id) != "10.0.0.61" {
		t.Fatalf("its own session: status %d, address %s", status, w.addr(t, id))
	}
	w.changed(t, id, func(d *model.Device) { *d = stored })
	again, err := w.st.UpsertProposal(t.Context(), row, 0)
	if err != nil || again.ID != p.ID {
		t.Fatalf("err %v, number %d: not the case this test is about", err, again.ID)
	}
	asksAgain("a", token)
}
