package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/templates"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web"
)

// setupSettings builds the settings service and the policy report. The rules
// are the ones managed on the policy page; saved rules reach the report live.
// A POLICY_RULES value that is still in the environment is imported once.
func (a *runtime) setupSettings() error {
	// Stop and Verify: the shared read ends with TasmoFleet, and nothing from another device answering at the
	// stored address is remembered (#662); the policy poller below asks the same question of its reads. Both read
	// through the router (svc.Client), so the MAC is asked that way too (VerifyRead, not VerifyAddress's HTTP).
	a.settings = settings.New(settings.Options{Devices: a.svc.Store, Client: a.svc.Client, Audit: a.svc.Audit, Stop: a.bgContext, Verify: a.svc.Prober.VerifyRead})
	rep := &policyReporter{devices: fwDevices{a.svc.Store, a.fw}, backups: a.backups, reader: a.settings, audit: a.svc.Audit, skip: a.apiOffRead, verify: a.svc.Prober.VerifyRead, log: a.log}
	a.policyLive = rep
	a.rules = newRulesService(a.svc, rep.Preview, rep.setRules)
	// The stored rules are the source of truth (#1309): the report loads them now and again before every
	// check, so a version another process stored (tasmofleet settings import) reaches the running server.
	rep.load = func(ctx context.Context) (ruleSet, error) { return storedRuleSet(ctx, a.rules) }
	rep.reloadRules(a.bgContext)
	var err error
	a.importLegacyPolicy()
	a.policy = rep
	a.fixer = &policy.Fixer{Client: a.svc.Client, Reader: a.settings, Stop: a.bgContext}
	a.templates = templates.New(templates.Options{Devices: fwDevices{a.svc.Store, a.fw}, Client: a.svc.Client, Backups: a.backups, Settings: a.settings,
		Health: func(id model.DeviceID) model.Health {
			if a.tracker == nil {
				return model.Health{}
			}
			return a.tracker.Get(id)
		}, Skip: a.apiOffRead, Log: a.log})
	if a.livePause, err = sysconfig.NewLivePause(a.bgContext, a.svc.Store, a.svc.Audit); err != nil {
		return err
	}
	a.startPolicyLive()
	return nil
}

// validateWant checks an expected value with the validator of the setting it
// names; commands outside the curated list (SetOptions) are checked by the
// rule parser only.
func validateWant(command, want string) error {
	if f, ok := settings.Lookup(command); ok && f.Validate != nil {
		return f.Validate(want)
	}
	if settings.SetOptionParam(command) {
		return settings.ValidateSetOptionParam(command, want)
	}
	return nil
}

// settingsDep avoids a typed-nil interface in web.Deps.
func (a *runtime) settingsDep() web.SettingsService {
	if a.settings == nil {
		return nil
	}
	return a.settings
}

type deviceLister interface {
	ListDevices(ctx context.Context) ([]model.Device, error)
}

type keyReader interface {
	ReadKeys(ctx context.Context, id model.DeviceID, keys []string) (map[string]string, error)
}

// policyReporter builds the policy view. Live values are primary: they come
// from the hourly poller (policyPoller), from MQTT stat messages and from the
// on-demand check, and each carries the time it was read. A backup value is
// only a fallback for a setting that has no live value, and is labelled with
// the backup's date.
//
// The on-demand check is rate limited: one run at a time, at least liveGap
// between runs, and a device is not read again within liveDeviceCooldown of a read that delivered a value
// for every setting its rules judge (see cooldownAnchor): a read of some other setting (an MQTT stat, the
// Make compliant verify, a read that failed half way) neither holds a check back nor pushes it back (#989).
// Requests over the limit get the cached values and a notice, never a refusal.
type policyReporter struct {
	rmu     sync.RWMutex // guards rules and loaded, which the policy editor and reloadRules replace live
	rules   []policy.Rule
	load    func(context.Context) (ruleSet, error) // the stored rules (nil: the rules are only the ones set here)
	loaded  *int64                                 // the stored version rules came from through load; nil: none yet
	log     *slog.Logger                           // optional
	devices deviceLister
	backups backup.Service
	reader  keyReader
	audit   audit.Recorder // optional
	now     func() time.Time
	// skip says the on-demand check leaves a device alone: its HTTP API is off and nothing else reads it (#659); nil reads all.
	skip func(model.DeviceID) bool

	// verify (may be nil) says whether the device that answered is the stored one; a read of another device is
	// not cached (#662).
	verify func(ctx context.Context, d model.Device, read *transport.Trace) error

	vals liveStore

	mu      sync.Mutex // held for a whole on-demand run (single flight)
	lastRun time.Time
}

