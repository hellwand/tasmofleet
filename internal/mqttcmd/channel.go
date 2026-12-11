package mqttcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// Defaults of Options (D3 of the 0.20.0 plan; live replies took 40-100 ms).
const (
	DefaultGap          = 100 * time.Millisecond
	DefaultReplyWait    = 8 * time.Second
	DefaultBacklogQuiet = 600 * time.Millisecond
	DefaultBacklogMax   = 10 * time.Second
	DefaultFileTotal    = 30 * time.Second

	maxTopics = 1024 // bound of the LWT and INFO tables; known devices are far fewer
	waitDepth = 32   // messages kept for one waiting command; more are dropped
)

// defaultGroupTopic is Tasmota's default GroupTopic: a command to it reaches every device that kept it.
const defaultGroupTopic = "tasmotas"

// ErrRefused marks a command the channel will not publish. Nothing was sent.
var ErrRefused = errors.New("mqttcmd: command refused")

// Causes of a refusal that a person can fix. Each wraps with ErrRefused; Reason turns them into a
// sentence written here, so callers never have to quote an error text.
var (
	ErrFirmwarePending = errors.New("a firmware upload to this device has an unknown outcome; wait for the device to restart")
	ErrPasswordChars   = errors.New("the MQTT password contains a character that cannot be sent in a file transfer command; choose another password")
	ErrBufferFull      = errors.New("the command does not fit the device's MQTT buffer")
	ErrNoPassword      = errors.New("no MQTT password is set for this device")
)

// ErrWentOffline marks a command whose device published LWT Offline (a restart, a lost connection) while the channel
// waited for the answer. It always comes with tasmota.ErrTimeout: the outcome is unknown, the command may have run.
// The page words it apart from a device that stayed silent (#818).
var ErrWentOffline = errors.New("the device went offline before it answered")

// ErrPublished marks a failed transfer for which at least one command reached the bus (the opening
// abort, the start, ...), whatever else went wrong: the device may have been touched. Errors that
// lack it were decided before anything was published.
var ErrPublished = errors.New("mqttcmd: a command was published for this transfer")

// Reason is the sentence for a refusal (nothing was sent), or a generic one when the cause is not one
// of the named ones. It is never built from err.Error(): refusals of file transfers sit next to the
// device's password.
func Reason(err error) string {
	for _, c := range []error{ErrFirmwarePending, ErrPasswordChars, ErrBufferFull, ErrNoPassword} {
		if errors.Is(err, c) {
			return c.Error()
		}
	}
	return "the MQTT channel refused the transfer; nothing was sent"
}

// Doer is what consumers (devicecmd, identity, later the transport router) depend on.
type Doer interface {
	// Do sends cmd to d over MQTT and returns the matching reply.
	Do(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error)
	// Connected reports whether the broker connection is usable for a command right now.
	Connected() bool
}

// Options tune the channel. Zero values select the defaults.
type Options struct {
	Gap          time.Duration // between two publishes on the whole bus
	ReplyWait    time.Duration // for the reply to one command
	BacklogQuiet time.Duration // after the last collected Backlog reply
	BacklogMax   time.Duration // for a whole Backlog
	FileTotal    time.Duration // for a whole FileDownload (ReplyWait applies to each message)
	// Known, if set, limits the LWT and INFO tables to inventory devices.
	Known func(mqttbus.Message) bool
}

// Channel implements Doer on a bus.
type Channel struct {
	bus   mqttbus.Bus
	o     Options
	unsub func()
	done  chan struct{} // closed by Close: wakes every command in flight
	once  sync.Once

	mu      sync.Mutex
	lwt     map[string]string // topic -> "Online" | "Offline"
	info    map[string]*Info
	sems    map[string]chan struct{}
	waiters map[string]*waiter
	nextPub time.Time

	files     map[string]chan mqttbus.Message // topic -> stat/<t>/FILEDOWNLOAD|FILEUPLOAD of the transfer in flight
	pubs      map[string]int                  // topic -> file transfer commands handed to the bus (see Download)
	fileClean map[string]bool                 // topic -> the last download ended with a matching MD5
	reboots   map[string]int                  // topic -> LWT Offline->Online pairs seen (bounded by lwt)
	fwPending map[string]int                  // topic -> reboots when a Type 1 upload ended unconfirmed
}

