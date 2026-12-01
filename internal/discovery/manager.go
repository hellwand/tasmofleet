package discovery

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hellwand/tasmofleet/internal/netaddr"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// Limits. They bound what an untrusted publisher or scan can cost.
const (
	// Caps per class: proposals for unknown devices cannot crowd out the
	// address-change and conflict proposals about devices we manage.
	maxNewProposals     = 500
	maxRelatedProposals = 500
	// ProposalTTL is how long a proposal (open or ignored) lives without a new sighting; the Add
	// page quotes it at "Show ignored", so the number there cannot drift from the prune.
	ProposalTTL       = 30 * 24 * time.Hour
	pruneEvery        = time.Hour
	maxQueuedMessages = 4096
	maxQueuedBytes    = 8 << 20
	// minMessageGap is the shortest time between two evaluations of one MAC
	// from MQTT. Evaluating a moved device probes its new address, so a
	// publisher repeating one message must not turn into a probe stream.
	minMessageGap = 15 * time.Second
	maxGapEntries = 8192
	// maxRefusedEntries bounds the table that remembers which refused configs were logged;
	// maxRefusedReasons bounds the reasons kept per MAC (badClaim has a handful of fixed texts).
	maxRefusedEntries = 4096
	maxRefusedReasons = 8
	// mqttProofTimeout bounds the check over MQTT of an address change. Accept holds cmu meanwhile.
	mqttProofTimeout = 15 * time.Second
	// dropQueueFull is the OnDropped kind of a message the queue had no room for.
	dropQueueFull = "queue_full"
)

// Inventory is the part of the inventory the manager uses. UpsertExisting
// must never create a device; UpdateIf must write only if the stored record
// still equals expected (*inventory.Manager implements both).
type Inventory interface {
	inventory.Service
	UpsertExisting(ctx context.Context, actor string, id model.DeviceID, d model.Device) (model.DeviceID, bool, error)
	UpdateIf(ctx context.Context, actor string, expected, next model.Device) error
}

// Resolver resolves a stored hostname (*net.Resolver implements it). It is
// used only to compare a device's stored hostname with the IP it was seen at;
// nothing connects to the result.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// resolveTimeout bounds one hostname lookup.
const resolveTimeout = 2 * time.Second

// Options configure the Manager.
type Options struct {
	Inventory Inventory // required
	Store     store.DiscoveryStore
	Audit     audit.Recorder // required
	// Client probes devices during a scan; it must refuse addresses outside
	// the device networks (tasmota.NewHTTPClient does). Without it StartScan
	// fails.
	Client tasmota.Client
	// Verifier, if set, is asked at Accept time which MAC answers at the
	// proposed address; an answer with another MAC refuses the accept (stale
	// proposal). A new device that cannot answer is accepted. The address
	// change of a stored device that cannot answer needs the admin's
	// confirmation, and without a Verifier it is refused (D8).
	Verifier inventory.Verifier
	// MQTTVerifier, if set, is asked when the Verifier does not prove the MAC of an address change, and for a device with
	// a web password always. What it learns refuses the change or goes into the question to the admin; it never applies
	// one (D8).
	MQTTVerifier MQTTVerifier
	Networks     []netip.Prefix // DEVICE_NETWORKS
	// Resolver compares stored hostnames with discovered IPs (default net.DefaultResolver).
	Resolver Resolver
	// NetworkSet, if set, replaces Networks and can change while the manager runs.
	NetworkSet *tasmota.NetworkSet
	// Ports are probed on every scanned address (default 80).
	Ports []int
	Clock clock.Clock // default clock.Real
	// Concurrency is the number of probes in flight (default 16);
	// ProbeTimeout is the limit of one request (default 2 s).
	Concurrency  int
	ProbeTimeout time.Duration
	Logger       *slog.Logger
	// OnDropped, if set, is called when a proposal is not stored because the
	// per-kind limit is reached, with its kind, and when an MQTT message finds
	// the queue full, with dropQueueFull (metric
	// tasmofleet_discovery_proposals_dropped_total{kind}). It must not block.
	OnDropped func(kind string)
	// Asker sends the Status 5 questions of MQTT-first discovery (mqttcmd.Channel): one command at a
	// time per topic, a gap between publishes on the whole bus, the same refusals as every other
	// command. Without it discovery listens but asks nothing.
	Asker StatusAsker
	// OnAccepted, if set, is called with the ID of every device created by an accept. The
	// proposal carries no identity, so the caller starts the first probe here. It must not block.
	OnAccepted func(id model.DeviceID)
	// OnTopicClaim, if set, is called with a stored device and its topic when a discovery config names that
	// topic with a MAC the device does not have: a board claims to listen where the device's commands over MQTT
	// go (#852, #876). The claim is unverified, anyone who can publish on the discovery topics can make it, so it
	// only asks the caller to have the router's own check look at the topic (Router.TopicStatus5 hears every
	// reply there); it marks nothing. It must not block: it runs on the discovery worker.
	OnTopicClaim func(id model.DeviceID, topic string)
}

// StatusAsker is the command channel as discovery uses it.
type StatusAsker interface {
	Do(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error)
}

