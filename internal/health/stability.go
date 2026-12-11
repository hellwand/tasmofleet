package health

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/stability"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// Stability history (#325): the tracker notices restarts and keeps an hourly Wi-Fi sample.
//
//   - Over MQTT a restart is the device's own tele/INFO3 ("RestartReason", "BootCount"): exact, with
//     the reason, and the uptime it had before is the last one we saw.
//   - Over HTTP (and for an MQTT device whose INFO3 we missed) a restart is an uptime that dropped
//     between two readings. Then one "Status 1" (never Status 0) gives the reason and BootCount.
//   - The first time a device's uptime is known and no restart is stored for it, the same "Status 1"
//     records its last restart, so "Last restart" is not empty until the next one.
//
// Everything is memory work on the bus goroutine; the Status 1 reads and the store writes happen in
// tick's goroutines, one device at a time (the poll flag), like the polls.

const (
	// uptimeDropSlack: a reading counts as a restart only when the uptime fell by more than this.
	// An HTTP poll and an MQTT STATE of the same moment can arrive out of order, a few seconds apart.
	uptimeDropSlack = 30
	// bootCheckRetry spaces the retries of a failed "Status 1"; after bootCheckTries failures it is dropped
	// (a device on minimal firmware, or one that neither MQTT nor HTTP reaches, never answers).
	bootCheckRetry = 5 * time.Minute
	bootCheckTries = 3
	// bootSameWindow: two sightings of a restart (INFO3 and the uptime drop) closer than this are one.
	bootSameWindow = 45 * time.Second
)

const (
	checkBaseline = "baseline" // the first known uptime: record the last restart if none is stored
	checkDrop     = "drop"     // the uptime fell: a restart TasmoFleet may not have been told about
)

type info3Doc struct {
	Info3 struct {
		// RestartReason is a string, or after a crash the crash dump, an object whose "Reason" is the
		// reset reason (support_crash_recorder.ino): reasonText takes both.
		RestartReason json.RawMessage `json:"RestartReason"`
		BootCount     int             `json:"BootCount"`
	} `json:"Info3"`
}

// reasonText is the RestartReason as text: the string itself, or the Reason of a crash dump.
func reasonText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return cleanReason(s)
	}
	var dump struct {
		Reason string `json:"Reason"`
	}
	if json.Unmarshal(raw, &dump) == nil {
		if dump.Reason == "" {
			return "Exception"
		}
		return cleanReason(dump.Reason)
	}
	return ""
}

// uptimeDropped says whether an uptime that fell from prev to sec is a restart and not jitter. The one place the
// rule lives: noteUptime (the restart check) and noteBootAt (the shown restart instant) both ask it.
func uptimeDropped(prev, sec int64) bool { return sec+uptimeDropSlack < prev }

// noteBootAt runs under s.mu with a new UptimeSec reading taken at `at`, before ds.h.UptimeSec is overwritten, and
// keeps the restart instant ds.h.BootAt (#1601). The instant is the reading time minus the uptime, taken once: the
// uptime is whole seconds and a poll and a STATE of one moment arrive out of order, so recomputing it on every read
// would move it by seconds although nothing restarted. It is replaced when the uptime fell beyond uptimeDropSlack
// (a restart), or when the new estimate is more than bootSameWindow away (a restart missed while the device was
// silent whose new run is already longer, a clock step, other hardware under the same record). A slow poll, whose
// answer is up to pollTimeout old, stays inside the window. A late answer produced before a restart and applied
// after the new run's first STATE sends it back to the old boot; the next STATE has a drop and puts it right.
// It does not depend on s.d.Stability: the display needs the instant with or without the restart log.
func (s *Service) noteBootAt(ds *devState, sec int64, at time.Time) {
	if sec < 0 {
		return
	}
	est := at.Add(-time.Duration(sec) * time.Second)
	if ds.h.BootAt.IsZero() || uptimeDropped(ds.h.UptimeSec, sec) || est.Sub(ds.h.BootAt).Abs() > bootSameWindow {
		ds.h.BootAt = est
	}
}