// waiter receives the live replies of the one command in flight on a topic.
type waiter struct {
	ch  chan mqttbus.Message
	off chan struct{} // LWT Offline arrived
	// dropped: onMessage (the bus goroutine) found ch full and dropped a message for this command (#1407). Never
	// cleared: it ends with the waiter. Only DoAll's window reads it (moreReplies).
	dropped atomic.Bool
}

// New creates the channel and subscribes before it returns, so the first Do cannot miss a reply.
func New(bus mqttbus.Bus, o Options) *Channel {
	if o.Gap == 0 {
		o.Gap = DefaultGap
	}
	if o.ReplyWait == 0 {
		o.ReplyWait = DefaultReplyWait
	}
	if o.BacklogQuiet == 0 {
		o.BacklogQuiet = DefaultBacklogQuiet
	}
	if o.BacklogMax == 0 {
		o.BacklogMax = DefaultBacklogMax
	}
	if o.FileTotal == 0 {
		o.FileTotal = DefaultFileTotal
	}
	c := &Channel{bus: bus, o: o, lwt: map[string]string{}, info: map[string]*Info{}, sems: map[string]chan struct{}{}, waiters: map[string]*waiter{}, files: map[string]chan mqttbus.Message{}, fileClean: map[string]bool{}, pubs: map[string]int{}, reboots: map[string]int{}, fwPending: map[string]int{}, done: make(chan struct{})}
	c.unsub = bus.Subscribe([]mqttbus.Kind{mqttbus.KindLWT, mqttbus.KindInfo, mqttbus.KindResult, mqttbus.KindStatus, mqttbus.KindPower, mqttbus.KindCommand, mqttbus.KindUpgrade, mqttbus.KindFile}, c.onMessage)
	return c
}

// Close stops listening and wakes every command in flight with ErrUnreachable.
func (c *Channel) Close() {
	c.once.Do(func() {
		c.unsub()
		close(c.done)
	})
}

// closed is the error of a command that was not published.
func (c *Channel) closed() error {
	return fmt.Errorf("%w: the MQTT command channel is closed", tasmota.ErrUnreachable)
}

// closedAfterSend is the error of a command that was published and whose answer the shutdown cut
// off: the device may have run it, so it is an unknown outcome (ErrTimeout), never "not sent".
func (c *Channel) closedAfterSend(name string) error {
	return fmt.Errorf("mqtt: %s was sent and the command channel closed before it was answered (outcome unknown): %w", name, tasmota.ErrTimeout)
}

// Connected reports whether the bus is connected and subscribed.
func (c *Channel) Connected() bool { return c.bus.Connected() }

// Do sends cmd and returns the reply that belongs to it (see the package comment). Automated
// reads and writes use this; a reply without a key that names the command is not accepted.
func (c *Channel) Do(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error) {
	return c.do(ctx, d, cmd, false)
}

// DoLoose is Do for the console: a command whose reply carries other keys than its name
// (Template, Gpios; checked against v16 source, docs/research/tasmota-mqtt-transport.md section 8)
// takes the first RESULT. Every other command is matched exactly as in Do.
func (c *Channel) DoLoose(ctx context.Context, d model.Device, cmd string) (json.RawMessage, error) {
	return c.do(ctx, d, cmd, true)
}

func (c *Channel) do(ctx context.Context, d model.Device, cmd string, loose bool) (json.RawMessage, error) {
	all, err := c.doAll(ctx, d, cmd, loose, 0)
	if err != nil {
		return nil, err
	}
	return all[0], nil
}

// DoAll is Do that keeps the topic and listens for window after the first reply and returns every
// reply that matched, the first one first; a further reply that answered with a failure (Unknown,
// Error) counts too and comes back as {"Command":"Error"}. A second reply means two devices answer on
// the topic. A failure as the first reply is the command's error, as for Do, and no list.
// It is for identity checks (Status 5) right before a transfer; Backlogs are not supported. A window
// cut short (ctx ends or the channel closes inside it) is an error wrapping tasmota.ErrTimeout and
// returns no replies: the ones heard so far are not every reply on the topic (#877). So is a window
// whose waiter dropped a message, before the first reply or inside the window (a flood on the topic,
// more than waitDepth messages waiting): a reply may have been among them (#1407). So is a window in which the broker
// connection went down or was re-established since the publish: replies sent in the gap are lost (#1439).
func (c *Channel) DoAll(ctx context.Context, d model.Device, cmd string, window time.Duration) ([]json.RawMessage, error) {
	return c.doAll(ctx, d, cmd, false, window)
}

