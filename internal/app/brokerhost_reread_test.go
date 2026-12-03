package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// #1410, #1333: a device that came back at another address on the same topic kept its old IP. The read after its restart
// was not heard on the topic, met another device at the old address and was refused, and the next identity read was a
// day away. After such a refusal the identity is tried again every ten minutes over MQTT alone (rereadRefused). Two
// defects of the first prototype (e5db0d01) are tested here too: everything that follows a retry stays pinned to MQTT or
// does not start (F1: the web password went to the foreign host at the address), and a refused broker read of a restart
// the retry braked puts the schedule back (F2: forged restarts made identity reads at the address).

// bootingTopic is the production channel to a device whose first Status 5 checks after its restart go unheard: silent
// says which (the first is 1).
type bootingTopic struct {
	*mqttcmd.Channel
	silent func(n int) bool
	n      int
}

func (b *bootingTopic) DoAll(ctx context.Context, d model.Device, cmd string, window time.Duration) ([]json.RawMessage, error) {
	if b.n++; b.silent(b.n) {
		return nil, tasmota.ErrTimeout
	}
	return b.Channel.DoAll(ctx, d, cmd, window)
}

// Why (#1333): a device known at one address came back at another, on the same topic, and TasmoFleet kept the old IP: the
// read after its restart was not heard on the topic, went to the old address, met another device there and was refused,
// and the next identity read came only with the daily one. The device answers on its topic, so the address it reports has
// to be stored within the ten minutes of a failed read. Through the real store, prober, router, channel and broker.
//
// "nothing at the old address" is a regression guard: a read that fails there is retried after ten minutes without this fix.
func TestTheAddressOfAMovedDeviceIsStoredTenMinutesAfterItsRestart(t *testing.T) {
	for _, c := range []struct {
		name   string
		other  bool // another device answers at the old address (and to the HTTP health poll)
		silent func(n int) bool
	}{
		{"the broker read meets another device at the old address", true, func(n int) bool { return n == 1 }},
		{"the identity read meets another device at the old address", true, func(n int) bool { return n == 2 }},
		{"nothing at the old address", false, func(n int) bool { return n == 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			br, err := simulator.StartBroker()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = br.Close() }) // test teardown
			fleet, err := simulator.NewFleet(simulator.FleetOptions{FixturesDir: "../../testdata/fixtures", MQTTURL: br.URL()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = fleet.Close() }) // test teardown
			moved, err := fleet.Add(t.Context(), simulator.DeviceSpec{Name: "moved", Profile: simulator.ProfileESP8266_4M})
			if err != nil {
				t.Fatal(err)
			}
			ctl, _ := simulator.Control(moved)
			waitCond(t, "the device never connected", ctl.MQTTReady)
			newIP, _ := splitAddr(t, moved.Addr())
			atOld, err := fleet.Add(t.Context(), simulator.DeviceSpec{Name: "other", Profile: simulator.ProfileESP8266_4M})
			if err != nil {
				t.Fatal(err)
			}
			host, port := splitAddr(t, atOld.Addr())
			if !c.other {
				if err := atOld.Close(); err != nil {
					t.Fatal(err)
				}
			}

			client := tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: loopbackNets()})
			st := openBrokerStore(t)
			id, err := st.CreateDevice(t.Context(), model.Device{Name: "moved", Address: host, Port: port, MAC: ctl.MAC(), Topic: moved.Topic(), MQTT: model.MQTTOurs,
				Identity: model.Identity{Version: "15.1.0", Variant: "tasmota", Family: "esp8266"}})
			if err != nil {
				t.Fatal(err)
			}
			const oldIP = "192.0.2.111"
			if err := st.UpdateNet(t.Context(), id, store.ProbeGuard{Address: host, Port: port, MAC: ctl.MAC()}, model.NetFacts{IP: oldIP, ReadAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			bus, err := mqttbus.Connect(t.Context(), mqttbus.Options{BrokerURL: br.URL(), ClientID: "moved-test"})
			if err != nil {
				t.Fatal(err)
			}
			waitCond(t, "the bus never connected", bus.Connected)
			ch := &bootingTopic{Channel: mqttcmd.New(bus, mqttcmd.Options{Gap: 5 * time.Millisecond}), silent: c.silent}
			t.Cleanup(ch.Close)
			router := transport.NewRouter(transport.Options{HTTP: client, Devices: st})
			facts := routerFacts(st, router, id, "Online")
			router.SetFacts(facts)
			router.SetMQTT(ch)
			rt := &runtime{facts: facts}
			p := &Prober{Client: router.HTTPOnly(), Reads: router, Devices: st, Gap: time.Millisecond, Broker: anyBroker{}, Topics: router.TopicTaken(), ReadsOverMQTT: rt.readsOverMQTT}

			clock := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
			r := newBrokerHostReader(st.ListDevices, func(model.DeviceID) bool { return c.other }, p.ReadBroker,
				func(context.Context, model.DeviceID, string) (func(), error) { return func() {}, nil }, slog.New(slog.DiscardHandler))
			r.now = func() time.Time { return clock }
			r.readIdentity = p.RefreshFacts
			r.readsOverMQTT = rt.readsOverMQTT
			far := clock.Add(20 * time.Hour)
			r.next[id], r.dataNext[id], r.identityNext[id] = far, far, far // only the restart reads
			ip := func() string {
				d, err := st.GetDevice(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				return d.Net.IP
			}

			r.wantRestart(id)
			clock = clock.Add(brokerHostSettle)
			r.pass(t.Context())
			if got := ip(); got != oldIP {
				t.Fatalf("the read right after the restart stored %s: the test does not show its case", got)
			}
			for end := clock.Add(brokerHostRetry + brokerHostTick); clock.Before(end); {
				clock = clock.Add(brokerHostTick)
				r.pass(t.Context())
			}
			if got := ip(); got != newIP {
				t.Fatalf("ten minutes after the restart the stored IP is %s, want %s, which the device reports on its topic", got, newIP)
			}
		})
	}
}

