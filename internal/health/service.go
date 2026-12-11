package health

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// Defaults, see spec "Health model".
const (
	DefaultStaleAfter   = 660 * time.Second // 2 x TelePeriod (300 s) + 60 s
	DefaultOfflineAfter = 3
	DefaultPollInterval = 5 * time.Minute
	DefaultPollParallel = 4

	// detailMQTT starts the detail of a state change that an MQTT message caused: "mqtt " and the kind of the message.
	detailMQTT = "mqtt "
	// DetailMQTTLWT is the detail of a state change caused by a message on the device's LWT topic (the broker's last will or the device's own Online). The UI words it
	// ("MQTT LWT topic"); it compares against this value, so the two cannot drift apart.
	DetailMQTTLWT = detailMQTT + string(mqttbus.KindLWT)

	maxBackoff    = 30 * time.Minute
	jitterFrac    = 0.2
	tickEvery     = 5 * time.Second
	reloadEvery   = 30 * time.Second
	pollTimeout   = 30 * time.Second // backstop; the client has its own per-request timeout
	persistBuffer = 256

	// snapshotRetry spaces repeated snapshot fetches of one device that keeps
	// answering without usable STATE data (minimal firmware).
	snapshotRetry = time.Minute

	// probeFreshFor: an HTTP answer this recent needs no probe. probeOKGap and probeFailGap space the
	// probes of one device (ProbeHTTP): a person reloading a page cannot hammer it, and a device whose
	// HTTP fails is asked less often than one that answers.
	probeFreshFor = 5 * time.Minute
	probeOKGap    = 5 * time.Minute
	probeFailGap  = 10 * time.Minute

	// pollSlack: what a background poll's contact lasts beyond the latest point its next poll is due (#669): the
	// tick that starts that poll and the poll's own round trip.
	pollSlack = tickEvery + pollTimeout
)

// Store is the persistence the tracker needs.
type Store interface {
	store.DeviceStore
	store.HealthStore
}

// Deps are the collaborators of a Service. Bus may be nil: without a broker
// every device is health-checked by HTTP polling alone, and nothing is
// reported as degraded because MQTT is missing.
type Deps struct {
	Store  Store
	Client tasmota.Client
	Bus    mqttbus.Bus    // optional
	Clock  clock.Clock    // default clock.Real
	Hub    *events.Hub    // optional; receives TopicHealth events
	Rand   func() float64 // optional, [0,1); jitter source for tests
	// Reads, if set, carries the reads that do not measure HTTP (Client, the raw HTTP client, does: the polls and the
	// probes): the Status 1 of a restart check (#839). It is the router, which asks a device usable on TasmoFleet's
	// broker over MQTT first. Nil: Client.
	Reads tasmota.Client
	// Stability is optional: with it the tracker stores the restarts it notices and an hourly Wi-Fi
	// sample (#325).
	Stability store.StabilityStore
	// Expected is optional: it says whether TasmoFleet was working on a device at the given restart instant (an
	// update or restore job ran or had just ended, a restart was asked for), so that a restart it caused is stored
	// as expected and does not count towards a boot loop. It is asked at the restart's instant, not when the row is
	// stored, which can be minutes later (#1671). It may do I/O; the tracker calls it off the bus goroutine.
	Expected func(model.DeviceID, time.Time) bool
	// VerifyRead is the identity check after reads (app: Prober.VerifyRead): it says whether the device that
	// answered the reads recorded in the trace is the stored one, on each transport that answered them. The restart
	// check's Status 1 is used only when it passes (#1671): over MQTT whoever listens on the topic answers, over
	// HTTP whoever holds the address. Nil: nothing vouches for the reply, and it is not used.
	VerifyRead func(context.Context, model.Device, *transport.Trace) error

	// OnMQTTSeen is called once per device (and run) when the first message
	// on our broker matches the device's topic. Inventory uses it to set
	// Device.MQTT to MQTTOurs (spec 6.4). It runs off the bus goroutine.
	OnMQTTSeen func(id model.DeviceID, topic string)

	// HTTPFailedSince is optional: since when the router remembers the device's HTTP calls failing (transport.Memory,
	// what the pages and the routing read), zero while it remembers none. ProbeHTTP counts an answer from before that
	// failure as stale: it says nothing about HTTP now, and only a probe can show that HTTP works again.
	HTTPFailedSince func(model.DeviceID) time.Time

	// TopicTaken reports whether the router holds the device's stored topic as taken by another device (#852, app:
	// the router's topic marks). An INFO3 on such a topic may come from that other device, so it is stored without
	// BootCount and reason (#1692). Nil: no topic is taken. It is called under the tracker's lock and must do no I/O.
	TopicTaken func(id model.DeviceID, topic string) bool
}

var _ Tracker = (*Service)(nil)

// Service is the Tracker implementation.
type Service struct {
	d       Deps
	o       Options
	started time.Time
	staleNS atomic.Int64 // StaleAfter in nanoseconds; SetIntervals changes it
	pollNS  atomic.Int64 // PollInterval in nanoseconds

	mu      sync.Mutex
	devs    map[model.DeviceID]*devState
	byTopic map[string]model.DeviceID
	// lastLWT is the latest LWT seen per topic, matched to a device or not. The bus
	// replays retained LWTs only once, at Subscribe; a device added (again) or given
	// its topic later takes the topic's current LWT from here on the next reload (#105).
	lastLWT    map[string]mqttbus.Message
	lastReload time.Time
	lastVer    int64 // DataVersion seen by the last reload

	sem  chan struct{}
	work chan func()
	wg   sync.WaitGroup
}