func (c *Channel) doAll(ctx context.Context, d model.Device, cmd string, loose bool, window time.Duration) ([]json.RawMessage, error) {
	req, err := parseRequest(cmd)
	if err != nil {
		return nil, err
	}
	if window > 0 && req.backlog != nil {
		return nil, fmt.Errorf("%w: DoAll does not take a Backlog", ErrRefused)
	}
	if err := checkTopic(d); err != nil {
		return nil, err
	}
	if !c.bus.Connected() {
		return nil, fmt.Errorf("%w: %w", tasmota.ErrUnreachable, mqttbus.ErrNotConnected)
	}
	select {
	case <-c.done: // closed: a ready semaphore must not win the race below
		return nil, c.closed()
	default:
	}
	sem := c.sem(d.Topic)
	select {
	case sem <- struct{}{}: // one command in flight per topic; blocked callers are served in order
	case <-ctx.Done():
		return nil, ctx.Err() // still queued: nothing was sent
	case <-c.done:
		return nil, c.closed()
	}
	release := func() { <-sem }

	if c.offline(d.Topic) { // checked after the wait: the device may have gone while we queued
		release()
		return nil, fmt.Errorf("%w: the device reported itself offline (LWT), nothing was sent", tasmota.ErrUnreachable)
	}
	if err := c.waitTurn(ctx); err != nil {
		release()
		return nil, err
	}
	w := &waiter{ch: make(chan mqttbus.Message, waitDepth), off: make(chan struct{}, 1)}
	c.setWaiter(d.Topic, w)
	published := time.Now() // before the publish: a connection that came back after this one lost replies in between
	if err := c.bus.Command(ctx, d.Topic, req.name, req.args); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// The publish was attempted: the command may have reached the device.
			c.holdUntilLate(d.Topic, w, req, release)
			return nil, fmt.Errorf("%w: %s may have been sent: %w", tasmota.ErrTimeout, req.name, err)
		}
		c.setWaiter(d.Topic, nil)
		release()
		return nil, fmt.Errorf("%w: %s not sent: %w", tasmota.ErrUnreachable, req.name, err)
	}
	var raw json.RawMessage
	var owed []*request // Backlog parts that still owe their reply
	switch {
	case req.backlog != nil:
		raw, owed, err = c.collectBacklog(ctx, w, req)
	case req.confirm != nil:
		if err = c.sendConfirm(ctx, d.Topic, req); err == nil {
			raw, err = c.collect(ctx, w, req, loose)
		}
	default:
		raw, err = c.collect(ctx, w, req, loose)
	}
	if errors.Is(err, tasmota.ErrTimeout) {
		// The outcome is unknown and the reply may still come. Keep the topic and the listener for a
		// grace period and drop that reply, or it would answer the next command with the same key.
		c.holdUntilLate(d.Topic, w, req, release)
		return nil, err
	}
	if cr := req.confirmation(); err != nil && cr != nil {
		// The write (or a Backlog part) failed on its own after its Status 11 went out: that STATUS11 is still on its way
		// and would answer the next command that takes one (a light write, a Status 11 read). Keep the topic until it
		// comes, as for any late reply (#813).
		c.holdUntilLate(d.Topic, w, cr, release)
		return nil, err
	}
	if err != nil && req.backlog != nil {
		// A part answered with a failure and collectBacklog gave up at once, but Tasmota keeps working through the rest of
		// the queue and publishes its replies afterwards. Keep the topic until they have come, or the next command on it
		// takes one as its own answer (#1362).
		c.holdBacklogTail(d.Topic, w, req, owed, release)
		return nil, err
	}
	var more []json.RawMessage
	if err == nil && window > 0 {
		more, err = c.moreReplies(ctx, w, req, loose, published, window) // the topic stays ours meanwhile
	}
	if len(owed) > 0 || hasPowerPart(req) {
		// The Backlog ended on its quiet timer (or at BacklogMax) while parts still owe their reply: the part behind a
		// Delay N answers N x 100 ms later. Keep the topic until it has come, or the next command takes it (#1362).
		// A Backlog whose parts have all answered is held BacklogQuiet when it has a Power part: the stat/<t>/POWERn
		// echo of its last Power part follows the RESULT and would answer the next Power command (#1696).
		c.holdBacklogTail(d.Topic, w, req, owed, release)
	} else {
		c.setWaiter(d.Topic, nil)
		release()
	}
	if err != nil {
		return nil, err // a window cut short included: the replies heard so far are not every reply
	}
	if req.redact {
		raw = cmdpolicy.ScrubReply(raw)
	}
	return append([]json.RawMessage{raw}, more...), nil
}