// rereadRig is a refreshRig whose devices have a MAC and are read over MQTT (the router's choice); every identity read is
// recorded with the way it may go: pinned to MQTT (the retry after a refusal) or free to ask the address.
type rereadRig struct {
	*refreshRig
	devs    []model.Device
	overMQ  bool
	topic   func() error // what a read pinned to MQTT ends with
	address func() error // what any other read ends with
	got     []identityRead
}

type identityRead struct {
	id     model.DeviceID
	at     time.Time
	pinned bool
}

func newRereadRig(ids ...model.DeviceID) *rereadRig {
	g := &rereadRig{refreshRig: newRefreshRig(ids...), overMQ: true,
		topic:   func() error { return tasmota.ErrTimeout },
		address: func() error { return &RefreshRefusedError{Reported: otherMAC, Reason: refusedOther} }}
	far := g.clock.Add(48 * time.Hour)
	for _, id := range ids {
		g.devs = append(g.devs, model.Device{ID: id, MAC: storedMAC, Topic: "plug"})
		g.r.next[id], g.r.dataNext[id], g.r.identityNext[id] = far, far, far // only what a test asks for
	}
	g.r.list = func(context.Context) ([]model.Device, error) { return g.devs, nil }
	g.r.readsOverMQTT = func(context.Context, model.Device) bool { return g.overMQ }
	g.r.readIdentity = func(ctx context.Context, id model.DeviceID) error {
		read := identityRead{id: id, at: g.clock, pinned: onlyMQTT(ctx)}
		g.got = append(g.got, read)
		if read.pinned {
			return g.topic()
		}
		return g.address()
	}
	return g
}

// tick runs the reader's passes for d.
func (g *rereadRig) tick(t *testing.T, d time.Duration) {
	t.Helper()
	for end := g.clock.Add(d); g.clock.Before(end); {
		g.advance(brokerHostTick)
		g.r.pass(t.Context())
	}
}

// refused is a restart whose identity read is refused at the address.
func (g *rereadRig) refused(t *testing.T) {
	t.Helper()
	for _, d := range g.devs {
		g.r.wantRestart(d.ID)
	}
	g.advance(brokerHostSettle)
	g.r.pass(t.Context())
	if a, m := g.counts(); a != len(g.devs) || m != 0 {
		t.Fatalf("the restarts read the identity %d times at the address and %d times on the topic, want %d and 0", a, m, len(g.devs))
	}
}

func (g *rereadRig) counts() (address, topic int) {
	for _, r := range g.got {
		if r.pinned {
			topic++
		} else {
			address++
		}
	}
	return
}

// Why (#1333, T20): the retry must not become a way to ask the foreign device at the old address more often than before.
// A refusal is an audit row and an answer from somebody else's device; asked every ten minutes it would be 144 of each a
// day. Over a day in which the topic stays silent the address is asked as often as without the retry: once, and once more
// for a second restart inside the refusal's ten minutes whose broker read works (a restart any broker client can forge).
// The topic is asked all day. With the real prober, so the rows of device.refresh_refused are the real ones.
func TestTheRetryAfterARefusalNeverCostsAnotherReadAtTheAddress(t *testing.T) {
	for _, c := range []struct {
		name    string
		again   bool // a second restart five minutes after the refusal
		refused int
	}{
		{"one restart", false, 1},
		{"a second restart inside the ten minutes", true, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			onTopic := &probeTopic{mac: storedMAC, noReply: true}
			p, addr, id, get := probeOverRouter(t, onTopic, "Online")
			addr.Client = override{Client: addr.Client, reply: map[string]string{"Status 5": string(mac5(otherMAC))}}
			au := &idAudit{}
			p.Audit = au
			p.Gap = time.Nanosecond
			g := newRereadRig(id)
			g.devs = []model.Device{get(id)}
			g.r.readIdentity = p.RefreshFacts
			g.r.wantRestart(id)
			g.advance(brokerHostSettle)
			g.r.pass(t.Context())
			if c.again {
				g.tick(t, 5*time.Minute)
				g.r.wantRestart(id)
			}
			g.tick(t, 23*time.Hour)
			rows := 0
			for _, a := range au.actions() {
				if a == "device.refresh_refused" {
					rows++
				}
			}
			if got := addr.asked(); len(got) != c.refused || rows != c.refused {
				t.Errorf("a day of a silent topic asked the address %d times and wrote %d refusals into the audit, want %d of each: %v", len(got), rows, c.refused, got)
			}
			if got := len(onTopic.asked()); got < 100 {
				t.Errorf("the topic was asked %d times in 23 hours, want about every ten minutes", got)
			}
		})
	}
}

// Why (#1333, T20): a restart can be forged by any client on the broker, and a refusal can last. The bound of
// TestARefusedRestartReadIsBrakedForTenMinutes, one identity read per ten minutes, holds for the restarts and the retries
// together, also when a retry ends without an answer and when a restart's own read does. And no restart costs more than
// the one read at the address it cost before.
func TestRestartsAndRetriesTogetherReadTheIdentityOncePerTenMinutes(t *testing.T) {
	refused := func() error { return &RefreshRefusedError{Reported: otherMAC, Reason: refusedOther} }
	for _, c := range []struct {
		name  string
		every time.Duration // between two restarts
		later func() error  // what the reads at the address end with after the first
	}{
		{"restarts inside the ten minutes", 5 * time.Minute, refused},
		{"restarts between two retries", 13 * time.Minute, refused},
		{"a restart as the retry is due, left unanswered", brokerHostRetry, func() error { return tasmota.ErrTimeout }},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRereadRig(1)
			restarts := 0
			for end := g.clock.Add(3 * time.Hour); g.clock.Before(end); restarts++ {
				g.r.wantRestart(1)
				g.advance(brokerHostSettle)
				g.r.pass(t.Context())
				g.address = c.later
				for next := g.clock.Add(c.every - brokerHostSettle); g.clock.Before(next); {
					g.advance(10 * time.Second)
					g.r.pass(t.Context())
				}
			}
			g.r.pass(t.Context())
			for i := 1; i < len(g.got); i++ {
				if gap := g.got[i].at.Sub(g.got[i-1].at); gap < brokerHostRetry {
					t.Fatalf("two identity reads %v apart (number %d of %d, pinned %v after %v), want at least %v", gap, i+1, len(g.got), g.got[i].pinned, g.got[i-1].pinned, brokerHostRetry)
				}
			}
			address, _ := g.counts()
			if address > restarts {
				t.Errorf("%d restarts read the identity at the address %d times, want at most once each", restarts, address)
			}
			g.tick(t, time.Hour) // the restarts end: the topic is asked
			if _, topic := g.counts(); topic == 0 {
				t.Error("no retry over MQTT: the test shows nothing about restarts and retries together")
			}
		})
	}
}