type devState struct {
	id    model.DeviceID
	topic string
	cap   model.MQTTCapability

	mqttSeen  bool // a message on our broker matched this device
	lwt       string
	lastMQTT  time.Time
	lastLive  time.Time // lastMQTT without replays: only what the device sent while we listened (LiveMQTT)
	lastHTTP  time.Time
	refusedAt time.Time // the last HTTP call found the API off (Health.HTTPRefusedAt)
	// refusedSince is when the API was first found off in the current run of refusals; it is cleared with
	// refusedAt (Health.HTTPRefusedSince). In memory only.
	refusedSince time.Time
	fails        int
	authFailed   bool
	minimal      bool

	// lastRefused is when the device last refused an HTTP API call. A refusal is an answer (the web page is
	// up, #447), so it counts as contact like lastHTTP, but it never moves lastHTTP: SeenHTTP means the API
	// answered, and routing, the #598 re-read and the #580 hint rely on that.
	lastRefused time.Time

	// lastPolled is when the background poll (a snapshot read included, never a probe) last reached the device: an
	// answer, or a refused HTTP API, which is an answer too (#619, #447). It keeps a quiet device on our broker fresh
	// until its next poll (pollFresh, #669), and it decides a device whose retained last will says Offline. The will is a
	// hint: a device that left our broker unclean (power cut while switching, a restored config for another
	// broker) or has MQTT switched off keeps it, yet answers HTTP. pollGone: since then a run of OfflineAfter
	// failed background polls ended without an answer. Only the background poll sets either, so a probe a page
	// view asked for never moves such a device between online and offline (#456); a new will clears lastPolled.
	lastPolled time.Time
	pollGone   bool
	// pollMissed: the last background poll did not reach the device (no answer, or a rejected password). It ends
	// pollFresh's window until a background poll reaches the device again. Unlike fails, no MQTT message and no probe
	// clears it: they are contact of their own, and they keep StaleAfter (#669).
	pollMissed bool
	// willReplayed: the Offline will came from the broker's replay (a retained message at start or after a
	// reconnect), not from the device going away while we listened (#652). The first background poll that follows
	// is the device's baseline for this run, like a first observation: it writes no history row.
	willReplayed bool

	nextPoll time.Time
	polling  bool

	wantProbe  bool      // ProbeHTTP asked for one HTTP probe; the next tick runs it
	probeAfter time.Time // earliest next probe
	probedAt   time.Time // when the last probe ran, whatever it found (#919)

	hasSnap   bool      // uptime/RSSI/power came in via STATE or Status 11
	snapAfter time.Time // earliest next snapshot fetch
	h         model.Health

	// powerGen counts the relay states a command confirmed (NotePower). A poll that began before the
	// last one carries a stale power state and must not overwrite it (#206).
	powerGen uint64

	// Stability bookkeeping (stability.go).
	lastUptime  int64     // the previous UptimeSec reading; valid when uptimeKnown
	uptimeKnown bool      //
	dropUptime  int64     // the uptime before the drop that flagged checkDrop
	baselined   bool      // the first-reading check was flagged (or INFO3 made it unnecessary)
	bootsSeeded bool      // lastBootAt was read from the store
	lastBootAt  time.Time // when the newest restart stored or seen happened
	check       string    // "", checkBaseline or checkDrop: a Status 1 is wanted
	checkTries  int       //
	checkAfter  time.Time // earliest next Status 1
	lastSample  time.Time // the hour of the last Wi-Fi sample

	sigDBm  int                      // Wifi.Signal from STATE; valid when hasSig
	hasSig  bool                     //
	energy  map[string]EnergyChannel // channel ("" = single meter) -> last tele/SENSOR ENERGY
	sensors []SensorReading          // last tele/SENSOR readings other than ENERGY
}

// New builds a Service. Zero Options fields select the defaults.
func New(d Deps, o Options) *Service {
	if d.Clock == nil {
		d.Clock = clock.Real{}
	}
	if d.Rand == nil {
		d.Rand = rand.Float64
	}
	if o.StaleAfter <= 0 {
		o.StaleAfter = DefaultStaleAfter
	}
	if o.OfflineAfter <= 0 {
		o.OfflineAfter = DefaultOfflineAfter
	}
	if o.PollInterval <= 0 {
		o.PollInterval = DefaultPollInterval
	}
	if o.PollParallel <= 0 {
		o.PollParallel = DefaultPollParallel
	}
	svc := &Service{
		d: d, o: o,
		started: d.Clock.Now(),
		devs:    make(map[model.DeviceID]*devState),
		byTopic: make(map[string]model.DeviceID),
		sem:     make(chan struct{}, o.PollParallel),
		work:    make(chan func(), persistBuffer),
	}
	svc.staleNS.Store(int64(o.StaleAfter))
	svc.pollNS.Store(int64(o.PollInterval))
	return svc
}

// Get returns the health of one device; unknown devices are "unknown".
func (s *Service) Get(id model.DeviceID) model.Health {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ds, ok := s.devs[id]; ok {
		return cloneHealth(ds.h)
	}
	return model.Health{DeviceID: id, State: model.HealthUnknown}
}

// All returns a snapshot of every tracked device.
func (s *Service) All() map[model.DeviceID]model.Health {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[model.DeviceID]model.Health, len(s.devs))
	for id, ds := range s.devs {
		out[id] = cloneHealth(ds.h)
	}
	return out
}

// LiveMQTT is when the device last sent something on our broker while we listened, the zero time
// when it has not since this process started. Unlike Health.SeenMQTT it ignores the retained LWT
// the broker replays at startup and after every reconnect, and an LWT "Offline": a retained
// "Online" outlives a device that moved to another broker, so it is no proof the device is here (#597).
func (s *Service) LiveMQTT(id model.DeviceID) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ds, ok := s.devs[id]; ok {
		return ds.lastLive
	}
	return time.Time{}
}

// Minimal reports whether the last successful poll found minimal firmware
// (Status 11 unknown, Upgrade probe answered). The UI shows it as "minimal".
func (s *Service) Minimal(id model.DeviceID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ds, ok := s.devs[id]
	return ok && ds.minimal
}