const (
	liveParallel       = 4
	liveTimeout        = 30 * time.Second
	liveGap            = time.Minute
	liveDeviceCooldown = web.LiveDeviceCooldown // the pages name it, so it is defined there
)

func (p *policyReporter) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *policyReporter) currentRules() []policy.Rule {
	p.rmu.RLock()
	defer p.rmu.RUnlock()
	return p.rules
}

// setRules replaces the rules the report checks (live reload).
func (p *policyReporter) setRules(rules []policy.Rule) {
	p.rmu.Lock()
	p.rules = rules
	p.rmu.Unlock()
}

// ruleSet is the managed rules as the report judges them: the valid rules of the newest stored version.
type ruleSet struct {
	version int64
	rules   []policy.Rule
	ignored error // rules left out because they no longer validate; the valid ones still apply
}

// storedRuleSet reads the newest stored version. Rules that were valid when saved can only fail here after a
// code change (or came from an older, laxer import): they are left out and named in ignored, the valid ones
// still apply, so one bad rule never makes the whole fleet look compliant. A store error is an error, not an
// empty set. (Not Rules.Active: it reports a store error and a version without a valid rule the same way.)
func storedRuleSet(ctx context.Context, r *sysconfig.Rules) (ruleSet, error) {
	st, err := r.State(ctx)
	if err != nil {
		return ruleSet{}, err
	}
	set := ruleSet{version: st.VersionID}
	if len(st.Specs) == 0 {
		return set, nil
	}
	rules, _, bad := r.ValidRules(st.Specs)
	set.rules = rules
	if len(bad) > 0 {
		msgs := make([]string, len(bad))
		for i, b := range bad {
			msgs[i] = b.Error()
		}
		set.ignored = errors.New("stored rules left out: " + strings.Join(msgs, "; "))
	}
	return set, nil
}

// reloadRules makes the report judge the newest stored version. The policy editor pushes its saves through
// setRules at once, but another process (tasmofleet settings import runs in the CLI, which has no way to reach
// the server) stores a version the running server would otherwise never see: Run now then read the devices and
// judged the cooldown with the old rules, and the page, which lists the stored ones, showed rules that had no
// outcome (#1309). It runs before every report and every poller tick; a version it already holds costs one
// history read and one validation of its rules. On a store error the rules in use stay: an error must not empty the rule set.
// A save made through the editor while a reload is reading can be overwritten here with the older version once;
// the next call sees the newer version and replaces it again.
func (p *policyReporter) reloadRules(ctx context.Context) {
	if p.load == nil {
		return
	}
	set, err := p.load(ctx)
	p.rmu.Lock()
	defer p.rmu.Unlock()
	if err != nil {
		switch {
		case ctx.Err() != nil:
		case p.loaded == nil: // nothing was ever loaded: no rule applies until the store answers
			p.logger().Error("policy rules not loaded, none apply until the store answers", "err", err)
		default:
			p.logger().Warn("policy rules not reloaded, the last loaded ones stay in use", "err", err)
		}
		return
	}
	if p.loaded != nil && *p.loaded == set.version {
		return
	}
	p.rules, p.loaded = set.rules, &set.version
	if set.ignored != nil {
		p.logger().Error("stored policy rules partly ignored", "version", set.version, "err", set.ignored)
	}
}

func (p *policyReporter) logger() *slog.Logger {
	if p.log != nil {
		return p.log
	}
	return slog.Default()
}

// ruleCommands lists the distinct commands of the enabled rules that can be
// read live. A disabled rule judges nothing, so it must not cost device reads.
func ruleCommands(rules []policy.Rule) []string {
	var cmds []string
	seen := map[string]bool{}
	for _, r := range rules {
		if !r.Disabled && !seen[r.Command] && settings.LiveReadable(r.Command) {
			seen[r.Command] = true
			cmds = append(cmds, r.Command)
		}
	}
	return cmds
}

