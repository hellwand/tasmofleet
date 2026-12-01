package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// countingInventory counts List, which the discovery worker calls once before it takes the manager's lock (the topic
// claim) and once under it.
type countingInventory struct {
	discovery.Inventory
	lists atomic.Int32
}

func (c *countingInventory) List(ctx context.Context) ([]model.Device, error) {
	c.lists.Add(1)
	return c.Inventory.List(ctx)
}

// aheadClock is the wall clock, moved on by the test: past discovery's limit of one evaluation of a MAC in 15 s.
type aheadClock struct {
	clock.Real
	ahead atomic.Int64
}

func (c *aheadClock) Now() time.Time { return c.Real.Now().Add(time.Duration(c.ahead.Load())) }

// hookedChannel runs before, then asks the topic through the production channel.
type hookedChannel struct {
	*mqttcmd.Channel
	before, after func()
}

func (h *hookedChannel) DoAll(ctx context.Context, d model.Device, cmd string, window time.Duration) ([]json.RawMessage, error) {
	if h.before != nil {
		h.before()
	}
	raw, err := h.Channel.DoAll(ctx, d, cmd, window)
	if h.after != nil {
		h.after()
	}
	return raw, err
}

func waitCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// Why (#1338): a device moved to another network, where TasmoFleet reaches it only over MQTT, announced its new address
// and could never be applied there: the check over HTTP cannot succeed. Through the app's own wiring (the discovery
// options, the prober, the router, the command channel, the embedded broker and a simulated device whose HTTP refuses
// every connection) Apply asks it on its topic, the person gets the question with that proof, and the device moves on
// their confirmation and not before.
//
// The check holds the lock that the discovery worker needs to evaluate a sighting, and its answer arrives on the same
// bus the worker reads. So a sighting of the device arrives before the answer and the worker really waits for the lock:
// an answer that had to pass the worker would never come.
func TestADeviceReachableOnlyOverMQTTIsMovedOnConfirmationAfterItsProof(t *testing.T) {
	br, err := simulator.StartBroker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = br.Close() }) // test teardown
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	fleet, err := simulator.NewFleet(simulator.FleetOptions{FixturesDir: "../../testdata/fixtures", MQTTURL: br.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fleet.Close() }) // test teardown
	sim, err := fleet.Add(ctx, simulator.DeviceSpec{Name: "remote", Profile: simulator.ProfileESP32, Version: "15.1.0",
		Faults: []simulator.Fault{{Kind: simulator.FaultHTTPUnreachable}}})
	if err != nil {
		t.Fatal(err)
	}
	ctl, _ := simulator.Control(sim)
	waitCond(t, "the device never connected", ctl.MQTTReady)
	newHost, port := splitAddr(t, sim.Addr())

	nets := tasmota.NewNetworkSet([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	client := tasmota.NewHTTPClient(tasmota.Options{Networks: nets})
	st := openBrokerStore(t)
	inv, err := inventory.New(inventory.Options{Store: st, Audit: nopAudit{}, NetworkSet: nets, Verifier: macVerifier{client: client}})
	if err != nil {
		t.Fatal(err)
	}
	// 127.0.0.2 is where it used to be. It has no password: the case that was a hard refusal.
	id, err := inv.Create(ctx, "t", model.Device{Name: "remote", Address: "127.0.0.2", Port: port, MAC: ctl.MAC(), Topic: sim.Topic(), MQTT: model.MQTTOurs})
	if err != nil {
		t.Fatal(err)
	}
	bus, err := mqttbus.Connect(ctx, mqttbus.Options{BrokerURL: br.URL(), ClientID: "move-test"})
	if err != nil {
		t.Fatal(err)
	}
	waitCond(t, "the bus never connected", bus.Connected)
	ch := &hookedChannel{Channel: mqttcmd.New(bus, mqttcmd.Options{Gap: 5 * time.Millisecond})}
	t.Cleanup(ch.Close)
	router := transport.NewRouter(transport.Options{HTTP: client, Devices: st})
	facts := routerFacts(st, router, id, "Online")
	router.SetFacts(facts)
	router.SetMQTT(ch)
	p := &Prober{Client: router.HTTPOnly(), Reads: router, Devices: st, Broker: anyBroker{}, Topics: router.TopicTaken()}

	log := slog.New(slog.DiscardHandler)
	rt := &runtime{svc: &Services{Inventory: inv, Store: st, HTTP: router.HTTPOnly(), Networks: nets, Router: router, Prober: p}, log: log}
	counted, clk := &countingInventory{Inventory: inv}, &aheadClock{}
	opts := rt.discoveryOptions(client, nil)
	opts.Inventory, opts.Audit, opts.Clock = counted, nopAudit{}, clk
	opts.OnAccepted = nil // no first probe of the device without an identity: what it is asked here is the test's
	mgr, err := discovery.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	var config atomic.Pointer[mqttbus.Message] // the device's own announcement, as the broker retains it
	bus.Subscribe([]mqttbus.Kind{mqttbus.KindDiscovery}, func(m mqttbus.Message) { config.Store(&m) })
	ran := make(chan struct{})
	go func() { _ = mgr.Run(ctx); close(ran) }() // returns ctx's error at the end of the test
	t.Cleanup(func() { cancel(); <-ran })
	t.Cleanup(mgr.Attach(bus))

	var prop discovery.Proposal
	waitCond(t, "the new address was never proposed", func() bool {
		ps, err := mgr.Proposals(ctx)
		if err != nil || len(ps) != 1 || config.Load() == nil {
			return false
		}
		prop = ps[0]
		return prop.Kind == discovery.KindAddressChange
	})
	stored := func() string {
		d, err := inv.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Address
	}

	var waited int32
	ch.before = func() {
		clk.ahead.Add(int64(time.Minute))
		counted.lists.Store(0)
		mgr.HandleMQTT(*config.Load())
		// the worker looked at the sighting and goes on to the lock that Apply holds
		for deadline := time.Now().Add(5 * time.Second); counted.lists.Load() == 0 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		}
	}
	ch.after = func() { waited = counted.lists.Load() }
	accept := func(ctx context.Context) error {
		actx, done := context.WithTimeout(ctx, 40*time.Second)
		defer done()
		_, err := mgr.AcceptVersion(actx, "admin", prop.ID, prop.Version)
		return err
	}
	err = accept(ctx)
	var q *discovery.UnprovenMoveError
	if !errors.As(err, &q) {
		t.Fatalf("Apply: %v, want the question to the person", err)
	}
	if want := (discovery.UnprovenMoveError{Target: inventory.MoveTarget(newHost, port), HTTP: discovery.HTTPNoConnection, MQTT: true, Record: q.Record}); q.Record == "" || *q != want {
		t.Fatalf("question = %+v, want %+v", *q, want)
	}
	if waited != 1 {
		t.Errorf("the worker listed the devices %d times while the topic was asked, want once: it has to wait for the lock there, or the test proves nothing", waited)
	}
	if got := stored(); got != "127.0.0.2" {
		t.Fatalf("a proof over MQTT moved the device to %s without a confirmation", got)
	}
	if err := accept(inventory.WithUnverifiedMoveConfirmed(ctx, q.Target)); err == nil || stored() != "127.0.0.2" {
		t.Fatalf("the confirmation for a device with a password counted for one without: %v", err)
	}
	if err := accept(discovery.WithMoveConfirmed(discovery.WithRecordShown(ctx, q.Record), q.Target)); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	if got := stored(); got != newHost {
		t.Errorf("confirmed, the device is at %s, want %s", got, newHost)
	}
	for _, c := range sim.Commands() {
		if c := strings.ToUpper(strings.TrimSpace(c)); c != "STATUS 5" {
			t.Errorf("Apply sent %q to the device, want Status 5 only", c)
		}
	}
}