// Manager implements Service and consumes MQTT discovery messages.
type Manager struct {
	o   Options
	clk clock.Clock
	log *slog.Logger

	// cmu serialises the evaluation of candidates (MQTT and scan) and Accept,
	// so two sightings cannot race into duplicate decisions and a proposal
	// cannot change between the check and the write of an Accept.
	cmu sync.Mutex

	recordKey []byte // keys recordOf; a new one per process, so no question survives a restart

	qmu     sync.Mutex
	pending map[string]mqttbus.Message
	qbytes  int
	order   []string
	wake    chan struct{}

	gapMu sync.Mutex
	last  map[string]time.Time

	// refMu guards refused: the reasons already logged for the MAC of a refused discovery config.
	refMu   sync.Mutex
	refused map[string]map[string]struct{}

	smu      sync.Mutex
	base     context.Context
	scans    map[ScanID]*scan
	scanList []ScanID

	// tmu guards the topic side of MQTT discovery (mqttfirst.go).
	tmu      sync.Mutex
	bus      mqttbus.Bus
	attached bool
	topics   map[string]*topicState
	lastAsk  time.Time
	askGrace time.Duration // askGrace; tests shorten it
	reprobed map[model.DeviceID]time.Time
	// mqttProof is mqttProofTimeout; tests shorten it.
	mqttProof time.Duration
	// seenNets are the device networks recheckNetworks last saw (Run goroutine only).
	seenNets []netip.Prefix
}

var _ Service = (*Manager)(nil)