// values merges, per device and setting, the live value (preferred) with the
// newest decoded backup (fallback). It never talks to a device.
func (p *policyReporter) values(ctx context.Context, devs []model.Device, rules []policy.Rule) (map[model.DeviceID]map[string]string, map[model.DeviceID]map[string]web.ValueSource) {
	vals := map[model.DeviceID]map[string]string{}
	prov := map[model.DeviceID]map[string]web.ValueSource{}
	for _, d := range devs {
		v, pv := map[string]string{}, map[string]web.ValueSource{}
		if policy.LimitedFirmware(d.Identity.Variant) { // answers none of the rules (#558): no old value judges it
			vals[d.ID], prov[d.ID] = v, pv
			continue
		}
		live := p.vals.get(d.ID)
		var backupVals map[string]string
		var backupAt time.Time
		backupLoaded := false
		for _, r := range rules {
			key := strings.ToLower(r.Command)
			if _, done := v[key]; done {
				continue
			}
			if lv, ok := live[r.Command]; ok {
				v[key], pv[key] = lv.value, web.ValueSource{Kind: "live", At: lv.at}
				continue
			}
			if !backupLoaded {
				backupVals, backupAt = p.fromBackup(ctx, d.ID)
				backupLoaded = true
			}
			if bv, ok := backupVals[r.Command]; ok {
				v[key], pv[key] = bv, web.ValueSource{Kind: "backup", At: backupAt}
			}
		}
		vals[d.ID], prov[d.ID] = v, pv
	}
	return vals, prov
}

// Preview says what rules would flag, judged from cached live values and the
// newest decoded backups. It never talks to a device.
func (p *policyReporter) Preview(ctx context.Context, rules []policy.Rule) (sysconfig.PreviewResult, error) {
	devs, err := p.devices.ListDevices(ctx)
	if err != nil {
		return sysconfig.PreviewResult{}, err
	}
	values, _ := p.values(ctx, devs, rules)
	res := sysconfig.PreviewResult{Devices: len(devs), Rules: make([]sysconfig.RulePreview, len(rules))}
	for _, d := range devs {
		if len(values[d.ID]) == 0 {
			res.NoData++
		}
	}
	// One check with precedence: a rule is counted only for the devices where
	// it is the one evaluated, exactly as the policy page reports them.
	for _, f := range policy.Check(rules, devs, values) {
		if f.Unknown {
			res.Rules[f.RuleIndex].Unknown++
		} else {
			res.Rules[f.RuleIndex].Flagged++
		}
	}
	res.Conflicts = policy.Conflicts(rules, devs)
	return res, nil
}

func (p *policyReporter) Report(ctx context.Context, actor string, live bool) (web.PolicyReport, error) {
	devs, err := p.devices.ListDevices(ctx)
	if err != nil {
		return web.PolicyReport{}, err
	}
	p.reloadRules(ctx) // refresh and evaluate below judge the version the page lists
	throttled := false
	var held map[model.DeviceID]time.Time
	if live {
		throttled, held = p.refresh(ctx, actor, devs)
	}
	rep := p.evaluate(ctx, devs, p.currentRules())
	rep.LiveThrottled = throttled
	rep.Cooldown = held
	return rep, nil
}

// Evaluate judges the given rules (a draft the rule page is editing) from the
// cached live values and the newest backups. It never reads a device and never
// starts a refresh.
func (p *policyReporter) Evaluate(ctx context.Context, rules []policy.Rule) (web.PolicyReport, error) {
	devs, err := p.devices.ListDevices(ctx)
	if err != nil {
		return web.PolicyReport{}, err
	}
	return p.evaluate(ctx, devs, rules), nil
}

// evaluate is the one evaluation behind Report and Evaluate: the findings are
// the Deviate and Unknown outcomes of the same policy.Outcomes pass.
func (p *policyReporter) evaluate(ctx context.Context, devs []model.Device, rules []policy.Rule) web.PolicyReport {
	values, prov := p.values(ctx, devs, rules)
	notLive := map[string]bool{}
	for _, r := range rules {
		if !settings.LiveReadable(r.Command) {
			notLive[strings.ToLower(r.Command)] = true
		}
	}
	outcomes := policy.Outcomes(rules, devs, values)
	return web.PolicyReport{
		Rules: rules, Devices: devs, Findings: policy.Check(rules, devs, values),
		Provenance: prov, NotLive: notLive, Values: values, Outcomes: outcomes,
		HasBackup: p.hasBackup(ctx, outcomes),
	}
}