// sendConfirm publishes the Status 11 that confirms a LightState write (req.confirm, #813), on the same topic, after the
// Gap, while the topic is still ours. The write is published already, so every failure here is an unknown outcome
// (ErrTimeout), never "not sent": the caller must not send the write again.
func (c *Channel) sendConfirm(ctx context.Context, topic string, req *request) error {
	if err := c.waitTurn(ctx); err != nil {
		if errors.Is(err, tasmota.ErrUnreachable) { // closed while waiting for the turn
			return c.closedAfterSend(req.name)
		}
		return fmt.Errorf("mqtt: %s was sent and the caller gave up before %s could confirm it (outcome unknown): %w: %w", req.name, ConfirmRead, tasmota.ErrTimeout, err)
	}
	if err := c.bus.Command(ctx, topic, req.confirm.name, req.confirm.args); err != nil {
		// ErrTimeout, whatever the bus's cause: the router reads an error with it as "may have run" (notPublished).
		return fmt.Errorf("mqtt: %s was sent and the %s that would confirm it was not (outcome unknown): %w: %w", req.name, ConfirmRead, tasmota.ErrTimeout, err)
	}
	return nil
}

// failedReply stands in moreReplies for a further reply that answered the command with a failure.
var failedReply = json.RawMessage(`{"Command":"Error"}`)

// moreReplies returns the further replies that match req within window, a failed one as failedReply. Only a window heard to its end gives a list:
// when the caller's context ends or the channel closes inside it, a device that would answer later went unheard, so
// the replies so far are not every reply (#877). That is an error (ErrTimeout: published and answered, outcome of the
// window unknown, never "not sent") and no list. The same holds for a window whose waiter dropped a message since
// the command was published (#1407), and for one in which the broker connection went down or came back since then
// (#1439): checked when the window ends, never earlier, so a late reply still lands here and not in the next command on
// the topic.
func (c *Channel) moreReplies(ctx context.Context, w *waiter, req *request, loose bool, published time.Time, window time.Duration) ([]json.RawMessage, error) {
	var out []json.RawMessage
	timer := time.NewTimer(window)
	defer timer.Stop()
	for {
		select {
		case m := <-w.ch:
			if v, ok := req.match(m, loose); ok {
				if v.err != nil {
					// A failure answers too: a second device that does not know the command (minimal firmware answers
					// Unknown) is still a second device on the topic. Its Input is never passed on (a secret for some).
					out = append(out, failedReply)
				} else {
					out = append(out, v.reply)
				}
			}
		case <-timer.C:
			if w.dropped.Load() {
				return nil, fmt.Errorf("mqtt: messages on the topic were dropped while %s waited for its replies (more than %d waiting), so not every device on the topic was heard: %w", req.name, waitDepth, tasmota.ErrTimeout)
			}
			if !c.heldSince(published) {
				return nil, fmt.Errorf("mqtt: the broker connection was lost while %s waited for its replies, so not every device on the topic was heard: %w", req.name, tasmota.ErrTimeout)
			}
			return out, nil
		case <-ctx.Done():
			return nil, fmt.Errorf("mqtt: the reply window of %s was cut short before every device on the topic was heard: %w: %w", req.name, tasmota.ErrTimeout, ctx.Err())
		case <-c.done:
			return nil, c.closedAfterSend(req.name)
		}
	}
}

// heldSince reports whether the broker connection held from since to now: the bus is up, and its subscriptions are not
// newer than since (a reconnect puts new ones in place, and replies sent in between were lost, #1439). A bus that cannot
// tell when its subscriptions came into place (not an mqttbus.ConnectedSincer) is judged by being up alone. The time is
// read on both sides of the Connected check: a bus that drops after a read answers zero for the next one (a zero time
// is not "after since", so a time that turned zero is refused), and a reconnect shows in the second read.
func (c *Channel) heldSince(since time.Time) bool {
	cs, ok := c.bus.(mqttbus.ConnectedSincer)
	if !ok {
		return c.bus.Connected()
	}
	first := cs.ConnectedSince()
	if first.After(since) || !c.bus.Connected() {
		return false
	}
	last := cs.ConnectedSince()
	// A time that turned zero is a drop after the Connected read; a bus that never tells is zero both times.
	return !last.After(since) && (first.IsZero() || !last.IsZero())
}

