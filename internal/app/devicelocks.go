package app

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web"
)

// Device write exclusion (docs/security/restore.md, L5). Protocol for every
// writer: take the device lock, then make sure no OTA job is active for the
// device, then write, then release. OTA Submit takes the locks of all its
// devices while it creates the jobs; from then on the active job itself
// excludes the others (restore checks ActiveJobs, console/settings check
// below). So restore, console/power, settings and OTA never overlap.
type deviceGuard struct {
	locks *devlock.Locks
	jobs  store.JobStore
	// holds is the set of devices on which a typed firmware command has just started an update (#347); nil
	// holds nothing. Update starts are refused for those until they have restarted.
	holds *devlock.FirmwareHolds
	// tryOnly: never wait for the background read (acquire), refuse at once. For what TasmoFleet starts on its
	// own (backupGuard: a scheduled backup, the background read itself, the HTTP probe a device page asks for
	// while it renders): only a person's operation waits (#670).
	tryOnly bool
}

// activeStates are the job states that keep the person's writers (console, power, settings) off a device. A
// scheduled job is not among them: the device stays usable until the update starts (#603), and the start
// check (startCheck) takes the device lock first.
var activeStates = []model.JobState{
	model.JobQueued, model.JobPreflight, model.JobBackup, model.JobSetOtaURL, model.JobSafebootSwitch, model.JobSafebootRecover, model.JobUpgradeIssued,
	model.JobAwaitReboot, model.JobVerify, model.JobRestoreOtaURL, model.JobApplying,
}

// The lock owners of TasmoFleet's own background work on a device: backgroundRead is the reader that keeps the
// stored broker host and identity current (brokerhost.go), backgroundData its check before the data read and
// backgroundProbe the check before an HTTP probe (both take the lock and give it back at once).
// backgroundGrace is how long a person's operation waits for them instead of being refused.
// Why: the read is not the person's competitor but a short background visit, and it started without their
// knowing. Measured (#1441): the broker read takes about 2.0 s and the identity read about 3.0 s (the checks that
// hear every reply wait a fixed identityWindow of 1.5 s), so a visit that held one lock across both kept the
// device about 5.1 s (up to 7.0 s), longer than the grace, and a bulk command that arrived early in a visit was
// refused. The reader therefore takes the lock separately for each read (readLocked), so each hold is one of
// them, under the grace. A refusal "Another operation on this device is running (broker read)" asks them to retry
// something they did not start, and a bulk run or an update loses that device (or all of them) for it. The lock is
// free between the reads (the data check takes it again at once, a database query long), and a person who waits
// polls every 25 ms: they get the device in the first gap. Every other holder is an operation somebody chose, which
// can run for minutes: it still refuses at once.
const (
	backgroundRead  = "broker read"
	backgroundData  = "data read"
	backgroundProbe = "http probe"
)

var backgroundGrace = 5 * time.Second

// waitingHolder names what keeps the background work off a device: a person's operation that waits for it.
const waitingHolder = "operation waiting"

// backgroundHolder says whether holder is TasmoFleet's own background work on the device.
func backgroundHolder(holder string) bool {
	return holder == backgroundRead || holder == backgroundData || holder == backgroundProbe
}

// acquire is TryAcquire for a person's operation: it waits up to backgroundGrace for the background
// work to let go of the device, never for any other holder (and never with tryOnly).
func (g deviceGuard) acquire(ctx context.Context, id model.DeviceID, owner string) (release func(), holder string, ok bool) {
	if g.tryOnly && backgroundHolder(owner) && g.locks.Waiting(id) {
		// A person waits for the device, which the background work held a moment ago (the reader lets go between its
		// two reads, #1441): they poll every 25 ms and would never find the lock free for the instant the reader
		// takes it again, so the reader stays off and asks again later.
		return nil, waitingHolder, false
	}
	if !g.tryOnly {
		// Registered before the first try, so the reader cannot take the lock again between a failed try and the
		// registration (#1441).
		done := g.locks.Wait(id)
		defer done()
	}
	release, holder, ok = g.locks.TryAcquire(id, owner)
	if ok || g.tryOnly || !backgroundHolder(holder) {
		return release, holder, ok
	}
	deadline := time.NewTimer(backgroundGrace)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, holder, false
		case <-deadline.C:
			return nil, holder, false
		case <-tick.C:
			if release, holder, ok = g.locks.TryAcquire(id, owner); ok || !backgroundHolder(holder) {
				return release, holder, ok
			}
		}
	}
}