// noteUptime runs under s.mu with a new UptimeSec reading and flags the checks it implies.
func (s *Service) noteUptime(ds *devState, sec int64) {
	if s.d.Stability == nil {
		return
	}
	switch {
	case ds.uptimeKnown && uptimeDropped(ds.lastUptime, sec):
		ds.dropUptime = ds.lastUptime
		ds.check, ds.checkTries, ds.checkAfter = checkDrop, 0, time.Time{}
	case !ds.uptimeKnown && !ds.baselined:
		ds.baselined = true
		ds.check, ds.checkTries, ds.checkAfter = checkBaseline, 0, time.Time{}
	}
	ds.lastUptime, ds.uptimeKnown = sec, true
}

// noteInfo3 runs under s.mu for a tele/INFO3 and returns the restart to store, if it is one.
func (s *Service) noteInfo3(ds *devState, payload []byte, now time.Time) *model.DeviceBoot {
	if s.d.Stability == nil {
		return nil
	}
	var doc info3Doc
	if json.Unmarshal(payload, &doc) != nil || (len(doc.Info3.RestartReason) == 0 && doc.Info3.BootCount == 0) {
		return nil
	}
	// Every live INFO3 is one restart (the device sends it once per boot, when it connects; a retained
	// one never gets here). Its BootCount is no key: Tasmota raises it only after 10 s of uptime, so a
	// loop of faster boots repeats it.
	b := &model.DeviceBoot{DeviceID: ds.id, At: now, BootCount: doc.Info3.BootCount, Reason: reasonText(doc.Info3.RestartReason)}
	if s.d.TopicTaken != nil && s.d.TopicTaken(ds.id, ds.topic) {
		// Another device answers on this topic (#852): the INFO3 may be its own. It still counts as one restart,
		// but its BootCount and reason are not used, as for a Status 1 nobody vouches for (#1671, #1692).
		b.BootCount, b.Reason = 0, ""
	}
	ds.lastBootAt = now
	if ds.uptimeKnown { // after an earlier restart without a reading since, the old uptime belongs to the run before that
		b.UptimeBefore = time.Duration(ds.lastUptime) * time.Second
	}
	ds.baselined, ds.uptimeKnown, ds.check = true, false, "" // this restart is recorded: the next reading starts a new run
	return b
}

// cleanReason bounds a device-controlled text before it is stored and shown.
func cleanReason(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.ToValidUTF8(s, "")
}

// bootChecksDue lists the devices whose flagged check may run now, at most budget of them, and marks
// them busy (caller holds s.mu).
func (s *Service) bootChecksDue(now time.Time, budget int) []model.DeviceID {
	var due []model.DeviceID
	for id, ds := range s.devs {
		if budget == 0 {
			break
		}
		// A refused web password stops the check only when it reads over HTTP: through Reads (the router, MQTT first,
		// #839) a device live on the broker answers it whatever password is stored.
		if ds.check == "" || ds.polling || (ds.authFailed && s.d.Reads == nil) || now.Before(ds.checkAfter) || s.d.Stability == nil || s.restartReads() == nil {
			continue
		}
		ds.polling = true
		budget--
		due = append(due, id)
	}
	return due
}