// Why (#1333): a retry that gets no answer is no read of any other kind. It must not use up the hour of the boot-loop
// brake (#1003, #817), or the next real restart is read at the end of that hour; it must not move the regular identity
// read or make that read a retry, or an address that is fine again is asked late.
func TestAFailedRetryLeavesEveryOtherScheduleAlone(t *testing.T) {
	for _, left := range []bool{false, true} { // a restart left a read to a later time
		t.Run(map[bool]string{false: "no read left by a restart", true: "a read left by a restart"}[left], func(t *testing.T) {
			g := newRereadRig(1)
			g.refused(t)
			if left {
				g.r.restartLeft[1] = true
			}
			regular := g.r.identityNext[1]
			g.tick(t, 35*time.Minute)
			address, topic := g.counts()
			if topic != 3 || address != 1 {
				t.Fatalf("35 minutes after the refusal: %d reads on the topic and %d at the address, want 3 and 1", topic, address)
			}
			if got := g.r.identityNext[1]; !got.Equal(regular) {
				t.Errorf("the regular identity read moved from %v to %v", regular, got)
			}
			if len(g.r.retryAt) != 0 || len(g.r.retrying) != 0 {
				t.Errorf("the failed retries are on record as failed regular reads: %v %v", g.r.retryAt, g.r.retrying)
			}
			if at, ok := g.r.restartRead[1]; ok || g.r.restartLeft[1] != left {
				t.Errorf("the failed retries count as a restart's read: %v, left %v", at, g.r.restartLeft[1])
			}
			g.address = func() error { return nil }
			g.r.wantRestart(1) // a real one: inside the ten minutes of the last retry, so at their end
			g.tick(t, brokerHostRetry)
			if a, _ := g.counts(); a != address+1 {
				t.Errorf("the restart after the failed retries was not read within ten minutes: %d reads at the address", a)
			}
		})
	}
}

// Why (#1333, T20): restarts and retries share one identity read per ten minutes, counted from the read itself. A pass
// first serves the pending reads and the topic checks, which can take tens of seconds; a retry whose ten minutes counted
// from the pass's start would let the next one (and the next braked restart) come sooner than ten minutes after it.
func TestTheNextRetryWaitsTenMinutesFromTheRetryItself(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	slow := time.Duration(0)
	g.r.readsOverMQTT = func(context.Context, model.Device) bool {
		g.advance(slow) // the topic check before the retry takes its time
		slow = 0
		return true
	}
	for due := g.r.rereadNext[1]; g.clock.Add(brokerHostTick).Before(due); {
		g.tick(t, brokerHostTick)
	}
	slow = time.Minute
	g.tick(t, brokerHostTick)
	g.tick(t, 2*brokerHostRetry)
	var at []time.Time
	for _, r := range g.got {
		if r.pinned {
			at = append(at, r.at)
		}
	}
	if len(at) < 2 {
		t.Fatalf("%d retries in twenty minutes after the first was due, want at least 2", len(at))
	}
	if gap := at[1].Sub(at[0]); gap < brokerHostRetry {
		t.Errorf("the second retry came %v after the first, want at least %v", gap, brokerHostRetry)
	}
	if brake := g.r.restartRefusedNext[1]; brake.Before(at[len(at)-1].Add(brokerHostRetry)) {
		t.Errorf("the restart brake ends at %v, sooner than ten minutes after the last retry at %v", brake, at[len(at)-1])
	}
}

// Why (#1333): the retry is extra. A device it cannot serve (not read over MQTT now, or stored without a MAC, which nothing
// on the topic could be checked against) gets its regular identity read at its old time after a refused broker read, not
// later, and nothing is sent in between. So does the device that is served. (The last two rows are regression guards.)
func TestTheRegularIdentityReadKeepsItsTimeAfterARefusedBrokerRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		mac    string
		overMQ bool
		retry  bool
	}{
		{"read over MQTT", storedMAC, true, true},
		{"not read over MQTT", storedMAC, false, false},
		{"stored without a MAC", "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRereadRig(1)
			g.devs[0].MAC, g.overMQ = c.mac, c.overMQ
			g.address = func() error { return nil }
			regular := g.clock.Add(time.Hour)
			g.r.identityNext[1] = regular
			read := g.r.read
			g.r.read = func(context.Context, model.DeviceID) error { return errAnotherDevice }
			g.r.wantRestart(1)
			g.advance(brokerHostSettle)
			g.r.pass(t.Context())
			if len(g.got) != 0 {
				t.Fatalf("the refused broker read was followed by an identity read: %v", g.got)
			}
			g.r.read = read
			g.tick(t, 55*time.Minute)
			if address, topic := g.counts(); address != 0 || (topic > 0) != c.retry {
				t.Fatalf("55 minutes after the refusal: %d reads at the address and %d on the topic, want none at the address and retries: %v", address, topic, c.retry)
			}
			g.tick(t, 6*time.Minute)
			last := g.got[len(g.got)-1]
			if last.pinned || last.at.Before(regular) || last.at.After(regular.Add(brokerHostTick)) {
				t.Errorf("the last identity read is %+v, want the regular one at %v", last, regular)
			}
		})
	}
}