// holdUntilLate keeps the topic busy and the old listener registered until a reply that matches
// the abandoned request arrives (and is dropped), the device goes offline, or ReplyWait has
// passed again. It returns at once; the topic is released by a goroutine.
func (c *Channel) holdUntilLate(topic string, w *waiter, req *request, release func()) {
	go func() {
		defer release()
		defer c.setWaiter(topic, nil)
		timer := time.NewTimer(c.o.ReplyWait)
		defer timer.Stop()
		for {
			select {
			case m := <-w.ch:
				if req.matchesAny(m) {
					return // the late reply, dropped
				}
			case <-w.off:
				return
			case <-timer.C:
				return
			case <-c.done:
				return
			}
		}
	}()
}

// holdBacklogTail is holdUntilLate for a Backlog that ended while owed parts had not answered (owedParts): on a failed
// part, or on the quiet timer or at BacklogMax with a part behind a Delay still to run (#1362); and, with owed empty,
// for a fully answered Backlog with a Power part, whose last echo may still come (hasPowerPart, #1696). The parts still
// run and answer, each 200 ms apart by default and a Delay N later, so it drops every message that matches a part and
// starts the window again: BacklogQuiet plus the Delay sum of the Backlog (backlogDelay) while an owed part has not answered, then
// BacklogQuiet alone. It does not end on the last owed reply: a default Tasmota publishes stat/<t>/POWERn right after
// the RESULT of a Power part (MqttPublishPowerState, SetOption90 0), and that echo would answer the next Power command.
// BacklogMax from the start of the hold at the latest, or when the device goes offline or the channel closes. The topic
// is released by a goroutine.
func (c *Channel) holdBacklogTail(topic string, w *waiter, req *request, owed []*request, release func()) {
	delay := backlogDelay(req)
	window := func() time.Duration {
		if len(owed) > 0 {
			return c.o.BacklogQuiet + delay
		}
		return c.o.BacklogQuiet
	}
	go func() {
		defer release()
		defer c.setWaiter(topic, nil)
		quiet := time.NewTimer(window())
		defer quiet.Stop()
		limit := time.NewTimer(c.o.BacklogMax)
		defer limit.Stop()
		for {
			select {
			case m := <-w.ch:
				if req.matchesAny(m) {
					owed = answered(owed, m)
					quiet.Reset(window()) // a late reply, dropped; more may follow
				}
			case <-w.off:
				return
			case <-quiet.C:
				return
			case <-limit.C:
				return
			case <-c.done:
				return
			}
		}
	}()
}

// hasPowerPart reports whether req is a Backlog with a Power part. A default Tasmota follows every Power part's reply,
// a bare Power read included, with a plain stat/<t>/POWERn echo (powerEcho), which may come after the last part has
// answered (#1696).
func hasPowerPart(req *request) bool {
	for _, sub := range req.backlog {
		if sub.base == "power" {
			return true
		}
	}
	return false
}

// answered removes from owed the first part that m answers, matched strictly as collectBacklog's assign does: the loose
// match that decides what the hold drops could take another part's reply for this one. A power echo (powerEcho)
// answers no part; the hold still drops it.
func answered(owed []*request, m mqttbus.Message) []*request {
	if powerEcho(m) {
		return owed
	}
	for i, sub := range owed {
		if _, ok := sub.match(m, false); ok {
			return append(owed[:i:i], owed[i+1:]...)
		}
	}
	return owed
}

// collect waits for the one reply of a single command.
func (c *Channel) collect(ctx context.Context, w *waiter, req *request, loose bool) (json.RawMessage, error) {
	timer := time.NewTimer(c.o.ReplyWait)
	defer timer.Stop()
	heard := req.confirm == nil // a light write: its own response has come (writeResponse)
	for {
		select {
		case m := <-w.ch:
			heard = heard || req.writeResponse(m)
			v, ok := req.match(m, loose)
			if !ok {
				continue
			}
			if v.err != nil {
				return nil, v.err
			}
			if !heard {
				continue // a STATUS11 ahead of the write's own response shows the state from before the write (#813)
			}
			return v.reply, nil
		case <-w.off:
			return nil, fmt.Errorf("mqtt: %w (%s, outcome unknown): %w", ErrWentOffline, req.name, tasmota.ErrTimeout)
		case <-timer.C:
			return nil, fmt.Errorf("mqtt: no answer to %s: %w", req.name, tasmota.ErrTimeout)
		case <-ctx.Done():
			return nil, fmt.Errorf("mqtt: %s was sent and not answered before the caller gave up (outcome unknown): %w: %w", req.name, tasmota.ErrTimeout, ctx.Err())
		case <-c.done:
			return nil, c.closedAfterSend(req.name)
		}
	}
}