// checkBoot reads "Status 1" of a device flagged by noteUptime and records its restart, through Reads (the router).
func (s *Service) checkBoot(ctx context.Context, id model.DeviceID) {
	defer func() {
		s.mu.Lock()
		if ds := s.devs[id]; ds != nil {
			ds.polling = false
		}
		s.mu.Unlock()
	}()
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	// The poll slot is given back before the identity check (#1671): that check is no poll, and over MQTT it waits a
	// fixed window for every reply on the topic; held through it, the checks after a start delayed the other devices'
	// first polls.
	var freeOnce sync.Once
	freeSlot := func() { freeOnce.Do(func() { <-s.sem }) }
	defer freeSlot()
	s.mu.Lock()
	ds := s.devs[id]
	if ds == nil {
		s.mu.Unlock()
		return
	}
	kind, seeded := ds.check, ds.bootsSeeded
	s.mu.Unlock()

	if !seeded { // after a start the stored restarts tell when the last one was: no duplicate row for a restart already known
		last, err := s.d.Stability.ListBoots(ctx, id, 1)
		if err != nil {
			slog.Warn("health: reading stored restarts failed", "device", id, "err", err)
			s.retryCheck(id, kind)
			return
		}
		s.mu.Lock()
		if ds := s.devs[id]; ds != nil {
			ds.bootsSeeded = true
			if len(last) > 0 && ds.lastBootAt.IsZero() {
				ds.lastBootAt = last[0].At
			}
			if kind == checkBaseline && len(last) > 0 {
				ds.check = "" // a restart is stored already
				s.mu.Unlock()
				return
			}
		}
		s.mu.Unlock()
	}

	dev, err := s.d.Store.GetDevice(ctx, id)
	if err != nil {
		s.mu.Lock()
		if ds := s.devs[id]; ds != nil {
			ds.check = ""
		}
		s.mu.Unlock()
		return
	}
	pctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	tctx, read := transport.WithTrace(pctx)
	raw, err := s.restartReads().Command(tctx, tasmota.TargetFor(dev), "Status 1")
	var env struct {
		StatusPRM struct {
			RestartReason string `json:"RestartReason"`
			BootCount     int    `json:"BootCount"`
		} `json:"StatusPRM"`
	}
	if err == nil && json.Unmarshal(raw, &env) != nil {
		err = tasmota.ErrBadResponse
	}
	if err != nil {
		if ctx.Err() == nil {
			s.retryCheck(id, kind)
		}
		return
	}
	s.mu.Lock()
	ds = s.devs[id]
	if ds == nil {
		s.mu.Unlock()
		return
	}
	ds.check = ""
	prm := env.StatusPRM
	bootAt := ds.h.BootAt // the instant of the reading, not of this answer (#1601)
	if bootAt.IsZero() {
		s.mu.Unlock() // no valid uptime was ever read (a negative one is ignored): there is no restart to place
		return
	}
	if kind == checkDrop && !ds.lastBootAt.IsZero() && bootAt.Sub(ds.lastBootAt).Abs() <= bootSameWindow {
		s.mu.Unlock() // the device's own INFO3 told us about this restart already
		return
	}
	ds.lastBootAt = bootAt
	b := model.DeviceBoot{DeviceID: id, At: bootAt, BootCount: prm.BootCount, Reason: cleanReason(prm.RestartReason)}
	if kind == checkDrop {
		b.UptimeBefore = time.Duration(ds.dropUptime) * time.Second
	}
	s.publish(ds)
	s.mu.Unlock()
	freeSlot()
	if !s.vouched(ctx, dev, read) {
		if ctx.Err() != nil {
			return // shut down during the check: nothing stored, as on a failed read
		}
		b.BootCount, b.Reason = 0, "" // the restart still counts once; nothing of a reply nobody vouched for is used
	}
	s.storeBoot(ctx, b)
}

// vouched says whether the restart check's Status 1 reply, whose reads are recorded in read, came from the stored
// device (#1671): VerifyRead passes on every transport that answered. A device stored without a MAC has nothing to
// compare (VerifyRead passes those), so its reply is not vouched for either. The check has its own timeout: over MQTT
// it listens for the topic's identity window, which the Status 1 may have used up.
func (s *Service) vouched(ctx context.Context, dev model.Device, read *transport.Trace) bool {
	if s.d.VerifyRead == nil || dev.MAC == "" {
		return false
	}
	vctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	if err := s.d.VerifyRead(vctx, dev, read); err != nil {
		if ctx.Err() == nil {
			slog.Info("health: the restart check's reply is not shown to come from the device; its BootCount and reason are not used", "device", dev.ID, "err", err)
		}
		return false
	}
	return true
}

// restartReads is the client of the restart check's Status 1: Reads, the router (the restart reason is a read like
// any other: MQTT first, #839, HTTP when MQTT cannot), or Client without one.
func (s *Service) restartReads() tasmota.Client {
	if s.d.Reads != nil {
		return s.d.Reads
	}
	return s.d.Client
}