// hasBackup says, for the devices with an Unknown outcome, whether they have a stored backup of any kind.
// fromBackup cannot say it: it returns nothing both for "no backup" and for "the newest decoded backup does not
// hold this key", and it ignores dump and snapshot backups. The rule page needs the difference (#1240). The
// second List per such device is deliberate: it keeps values/fromBackup as they are.
func (p *policyReporter) hasBackup(ctx context.Context, outcomes []policy.Outcome) map[model.DeviceID]bool {
	have := map[model.DeviceID]bool{}
	seen := map[model.DeviceID]bool{}
	for _, o := range outcomes {
		if o.Kind != policy.OutcomeUnknown || seen[o.DeviceID] {
			continue
		}
		seen[o.DeviceID] = true
		if list, err := p.backups.List(ctx, o.DeviceID); err == nil && len(list) > 0 {
			have[o.DeviceID] = true // a failed List leaves it false: "no backup yet", as fromBackup treats it
		}
	}
	return have
}

// ReadValue reads one setting of one device so a rule can start from it ("Copy
// from a device"). A command that must not be sent is refused first, without
// touching the device. A live read is preferred; when the device does not
// answer, a command the decoded backups know falls back to the newest backup.
// The value is refused when it holds credentials or cannot be an expected
// value. Nothing goes into the live cache (the poller's semantics stay), and
// the audit entry names the device and command, never the value.
func (p *policyReporter) ReadValue(ctx context.Context, actor string, id model.DeviceID, command string) (string, web.ValueSource, error) {
	if err := policy.ReadProblem(command); err != nil {
		return "", web.ValueSource{}, &web.ValueRefusedError{Reason: err.Error()}
	}
	if !settings.Queryable(command) {
		return "", web.ValueSource{}, &web.ValueRefusedError{Reason: "this command cannot be read without side effects"}
	}
	if devs, err := p.devices.ListDevices(ctx); err == nil {
		i := slices.IndexFunc(devs, func(d model.Device) bool { return d.ID == id })
		switch {
		case i < 0:
			return "", web.ValueSource{}, &web.ValueRefusedError{Reason: "unknown device"}
		case policy.LimitedFirmware(devs[i].Identity.Variant):
			return "", web.ValueSource{}, &web.ValueRefusedError{Reason: "the device " + policy.FirmwareNote(devs[i]) + ", which does not know this command; try again once it runs regular firmware (TasmoFleet checks about once an hour)"}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	got, readErr := p.reader.ReadKeys(cctx, id, []string{command})
	value, src, ok := got[command], web.ValueSource{Kind: "live", At: p.clock()}, false
	if _, ok = got[command]; !ok && policy.BackupReadable(command) {
		bv, at := p.fromBackup(ctx, id)
		if value, ok = bv[command]; ok {
			src = web.ValueSource{Kind: "backup", At: at}
		}
	}
	if !ok {
		p.auditCopy(ctx, actor, id, command, "no value")
		if readErr != nil {
			return "", web.ValueSource{}, fmt.Errorf("the device did not answer: %w", readErr)
		}
		return "", web.ValueSource{}, errors.New("the device did not report this setting")
	}
	reason := ""
	switch {
	case strings.Contains(value, "***"): // the redaction marker of settings.RedactURLCredentials
		reason = "the value contains credentials; enter it by hand"
	case !policy.ValidWant(value), validateWant(command, value) != nil:
		reason = "this value cannot be an expected value"
	}
	if reason != "" {
		p.auditCopy(ctx, actor, id, command, "refused: "+reason)
		return "", web.ValueSource{}, &web.ValueRefusedError{Reason: reason}
	}
	p.auditCopy(ctx, actor, id, command, "ok")
	return value, src, nil
}

func (p *policyReporter) auditCopy(ctx context.Context, actor string, id model.DeviceID, command, result string) {
	if p.audit == nil {
		return
	}
	detail, _ := json.Marshal(map[string]any{"device": int64(id), "command": command}) // a plain map always encodes
	p.audit.Record(ctx, model.AuditEvent{Actor: actor, Action: "policy.copy", Target: "device:" + strconv.FormatInt(int64(id), 10), Detail: string(detail), Result: result})
}

// fromBackup returns the policy values of the newest decoded backup and its date. A copy an older decoder made
// (backup.DecodedByOlder) is passed over: its values may be wrong, and they become findings and expected values.
func (p *policyReporter) fromBackup(ctx context.Context, id model.DeviceID) (map[string]string, time.Time) {
	list, err := p.backups.List(ctx, id)
	if err != nil {
		return nil, time.Time{}
	}
	var newest *model.Backup
	for i := range list {
		if list[i].Kind == model.BackupDecoded && !backup.DecodedByOlder(list[i]) && (newest == nil || list[i].TakenAt.After(newest.TakenAt)) {
			newest = &list[i]
		}
	}
	if newest == nil {
		return nil, time.Time{}
	}
	data, _, err := p.backups.Open(ctx, newest.ID)
	if err != nil {
		return nil, time.Time{} // an unreadable backup means "unknown", not a failed page
	}
	return policy.ValuesFromDecoded(data), newest.TakenAt
}

// refresh is the on-demand live check. It reports whether the rate limit stopped fresh reads, and which devices
// the per-device cooldown held back, each with the time its next read is possible.
func (p *policyReporter) refresh(ctx context.Context, actor string, devs []model.Device) (bool, map[model.DeviceID]time.Time) {
	if !p.mu.TryLock() { // single flight: wait for the run in progress, then use what it read
		p.mu.Lock()
		defer p.mu.Unlock()
		return true, nil
	}
	defer p.mu.Unlock()
	t := p.clock()
	throttled := !p.lastRun.IsZero() && t.Sub(p.lastRun) < liveGap
	var fresh []model.Device
	var held map[model.DeviceID]time.Time
	if !throttled {
		rules := p.currentRules() // one snapshot: the editor replaces the rules live
		for _, d := range devs {
			if p.skip != nil && p.skip(d.ID) {
				continue
			}
			at := p.cooldownAnchor(d, rules)
			if at.IsZero() || t.Sub(at) >= liveDeviceCooldown {
				fresh = append(fresh, d)
				continue
			}
			if !policy.LimitedFirmware(d.Identity.Variant) { // never judged, nothing is sent to it: nothing to say
				if held == nil {
					held = map[model.DeviceID]time.Time{}
				}
				held[d.ID] = at.Add(liveDeviceCooldown)
			}
		}
	}
	if len(fresh) > 0 {
		p.lastRun = t
		p.readMany(ctx, fresh, liveParallel)
	}
	if p.audit != nil {
		detail, _ := json.Marshal(map[string]any{"devices_read": len(fresh), "throttled": throttled}) // a plain map always encodes
		p.audit.Record(ctx, model.AuditEvent{Actor: actor, Action: "policy.live", Target: "fleet", Detail: string(detail)})
	}
	return throttled, held
}

// cooldownAnchor is the time the per-device cooldown counts from: the OLDEST live read among the settings the
// device's rules judge, and zero (read now) when one of them has no live value. So only a read that delivered
// every judged setting holds the next check back, and a read of a single setting moves only that setting, never
// the minimum (#989). Which settings are judged is policy.Outcomes' call (scope, family, exception, shadowing,
// disabled), and each is looked up under the rule's own spelling, as values() does. A device no rule judges
// keeps the old anchor, its newest read of any setting.
func (p *policyReporter) cooldownAnchor(d model.Device, rules []policy.Rule) time.Time {
	live := p.vals.get(d.ID)
	var oldest time.Time
	judged := false
	for _, o := range policy.Outcomes(rules, []model.Device{d}, nil) { // no values: a judged pair is Unknown here
		if o.Kind != policy.OutcomeUnknown {
			continue // excepted or shadowed: not judged on this device
		}
		cmd := rules[o.RuleIndex].Command
		if !settings.LiveReadable(cmd) {
			continue // never read live (backup only): its missing value must not keep the device "unread"
		}
		judged = true
		lv, ok := live[cmd]
		if !ok {
			return time.Time{}
		}
		if oldest.IsZero() || lv.at.Before(oldest) {
			oldest = lv.at
		}
	}
	if !judged {
		return p.vals.newest(d.ID)
	}
	return oldest
}

// readMany reads the rule settings of the devices, parallel at a time.
func (p *policyReporter) readMany(ctx context.Context, devs []model.Device, parallel int) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallel)
	for _, d := range devs {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			p.readDevice(ctx, d)
		}()
	}
	wg.Wait()
}