// Why (#1338): the answer may come only from the check that hears every reply on the stored topic. A second board there,
// another MAC or a reply without one refuses (and marks the topic, as every such check does), nothing heard is not a
// proof, and the addresses are those of every interface, as the device reports them.
func TestTheMACOfANewAddressIsAskedOnTheStoredTopic(t *testing.T) {
	const both = `{"StatusNET":{"Mac":"` + storedMAC + `","IPAddress":"0.0.0.0","Ethernet":{"Mac":"` + otherMAC + `","IPAddress":"192.0.2.7"}}}`
	for _, c := range []struct {
		name    string
		replies []string
		err     error
		lwt     string
		want    error // nil: an answer
		macs    []string
		addrs   []string
		marked  bool
	}{
		{name: "the device alone", replies: []string{`{"StatusNET":{"Mac":"` + strings.ToUpper(storedMAC) + `","IPAddress":"192.0.2.7"}}`}, macs: []string{storedMAC}, addrs: []string{"192.0.2.7"}},
		{name: "both interfaces", replies: []string{both}, macs: []string{storedMAC, otherMAC}, addrs: []string{"0.0.0.0", "192.0.2.7"}},
		{name: "an address that does not parse", replies: []string{`{"StatusNET":{"Mac":"` + storedMAC + `","IPAddress":"<b>"}}`}, macs: []string{storedMAC}},
		{name: "a second device", replies: []string{string(mac5(storedMAC)), string(mac5(otherMAC))}, want: discovery.ErrTopicShared, marked: true},
		{name: "a second device that answers with a failure", replies: []string{string(mac5(storedMAC)), `{"Command":"Error"}`}, want: discovery.ErrTopicShared, marked: true},
		{name: "another MAC", replies: []string{string(mac5(otherMAC))}, want: discovery.ErrTopicShared, marked: true},
		{name: "no MAC", replies: []string{`{"StatusNET":{"IPAddress":"192.0.2.7"}}`}, want: discovery.ErrTopicShared, marked: true},
		{name: "no reply", err: tasmota.ErrTimeout, want: errNotHeard},
		{name: "a reply that does not parse", replies: []string{`"`}, want: errNotHeard},
		{name: "MQTT not usable", replies: []string{string(mac5(storedMAC))}, lwt: "Offline", want: errNotHeard},
	} {
		t.Run(c.name, func(t *testing.T) {
			lwt := c.lwt
			if lwt == "" {
				lwt = "Online"
			}
			atAddr := &brokerAnswers{mac: storedMAC}
			p, st, id := brokerReadOverRouter(t, &brokerAnswers{}, atAddr, lwt)
			p.Reads.(*transport.Router).SetMQTT(repliesOnTopic{replies: c.replies, err: c.err})
			d, err := st.GetDevice(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			a, err := p.VerifyMACOverMQTT(t.Context(), d)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if c.want != nil && (a.Asked.ID != 0 || a.MACs != nil || a.Addrs != nil) {
				t.Errorf("a refusal came with an answer: %+v", a)
			}
			var addrs []string
			for _, ip := range a.Addrs {
				addrs = append(addrs, ip.String())
			}
			if !slices.Equal(a.MACs, c.macs) || !slices.Equal(addrs, c.addrs) {
				t.Errorf("MACs %v, addresses %v, want %v and %v", a.MACs, addrs, c.macs, c.addrs)
			}
			if c.want == nil && (a.Asked.ID != id || a.Asked.Topic != "plug" || a.Asked.MAC != storedMAC) {
				t.Errorf("asked = %+v, want the stored device", a.Asked)
			}
			if got := p.topicMarked(d); got != c.marked {
				t.Errorf("topic marked = %v, want %v", got, c.marked)
			}
			if got := atAddr.asked(); len(got) != 0 {
				t.Errorf("asked over HTTP: %v; who is on the topic is no question HTTP can answer", got)
			}
		})
	}
}

// repliesOnTopic is a command channel with fixed replies to Status 5.
type repliesOnTopic struct {
	replies []string
	err     error
}

func (repliesOnTopic) Connected() bool { return true }
func (r repliesOnTopic) Do(context.Context, model.Device, string) (json.RawMessage, error) {
	return nil, errors.New("one reply proves nothing: the check must hear every reply")
}
func (r repliesOnTopic) DoLoose(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error) {
	return r.Do(ctx, d, cmd)
}
func (r repliesOnTopic) DoAll(context.Context, model.Device, string, time.Duration) ([]json.RawMessage, error) {
	if r.err != nil {
		return nil, r.err
	}
	var out []json.RawMessage
	for _, s := range r.replies {
		out = append(out, json.RawMessage(s))
	}
	return out, nil
}

// Why: a topic the router holds as taken is still asked (that check alone can end the mark), and the topic is the stored
// one of now: what was asked comes back with the answer, so the caller can tell.
func TestAMarkedTopicIsAskedForTheNewAddressToo(t *testing.T) {
	p, st, id := brokerReadOverRouter(t, &brokerAnswers{mac: storedMAC}, &brokerAnswers{}, "Online")
	old, err := st.GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	p.Topics.Mark(id, "plug")
	if a, err := p.VerifyMACOverMQTT(t.Context(), old); err != nil || a.Asked.Topic != "plug" || p.topicMarked(old) {
		t.Errorf("answer %+v, err %v, marked %v: the device alone on its topic is an answer and ends the mark", a, err, p.topicMarked(old))
	}
	d := old
	d.Topic = "plug-new"
	if err := st.UpdateDevice(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	if a, err := p.VerifyMACOverMQTT(t.Context(), old); err != nil || a.Asked.Topic != "plug-new" {
		t.Errorf("answer %+v, err %v, want the topic that was asked", a, err)
	}
}