// enter takes the device lock for owner and refuses while an OTA job is
// active for the device. The caller must call the returned release.
func (g deviceGuard) enter(ctx context.Context, id model.DeviceID, owner string) (func(), error) {
	release, holder, ok := g.acquire(ctx, id, owner)
	if !ok {
		return nil, devlock.BusyError{Holder: holder}
	}
	jobs, err := g.jobs.ListJobs(ctx, store.JobFilter{DeviceID: id, States: activeStates, Limit: 1})
	if err != nil {
		release()
		return nil, err
	}
	if len(jobs) > 0 {
		release()
		if jobs[0].IsPolicy() {
			return nil, devlock.BusyError{Holder: "policy"}
		}
		if jobs[0].IsCommand() {
			return nil, devlock.BusyError{Holder: "command"}
		}
		if jobs[0].IsBackup() {
			return nil, devlock.BusyError{Holder: "backup"}
		}
		if jobs[0].IsTemplate() {
			return nil, devlock.BusyError{Holder: "template"}
		}
		return nil, devlock.BusyError{Holder: "ota"}
	}
	return release, nil
}

// lockedDeviceCmd serialises console commands and power toggles with the
// other writers.
type lockedDeviceCmd struct {
	web.DeviceCmd
	g deviceGuard
}

func (l lockedDeviceCmd) Power(ctx context.Context, actor string, id model.DeviceID, relay int, action string) (string, error) {
	release, err := l.g.enter(ctx, id, "power")
	if err != nil {
		return "", err
	}
	defer release()
	return l.DeviceCmd.Power(ctx, actor, id, relay, action)
}

func (l lockedDeviceCmd) Run(ctx context.Context, p model.Principal, id model.DeviceID, cmd string) (json.RawMessage, error) {
	release, err := l.g.enter(ctx, id, "console")
	if err != nil {
		if p.Role >= model.RoleAdmin && cmdpolicy.StartsFirmware(cmd) && busyBy(err, "ota") { // an operator may not send it at all: keep the generic text
			return nil, cmdpolicy.ErrUpdateJob // the same decision as the console page: say why, not just "busy"
		}
		return nil, err
	}
	defer release()
	return l.DeviceCmd.Run(ctx, p, id, cmd)
}

// busyBy reports whether err says the device is held by holder.
func busyBy(err error, holder string) bool {
	var b devlock.BusyError
	return errors.As(err, &b) && b.Holder == holder
}

// lockedSettings serialises settings writes; reads are not locked.
type lockedSettings struct {
	web.SettingsService
	g deviceGuard
	// onBroker is told of a device whose MqttHost or MqttPort was set (#598); nil: nobody.
	onBroker func(model.DeviceID)
}

func (l lockedSettings) Apply(ctx context.Context, actor string, id model.DeviceID, changes map[string]string) ([]settings.Result, error) {
	release, err := l.g.enter(ctx, id, "settings")
	if err != nil {
		return nil, err
	}
	defer release()
	res, err := l.SettingsService.Apply(ctx, actor, id, changes)
	if l.onBroker != nil {
		for _, r := range res {
			if r.OK() && (r.Key == "MqttHost" || r.Key == "MqttPort") {
				l.onBroker(id)
				break
			}
		}
	}
	return res, err
}

func (l lockedSettings) Save(ctx context.Context, actor string, id model.DeviceID, saveData string) (settings.Result, error) {
	release, err := l.g.enter(ctx, id, "settings")
	if err != nil {
		return settings.Result{}, err
	}
	defer release()
	return l.SettingsService.Save(ctx, actor, id, saveData)
}

// lockedOTA holds the locks of all requested devices while the batch is
// created, so a restore or settings write cannot start in between; the
// active jobs exclude them afterwards.
type lockedOTA struct {
	web.OTA
	g deviceGuard
}

// Preview marks a device that a typed firmware command holds as refused, with the reason, so the person
// sees it before confirming; Submit refuses it too.
func (l lockedOTA) Preview(ctx context.Context, reqs []ota.Request) ([]ota.PreviewItem, error) {
	items, err := l.OTA.Preview(ctx, reqs)
	if err != nil || l.g.holds == nil {
		return items, err
	}
	ids := make([]model.DeviceID, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.DeviceID)
	}
	reasons := l.g.heldReasons(ids)
	for i, it := range items {
		if r, ok := reasons[it.DeviceID]; ok {
			items[i].Decision, items[i].Reason = "refuse", r
			items[i].BuildChoice, items[i].LanguageChoice, items[i].VariantChoice = false, false, false // a choice cannot lift this refusal
		}
	}
	return items, nil
}