func checkTopic(d model.Device) error {
	switch {
	case d.Topic == "":
		return fmt.Errorf("%w: the device has no MQTT topic", ErrRefused)
	case strings.ContainsAny(d.Topic, "/+#") || strings.TrimSpace(d.Topic) != d.Topic:
		return fmt.Errorf("%w: the topic contains characters that are not allowed", ErrRefused)
	case d.Topic == defaultGroupTopic || slices.Contains(d.GroupTopics(), d.Topic): // any of GroupTopic1 to 4 (#1005)
		return fmt.Errorf("%w: the topic is the group topic, which would reach many devices", ErrRefused)
	}
	return nil
}

func (c *Channel) sem(topic string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sems[topic]
	if s == nil {
		s = make(chan struct{}, 1)
		c.sems[topic] = s
	}
	return s
}

func (c *Channel) setWaiter(topic string, w *waiter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w == nil {
		delete(c.waiters, topic)
		return
	}
	c.waiters[topic] = w
}

func (c *Channel) offline(topic string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lwt[topic] == "Offline"
}

// waitTurn keeps Gap between two publishes on the whole bus.
func (c *Channel) waitTurn(ctx context.Context) error {
	now := time.Now()
	c.mu.Lock()
	turn := now
	if c.nextPub.After(turn) {
		turn = c.nextPub
	}
	c.nextPub = turn.Add(c.o.Gap)
	c.mu.Unlock()
	wait := turn.Sub(now)
	if wait <= 0 {
		return nil
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.closed() // not published yet
	}
}

// onMessage runs on the bus goroutine and never blocks.
func (c *Channel) onMessage(m mqttbus.Message) {
	switch m.Kind {
	case mqttbus.KindLWT:
		c.onLWT(m)
	case mqttbus.KindInfo:
		c.onInfo(m)
	case mqttbus.KindResult, mqttbus.KindStatus, mqttbus.KindPower, mqttbus.KindCommand, mqttbus.KindUpgrade:
		// KindUpgrade: the Upgrade reply of a SetOption4 1 device (#648). The download reports on the same
		// topic reach the waiter too and are refused by match; the bus hands them to every other subscriber.
		if m.Retained {
			return // old news, never an answer
		}
		c.mu.Lock()
		w := c.waiters[m.Topic]
		c.mu.Unlock()
		if w != nil {
			select {
			case w.ch <- m:
			default:
				// A flood must not block the bus: the message is lost. A single command times out if it was its
				// reply; DoAll's window reads the mark and fails, since a lost reply may be a second device's (#1407).
				w.dropped.Store(true)
			}
		}
	case mqttbus.KindFile:
		c.onFile(m)
	case mqttbus.KindState, mqttbus.KindSensor, mqttbus.KindDiscovery:
		// not subscribed
	}
}

func (c *Channel) onLWT(m mqttbus.Message) {
	state := string(m.Payload)
	if state != "Online" && state != "Offline" {
		return
	}
	c.mu.Lock()
	_, have := c.lwt[m.Topic]
	c.mu.Unlock()
	if !have && c.o.Known != nil && !c.o.Known(m) { // outside the lock: may consult the inventory
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !have && len(c.lwt) >= maxTopics {
		return
	}
	if state == "Online" && c.lwt[m.Topic] == "Offline" {
		c.reboots[m.Topic]++ // a reboot: Offline (the will) followed by Online
	}
	c.lwt[m.Topic] = state
	if m.Retained {
		// Replayed right after we subscribed: we may have missed a reboot, so what the device
		// announced before is of unknown age.
		delete(c.info, m.Topic)
	}
	if state == "Offline" {
		// Every software restart publishes Offline (the will, no DISCONNECT): what the device
		// announced before it is stale, and a command waiting for its answer lost it.
		delete(c.info, m.Topic)
		if w := c.waiters[m.Topic]; w != nil {
			select {
			case w.off <- struct{}{}:
			default:
			}
		}
	}
}