// readDevice reads the rule settings of one device with side-effect-free
// queries and stores what it got. A dead device keeps what it answered; the
// rest stays as it was. A device on safeboot or minimal firmware knows none of
// the commands (#558): nothing is sent, it is not judged, and false makes the
// poller look at it again soon, so it is read as soon as it reports regular
// firmware.
func (p *policyReporter) readDevice(ctx context.Context, d model.Device) bool {
	if policy.LimitedFirmware(d.Identity.Variant) {
		return false
	}
	id := d.ID
	cmds := ruleCommands(p.currentRules())
	if pin, _ := transport.PathFrom(ctx); pin == transport.MQTT {
		// a refresh pinned to MQTT (#676) leaves out what the router keeps HTTP first while HTTP works: a read the
		// channel cannot match (State, whose reply holds no "State" key, so no value either way) would only time out,
		// and one it counts as a write (PulseTime1, Mem1: not cmdpolicy.ReportsOnly) needs the strict write
		// conditions there. Either would fail the policy part and with it the template part; the policy poller,
		// under the same gate, keeps reading them unpinned.
		cmds = slices.DeleteFunc(cmds, func(c string) bool {
			return transport.MQTTCannotMatch(c) || transport.CommandAction(c) != transport.ActCommands
		})
	}
	if len(cmds) == 0 {
		return true
	}
	cctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	rctx, read := transport.WithTrace(cctx)
	v, err := p.reader.ReadKeys(rctx, id, cmds)
	if p.verify != nil && len(v) > 0 {
		// the same rule as ReadNet's; asked after the reads, which it covers, over the transports they used (#810).
		// Its own variable: a read that failed half way stays a failure (false: read again soon) when the device then
		// shows its MAC.
		if verr := p.verify(cctx, d, read); verr != nil {
			return false
		}
	}
	if len(v) > 0 {
		p.vals.put(id, v, p.clock())
	}
	return err == nil
}