func (l lockedOTA) Submit(ctx context.Context, actor string, reqs []ota.Request) (model.BatchID, error) {
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	seen := map[model.DeviceID]bool{}
	for _, r := range reqs {
		if seen[r.DeviceID] {
			continue // the engine refuses duplicates itself
		}
		seen[r.DeviceID] = true
		release, holder, ok := l.g.acquire(ctx, r.DeviceID, "ota")
		if !ok {
			return 0, devlock.BusyError{Holder: holder}
		}
		releases = append(releases, release)
	}
	// Checked with the locks held: a console command that holds a device records its hold before it lets go,
	// so a hold cannot appear between this check and the batch.
	ids := make([]model.DeviceID, 0, len(reqs))
	for _, r := range reqs {
		ids = append(ids, r.DeviceID)
	}
	if err := l.g.refuseHeld(ids); err != nil {
		return 0, err // like any refusal, all or nothing: the person sees which device and why
	}
	return l.OTA.Submit(ctx, actor, reqs)
}

// startCheck is ota.Options.StartCheck (#603): at the start of a scheduled update it checks what Submit
// checks for a person, the device lock and the firmware holds. It never waits for the lock (TasmoFleet starts
// this on its own, #670; the engine tries again within the window). On success the lock stays held until the
// engine calls the release, after it stored the job as queued: from then on the active job keeps the others away.
func (g deviceGuard) startCheck(ctx context.Context, id model.DeviceID) (func(), error) {
	g.tryOnly = true
	release, holder, ok := g.acquire(ctx, id, "ota")
	if !ok {
		return nil, devlock.BusyError{Holder: holder}
	}
	if reason, held := g.heldReasons([]model.DeviceID{id})[id]; held { // what refuseHeld refuses, as one sentence
		release()
		return nil, errors.New(reason)
	}
	return release, nil
}

// SubmitRetry takes the locks of the devices that would be retried (the
// selected ones, or every failed or cancelled device of the batch) while the
// retry batch is created, like Submit does.
func (l lockedOTA) SubmitRetry(ctx context.Context, actor string, batch model.BatchID, devices []model.DeviceID) (ota.RetryResult, error) {
	jobs, err := l.g.jobs.ListJobs(ctx, store.JobFilter{BatchID: batch})
	if err != nil {
		return ota.RetryResult{}, err
	}
	want := map[model.DeviceID]bool{}
	for _, d := range devices {
		want[d] = true
	}
	var retried []model.DeviceID
	for _, j := range jobs {
		if (len(want) == 0 || want[j.DeviceID]) && (j.State == model.JobFailed || j.State == model.JobCancelled) {
			retried = append(retried, j.DeviceID)
		}
	}
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	for _, j := range jobs {
		if (len(want) > 0 && !want[j.DeviceID]) || (j.State != model.JobFailed && j.State != model.JobCancelled) {
			continue // the engine refuses what is not retryable
		}
		release, holder, ok := l.g.acquire(ctx, j.DeviceID, "ota")
		if !ok {
			return ota.RetryResult{}, devlock.BusyError{Holder: holder}
		}
		releases = append(releases, release)
	}
	if err := l.g.refuseHeld(retried); err != nil { // with the locks held, like Submit
		return ota.RetryResult{}, err
	}
	return l.OTA.SubmitRetry(ctx, actor, batch, devices)
}

// lockedPolicyFix starts "Make compliant" transactions. It takes the lock of
// every device while the jobs are created, like lockedOTA; a device somebody
// else holds is left out with the holder named, the others still start.
type lockedPolicyFix struct {
	e *ota.Engine
	g deviceGuard
}

func (l lockedPolicyFix) Submit(ctx context.Context, actor string, reqs []ota.PolicyRequest) (model.BatchID, []ota.Refusal, error) {
	var releases []func()
	defer func() {
		for _, r := range releases {
			r()
		}
	}()
	var free []ota.PolicyRequest
	var skipped []ota.Refusal
	seen := map[model.DeviceID]bool{}
	for _, r := range reqs {
		if seen[r.DeviceID] {
			free = append(free, r) // the engine reports the duplicate itself
			continue
		}
		seen[r.DeviceID] = true
		release, holder, ok := l.g.acquire(ctx, r.DeviceID, "policy")
		if !ok {
			skipped = append(skipped, ota.Refusal{DeviceID: r.DeviceID, Reason: devlock.BusyError{Holder: holder}.Error()})
			continue
		}
		releases = append(releases, release)
		free = append(free, r)
	}
	if len(free) == 0 {
		return 0, skipped, ota.ErrNothingToFix
	}
	id, more, err := l.e.SubmitPolicy(ctx, actor, free)
	return id, append(skipped, more...), err
}