// New returns the discovery manager. Call Run to start it.
func New(o Options) (*Manager, error) {
	if o.Inventory == nil || o.Store == nil || o.Audit == nil {
		return nil, errors.New("discovery: Inventory, Store and Audit are required")
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Concurrency <= 0 {
		o.Concurrency = 16
	}
	if o.ProbeTimeout <= 0 {
		o.ProbeTimeout = 2 * time.Second
	}
	if len(o.Ports) == 0 {
		o.Ports = []int{80}
	}
	if len(o.Ports) > 8 {
		return nil, errors.New("discovery: at most 8 scan ports")
	}
	for _, p := range o.Ports {
		if p < 1 || p > 65535 {
			return nil, fmt.Errorf("discovery: scan port %d", p)
		}
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Resolver == nil {
		o.Resolver = net.DefaultResolver
	}
	key := make([]byte, sha256.Size)
	_, _ = rand.Read(key) // crypto/rand.Read never returns an error (Go >= 1.24)
	return &Manager{
		recordKey: key,
		o:         o, clk: o.Clock, log: o.Logger,
		pending: map[string]mqttbus.Message{}, wake: make(chan struct{}, 1),
		last: map[string]time.Time{}, refused: map[string]map[string]struct{}{}, scans: map[ScanID]*scan{},
		topics: map[string]*topicState{}, reprobed: map[model.DeviceID]time.Time{}, askGrace: askGrace,
		mqttProof: mqttProofTimeout,
	}, nil
}

// Run processes queued MQTT messages and expires old proposals until ctx is
// done. Scans started with StartScan live as long as ctx.
func (m *Manager) Run(ctx context.Context) error {
	m.smu.Lock()
	m.base = ctx
	m.smu.Unlock()
	m.prune(ctx)
	m.seenNets = m.networks()
	tick := time.NewTicker(pruneEvery)
	defer tick.Stop()
	ask := time.NewTicker(askGap)
	defer ask.Stop()
	for {
		for {
			msg, ok := m.pop()
			if !ok {
				break
			}
			m.handleMessage(ctx, msg)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		m.recheckNetworks(ctx)
		m.askDue(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.wake:
		case <-ask.C:
		case <-tick.C:
			m.prune(ctx)
		}
	}
}

func (m *Manager) prune(ctx context.Context) {
	if n, err := m.o.Store.PruneProposals(ctx, m.clk.Now().Add(-ProposalTTL)); err != nil {
		m.log.Warn("discovery: expire proposals", "err", err)
	} else if n > 0 {
		m.log.Info("discovery: expired proposals", "n", n)
	}
}

// Attach subscribes to the discovery messages and the device topics (LWT,
// STATE, INFO, STATUS5; spec 11.3a) of bus, and lets discovery send its
// Status 5 queries there. Retained messages are replayed by the bus before
// Attach returns; they are queued, not processed inline. The returned func
// unsubscribes and stops the queries (the MQTT discovery setting).
func (m *Manager) Attach(bus mqttbus.Bus) (unsubscribe func()) {
	m.tmu.Lock()
	m.bus, m.attached = bus, true
	m.tmu.Unlock()
	unsub := bus.Subscribe([]mqttbus.Kind{mqttbus.KindDiscovery, mqttbus.KindLWT, mqttbus.KindState, mqttbus.KindInfo, mqttbus.KindStatus}, m.HandleMQTT)
	return func() {
		unsub()
		m.tmu.Lock()
		m.bus, m.attached = nil, false
		m.topics = map[string]*topicState{}
		m.tmu.Unlock()
	}
}

// HandleMQTT queues a discovery or device-topic message. It never blocks (it
// runs on the bus goroutine). Messages are coalesced per MAC (discovery) or
// per topic and kind, so a flood of one key costs one slot; new keys beyond
// the queue limit are dropped.
func (m *Manager) HandleMQTT(msg mqttbus.Message) {
	if len(msg.Payload) > maxDiscoveryPayload {
		return // real messages are ~1.5 KiB; never hold a big one in memory
	}
	switch msg.Kind {
	case mqttbus.KindDiscovery, mqttbus.KindLWT, mqttbus.KindState, mqttbus.KindInfo:
	case mqttbus.KindStatus:
		if msg.Suffix != "STATUS5" {
			return
		}
	case mqttbus.KindSensor, mqttbus.KindResult, mqttbus.KindPower, mqttbus.KindUpgrade, mqttbus.KindFile, mqttbus.KindCommand:
		return // nothing discovery needs
	}
	key := string(msg.Kind) + "/" + msg.Suffix + "/" + msg.Topic
	if msg.Kind == mqttbus.KindDiscovery {
		key = strings.ToLower(key)
	}
	m.qmu.Lock()
	old, queued := m.pending[key]
	if !queued && len(m.pending) >= maxQueuedMessages || m.qbytes-len(old.Payload)+len(msg.Payload) > maxQueuedBytes {
		m.qmu.Unlock()
		if m.o.OnDropped != nil { // after the unlock: neither a callback nor a log line under qmu
			m.o.OnDropped(dropQueueFull)
		}
		return
	}
	if !queued {
		m.order = append(m.order, key)
	}
	m.qbytes += len(msg.Payload) - len(old.Payload)
	m.pending[key] = msg
	m.qmu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) pop() (mqttbus.Message, bool) {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	if len(m.order) == 0 {
		return mqttbus.Message{}, false
	}
	key := m.order[0]
	m.order = m.order[1:]
	msg := m.pending[key]
	m.qbytes -= len(msg.Payload)
	delete(m.pending, key)
	return msg, true
}

// handleMessage evaluates one queued message.
func (m *Manager) handleMessage(ctx context.Context, msg mqttbus.Message) {
	if msg.Kind != mqttbus.KindDiscovery {
		m.handleTopic(ctx, msg)
		return
	}
	if len(msg.Payload) == 0 {
		// An empty payload withdraws the retained config (Tasmota does so when discovery is switched
		// off). That is no refusal. The log note stays, so withdrawing cannot re-arm the log.
		m.log.Debug("discovery: config withdrawn", "topic", msg.Topic)
		return
	}
	c, err := parseDiscovery(msg.Topic, msg.Payload)
	if err != nil {
		m.logRefused(msg.Topic, err)
		return
	}
	m.noteDiscoveryTopic(c)
	if !m.allowMAC(c.mac) {
		return // a kept claim of the topic stays (a reconnect replays the same config)
	}
	m.noteTopicClaim(ctx, c) // before consider: the device networks do not decide who listens on a topic
	// After the rate limit: a working config re-arms the refusal log at most once per minMessageGap.
	m.forgetRefused(c.mac)
	m.dropClaim(c.topic)
	out, err := m.consider(ctx, c)
	switch {
	case err != nil && ctx.Err() == nil:
		m.log.Warn("discovery: could not evaluate device", "mac", c.mac, "err", err)
	case out == outIgnored && !tasmota.IPAllowed(c.ip, m.networks()):
		m.log.Info("discovery: announced address outside the device networks", "mac", c.mac, "topic", c.topic, "ip", c.ip.String())
		m.keepOutsideClaim(c.topic, fmt.Sprintf("its announced address %s is outside the device networks", c.ip), c, m.clk.Now())
	}
}

// logRefused makes a refused discovery config visible. topic is the MAC level of the MQTT topic (the
// bus accepts only 12 hex digits there), which is known even when the payload is unusable. The reason
// is the text of badClaim, never payload text: the payload is chosen by whoever can publish. A retained
// config comes back at every reconnect, so a refusal is logged at info once per MAC and reason (every
// reason is remembered, so alternating payloads cannot repeat a line); the debug line stays for every
// message. The table is bounded and fails closed, like the gap table: when it is full, a MAC it does
// not know yet gets only the debug line.
func (m *Manager) logRefused(topic string, err error) {
	reason := strings.TrimPrefix(err.Error(), errBadClaim.Error()+": ")
	mac, merr := inventory.NormaliseMAC(topic)
	if merr != nil || mac == "" {
		m.log.Debug("discovery: message ignored", "reason", reason)
		return
	}
	m.log.Debug("discovery: config refused", "mac", mac, "reason", reason)
	m.refMu.Lock()
	seen, known := m.refused[mac]
	_, logged := seen[reason]
	news := false
	switch {
	case logged:
	case known && len(seen) < maxRefusedReasons:
		seen[reason] = struct{}{}
		news = true
	case !known && len(m.refused) < maxRefusedEntries:
		m.refused[mac] = map[string]struct{}{reason: {}}
		news = true
	}
	m.refMu.Unlock()
	if news {
		m.log.Info("discovery: config refused, the device is not offered", "mac", mac, "reason", reason)
	}
}

// forgetRefused clears the note of mac once its config works, so a later breakage is logged again.
func (m *Manager) forgetRefused(mac string) {
	m.refMu.Lock()
	delete(m.refused, mac)
	m.refMu.Unlock()
}

// allowMAC enforces minMessageGap per MAC. The table never resets: when it
// is full, entries older than the gap are dropped (they carry no information)
// and, if it is still full, the MAC is refused (fail closed).
func (m *Manager) allowMAC(mac string) bool {
	now := m.clk.Now()
	m.gapMu.Lock()
	defer m.gapMu.Unlock()
	if t, ok := m.last[mac]; ok && now.Sub(t) < minMessageGap {
		return false
	}
	if _, known := m.last[mac]; !known && len(m.last) >= maxGapEntries {
		for k, t := range m.last {
			if now.Sub(t) >= minMessageGap {
				delete(m.last, k)
			}
		}
		if len(m.last) >= maxGapEntries {
			return false
		}
	}
	m.last[mac] = now
	return true
}

func portOf(d model.Device) int {
	if d.Port == 0 {
		return 80
	}
	return d.Port
}

type matchKind int

const (
	matchNone matchKind = iota
	matchMAC
	matchTopic
	matchAddress
)

// match mirrors the lookup order of inventory.Upsert: MAC (any MAC of either
// set), topic, address.
func match(devs []model.Device, c candidate) (model.Device, matchKind) {
	ip := c.ip.String()
	for _, d := range devs {
		for _, m := range c.allMACs() {
			if d.HasMAC(m) {
				return d, matchMAC
			}
		}
	}
	if c.topic != "" {
		for _, d := range devs {
			if d.Topic == c.topic {
				return d, matchTopic
			}
		}
	}
	for _, d := range devs {
		if strings.EqualFold(d.Address, ip) && (c.port == 0 || portOf(d) == c.port) {
			return d, matchAddress
		}
	}
	return model.Device{}, matchNone
}

// Outcomes reported per scan hit.
const (
	outNew           = "new proposal"
	outKnown         = "known device"
	outAddressChange = "address-change proposal"
	outConflict      = "conflict proposal"
	outMoved         = "address updated"
	outIgnored       = "ignored"
)

// consider decides what a device claim means. It never changes an existing
// device except through inventory.Upsert, whose identity rules decide
// whether a move is proven; everything else becomes a proposal.
func (m *Manager) consider(ctx context.Context, c candidate) (string, error) {
	if !tasmota.IPAllowed(c.ip, m.networks()) {
		return outIgnored, nil // outside DEVICE_NETWORKS: could never be accepted
	}
	m.cmu.Lock()
	defer m.cmu.Unlock()
	devs, err := m.o.Inventory.List(ctx)
	if err != nil {
		return "", err
	}
	rec, how := match(devs, c)
	if how == matchNone {
		return outNew, m.propose(ctx, c, store.ProposalNew, 0, "not in the inventory")
	}
	if how == matchMAC {
		// Same MAC = same device (spec 11.1). Where it is stored decides what happens.
		if (c.port == 0 || portOf(rec) == c.port) && m.sameHost(ctx, rec.Address, c.ip) {
			return outKnown, nil // a hostname that resolves to the IP is the same place: no-op, no audit
		}
		switch {
		case !isIP(rec.Address):
			// A stored hostname is never replaced by an IP automatically.
			reason := fmt.Sprintf("%q is stored as %s; MAC %s now answers at %s (the name does not resolve there)",
				rec.Name, netaddr.Display(rec.Address, portOf(rec), "http"), c.mac, netaddr.Display(c.ip.String(), c.port, "http"))
			return outAddressChange, m.propose(ctx, c, store.ProposalAddressChange, rec.ID, reason)
		case rec.HasCredentials():
			// Its password would move to whatever answers: an admin decides, not discovery.
			reason := fmt.Sprintf("%q is stored at %s; MAC %s answers at %s. The device has a password: \"Update address\" sends it to the new address",
				rec.Name, netaddr.Display(rec.Address, portOf(rec), "http"), c.mac, netaddr.Display(c.ip.String(), c.port, "http"))
			return outAddressChange, m.propose(ctx, c, store.ProposalAddressChange, rec.ID, reason)
		}
	}
	in := model.Device{Name: rec.Name, Address: c.ip.String(), Port: c.port, MAC: c.mac}
	if in.Port == 0 {
		in.Port = rec.Port
	}
	if how == matchTopic {
		in.Topic = rec.Topic // find the same record; never a topic taken from the claim
	}
	_, _, err = m.o.Inventory.UpsertExisting(ctx, "discovery", rec.ID, in)
	switch {
	case err == nil:
		if how == matchMAC { // only then the address above is another one
			m.dropMoves(ctx, rec.ID)
		}
		return outMoved, nil
	case errors.Is(err, inventory.ErrConflict):
		m.log.Debug("discovery: claim dropped, the device changed meanwhile", "mac", c.mac, "via", c.via)
		return outIgnored, nil // the device changed or vanished meanwhile; the next sighting decides
	case errors.Is(err, inventory.ErrNeedsVerification):
		reason := fmt.Sprintf("%q is stored at %s; MAC %s answers at %s and must be confirmed (%s)",
			rec.Name, netaddr.Display(rec.Address, portOf(rec), "http"), c.mac, netaddr.Display(c.ip.String(), c.port, "http"), detail(err))
		return outAddressChange, m.propose(ctx, c, store.ProposalAddressChange, rec.ID, reason)
	case errors.Is(err, inventory.ErrIdentityMismatch):
		reason := fmt.Sprintf("%q (%s) is stored with MAC %s, but MAC %s claims its address or topic",
			rec.Name, rec.Address, orNone(rec.MAC), c.mac)
		return outConflict, m.propose(ctx, c, store.ProposalConflict, rec.ID, reason)
	default:
		return "", err
	}
}

// dropMoves removes the open address-change proposals of a device that just moved to a proven address: they, and the
// questions asked about them, are about where it was before. One that still holds is proposed again by the next
// sighting. Ignored ones stay ignored (D11).
func (m *Manager) dropMoves(ctx context.Context, id model.DeviceID) {
	rows, err := m.o.Store.ListProposals(ctx)
	if err != nil {
		m.log.Warn("discovery: drop the proposals of a moved device", "device", id, "err", err)
		return
	}
	for _, r := range rows {
		if r.Kind != store.ProposalAddressChange || r.ExistingID != id {
			continue
		}
		if err := m.o.Store.DeleteProposal(ctx, r.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			m.log.Warn("discovery: drop the proposal of a moved device", "id", r.ID, "err", err)
		}
	}
}

// sameHost reports whether the stored address is the IP ip, or a hostname that
// resolves to it. A lookup that fails means "not the same".
func (m *Manager) sameHost(ctx context.Context, stored string, ip netip.Addr) bool {
	if a, err := netip.ParseAddr(stored); err == nil {
		return a.Unmap() == ip.Unmap()
	}
	rctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	addrs, err := m.o.Resolver.LookupNetIP(rctx, "ip", stored)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if a.Unmap() == ip.Unmap() {
			return true
		}
	}
	return false
}

func isIP(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

func orNone(mac string) string {
	if mac == "" {
		return "(none)"
	}
	return mac
}

// detail trims the inventory prefix from an error text for display.
func detail(err error) string {
	s := err.Error()
	if _, after, ok := strings.Cut(s, ": "); ok {
		return after
	}
	return s
}

func (m *Manager) propose(ctx context.Context, c candidate, kind string, existing model.DeviceID, reason string) error {
	limit := maxRelatedProposals
	if kind == store.ProposalNew {
		limit = maxNewProposals
	}
	row := store.ProposalRow{
		Kind: kind, Via: c.via, Reason: reason, ExistingID: existing, SeenAt: m.clk.Now(),
		Device: model.Device{Name: c.name, Address: c.ip.String(), Port: c.port, MAC: c.mac, Topic: c.topic, FullTopic: c.fullTopic, Net: model.NetFacts{Hostname: c.host}},
	}
	if err := m.mergeSighting(ctx, &row); err != nil {
		return err
	}
	_, err := m.o.Store.UpsertProposal(ctx, row, limit)
	if errors.Is(err, store.ErrProposalLimit) {
		m.log.Warn("discovery: proposal limit reached, a device is not shown", "kind", kind, "limit", limit)
		if m.o.OnDropped != nil {
			m.o.OnDropped(kind)
		}
	}
	return err
}

// mergeSighting folds the stored row of the same MAC into row, so the two
// sources describe one device without overwriting each other (D14): MQTT
// owns topic, full topic, name and source, a scan contributes the port.
func (m *Manager) mergeSighting(ctx context.Context, row *store.ProposalRow) error {
	prev, ok, err := m.storedRow(ctx, row.Device.MAC)
	if err != nil || !ok {
		return err
	}
	if row.Via == ViaScan && prev.Via == ViaMQTT {
		row.Via = ViaMQTT
		row.Device.Name, row.Device.Topic, row.Device.FullTopic = prev.Device.Name, prev.Device.Topic, prev.Device.FullTopic
	}
	if row.Device.Net.Hostname == "" {
		row.Device.Net.Hostname = prev.Device.Net.Hostname // a sighting without one keeps the known hostname
	}
	if row.Via == ViaMQTT && row.Device.Port == 0 {
		row.Device.Port = prev.Device.Port
	}
	return nil
}

// storedRow finds the visible or dismissed proposal of mac.
func (m *Manager) storedRow(ctx context.Context, mac string) (store.ProposalRow, bool, error) {
	for _, list := range []func(context.Context) ([]store.ProposalRow, error){m.o.Store.ListProposals, m.o.Store.ListDismissedProposals} {
		rows, err := list(ctx)
		if err != nil {
			return store.ProposalRow{}, false, err
		}
		for _, r := range rows {
			if r.Device.MAC == mac {
				return r, true, nil
			}
		}
	}
	return store.ProposalRow{}, false, nil
}

// Proposals lists the open proposals, newest first. Rows the inventory has
// overtaken (the device was added or moved by hand, or its hostname resolves
// to the proposed address) are dropped.
func (m *Manager) Proposals(ctx context.Context) ([]Proposal, error) {
	rows, err := m.o.Store.ListProposals(ctx)
	if err != nil {
		return nil, err
	}
	return m.visible(ctx, rows)
}

// Ignored lists the dismissed proposals ("Show ignored"), newest first.
func (m *Manager) Ignored(ctx context.Context) ([]Proposal, error) {
	rows, err := m.o.Store.ListDismissedProposals(ctx)
	if err != nil {
		return nil, err
	}
	return m.visible(ctx, rows)
}

func (m *Manager) visible(ctx context.Context, rows []store.ProposalRow) ([]Proposal, error) {
	devs, err := m.o.Inventory.List(ctx)
	if err != nil {
		return nil, err
	}
	byMAC := map[string]model.Device{}
	byID := map[model.DeviceID]model.Device{}
	for _, d := range devs {
		for _, mac := range append([]string{d.MAC}, d.MACs...) {
			if mac != "" {
				byMAC[mac] = d
			}
		}
		byID[d.ID] = d
	}
	var out []Proposal
	for _, r := range rows {
		if m.overtaken(ctx, r, byMAC, byID) {
			if err := m.o.Store.DeleteProposal(ctx, r.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				m.log.Warn("discovery: drop overtaken proposal", "id", r.ID, "err", err)
			}
			continue
		}
		out = append(out, Proposal{ID: r.ID, Device: r.Device, Via: r.Via, Kind: r.Kind, Reason: r.Reason, SeenAt: r.SeenAt, FirstSeen: r.FirstSeen, ExistingID: r.ExistingID, Version: versionOf(r),
			LWT: m.topicLWT(r.Device.Topic), OfflineSince: m.topicOfflineSince(r.Device.Topic)})
	}
	return out, nil
}

// overtaken reports whether the inventory already reflects the proposal.
func (m *Manager) overtaken(ctx context.Context, r store.ProposalRow, byMAC map[string]model.Device, byID map[model.DeviceID]model.Device) bool {
	_, known := byMAC[r.Device.MAC]
	switch r.Kind {
	case store.ProposalNew:
		return known // a device whose MAC is in the inventory is never new
	case store.ProposalAddressChange:
		cur, ok := byID[r.ExistingID]
		if !ok {
			return true // the device is gone
		}
		if !cur.HasMAC(r.Device.MAC) {
			return false // now bound to another MAC; Accept reports it as stale
		}
		if ip, err := netip.ParseAddr(r.Device.Address); err == nil && (r.Device.Port == 0 || portOf(cur) == r.Device.Port) {
			return m.sameHost(ctx, cur.Address, ip)
		}
	}
	return false
}

func (m *Manager) audit(ctx context.Context, actor, action, target string, detail map[string]any, err error) {
	e := model.AuditEvent{Actor: actor, Action: action, Target: target, Result: "ok"}
	if b, merr := json.Marshal(detail); merr == nil {
		e.Detail = string(b)
	}
	if err != nil {
		e.Result = err.Error()
	}
	m.o.Audit.Record(ctx, e)
}

// Accept turns a proposal into inventory state on admin authority.
//
//   - "new": the device is created through inventory.Create (full
//     validation). If a Verifier is set and the address now answers with
//     another MAC, the proposal is stale and refused.
//   - "address-change": the new address is probed without credentials. If it
//     answers with the candidate's and the device's MAC, or the admin confirms
//     what it could not prove, the stored device gets it through
//     inventory.UpdateIf (see acceptMove).
//   - "conflict": refused, the admin resolves it in the inventory.
func (m *Manager) Accept(ctx context.Context, actor string, id int64) (model.DeviceID, error) {
	return m.AcceptVersion(ctx, actor, id, "")
}

// versionOf identifies the content of a proposal: everything an admin sees
// and everything Accept applies. A new sighting with other content gives
// another version, so a confirmation of the old one is stale.
func versionOf(r store.ProposalRow) string {
	h := sha256.New()
	for _, f := range []string{r.Kind, r.Device.MAC, r.Device.Address, fmt.Sprint(r.Device.Port), fmt.Sprint(int64(r.ExistingID)),
		r.Device.Name, r.Device.Topic, r.Device.FullTopic} {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(f), f) // hash.Hash.Write never fails
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AcceptVersion is Accept for a proposal the admin looked at: version is the
// Proposal.Version that was shown. If the proposal changed since (a newer
// sighting claims another address, say), nothing is applied (ErrStale).
// Accept runs under the same lock as the evaluation of new sightings, so the
// proposal cannot change between this check and the write.
func (m *Manager) AcceptVersion(ctx context.Context, actor string, id int64, version string) (model.DeviceID, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	row, err := m.o.Store.GetProposal(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	if row.Dismissed {
		return 0, ErrNotFound // hidden proposals cannot be accepted
	}
	target := fmt.Sprintf("proposal:%d", id)
	det := map[string]any{"kind": row.Kind, "mac": row.Device.MAC, "address": row.Device.Address, "version": versionOf(row)}
	var devID model.DeviceID
	switch {
	case version != "" && version != versionOf(row):
		err = fmt.Errorf("%w: the proposal changed after it was shown", ErrStale)
	case row.Kind == store.ProposalNew:
		devID, err = m.acceptNew(ctx, actor, row, det)
	case row.Kind == store.ProposalAddressChange:
		devID, err = m.acceptMove(ctx, actor, row, det)
	default:
		err = ErrNotAcceptable
	}
	m.audit(ctx, actor, "discovery.accept", target, det, err)
	if err != nil {
		return 0, err
	}
	if derr := m.o.Store.DeleteProposal(ctx, id); derr != nil && !errors.Is(derr, store.ErrNotFound) {
		m.log.Warn("discovery: remove accepted proposal", "id", id, "err", derr)
	}
	return devID, nil
}

type devicePasswordKey struct{}

// WithDevicePassword marks ctx as an accept in which the admin chose the fleet
// default device password (N20) for the new device. Only a new device takes
// it; an address change keeps the stored password.
func WithDevicePassword(ctx context.Context, password string) context.Context {
	return context.WithValue(ctx, devicePasswordKey{}, password)
}

// DevicePassword returns the password WithDevicePassword put into ctx, or "".
func DevicePassword(ctx context.Context) string {
	pw, _ := ctx.Value(devicePasswordKey{}).(string)
	return pw
}

// acceptNew creates the proposed device. Without a password an unanswered
// MAC probe is fine (nothing secret goes anywhere). With the fleet default
// password (N20) it fails closed: the address came from a sighting, not from
// the admin, and the fleet-wide password would go via basic auth to whatever
// answers there, so the host must prove the proposal's MAC first (security
// review 2026-10-22). A device that answers the unauthenticated probe with
// 401 asks for its web password: nothing is created and ErrNeedsPassword
// tells the admin to add it by address with that password (#1110); the
// default is not sent to it either, its MAC is not proven.
func (m *Manager) acceptNew(ctx context.Context, actor string, row store.ProposalRow, det map[string]any) (model.DeviceID, error) {
	d := row.Device
	d.ID = 0
	pw := DevicePassword(ctx)
	err := errors.New("no verifier configured")
	offline := m.topicLWT(d.Topic) == "Offline"
	switch {
	case offline:
		// Seen on MQTT and offline (D15): the check could only time out. Nothing
		// secret goes anywhere: the fleet default password, which needs a proven
		// MAC, is withheld; the admin sets it in the device edit form if needed.
		// Its identity is read when it comes online (reprobe).
		err = nil
		det["mac_unverified"] = true
		if pw != "" {
			pw = ""
			det["default_password_withheld"] = "offline"
		}
	case m.o.Verifier != nil:
		var mac string
		if mac, err = m.o.Verifier.VerifyMAC(ctx, d.Address, portOf(d)); err == nil {
			if got, nerr := inventory.NormaliseMAC(mac); nerr != nil || got != d.MAC {
				return 0, fmt.Errorf("%w: %s now answers with a different MAC", ErrStale, d.Address)
			}
		} else if errors.Is(err, tasmota.ErrAuth) {
			// Only the address goes into the error (audit, log, page): the check carried no credential.
			return 0, fmt.Errorf("%w: %s", ErrNeedsPassword, d.Address)
		}
	}
	if err != nil && pw == "" {
		det["mac_unverified"] = true // accepted as before; the audit says that nothing was proven
	}
	if pw != "" {
		if err != nil {
			return 0, fmt.Errorf("%w: %s did not prove its MAC, so the default password is not sent there; add it by address and type the device's password (or none), or set it later in the device edit form: %w",
				ErrNotAcceptable, d.Address, err)
		}
		d.HTTPPassword = pw // the fleet default (N20); the user stays empty: Tasmota's admin
	}
	id, err := m.o.Inventory.Create(ctx, actor, d)
	if err == nil && m.o.OnAccepted != nil && !offline {
		m.markProbed(id)
		m.o.OnAccepted(id)
	}
	return id, err
}

// acceptMove applies an address change (always an admin action; the scan itself
// never gets here for a device with a password). The new address is probed
// WITHOUT credentials. If it answers with the MAC of the candidate and of the
// stored device, a device without a password moves.
//
// Everything else needs the admin's explicit confirmation for exactly this
// address (UnprovenMoveError), and the audit entry of a confirmed move carries
// "mac_unverified": a device with a password, always, because a genuine one
// cannot answer that probe and the password then goes to a host that may be an
// impostor (audit row 14, 2026-10-21, security review); and a device whose new
// address HTTP did not prove (#1338). Both are asked over MQTT
// (provenOverMQTT), whatever HTTP said: the host that is checked must not decide
// whether the device's topic can refuse. Its proof only changes what the admin
// is asked, and the answer to a question that showed it covers no move without it. An answer also covers only the
// stored device as it was when the question was asked (recordOf).
//
// No confirmation overrides a refusal: another MAC at the address
// (ErrOtherMAC), another device on the stored topic (ErrTopicShared), another
// address reported over MQTT (ErrOtherAddress). Every check runs again when the
// confirmed request comes.
func (m *Manager) acceptMove(ctx context.Context, actor string, row store.ProposalRow, det map[string]any) (model.DeviceID, error) {
	cur, err := m.o.Inventory.Get(ctx, row.ExistingID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, fmt.Errorf("%w: the device was deleted", ErrStale)
	}
	if err != nil {
		return 0, err
	}
	if err := MoveRefusal(cur); err != nil {
		return 0, err
	}
	if !cur.HasMAC(row.Device.MAC) {
		return 0, fmt.Errorf("%w: the device is now bound to another MAC", ErrStale)
	}
	ip, err := netip.ParseAddr(row.Device.Address)
	if err != nil || !tasmota.IPAllowed(ip.Unmap(), m.networks()) {
		return 0, notInNetworks(row)
	}
	port := portOf(row.Device)
	if row.Device.Port == 0 {
		port = portOf(cur)
	}
	if m.o.Verifier == nil {
		return 0, fmt.Errorf("%w: no verifier configured", ErrNotAcceptable)
	}
	got, err := m.o.Verifier.VerifyMAC(ctx, row.Device.Address, port)
	if cerr := ctx.Err(); cerr != nil {
		return 0, cerr // before anything err says: the end of the request looks like a timeout of the device
	}
	q := &UnprovenMoveError{Target: inventory.MoveTarget(row.Device.Address, port), WebAuth: cur.HasCredentials(), HTTP: httpCheck(err), Record: m.recordOf(cur)}
	switch {
	case err == nil:
		if got, err = inventory.NormaliseMAC(got); err != nil || got != row.Device.MAC {
			return 0, ErrOtherMAC
		}
	case errors.Is(err, tasmota.ErrForbiddenAddr):
		return 0, notInNetworks(row) // the networks changed meanwhile
	}
	if q.WebAuth || q.HTTP != HTTPMatched { // HTTP is no proof for this device
		if q.MQTT, err = m.provenOverMQTT(ctx, cur, row.Device.MAC, ip.Unmap()); err != nil {
			return 0, err
		}
		if !q.confirmed(ctx) {
			return 0, q
		}
		det["mac_unverified"] = true // also after a proof over MQTT: nothing proved the host at the address
	}
	next := cur
	next.Address, next.Port = row.Device.Address, port
	switch err := m.o.Inventory.UpdateIf(ctx, actor, cur, next); {
	case err == nil:
		return cur.ID, nil
	case errors.Is(err, inventory.ErrConflict):
		return 0, fmt.Errorf("%w: the device changed meanwhile", ErrStale)
	case errors.Is(err, inventory.ErrIdentityMismatch):
		return 0, ErrOtherMAC // a host appeared there since the first check
	default:
		return 0, err
	}
}

// recordOf stands for everything about the stored device d that an answer to the question about its move depends on: what
// the question names, where the device is, who it is, where its topic is asked and what goes to the new address. It is
// keyed, because it leaves this package and covers the web password: without the key, nobody can guess one against it.
func (m *Manager) recordOf(d model.Device) string {
	h := hmac.New(sha256.New, m.recordKey)
	fields := []string{fmt.Sprint(int64(d.ID)), d.Name, d.Address, fmt.Sprint(d.Port), d.MAC, d.Topic, d.FullTopic, d.HTTPUser, d.HTTPPassword}
	for _, f := range append(fields, slices.Sorted(slices.Values(d.MACs))...) {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(f), f) // hash.Hash.Write never fails
	}
	return hex.EncodeToString(h.Sum(nil))
}

func notInNetworks(row store.ProposalRow) error {
	return fmt.Errorf("%w: %s is not an address of the device networks", ErrStale, row.Device.Address)
}

// httpCheck words the error of the MAC check at the new address. tasmota.NotSent is also true for a 401 and for
// refused commands (ErrHTTPAPIRefused, which is an ErrUnreachable as well), so these come first.
func httpCheck(err error) HTTPCheck {
	switch {
	case err == nil:
		return HTTPMatched
	case errors.Is(err, tasmota.ErrAuth):
		return HTTPNeedsPassword
	case errors.Is(err, tasmota.ErrHTTPAPIRefused):
		return HTTPCommandsOff
	case errors.Is(err, tasmota.ErrTimeout):
		return HTTPTimeout
	case tasmota.NotSent(err):
		return HTTPNoConnection
	}
	return HTTPUnproven
}

// provenOverMQTT asks cur on its stored topic whether it is the device with this MAC at this address. Any reported
// address together with the MAC is enough: discovery may announce the Wi-Fi MAC with the Ethernet address. An error
// refuses the move. Not proven and no error: nothing was learnt (MQTT not usable, no reply, no address).
func (m *Manager) provenOverMQTT(ctx context.Context, cur model.Device, mac string, ip netip.Addr) (bool, error) {
	if m.o.MQTTVerifier == nil {
		return false, nil
	}
	mctx, cancel := context.WithTimeout(ctx, m.mqttProof)
	defer cancel()
	a, err := m.o.MQTTVerifier.VerifyMACOverMQTT(mctx, cur)
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr // the request ended; the end of mctx alone is "nothing learnt"
	}
	switch {
	case errors.Is(err, ErrTopicShared):
		return false, ErrTopicShared
	case err != nil:
		m.log.Debug("discovery: the new address could not be checked over MQTT", "device", cur.ID, "err", err)
		return false, nil
	case a.Asked.ID != cur.ID || a.Asked.Topic != cur.Topic || a.Asked.FullTopic != cur.FullTopic || a.Asked.MAC != cur.MAC || !slices.Equal(a.Asked.MACs, cur.MACs):
		// UpdateIf sees a change that lasts, not one that was taken back while the topic was asked.
		return false, fmt.Errorf("%w: the device changed meanwhile", ErrStale)
	}
	var reported []netip.Addr
	for _, r := range a.Addrs {
		// a zone is free text of the device, and no part of which address it is
		if r = r.Unmap().WithZone(""); r.IsValid() && !r.IsUnspecified() && r.Is4() == ip.Is4() { // the other family says nothing about ip
			reported = append(reported, r)
		}
	}
	if len(reported) > 0 && !slices.Contains(reported, ip) {
		return false, &OtherAddressError{Reported: reported}
	}
	return len(reported) > 0 && slices.Contains(a.MACs, mac), nil
}

// MoveRefusal says why a stored device's address cannot be changed through
// discovery, or nil. A device without MAC is never bound to a claimed MAC
// (an admin action in the device edit form). A device with a password can be
// moved by an admin ("Update address"); the page says that the password goes
// to the new address.
func MoveRefusal(d model.Device) error {
	if d.MAC == "" {
		return fmt.Errorf("%w: the device has no MAC; set its address and probe it in the device edit form", ErrNotAcceptable)
	}
	return nil
}

// Undismiss makes an ignored proposal visible again. version is the Proposal.Version the admin
// was shown; see Dismiss.
func (m *Manager) Undismiss(ctx context.Context, actor string, id int64, version string) error {
	return m.toggle(ctx, actor, "discovery.undismiss", id, version, m.o.Store.UndismissProposal)
}

// Dismiss hides a proposal. It stays hidden until the device is seen with
// different data, and is deleted after 30 days without a sighting.
//
// version is the Proposal.Version the admin was shown. Proposal numbers are reused after a row is
// deleted (Add, the overtaken cleanup, the 30-day prune), so the number alone can name another
// device than the one on the admin's screen. A version that does not match the row now behind
// the number is refused (ErrStale), and so is an empty one: Add checks the same (AcceptVersion).
func (m *Manager) Dismiss(ctx context.Context, actor string, id int64, version string) error {
	return m.toggle(ctx, actor, "discovery.dismiss", id, version, m.o.Store.DismissProposal)
}

// toggle runs write (hide or show) on the proposal id if it still has the shown version. It
// holds the lock of the evaluation of new sightings, like AcceptVersion, so the row cannot
// be replaced by a sighting between the check and the write. The audit entry says which device
// the proposal is about (what Accept records, and the name): the proposal id alone means nothing
// once the proposal is gone. A refusal is audited too, with the device now behind the number.
func (m *Manager) toggle(ctx context.Context, actor, action string, id int64, version string, write func(context.Context, int64) error) error {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	det := map[string]any{}
	row, err := m.o.Store.GetProposal(ctx, id)
	switch {
	case err == nil && (version == "" || version != versionOf(row)):
		det = proposalDetail(row)
		err = fmt.Errorf("%w: the proposal changed after it was shown", ErrStale)
	case err == nil:
		det = proposalDetail(row)
		err = write(ctx, id)
	}
	if errors.Is(err, store.ErrNotFound) {
		err = ErrNotFound
	}
	m.audit(ctx, actor, action, fmt.Sprintf("proposal:%d", id), det, err)
	return err
}

// proposalDetail is the audit detail that says which device a proposal is about.
func proposalDetail(row store.ProposalRow) map[string]any {
	return map[string]any{"kind": row.Kind, "name": row.Device.Name, "mac": row.Device.MAC, "address": row.Device.Address}
}

// networks returns the device networks in force now.
func (m *Manager) networks() []netip.Prefix {
	if m.o.NetworkSet != nil {
		return m.o.NetworkSet.Get()
	}
	return m.o.Networks
}