func (s *Service) retryCheck(id model.DeviceID, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ds := s.devs[id]
	if ds == nil {
		return
	}
	if ds.checkTries++; ds.checkTries >= bootCheckTries {
		ds.check = ""
		return
	}
	ds.check, ds.checkAfter = kind, s.d.Clock.Now().Add(bootCheckRetry)
}

// wifiSamplesDue returns the hourly samples to store now (caller holds s.mu): one per device that
// reports a signal and is online, at most one per clock hour.
func (s *Service) wifiSamplesDue(now time.Time) []model.WifiSample {
	if s.d.Stability == nil {
		return nil
	}
	hour := now.Truncate(time.Hour)
	var out []model.WifiSample
	for id, ds := range s.devs {
		if !ds.hasSig || ds.h.State != model.HealthOnline || !hour.After(ds.lastSample) {
			continue
		}
		ds.lastSample = hour
		out = append(out, model.WifiSample{DeviceID: id, At: hour, DBm: ds.sigDBm})
	}
	return out
}

func (s *Service) storeWifiSamples(ctx context.Context, samples []model.WifiSample) {
	for _, w := range samples {
		if err := s.d.Stability.AppendWifiSample(ctx, w); err != nil {
			slog.Warn("health: storing a Wi-Fi sample failed", "device", w.DeviceID, "err", err)
		}
	}
}

// maxDowntimeDays bounds the day count of a Wifi.Downtime: the value comes from the device's payload, and a larger
// one is not a plausible uptime (about 274 years) while the product with 24h must stay far from overflowing time.Duration.
const maxDowntimeDays = 100000

// parseDowntime reads Tasmota's "0T00:03:41" (days T hh:mm:ss); ok is false for anything else, including a day count
// above maxDowntimeDays, hours above 23 and minutes or seconds above 59.
func parseDowntime(s string) (time.Duration, bool) {
	day, clock, found := strings.Cut(s, "T")
	if !found {
		return 0, false
	}
	d, err := strconv.Atoi(day)
	parts := strings.Split(clock, ":")
	if err != nil || len(parts) != 3 {
		return 0, false
	}
	var n [3]int
	for i, p := range parts {
		if n[i], err = strconv.Atoi(p); err != nil || n[i] < 0 {
			return 0, false
		}
	}
	if d < 0 || d > maxDowntimeDays || n[0] > 23 || n[1] > 59 || n[2] > 59 {
		return 0, false
	}
	return time.Duration(d)*24*time.Hour + time.Duration(n[0])*time.Hour + time.Duration(n[1])*time.Minute + time.Duration(n[2])*time.Second, true
}

// storeBoot stores a restart of either path (INFO3, the restart check), judged expected at its own instant (#1671). A
// BootCount step to the row before it that the time between them cannot hold is logged here, once per row: the
// verdict (stability.UnseenBetween) leaves it out on every page, and the log says why.
func (s *Service) storeBoot(ctx context.Context, b model.DeviceBoot) {
	b.Expected = s.expected(b.DeviceID, b.At)
	if last, err := s.d.Stability.ListBoots(ctx, b.DeviceID, 1); err == nil && len(last) > 0 && last[0].At.Before(b.At) {
		if unseen, ok := stability.UnseenBetween(last[0], b); !ok {
			slog.Warn("health: a BootCount step the time since the previous restart cannot hold; it is not counted as unseen restarts",
				"device", b.DeviceID, "before", last[0].BootCount, "after", b.BootCount, "unseen", unseen)
		}
	}
	if err := s.d.Stability.AppendBoot(ctx, b); err != nil {
		slog.Warn("health: storing a restart failed", "device", b.DeviceID, "err", err)
	}
}

// expected asks whether TasmoFleet itself was working on the device at the restart instant at (an update or restore
// job, a restart it asked for).
func (s *Service) expected(id model.DeviceID, at time.Time) bool {
	return s.d.Expected != nil && s.d.Expected(id, at)
}