func cloneHealth(h model.Health) model.Health {
	if h.Power != nil {
		p := make(map[string]string, len(h.Power))
		for k, v := range h.Power {
			p[k] = v
		}
		h.Power = p
	}
	return h
}

// Run consumes bus messages and polls until ctx is done.
func (s *Service) Run(ctx context.Context) error {
	// Load the inventory first: Subscribe replays the retained LWTs at once
	// and they can only be matched to devices by topic.
	s.reload(ctx, s.d.Clock.Now())
	if s.d.Bus != nil {
		unsub := s.d.Bus.Subscribe([]mqttbus.Kind{
			mqttbus.KindLWT, mqttbus.KindState, mqttbus.KindSensor, mqttbus.KindResult,
			mqttbus.KindPower, mqttbus.KindStatus, mqttbus.KindInfo, mqttbus.KindUpgrade,
		}, s.onMessage)
		defer unsub()
	}
	var devCh <-chan events.Event
	if s.d.Hub != nil {
		ch, cancel := s.d.Hub.Subscribe(events.TopicDevice)
		defer cancel()
		devCh = ch
	}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		for {
			select {
			case f := <-s.work:
				f()
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		s.wg.Wait()
		<-workerDone
	}()

	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-s.d.Clock.After(tickEvery):
		case <-devCh: // inventory changed: pick the change up now
			s.mu.Lock()
			s.lastReload = time.Time{}
			s.mu.Unlock()
		}
	}
}

// tick reloads the inventory when due, re-evaluates time-based states and
// starts the polls that are due. It never blocks on a poll.
func (s *Service) tick(ctx context.Context) {
	now := s.d.Clock.Now()
	s.mu.Lock()
	reload := s.lastReload.IsZero() || now.Sub(s.lastReload) >= reloadEvery
	lastVer := s.lastVer
	s.mu.Unlock()
	// Another process (CLI import) can change the inventory without a hub
	// event: a cheap version check per tick picks that up; the full reload
	// every reloadEvery stays as the backstop.
	if !reload {
		if v, ok := s.dataVersion(ctx); ok && v != lastVer {
			reload = true
		}
	}
	if reload {
		s.reload(ctx, now)
	}

	var trs []transition
	var due, probes []model.DeviceID
	snapBudget := s.o.PollParallel // per tick: no burst of snapshot fetches
	s.mu.Lock()
	// A flagged restart read goes before the next poll of its device (a poll is due every interval
	// and would otherwise always take the device first).
	checks := s.bootChecksDue(now, snapBudget)
	for id, ds := range s.devs {
		if tr, ok := s.evaluate(ds, now, ds.h.Source, "no recent observation"); ok {
			trs = append(trs, tr)
		}
		if ds.polling {
			continue
		}
		if s.pollEligible(ds, now) && !now.Before(ds.nextPoll) {
			ds.polling, ds.wantProbe = true, false // the poll answers what the probe would
			due = append(due, id)
		} else if ds.wantProbe {
			ds.polling, ds.wantProbe = true, false
			probes = append(probes, id)
		} else if snapBudget > 0 && s.snapshotDue(ds, now) {
			ds.polling = true
			snapBudget--
			due = append(due, id)
		}
	}
	samples := s.wifiSamplesDue(now)
	s.mu.Unlock()
	s.persist(ctx, trs)
	s.storeWifiSamples(ctx, samples)
	for _, id := range checks {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.checkBoot(ctx, id)
		}()
	}
	for _, id := range due {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.poll(ctx, id, false)
		}()
	}
	for _, id := range probes {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.poll(ctx, id, true)
		}()
	}
}