// Why (#1333, #1003): only another device's answer opens the retry. Minimal firmware (the first step of an update) shows no
// MAC and answers no Status 5 on its topic either, so a retry could not succeed, and as a retry holds the next restart's
// read back for ten minutes it would delay the boot into the new firmware. (The last three rows are regression guards.)
// A read of the broker alone put no identity read off, so there is nothing to try again.
func TestOnlyAnotherDevicesAnswerOpensTheRetry(t *testing.T) {
	for _, c := range []struct {
		name     string
		broker   error
		identity error
		only     bool // a read of the broker alone (a broker command): nobody asked for the identity
		retry    bool
	}{
		{"another device at the broker read", errAnotherDevice, nil, false, true},
		{"another device at the identity read", nil, &RefreshRefusedError{Reported: otherMAC, Reason: refusedOther}, false, true},
		{"minimal firmware at the broker read", settings.ErrNoMAC, nil, false, false},
		{"minimal firmware at the identity read", nil, &RefreshRefusedError{Reason: refusedUnverified}, false, false},
		{"another device at a read of the broker alone", errAnotherDevice, nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRereadRig(1)
			g.address = func() error { return c.identity }
			g.r.read = func(context.Context, model.DeviceID) error { return c.broker }
			if c.only {
				g.r.want(1)
			} else {
				g.r.wantRestart(1)
			}
			g.advance(brokerHostSettle)
			g.r.pass(t.Context())
			g.tick(t, brokerHostRetry+brokerHostTick)
			if _, topic := g.counts(); (topic > 0) != c.retry {
				t.Errorf("%d retries over MQTT, want some: %v", topic, c.retry)
			}
		})
	}
}

// Why (#1410, F1 of the prototype's review): the retry that works ends the retries, and nothing else of the refusal. The
// refusal put the data read off for a day because the address belongs to another device; a data read started now would
// not be pinned to MQTT and, with the topic silent again, would send the web password to that address. So the data
// schedule and the page's reason keep the refusal's day. The regular identity read is due in a day from the retry, a
// version that had asked may ask again, nothing retries any more, and the next restart is not braked by the retry that
// worked: the brake is for a device that keeps refusing.
func TestARetryThatWorksEndsTheRetriesAndKeepsTheRefusalsDay(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	dataAt := g.r.dataNext[1]
	if !dataAt.After(g.clock.Add(23 * time.Hour)) {
		t.Fatalf("the refusal put the data read off to %v, want a day: the test does not show its case", dataAt)
	}
	failure, had := g.r.outcomes.Failure(1)
	if !had {
		t.Fatal("the refusal left no reason for the page: the test does not show its case")
	}
	held := 0
	g.r.enter = func(context.Context, model.DeviceID, string) (func(), error) { held++; return func() { held-- }, nil }
	g.topic = func() error {
		if held != 1 {
			t.Errorf("the device lock is held %d times during the retry, want once, like every identity read", held)
		}
		return nil
	}
	g.r.versionAsked[1] = "16.0.0.5"
	g.data = nil
	g.tick(t, brokerHostRetry)
	if _, topic := g.counts(); topic != 1 || held != 0 {
		t.Fatalf("%d retries over MQTT ten minutes after the refusal, want 1; the lock is still held %d times", topic, held)
	}
	if want := g.got[len(g.got)-1].at.Add(identityEvery); !g.r.identityNext[1].Equal(want) {
		t.Errorf("the next regular identity read is at %v, want %v", g.r.identityNext[1], want)
	}
	if got := g.r.dataNext[1]; !got.Equal(dataAt) {
		t.Errorf("the data read moved from %v to %v: a data read after the retry is not pinned to MQTT", dataAt, got)
	}
	if got, ok := g.r.outcomes.Failure(1); !ok || got != failure {
		t.Errorf("the page's reason changed from %+v to %+v (%v): no data read ran", failure, got, ok)
	}
	if v := g.r.versionAsked[1]; v != "" {
		t.Errorf("version %q still counts as asked: the same version could not ask again", v)
	}
	if at, ok := g.r.restartRefusedNext[1]; ok && g.clock.Before(at) {
		t.Errorf("the retry that worked brakes the next restart until %v", at)
	}
	g.tick(t, 5*time.Hour)
	if _, topic := g.counts(); topic != 1 {
		t.Errorf("%d retries over MQTT, want no more after the one that worked", topic)
	}
	if len(g.data) != 0 {
		t.Errorf("the data was read %d times within five hours of the retry, want none: the refusal put it off for a day", len(g.data))
	}
}

// Why (#1333): the retry is done by whoever reads the device next, whichever read that is. A read at the address that works
// (the lease is back) ends it as well.
func TestAnyIdentityReadThatWorksEndsTheRetry(t *testing.T) {
	g := newRereadRig(1, 2)
	g.refused(t)
	g.address = func() error { return nil }
	g.r.identityWritten(1)
	g.kicks()
	g.tick(t, time.Hour)
	for _, r := range g.got {
		if r.id == 1 && r.pinned {
			t.Fatalf("device 1 was retried at %v although its identity was read: %v", r.at, g.got)
		}
	}
	if _, topic := g.counts(); topic == 0 {
		t.Error("device 2 was never retried: the test shows nothing")
	}
}