// liveStore caches the last live value of every setting with its read time.
type liveStore struct {
	mu sync.Mutex
	m  map[model.DeviceID]map[string]liveVal
}

type liveVal struct {
	value string
	at    time.Time
}

func (s *liveStore) put(id model.DeviceID, vals map[string]string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[model.DeviceID]map[string]liveVal{}
	}
	if s.m[id] == nil {
		s.m[id] = map[string]liveVal{}
	}
	for k, v := range vals {
		s.m[id][k] = liveVal{v, at}
	}
}

func (s *liveStore) get(id model.DeviceID) map[string]liveVal {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]liveVal, len(s.m[id]))
	for k, v := range s.m[id] {
		out[k] = v
	}
	return out
}

// newest is the time of the most recent read of any setting of the device.
func (s *liveStore) newest(id model.DeviceID) time.Time {
	var t time.Time
	for _, v := range s.get(id) {
		if v.at.After(t) {
			t = v.at
		}
	}
	return t
}

// importLegacyPolicy imports POLICY_RULES (inline JSON or a file path) from
// the environment as the first managed version, if no rules were ever saved.
// The variable is not read after that.
func (a *runtime) importLegacyPolicy() {
	raw := strings.TrimSpace(a.svc.Sys.LegacyPolicyRules())
	if raw == "" {
		return
	}
	ctx := a.bgContext
	if has, err := a.rules.HasVersions(ctx); err != nil || has {
		a.log.Warn("ignoring TASMOFLEET_POLICY_RULES: managed rules exist; remove it from the container configuration", "err", err)
		return
	}
	if !strings.HasPrefix(raw, "[") {
		b, err := os.ReadFile(raw) //nolint:gosec // G304: the path is operator configuration (a legacy variable), not request input
		if err != nil {
			a.log.Error("TASMOFLEET_POLICY_RULES not imported: cannot read the file", "err", err)
			return
		}
		raw = string(b)
	}
	if _, err := a.rules.ImportLegacy(ctx, "env-import", []byte(raw), a.svc.Audit); err != nil {
		a.log.Error("TASMOFLEET_POLICY_RULES not imported", "err", err)
		return
	}
	a.log.Warn("imported the policy rules from TASMOFLEET_POLICY_RULES as the managed rules; remove it from the container configuration")
}

// newRulesService builds the managed policy rules over the shared services; the
// server adds the live preview and the live push, the CLI needs neither.
func newRulesService(svc *Services, preview func(context.Context, []policy.Rule) (sysconfig.PreviewResult, error), onChange func([]policy.Rule)) *sysconfig.Rules {
	return sysconfig.NewRules(sysconfig.RulesOptions{
		Store: svc.Store, Audit: svc.Audit, Queryable: settings.Queryable, ValidateWant: validateWant,
		Preview: preview, OnChange: onChange,
	})
}