// ProbeHTTP asks for one HTTP check of a device, for the moment somebody needs to know whether HTTP
// works: its page is opened, a task waits for it (#456). A device that is fine on MQTT is not polled
// over HTTP, so without this its HTTP fact would only ever age. The probe is the same Status 11 as a
// poll, but it is a question about HTTP only: a failure never counts toward offline and the poll
// schedule does not move. For a device whose last will is Offline it records what HTTP showed (an answer, a
// refused API, #447) between two background polls, which alone decide that device's state (#619). Asked too soon
// (an answer within probeFreshFor, a probe within its gap), or for an unknown device, it does nothing. An answer from
// before the HTTP failure the router remembers (Deps.HTTPFailedSince) is not fresh (#919), and neither is the gap
// after a probe that ran before that failure: the page asks again. A failing probe extends the failure series, so
// its since stays older than the probe and the gap holds.
// The request is picked up by the next tick.
func (s *Service) ProbeHTTP(id model.DeviceID) {
	now := s.d.Clock.Now()
	var failedSince time.Time
	if s.d.HTTPFailedSince != nil {
		failedSince = s.d.HTTPFailedSince(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ds := s.devs[id]
	if ds == nil || ds.polling || ds.wantProbe ||
		now.Before(ds.probeAfter) && !failedSince.After(ds.probedAt) ||
		!ds.lastHTTP.IsZero() && now.Sub(ds.lastHTTP) < probeFreshFor && !failedSince.After(ds.lastHTTP) {
		return
	}
	ds.wantProbe = true
}

// dataVersion asks the store for its change marker; stores without one
// (fakes, other backends) report ok=false and rely on the periodic reload.
func (s *Service) dataVersion(ctx context.Context) (int64, bool) {
	dv, ok := s.d.Store.(interface {
		DataVersion(context.Context) (int64, error)
	})
	if !ok {
		return 0, false
	}
	v, err := dv.DataVersion(ctx)
	return v, err == nil
}

func (s *Service) reload(ctx context.Context, now time.Time) {
	// Read the version before the list: a commit in between triggers one more
	// reload instead of being missed.
	ver, _ := s.dataVersion(ctx)
	list, err := s.d.Store.ListDevices(ctx)
	if err != nil {
		slog.Warn("health: list devices failed", "err", err)
		return
	}
	var replay []mqttbus.Message
	defer func() {
		for _, m := range replay {
			s.handle(m, false) // a remembered LWT, not new traffic
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastReload = now
	s.lastVer = ver
	seen := make(map[model.DeviceID]struct{}, len(list))
	s.byTopic = make(map[string]model.DeviceID, len(list))
	for _, dev := range list {
		seen[dev.ID] = struct{}{}
		ds, ok := s.devs[dev.ID]
		if !ok {
			ds = &devState{id: dev.ID, h: model.Health{DeviceID: dev.ID, State: model.HealthUnknown, Since: now}}
			s.devs[dev.ID] = ds
		}
		if ds.topic != dev.Topic {
			// What was heard on the old topic (its LWT, often the Offline Tasmota sends there on
			// a topic change) says nothing about the new one: start over and take the new
			// topic's latest LWT below (#119).
			ds.mqttSeen, ds.lwt = false, ""
		}
		ds.topic, ds.cap = dev.Topic, dev.MQTT
		if dev.Topic != "" {
			s.byTopic[dev.Topic] = dev.ID
			if m, ok := s.lastLWT[dev.Topic]; ok && !ds.mqttSeen {
				replay = append(replay, m)
			}
		}
	}
	for id := range s.devs {
		if _, ok := seen[id]; !ok {
			delete(s.devs, id)
		}
	}
}

// busEnabled reports whether MQTT is in use right now. A bus that can be turned
// off while the server runs (mqttbus.Switch) says so; the others always are.
// Callers hold s.mu, so Enabled implementations must never block on a lock
// that is held while handlers run (Switch uses an atomic for this reason).
func (s *Service) busEnabled() bool {
	if s.d.Bus == nil {
		return false
	}
	if e, ok := s.d.Bus.(interface{ Enabled() bool }); ok {
		return e.Enabled()
	}
	return true
}

// mqttMode: health uses MQTT only for devices that talk to our broker.
func (s *Service) mqttMode(ds *devState) bool {
	return s.busEnabled() && ds.topic != "" && (ds.cap == model.MQTTOurs || ds.mqttSeen)
}

func (s *Service) lastObs(ds *devState) time.Time {
	if ds.lwt == "Offline" && s.mqttMode(ds) {
		// For a device its last will reports offline only its own MQTT messages and what the background poll
		// reached (an answer or a refusal, #619) count. An HTTP contact from a probe, which a person's page view
		// asked for, must not move "Offline since" (the page's banner) nor make the device look seen now (#456).
		return maxTime(ds.lastMQTT, ds.lastPolled)
	}
	t := ds.lastMQTT
	if ds.lastHTTP.After(t) {
		t = ds.lastHTTP
	}
	if ds.lastRefused.After(t) {
		t = ds.lastRefused
	}
	return t
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// answersDespiteWill: the device's last will says Offline, but the background poll reached it (an answer or
// a refused API) and no run of OfflineAfter failures followed (#619). It is reachable over HTTP, so it is not
// offline. It does not read fails: a probe's answer resets that count, and a probe decides nothing here.
func (s *Service) answersDespiteWill(ds *devState) bool {
	return !ds.lastPolled.IsZero() && !ds.pollGone
}

func (s *Service) fresh(ds *devState, now time.Time) bool {
	obs := s.lastObs(ds)
	return !obs.IsZero() && now.Sub(obs) < s.staleAfter() || s.pollFresh(ds, now)
}

// pollFresh: the background poll reached the device recently enough that its next poll is not overdue yet (#669). A
// device on our broker whose telemetry is quiet is kept fresh by its polls alone, and they come once per POLL_INTERVAL,
// up to 20 % late; StaleAfter follows TelePeriod, not the poll interval, so with an interval longer than that the
// device turned Stale before every poll and Online again at it. Only the background poll counts: a probe that a page
// view asked for decides nothing (#456), and MQTT contact keeps StaleAfter. It ends with the first background poll
// that does not reach the device (pollMissed): from then on the device is as fresh as its other contact says, and a
// message or a probe that follows does not bring the window back.
func (s *Service) pollFresh(ds *devState, now time.Time) bool {
	if ds.lastPolled.IsZero() || ds.pollMissed {
		return false
	}
	late := s.pollInterval() + time.Duration(float64(s.pollInterval())*jitterFrac)
	return now.Sub(ds.lastPolled) < max(s.staleAfter(), late)+pollSlack
}

// pollEligible: HTTP-only devices are always polled; MQTT devices only
// while their telemetry is silent (what the poll itself learns does not count as telemetry). A device whose last will says Offline is polled too (#619): the
// retained will outlives a device that moved to another broker. It is polled at the normal interval
// while it answers and backs off like any failing device (up to 30 minutes) while it does not.
func (s *Service) pollEligible(ds *devState, now time.Time) bool {
	if !s.mqttMode(ds) || ds.lwt == "Offline" {
		return true
	}
	if !ds.lastMQTT.IsZero() && now.Sub(ds.lastMQTT) < s.staleAfter() {
		return false // telemetry only: an HTTP answer or a refusal must not stop the polls that keep the device fresh (#652)
	}
	// Silent, or never heard since start and the grace period is over.
	return !s.lastObs(ds).IsZero() || now.Sub(s.started) >= s.staleAfter()
}

// snapshotDue: an MQTT device that is alive (a retained LWT or any message
// counts) but never delivered a STATE snapshot gets one Status 11 now instead
// of waiting up to a TelePeriod for its next tele/STATE. HTTP-only devices
// are covered by the normal poll, which starts at once.
func (s *Service) snapshotDue(ds *devState, now time.Time) bool {
	return s.mqttMode(ds) && !ds.hasSnap && !ds.minimal && !ds.authFailed &&
		ds.lwt != "Offline" && !s.lastObs(ds).IsZero() && !now.Before(ds.snapAfter)
}

func (s *Service) compute(ds *devState, now time.Time) model.HealthState {
	switch {
	case ds.authFailed:
		return model.HealthAuthFailed
	case s.mqttMode(ds):
		switch {
		case ds.lwt == "Offline":
			if s.answersDespiteWill(ds) {
				return model.HealthOnline
			}
			return model.HealthOffline
		case s.fresh(ds, now):
			return model.HealthOnline
		case ds.fails >= s.o.OfflineAfter:
			return model.HealthOffline
		case s.lastObs(ds).IsZero() && now.Sub(s.started) < s.staleAfter():
			return model.HealthUnknown
		default:
			return model.HealthStale
		}
	default:
		switch {
		case ds.fails >= s.o.OfflineAfter:
			return model.HealthOffline
		case ds.lastHTTP.IsZero() && ds.lastRefused.IsZero():
			return model.HealthUnknown
		default:
			return model.HealthOnline
		}
	}
}

type transition struct {
	id       model.DeviceID
	at       time.Time
	from, to model.HealthState
	source   model.HealthSource
	detail   string
	lastSeen time.Time
}

// evaluate recomputes the state (caller holds s.mu), updates the exported
// Health, publishes it and reports a state change for persistence.
func (s *Service) evaluate(ds *devState, now time.Time, src model.HealthSource, detail string) (transition, bool) {
	ds.h.LastSeen = s.lastObs(ds)
	ds.h.SeenMQTT, ds.h.SeenHTTP, ds.h.HTTPRefusedAt, ds.h.HTTPRefusedSince = ds.lastMQTT, ds.lastHTTP, ds.refusedAt, ds.refusedSince
	ds.h.LWT = ds.lwt
	if src != "" {
		ds.h.Source = src
	}
	st := s.compute(ds, now)
	if st == ds.h.State {
		return transition{}, false
	}
	tr := transition{id: ds.id, at: now, from: ds.h.State, to: st, source: ds.h.Source, detail: detail, lastSeen: ds.h.LastSeen}
	ds.h.State, ds.h.Since = st, now
	s.publish(ds)
	return tr, true
}

func (s *Service) publish(ds *devState) {
	if s.d.Hub != nil {
		s.d.Hub.Publish(events.Event{Topic: events.TopicHealth, At: s.d.Clock.Now(), Payload: cloneHealth(ds.h)})
	}
}

// persist writes transitions (only changes are stored, spec 10). A device's first observation
// since the start (from unknown) is its baseline, not a change: the summary below is written,
// but no history event, so a restart does not log "Unknown -> Online" for every device.
func (s *Service) persist(ctx context.Context, trs []transition) {
	for _, tr := range trs {
		if tr.from != "" && tr.from != model.HealthUnknown {
			if err := s.d.Store.AppendHealthEvent(ctx, store.HealthEvent{
				DeviceID: tr.id, At: tr.at, From: tr.from, To: tr.to, Source: tr.source, Detail: tr.detail,
			}); err != nil {
				slog.Warn("health: persisting transition failed", "device", tr.id, "err", err)
			}
		}
		// tr.lastSeen is zero when nothing was heard since the start: the store then keeps the
		// stored last_seen_at (the verdict's time is not a time the device was heard). A refused
		// password is an answer, though: the device is there and needs the person, so it must not
		// read as "never answered" (#409: auth_failed is tried and fails).
		seen := tr.lastSeen
		if seen.IsZero() && tr.to == model.HealthAuthFailed {
			seen = tr.at
		}
		if err := s.d.Store.SetLastSeen(ctx, tr.id, tr.to, seen); err != nil {
			slog.Warn("health: persisting last seen failed", "device", tr.id, "err", err)
		}
	}
}

// ---- MQTT ----

var powerKey = regexp.MustCompile(`^POWER[0-9]*$`)

type stateDoc struct {
	UptimeSec *int64 `json:"UptimeSec"`
	Wifi      *struct {
		RSSI   *int `json:"RSSI"`
		Signal *int `json:"Signal"` // dBm
		// LinkCount is how often the device connected to its access point since it started;
		// Downtime how long it was disconnected in total ("0T00:03:41").
		LinkCount *int    `json:"LinkCount"`
		Downtime  *string `json:"Downtime"`
	} `json:"Wifi"`
}

// onMessage runs on the bus goroutine: memory updates only, no I/O.
func (s *Service) onMessage(m mqttbus.Message) { s.handle(m, !m.Retained) }

// handle applies a message. live is false for what was only remembered or replayed: a retained
// message, or an LWT taken from the cache on a reload.
func (s *Service) handle(m mqttbus.Message, live bool) {
	if m.Retained && m.Kind != mqttbus.KindLWT {
		return // a retained telemetry message says nothing about now
	}
	now := s.d.Clock.Now()
	s.mu.Lock()
	if m.Kind == mqttbus.KindLWT {
		s.rememberLWT(m)
	}
	id, ok := s.byTopic[m.Topic]
	ds := s.devs[id]
	if !ok || ds == nil {
		s.mu.Unlock()
		return
	}
	firstSeen := !ds.mqttSeen
	ds.mqttSeen = true
	var boot *model.DeviceBoot
	// An LWT "Offline" comes from the broker (the device's will, or its replay after our
	// restart), not from the device: it is no contact, so it must not move "last seen" or
	// clear the failures.
	if m.Kind != mqttbus.KindLWT || !strings.EqualFold(strings.TrimSpace(string(m.Payload)), "offline") {
		ds.lastMQTT = now
		if live {
			ds.lastLive = now
		}
		ds.fails = 0 // the device is demonstrably alive
		ds.authFailed = false
	}

	switch m.Kind {
	case mqttbus.KindLWT:
		wasOffline := ds.lwt == "Offline"
		ds.lwt = strings.TrimSpace(string(m.Payload))
		switch {
		case strings.EqualFold(ds.lwt, "online"):
			ds.lwt = "Online"
			ds.willReplayed = false // the device is back: there is no baseline left for a poll to take
		case strings.EqualFold(ds.lwt, "offline"):
			ds.lwt = "Offline"
			if !wasOffline {
				// A new will is newer than any earlier poll answer: forget it and ask again. Not at once
				// (#652): a live will is usually a reboot or an OTA, and a poll now would only hit the device
				// while it restarts, so the first poll waits one interval. A replayed will (start, reconnect)
				// is spread over one interval, so that a start does not poll every such device on the first
				// tick and let the dead ones hold the poll slots until their connect timeout.
				// Only a will replayed before anything was known of the device makes the first poll a baseline:
				// its own change from unknown is not stored either (persist). A replay that takes a known device
				// offline (after our reconnect, on a new topic) is stored, so the poll's answer is stored too.
				ds.lastPolled, ds.willReplayed = time.Time{}, !live && ds.h.State == model.HealthUnknown
				if live {
					ds.nextPoll = now.Add(s.jitter(s.pollInterval()))
				} else {
					ds.nextPoll = now.Add(time.Duration(s.d.Rand() * float64(s.pollInterval())))
				}
			}
		}
	case mqttbus.KindState, mqttbus.KindResult:
		s.applyJSON(ds, m.Payload, m.Kind == mqttbus.KindState, false, now)
	case mqttbus.KindPower:
		state := strings.ToUpper(strings.TrimSpace(string(m.Payload)))
		if !validPowerState(state) {
			break
		}
		if ds.h.Power == nil {
			ds.h.Power = map[string]string{}
		}
		ds.h.Power[m.Suffix] = state
		ds.powerGen++ // a poll that read the device before this report is older than it
	case mqttbus.KindSensor:
		applyEnergy(ds, m.Payload)
		applySensors(ds, m.Payload)
	case mqttbus.KindInfo:
		if m.Suffix == "INFO3" {
			boot = s.noteInfo3(ds, m.Payload, now)
		}
	case mqttbus.KindStatus, mqttbus.KindDiscovery, mqttbus.KindUpgrade, mqttbus.KindFile, mqttbus.KindCommand:
		// A sign of life only; nothing to merge.
	}
	tr, changed := s.evaluate(ds, now, model.SourceMQTT, detailMQTT+string(m.Kind))
	if !changed {
		s.publish(ds)
	}
	topic := ds.topic
	if firstSeen {
		ds.cap = model.MQTTOurs
	}
	s.mu.Unlock()

	if changed {
		s.enqueue(func() { s.persist(context.Background(), []transition{tr}) })
	}
	if boot != nil {
		b := *boot
		s.enqueue(func() { s.storeBoot(context.Background(), b) })
	}
	if firstSeen && s.d.OnMQTTSeen != nil {
		s.enqueue(func() { s.d.OnMQTTSeen(id, topic) })
	}
}

// maxLastLWT bounds the topics whose LWT is kept; on a broker with more Tasmotas than that,
// the rest wait for their next message.
const maxLastLWT = 1024

// rememberLWT keeps the latest LWT of a topic (caller holds s.mu). An empty payload clears a
// retained LWT and is forgotten too.
func (s *Service) rememberLWT(m mqttbus.Message) {
	if len(m.Payload) == 0 {
		delete(s.lastLWT, m.Topic)
		return
	}
	if s.lastLWT == nil {
		s.lastLWT = make(map[string]mqttbus.Message)
	}
	if _, ok := s.lastLWT[m.Topic]; !ok && len(s.lastLWT) >= maxLastLWT {
		return
	}
	s.lastLWT[m.Topic] = m
}

func (s *Service) enqueue(f func()) {
	select {
	case s.work <- f:
	default:
		slog.Warn("health: persistence queue full, dropping one update")
	}
}

// validPowerState reports whether text a device sent can be a relay state. Tasmota's own states
// (ON, OFF, the custom StateText words) are plain printable text; anything with a control character,
// a line break above all, is not a state. The state goes into the page and into the live event
// stream, so such a value is dropped instead of shown (GHSA-fvgh-83hf-5jr9).
func validPowerState(v string) bool {
	return !strings.ContainsFunc(v, unicode.IsControl)
}

// applyJSON merges POWERn, Wifi.RSSI and UptimeSec from a STATE/RESULT
// payload. Unparsable payloads still count as a sign of life.
// skipPower leaves the power state as it is (a stale poll, see NotePower).
func (s *Service) applyJSON(ds *devState, payload []byte, telemetry, skipPower bool, now time.Time) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(payload, &raw) != nil {
		return
	}
	for k, v := range raw {
		if skipPower || !powerKey.MatchString(k) {
			continue
		}
		var val string
		if json.Unmarshal(v, &val) == nil && validPowerState(val) {
			if ds.h.Power == nil {
				ds.h.Power = map[string]string{}
			}
			ds.h.Power[k] = val
			if !telemetry {
				ds.powerGen++ // a command RESULT is as fresh as a NotePower: see there
			}
		}
	}
	if !telemetry {
		return
	}
	var doc stateDoc
	if json.Unmarshal(payload, &doc) != nil {
		return
	}
	if doc.UptimeSec != nil {
		s.noteBootAt(ds, *doc.UptimeSec, now)
		ds.h.UptimeSec = *doc.UptimeSec
		ds.hasSnap = true
		s.noteUptime(ds, *doc.UptimeSec)
	}
	if doc.Wifi != nil && doc.Wifi.RSSI != nil {
		ds.h.RSSI = *doc.Wifi.RSSI
	}
	if doc.Wifi != nil && doc.Wifi.Signal != nil {
		ds.sigDBm, ds.hasSig = *doc.Wifi.Signal, true
		ds.h.SignalDBm = *doc.Wifi.Signal
	}
	if doc.Wifi != nil && doc.Wifi.LinkCount != nil {
		ds.h.LinkCount = *doc.Wifi.LinkCount
	}
	if doc.Wifi != nil && doc.Wifi.Downtime != nil {
		if d, ok := parseDowntime(*doc.Wifi.Downtime); ok {
			ds.h.WifiDowntime = d
		}
	}
}

// NotePower records the state a device confirmed to a relay command that was sent over HTTP (over MQTT
// the device's own stat/POWER message does this). Without it the list showed the last poll's state
// until the next poll, and a poll that had read the device before the command overwrote the result
// (#206). The state goes under the key the device reports (POWER for a single relay, else POWERn).
func (s *Service) NotePower(id model.DeviceID, relay int, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ds := s.devs[id]
	if ds == nil || !validPowerState(state) {
		return
	}
	key := "POWER" + strconv.Itoa(relay)
	if relay == 1 {
		// relay 1 keeps whichever key the device reports; unknown yet: a device that reports no POWERn is single-relay
		if _, ok := ds.h.Power["POWER"]; ok || !hasNumberedPower(ds.h.Power) && !hasKey(ds.h.Power, key) {
			key = "POWER"
		}
	}
	if ds.h.Power == nil {
		ds.h.Power = map[string]string{}
	}
	ds.h.Power[key] = state
	ds.powerGen++
	s.publish(ds)
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }

func hasNumberedPower(m map[string]string) bool {
	for k := range m {
		if k != "POWER" {
			return true
		}
	}
	return false
}

// ---- HTTP poll ----

// poll reads Status 11 over HTTP. reach: a probe (ProbeHTTP), which records what HTTP showed but leaves
// the failure count, the credentials flag and the schedule alone.
func (s *Service) poll(ctx context.Context, id model.DeviceID, reach bool) {
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		s.finishPoll(id, time.Time{})
		return
	}
	dev, err := s.d.Store.GetDevice(ctx, id)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
			slog.Warn("health: loading device failed", "device", id, "err", err)
		}
		s.finishPoll(id, s.d.Clock.Now().Add(s.pollInterval())) // a vanished device is dropped by the next reload
		return
	}
	s.mu.Lock()
	powerGen := uint64(0)
	if ds := s.devs[id]; ds != nil {
		powerGen = ds.powerGen
	}
	s.mu.Unlock()
	pctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	res, err := s.probe(pctx, dev)
	if ctx.Err() != nil {
		s.finishPoll(id, time.Time{})
		return
	}
	now := s.d.Clock.Now()

	s.mu.Lock()
	ds := s.devs[id]
	if ds == nil {
		s.mu.Unlock()
		return
	}
	ds.polling = false
	if reach {
		ds.probedAt = now
	}
	silent := !reach && s.mqttMode(ds) && ds.lwt != "Offline" && s.pollEligible(ds, now)
	detail := "http poll ok"
	switch {
	case err == nil:
		ds.fails, ds.authFailed = 0, false
		ds.lastHTTP = now
		if !reach {
			ds.lastPolled, ds.pollGone, ds.pollMissed = now, false, false
		}
		ds.minimal = res.minimal
		if !res.minimal {
			s.applyJSON(ds, res.sts, true, ds.powerGen != powerGen, now)
		}
		ds.refusedAt, ds.refusedSince = time.Time{}, time.Time{}
		if reach {
			ds.probeAfter = now.Add(probeOKGap)
			break
		}
		ds.snapAfter = now.Add(snapshotRetry)
		ds.nextPoll = now.Add(s.jitter(s.pollInterval()))
	case errors.Is(err, tasmota.ErrHTTPAPIRefused):
		// The device answered: its web page is up and only its HTTP API is off (SetOption128 0, #447). That is
		// contact, not a failure, for a poll and a probe alike: it never counts toward offline. authFailed
		// follows the last answer, as for every answer that is not a 401 (/cm checks the Referer before the
		// password, so a refusal says nothing about the credentials).
		ds.fails, ds.authFailed = 0, false
		ds.refusedAt, ds.lastRefused = now, now
		if ds.refusedSince.IsZero() {
			ds.refusedSince = now // the first refusal of this run: the card's "Since" (#645)
		}
		detail = "http: API refused"
		if reach {
			ds.probeAfter = now.Add(probeFailGap)
			break
		}
		// Contact for a device its last will reports offline too: it is online, and APIOff says that no path is left
		// when MQTT cannot serve it either (#447, #619).
		ds.lastPolled, ds.pollGone, ds.pollMissed = now, false, false
		// Polled again like a failing device (up to every 30 minutes), not every interval: the refusal does not
		// change by itself, and the page's probe gives fresh information on demand.
		// A device on our broker whose last will is not Offline is Online only while its contact is fresh: once its
		// telemetry is silent its refusals are that contact, and backing off to 30 minutes would let it go Stale and
		// back after every refusal (#652), so its next poll is due at the normal interval, which is quick for a
		// refusal. That holds for a snapshot read too (#669): a quiet device's first read after a start is refused
		// while its telemetry still counts, and the poll that keeps it fresh comes once the telemetry is silent. A
		// snapshot read of a device whose telemetry goes on is not repeated before the back-off.
		delay := max(min(s.jitter(maxBackoff), maxBackoff), s.jitter(s.pollInterval()))
		ds.nextPoll, ds.snapAfter = now.Add(delay), now.Add(delay)
		if s.mqttMode(ds) && ds.lwt != "Offline" {
			ds.nextPoll = now.Add(s.jitter(s.pollInterval()))
			if silent {
				ds.snapAfter = ds.nextPoll
			}
		}
	case reach:
		ds.probeAfter = now.Add(probeFailGap)
		ds.forgetRefusal(err)
		detail = "http probe failed: " + errKind(err)
	case errors.Is(err, tasmota.ErrAuth):
		ds.fails++
		ds.authFailed = true
		ds.pollMissed = true
		ds.nextPoll = now.Add(s.failDelay(ds.fails))
		ds.snapAfter = ds.nextPoll
		detail = "http poll: credentials rejected"
	default:
		ds.fails++
		ds.authFailed = false
		ds.pollMissed = true
		ds.forgetRefusal(err)
		if ds.fails >= s.o.OfflineAfter {
			// A run of background polls without an answer ends what an earlier one reached (#619). A refused
			// password is an answer: the device is there, and fixing the password brings it back at once.
			ds.pollGone = true
		}
		ds.nextPoll = now.Add(s.failDelay(ds.fails))
		ds.snapAfter = ds.nextPoll
		detail = "http poll failed: " + errKind(err)
	}
	tr, changed := s.evaluate(ds, now, model.SourceHTTP, detail)
	if !changed {
		s.publish(ds)
	}
	if !reach && ds.willReplayed {
		// The first background poll after a replayed will is the baseline of this run (#652): what it finds
		// is not a change, so a start does not write one "Online" row per device the will called offline.
		ds.willReplayed = false
		tr.from = model.HealthUnknown
	}
	s.mu.Unlock()
	if changed {
		s.persist(ctx, []transition{tr})
	}
}

// forgetRefusal drops the finding that the HTTP API is off when nothing answers at all (no route, the web
// page is gone too); a timeout or a credentials error says nothing and leaves it.
func (ds *devState) forgetRefusal(err error) {
	if errors.Is(err, tasmota.ErrUnreachable) {
		ds.refusedAt, ds.refusedSince = time.Time{}, time.Time{}
	}
}

func (s *Service) finishPoll(id model.DeviceID, next time.Time) {
	s.mu.Lock()
	if ds := s.devs[id]; ds != nil {
		ds.polling = false
		ds.nextPoll = next
	}
	s.mu.Unlock()
}

type probeResult struct {
	minimal bool
	sts     json.RawMessage
}

// probe sends "Status 11" and, if the device answers Unknown (minimal
// firmware), the bare "Upgrade" probe. Never "Status 0".
//
// The poll asks without the stored web user and password first and sends them only after the host at the address
// answered 401 (#1438, the order of #1409): a host that took over the address and asks for no password never gets
// one, and its answer is all the poll measures. The bare Upgrade goes the way Status 11 got its answer.
func (s *Service) probe(ctx context.Context, dev model.Device) (probeResult, error) {
	t := tasmota.TargetFor(dev)
	if t.HasCredentials() {
		bare := tasmota.TargetFor(model.Device{ID: dev.ID, Address: dev.Address, Port: dev.Port})
		if res, err := s.probeAt(transport.WithoutCredentials(ctx), bare); !errors.Is(err, tasmota.ErrAuth) {
			return res, err
		}
	}
	return s.probeAt(ctx, t)
}

func (s *Service) probeAt(ctx context.Context, t tasmota.Target) (probeResult, error) {
	raw, err := s.d.Client.Command(ctx, t, "Status 11")
	if err == nil {
		var env struct {
			StatusSTS json.RawMessage `json:"StatusSTS"`
		}
		if json.Unmarshal(raw, &env) != nil || env.StatusSTS == nil {
			return probeResult{}, tasmota.ErrBadResponse
		}
		return probeResult{sts: env.StatusSTS}, nil
	}
	if !errors.Is(err, tasmota.ErrUnknownCommand) {
		return probeResult{}, err
	}
	if _, err := s.d.Client.Command(ctx, t, "Upgrade"); err != nil {
		return probeResult{}, err
	}
	return probeResult{minimal: true}, nil
}

func errKind(err error) string {
	switch {
	case errors.Is(err, tasmota.ErrTimeout):
		return "timeout"
	case errors.Is(err, tasmota.ErrUnreachable):
		return "unreachable"
	case errors.Is(err, tasmota.ErrBadResponse):
		return "bad response"
	case errors.Is(err, tasmota.ErrForbiddenAddr):
		return "address not allowed"
	default:
		return "error" // no err.Error(): it may carry device-controlled text
	}
}

// backoff is the poll delay after fails consecutive failures: the normal
// interval until the device counts as offline, then doubling up to 30 min.
func (s *Service) backoff(fails int) time.Duration {
	limit := max(maxBackoff, s.pollInterval()) // the cap never undercuts a longer POLL_INTERVAL (#652)
	d := s.pollInterval()
	for n := s.o.OfflineAfter; n <= fails && d < limit; n++ {
		d *= 2
	}
	return min(d, limit)
}

// jitter spreads d by +-20 % so that polls do not synchronise.
func (s *Service) jitter(d time.Duration) time.Duration {
	f := 1 + jitterFrac*(2*s.d.Rand()-1)
	return time.Duration(float64(d) * f)
}

// failDelay is the jittered delay after a failed poll, never beyond the
// 30 minute cap (or the poll interval when that is longer).
func (s *Service) failDelay(fails int) time.Duration {
	limit := maxBackoff
	if s.pollInterval() > limit {
		limit = s.pollInterval()
	}
	return min(s.jitter(s.backoff(fails)), limit)
}

func (s *Service) staleAfter() time.Duration { return time.Duration(s.staleNS.Load()) }

// StaleAfter is the silence after which an MQTT device counts as stale (the
// UI names it in the tooltip of the Stale badge).
func (s *Service) StaleAfter() time.Duration   { return s.staleAfter() }
func (s *Service) pollInterval() time.Duration { return time.Duration(s.pollNS.Load()) }

// SetIntervals changes the stale threshold and the HTTP poll interval while
// the service runs (the settings page). Non-positive values are ignored.
func (s *Service) SetIntervals(staleAfter, pollInterval time.Duration) {
	if staleAfter > 0 {
		s.staleNS.Store(int64(staleAfter))
	}
	if pollInterval > 0 {
		s.pollNS.Store(int64(pollInterval))
	}
}