// Why (#1333): the retry waits like every background read. A device a job holds gets nothing and is asked as soon as it is
// free; one with a read waiting (a restart that still settles) is read by that one, which the retry must not hold back.
func TestTheRetryWaitsForABusyDeviceAndForAReadThatWasAskedFor(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	g.busy[1] = true
	g.tick(t, brokerHostRetry+time.Minute)
	if len(g.got) != 1 {
		t.Fatalf("a held device was read: %v", g.got)
	}
	g.busy[1] = false
	g.tick(t, brokerHostTick)
	if _, topic := g.counts(); topic != 1 {
		t.Fatalf("%d retries after the device was free, want one at the next pass", topic)
	}

	g.tick(t, brokerHostRetry-brokerHostTick)
	g.advance(25 * time.Second)
	g.r.wantRestart(1) // five seconds before the next retry is due
	g.advance(5 * time.Second)
	g.r.pass(t.Context())
	w := g.r.pending[1]
	if _, topic := g.counts(); topic != 1 || !w.restart {
		t.Fatalf("a retry ran while a restart's read waits: %d, waiting %+v", topic, w)
	}
	g.advance(brokerHostTick)
	g.r.pass(t.Context())
	if address, topic := g.counts(); address != 2 || topic != 1 {
		t.Errorf("once the restart had settled: %d reads at the address and %d retries, want its read (2) and no further retry (1)", address, topic)
	}
}

// Why (#1333): one retry per pass, a pass every 30 seconds and a retry of each device every ten minutes: with more than
// twenty refused devices (a whole segment got new leases) those at the end of the list must get their turn too.
func TestTheRetriesOfManyDevicesTakeTurns(t *testing.T) {
	for name, end := range map[string]error{"nobody answers": tasmota.ErrTimeout, "every device answers": nil} {
		t.Run(name, func(t *testing.T) {
			var ids []model.DeviceID
			for id := range 30 {
				ids = append(ids, model.DeviceID(id+1))
			}
			g := newRereadRig(ids...)
			g.topic = func() error { return end }
			g.refused(t)
			seen := map[model.DeviceID]bool{}
			for over := g.clock.Add(time.Hour); g.clock.Before(over); {
				before := len(g.got)
				g.tick(t, brokerHostTick)
				if n := len(g.got) - before; n > 1 {
					t.Fatalf("%d retries in one pass, want at most one", n)
				}
			}
			for _, r := range g.got {
				if r.pinned {
					seen[r.id] = true
				}
			}
			if len(seen) != len(ids) {
				t.Errorf("%d of %d devices were retried within an hour", len(seen), len(ids))
			}
		})
	}
}

// Why (#1333, #1491): nothing of a refusal outlives the device: a deleted device's entry is gone with it, and so is the mark
// that a retry window was spent (#1491). devices.id is an INTEGER PRIMARY KEY without AUTOINCREMENT, so SQLite hands the
// next device added the highest id again; it would inherit a spent window and its first refusal would open no retries.
func TestTheRetryEndsWithTheDevice(t *testing.T) {
	g := newRereadRig(1, 2)
	g.refused(t)
	all := g.devs
	g.devs = all[1:] // device 1 is deleted
	g.tick(t, brokerHostTick)
	if _, kept := g.r.rereadSince[1]; kept {
		t.Error("the mark of a refusal outlived the device: SQLite gives the next device added the highest id again, and that device's first refusal would open no retries")
	}
	g.devs = all
	g.tick(t, 30*time.Minute)
	var retried []model.DeviceID
	for _, r := range g.got {
		if r.pinned && !slices.Contains(retried, r.id) {
			retried = append(retried, r.id)
		}
	}
	if !slices.Equal(retried, []model.DeviceID{2}) {
		t.Errorf("retried %v, want device 2 only", retried)
	}
}

// Why (#1333): the retry exists because the address belongs to somebody else. A probe pinned to MQTT therefore never goes
// there, whatever the topic does: not when nobody answers, not when the topic falls silent half way, not when another
// device answers on it, not when MQTT is not usable. It fails instead, and stores nothing. And a refresh pinned to MQTT
// queues no read of the network facts (ReadNet runs later with a context of its own, so it would not be pinned: F1 of
// the prototype's review, the web password to the address); one that is not pinned still does.
func TestAProbePinnedToMQTTNeverAsksTheAddress(t *testing.T) {
	for _, c := range []struct {
		name  string
		topic *probeTopic
		lwt   string
		want  error // nil: the probe works
	}{
		{"the device answers", &probeTopic{mac: "AA:BB:CC:00:00:01"}, "Online", nil},
		{"no reply", &probeTopic{mac: "AA:BB:CC:00:00:01", noReply: true}, "Online", tasmota.ErrUnreachable},
		{"MQTT is not usable", &probeTopic{mac: "AA:BB:CC:00:00:01"}, "Offline", tasmota.ErrUnreachable},
		{"the topic falls silent half way", &probeTopic{mac: "AA:BB:CC:00:00:01", silent: map[string]bool{"Status 4": true}}, "Online", tasmota.ErrTimeout},
		{"another device on the topic", &probeTopic{mac: otherMAC}, "Online", errAnotherDeviceOnTopic},
		{"a second device on the topic", &probeTopic{mac: "AA:BB:CC:00:00:01", second: otherMAC}, "Online", errAnotherDeviceOnTopic},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, addr, id, get := probeOverRouter(t, c.topic, c.lwt)
			queued := 0
			p.ReadNetLater = func(model.DeviceID) { queued++ }
			before := get(id)
			err := p.RefreshFacts(transport.WithPath(t.Context(), transport.MQTT), id)
			if !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if got := addr.asked(); len(got) != 0 {
				t.Errorf("asked at the address: %v", got)
			}
			if queued != 0 {
				t.Errorf("a refresh pinned to MQTT queued %d reads of the network facts, which would not be pinned", queued)
			}
			if d := get(id); c.want == nil && d.Identity.Version != "16.1.0" {
				t.Errorf("stored identity %+v, want the one read on the topic", d.Identity)
			} else if c.want != nil && (d.Identity.Version != before.Identity.Version || d.Net.IP != before.Net.IP || !d.Net.ReadAt.Equal(before.Net.ReadAt)) {
				t.Errorf("a failed probe stored %+v, %+v", d.Identity, d.Net)
			}
		})
	}
	t.Run("not pinned, the device answers", func(t *testing.T) { // control: the read of the facts is still queued
		p, _, id, _ := probeOverRouter(t, &probeTopic{mac: "AA:BB:CC:00:00:01"}, "Online")
		queued := 0
		p.ReadNetLater = func(model.DeviceID) { queued++ }
		if err := p.RefreshFacts(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if queued != 1 {
			t.Errorf("a refresh that is not pinned queued %d reads of the network facts, want 1", queued)
		}
	})
	t.Run("pinned, a probe without a check", func(t *testing.T) { // the address probe of first contact is no way out
		p, addr, id, get := probeOverRouter(t, &probeTopic{mac: "AA:BB:CC:00:00:01"}, "Online")
		if _, err := p.probe(transport.WithPath(t.Context(), transport.MQTT), get(id), nil); err == nil {
			t.Error("a probe pinned to MQTT without a check worked")
		}
		if got := addr.asked(); len(got) != 0 {
			t.Errorf("asked at the address: %v", got)
		}
	})
}

// movedTopic is the stored device on its topic, reporting the address it moved to; silent leaves every question there
// unanswered.
type movedTopic struct {
	*probeTopic
	mu     sync.Mutex
	silent bool
}

const movedIP = "192.0.2.50"

func (m *movedTopic) quiet() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.silent
}

func (m *movedTopic) setSilent(s bool) {
	m.mu.Lock()
	m.silent = s
	m.mu.Unlock()
}

func (m *movedTopic) Do(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error) {
	if m.quiet() {
		return nil, tasmota.ErrTimeout
	}
	if cmd == "Status 5" {
		return json.RawMessage(`{"StatusNET":{"Hostname":"plug","IPAddress":"` + movedIP + `","Gateway":"192.0.2.1","Subnetmask":"255.255.255.0","Mac":"` + storedMAC + `"}}`), nil
	}
	return m.probeTopic.Do(ctx, d, cmd)
}

func (m *movedTopic) DoLoose(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error) {
	return m.Do(ctx, d, cmd)
}

func (m *movedTopic) DoAll(ctx context.Context, d model.Device, cmd string, _ time.Duration) ([]json.RawMessage, error) {
	raw, err := m.Do(ctx, d, cmd)
	if err != nil {
		return nil, err
	}
	return []json.RawMessage{raw}, nil
}

// movedRig is a stored device (web password credsPassword) whose stored address another device holds now, a host that
// demands a password and records every request with or without the credentials (credsHost). The device itself answers on
// its topic (movedTopic). The reader runs the real broker read and identity refresh, the queued ReadNet runs after each
// pass with a context of its own (as the network facts reader runs it), and the data read is the first step of
// runtime.refreshData, which decides where all of its reads go: verifyAndPin.
type movedRig struct {
	*credsRig
	topic  *movedTopic
	r      *brokerHostReader
	clock  time.Time
	audit  *idAudit
	queued []model.DeviceID
	broker int // broker reads sent
	pinned int // identity reads pinned to MQTT (the retries)
	// quietAfter: the topic falls silent right after a retry that worked (a flaky link, or a host that answers as it likes)
	quietAfter bool
	free       int // identity reads that may go to the address
	dataRun    int // data reads started
	// drop: the next broker read gets no answer (tasmota.ErrTimeout) and sends nothing; it is cleared by that read
	drop bool
}

func newMovedRig(t *testing.T) *movedRig {
	t.Helper()
	g := &movedRig{topic: &movedTopic{probeTopic: &probeTopic{mac: storedMAC}}, audit: &idAudit{}, clock: time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)}
	g.credsRig = newCredsRigWith(t, &credsHost{mac: otherMAC, password: credsPassword}, false, 5*time.Second, func(d *model.Device) {
		d.Topic, d.MQTT, d.MQTTHost, d.MQTTPort = "plug", model.MQTTOurs, "mqtt.home", 1883
		d.Identity = model.Identity{Version: "15.1.0", Variant: "tasmota", Family: "esp8266"}
	})
	facts := routerFacts(g.st, g.router, g.d.ID, "Online")
	g.router.SetFacts(facts)
	g.router.SetMQTT(g.topic)
	rt := &runtime{facts: facts}
	if !rt.readsOverMQTT(t.Context(), g.d) {
		t.Fatal("the router does not read the device over MQTT: the rig does not show the case it is about")
	}
	g.p.Topics, g.p.ReadsOverMQTT, g.p.Broker, g.p.Audit = g.router.TopicTaken(), rt.readsOverMQTT, fixedBroker{host: "mqtt.home"}, g.audit
	g.p.ReadNetLater = func(id model.DeviceID) { g.queued = append(g.queued, id) }
	g.r = newBrokerHostReader(g.st.ListDevices, func(model.DeviceID) bool { return true }, func(ctx context.Context, id model.DeviceID) error {
		if g.drop {
			g.drop = false
			return tasmota.ErrTimeout
		}
		g.broker++
		return g.p.ReadBroker(ctx, id)
	}, func(context.Context, model.DeviceID, string) (func(), error) { return func() {}, nil }, slog.New(slog.DiscardHandler))
	g.r.now = func() time.Time { return g.clock }
	g.r.readsOverMQTT = rt.readsOverMQTT
	g.r.readIdentity = func(ctx context.Context, id model.DeviceID) error {
		pinned := onlyMQTT(ctx)
		if pinned {
			g.pinned++
		} else {
			g.free++
		}
		err := g.p.RefreshFacts(ctx, id)
		if pinned && err == nil && g.quietAfter {
			g.topic.setSilent(true)
		}
		return err
	}
	g.r.readData = func(ctx context.Context, d model.Device) error {
		g.dataRun++
		_, err := g.p.verifyAndPin(ctx, d)
		return err
	}
	return g
}

// pass runs one pass of the reader and then the reads of the network facts it queued.
func (g *movedRig) pass(t *testing.T) {
	t.Helper()
	g.r.pass(t.Context())
	queued := g.queued
	g.queued = nil
	for _, id := range queued {
		_ = g.p.ReadNet(t.Context(), id) // its requests are what the test counts; a refusal is one of the outcomes
	}
}

func (g *movedRig) tick(t *testing.T, d time.Duration) {
	t.Helper()
	for end := g.clock.Add(d); g.clock.Before(end); {
		g.clock = g.clock.Add(brokerHostTick)
		g.pass(t)
	}
}

func (g *movedRig) refusedRows() (n int) {
	for _, a := range g.audit.actions() {
		if a == "device.refresh_refused" {
			n++
		}
	}
	return n
}

func (g *movedRig) storedIP(t *testing.T) string {
	t.Helper()
	d, err := g.st.GetDevice(t.Context(), g.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return d.Net.IP
}

// Why (#1410, F1 of the prototype's review, CLAUDE.md safety rule 4): the identity read at the stored address was refused
// because another device holds that address now, and that host demands a password. The retry over MQTT then reads the
// device on its topic and stores the address it reports. Nothing that follows the retry may go to the old address: in the
// prototype the retry started the data read the refusal had put off for a day, and queued ReadNet, both unpinned, so
// with the topic silent again both asked the foreign host with the device's web password. After the retry the address
// gets only what it got without the retry: the broker read's check, every six hours, one credentialed Status 5 each.
func TestNothingAfterARetryThatWorkedSendsThePasswordToTheOldAddress(t *testing.T) {
	g := newMovedRig(t)
	id := g.d.ID
	g.r.next[id], g.r.dataNext[id] = g.clock.Add(time.Hour), g.clock.Add(25*time.Hour) // the identity read is due now
	g.topic.setSilent(true)
	g.pass(t)
	if g.free != 1 || g.refusedRows() != 1 {
		t.Fatalf("the identity read at the address: %d reads, %d refusals in the audit, want 1 and 1: the test does not show its case", g.free, g.refusedRows())
	}

	g.topic.setSilent(false) // the device answers on its topic, the retry, and falls silent right after it
	g.quietAfter = true
	g.host.reset()
	g.tick(t, brokerHostRetry+brokerHostTick)
	if g.pinned != 1 {
		t.Fatalf("%d retries over MQTT ten minutes after the refusal, want 1", g.pinned)
	}
	if got := g.storedIP(t); got != movedIP {
		t.Fatalf("after the retry the stored IP is %q, want %s, which the device reports on its topic", got, movedIP)
	}
	if reqs := g.host.log(); withCreds(reqs) != 0 || g.broker != 0 {
		t.Errorf("the retry and what followed it sent the web password to the old address (%d broker reads): %+v", g.broker, reqs)
	}
	broker := g.broker
	g.tick(t, 23*time.Hour)
	if g.broker == broker {
		t.Fatal("no broker read in 23 hours: the test does not show what the address may get")
	}
	if n, want := withCreds(g.host.log()), g.broker-broker; n != want {
		t.Errorf("23 hours after the retry the old address got the web password %d times, want %d (one per broker read): %+v", n, want, g.host.log())
	}
	if g.dataRun != 0 || g.free != 1 || g.pinned != 1 {
		t.Errorf("after the retry: %d data reads, %d identity reads that may go to the address, %d retries; want 0, 1, 1", g.dataRun, g.free, g.pinned)
	}
}

// Why (#1410, F2 of the prototype's review): a restart can be forged by any client on the broker. A retry that gets no
// answer brakes the next restart for ten minutes, and the braked branch moves the identity and the data read to the end
// of the brake before the visit. When that restart's broker read is then refused (another device at the address), the
// moved reads stay and go to the address: in the prototype forged restarts every 11 minutes made 117 identity reads and
// refusals there a day, each one an audit row and the web password for a host that demands it. A refused broker read of
// a restart puts the schedule back, so 23 hours of forged restarts and a silent topic costs no identity read at the address
// and no audit row, while the retry keeps asking the topic. The rows that start with a refused identity read hold the same
// for a restart inside the brake that refusal set, which moved the reads before the retry existed too (144 identity reads
// and refusals at the address a day with a restart every 5 minutes). The regular identity read a day after the refusal is
// not the restarts' and lies outside the 23 hours. The rows that drop the first broker read of each restart: a forger who
// also drops one request per restart (or a host that leaves it unanswered) makes that read fail and be asked again two
// minutes later, still inside the brake; if the failed attempt left the schedule moved, the next attempt saved the moved
// one, and its refusal "restored" that, so the identity read went to the address at the end of the brake (137 identity
// reads and audit rows in 23 hours with a restart every 5 minutes).
func TestForgedRestartsWithASilentTopicNeverReadTheIdentityAtTheAddress(t *testing.T) {
	for _, start := range []string{"broker", "identity"} {
		for _, every := range []time.Duration{5 * time.Minute, 11 * time.Minute, 21 * time.Minute} {
			for _, drop := range []bool{false, true} {
				name := start + " refused, a restart every " + every.String()
				if drop {
					name += ", its first broker read unanswered"
				}
				t.Run(name, func(t *testing.T) {
					g := newMovedRig(t)
					id := g.d.ID
					g.topic.setSilent(true)
					g.r.next[id], g.r.identityNext[id], g.r.dataNext[id] = g.clock.Add(time.Hour), g.clock.Add(25*time.Hour), g.clock.Add(25*time.Hour)
					free, rows := 0, 0
					if start == "broker" { // the first restart's broker read meets the other device
						g.r.wantRestart(id)
						g.clock = g.clock.Add(brokerHostSettle)
					} else { // the regular identity read meets it
						delete(g.r.identityNext, id)
						free, rows = 1, 1
					}
					g.pass(t)
					if g.free != free || g.refusedRows() != rows {
						t.Fatalf("the first refusal: %d identity reads at the address, %d audit rows, want %d and %d", g.free, g.refusedRows(), free, rows)
					}
					g.host.reset()
					broker := g.broker
					for end := g.clock.Add(23 * time.Hour); g.clock.Before(end); { // the regular identity read is due after a day
						next := g.clock.Add(every)
						g.r.wantRestart(id)
						g.drop = drop
						for g.clock.Before(next) {
							g.clock = g.clock.Add(brokerHostTick)
							g.pass(t)
						}
					}
					if g.free != free || g.refusedRows() != rows {
						t.Errorf("23 hours of forged restarts: %d identity reads that may go to the address, %d refusals in the audit; want %d and %d",
							g.free-free, g.refusedRows()-rows, 0, 0)
					}
					if n, want := withCreds(g.host.log()), g.broker-broker; n != want {
						t.Errorf("the old address got the web password %d times in 23 hours, want %d (one per broker read)", n, want)
					}
					if g.dataRun != 0 {
						t.Errorf("%d data reads started, want none: the refusal put them off and every restart's broker read was refused", g.dataRun)
					}
					if g.pinned == 0 {
						t.Error("no retry over MQTT: the test shows nothing about restarts and retries together")
					}
				})
			}
		}
	}
}

// onlyMQTT says whether a read made with ctx may go over MQTT alone (transport.WithPath).
func onlyMQTT(ctx context.Context) bool {
	p, ok := transport.PathFrom(ctx)
	return ok && p == transport.MQTT
}

// pinnedReads are the identity reads of device 1 that were pinned to MQTT (the retries), in order.
func (g *rereadRig) pinnedReads() (at []time.Time) {
	for _, r := range g.got {
		if r.id == 1 && r.pinned {
			at = append(at, r.at)
		}
	}
	return
}

// Why (#1491): a retry that gets no answer must not go on for as long as the process runs. The topic of a device that is
// really gone is asked every ten minutes for ever: 144 requests a day to a topic nobody listens on, and one at least that
// holds the reader up for the reply wait each time. The retries end 24 hours after the refusal that opened them; the
// regular identity read, at the address as it was before #1333, is the only one left, and it stays due (one a day).
func TestTheRetriesEndADayAfterTheRefusalAndTheDailyReadStays(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	refusal := g.clock
	g.r.next[1] = g.clock.Add(1000 * time.Hour) // the broker read has its own refusals: it is not what this test is about
	g.tick(t, 49*time.Hour)

	pinned := g.pinnedReads()
	if len(pinned) < 100 {
		t.Fatalf("%d retries over MQTT in the day after the refusal, want about every ten minutes: the test does not show its case", len(pinned))
	}
	if last := pinned[len(pinned)-1]; !last.Before(refusal.Add(rereadFor)) {
		t.Errorf("a retry over MQTT at %v, %v after the refusal: the retries must end at %v", last, last.Sub(refusal), rereadFor)
	}
	if _, open := g.r.rereadNext[1]; open {
		t.Error("a retry is still scheduled two days after the refusal")
	}
	var daily []time.Time
	for _, r := range g.got {
		if !r.pinned {
			daily = append(daily, r.at)
		}
	}
	// the restart's read, then the regular identity read a day and two days after it (finished: identityEvery)
	if len(daily) != 3 {
		t.Fatalf("%d identity reads at the address, want 3 (the restart's and one a day after each refusal): %v", len(daily), daily)
	}
	for i, d := range daily[1:] {
		if gap := d.Sub(daily[i]); gap < identityEvery || gap > identityEvery+brokerHostTick {
			t.Errorf("the regular identity read came %v after the one before, want one a day", gap)
		}
	}
}

// Why (#1491): the cap only holds if the refusals after it open no new window. The regular identity read a day after the
// refusal is refused at the address again, and so is any restart that anybody on the broker can forge; each of them would
// start the ten-minute retries over, and the cap would end nothing. A spent window stays spent until an identity read
// works.
func TestARefusalAfterTheSpentDayOpensNoNewRetries(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	g.r.next[1] = g.clock.Add(1000 * time.Hour)
	g.tick(t, rereadFor+time.Hour)
	before := len(g.pinnedReads())
	g.r.wantRestart(1) // forged restart: its read at the address is refused again
	g.advance(brokerHostSettle)
	g.r.pass(t.Context())
	g.tick(t, 3*time.Hour)
	if after := len(g.pinnedReads()); after != before {
		t.Errorf("%d retries over MQTT after a refusal that came once the day was spent, want none: they would never end", after-before)
	}
	if _, open := g.r.rereadNext[1]; open {
		t.Error("a refusal after the spent day scheduled a retry")
	}
}

// Why (#1491): the cap is no verdict on the device. Once an identity read works, the next refusal (the device moved
// again) is a new case, and its address may again only be found on the topic, so the retries start over, for a day.
func TestARefusalAfterAnIdentityReadThatWorkedStartsANewWindow(t *testing.T) {
	g := newRereadRig(1)
	g.refused(t)
	g.r.next[1] = g.clock.Add(1000 * time.Hour)
	g.tick(t, rereadFor+time.Hour) // spent
	g.address = func() error { return nil }
	g.r.identityNext[1] = g.clock // the regular read works: the lease is back
	g.tick(t, brokerHostTick)
	if len(g.pinnedReads()) == 0 {
		t.Fatal("no retry ever ran: the test does not show its case")
	}

	g.address = func() error { return &RefreshRefusedError{Reported: otherMAC, Reason: refusedOther} }
	g.r.wantRestart(1)
	g.advance(brokerHostSettle)
	g.r.pass(t.Context())
	second := g.clock
	n := len(g.pinnedReads())
	g.tick(t, 30*time.Minute)
	if len(g.pinnedReads()) == n {
		t.Fatal("no retry over MQTT after a new refusal: the window of the first one was never given back")
	}
	g.tick(t, rereadFor+time.Hour)
	pinned := g.pinnedReads()
	if last := pinned[len(pinned)-1]; !last.Before(second.Add(rereadFor)) {
		t.Errorf("a retry at %v, %v after the second refusal: the new window ends at %v", last, last.Sub(second), rereadFor)
	}
}
