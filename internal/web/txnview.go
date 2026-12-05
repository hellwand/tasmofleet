package web

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The wording and view helpers of the Updates pages (design v2, WP P4): transaction ids, titles,
// results, the short state of a device row and the "when" of a history row.

// txnLiveFormats are the whole sentences of the live region once devices have run, per kind of transaction
// (done: updates and commands, applied: a template) and per kind of trouble. The arguments are the counts in the
// order done, total, failed, cancelled, each sentence taking only the ones it names.
var txnLiveFormats = map[string]map[string]string{
	"done": {
		"plain":     "%[1]d of %[2]d done",
		"failed":    "%[1]d of %[2]d done, %[3]d failed",
		"cancelled": "%[1]d of %[2]d done, %[4]d cancelled",
		"both":      "%[1]d of %[2]d done, %[3]d failed, %[4]d cancelled",
	},
	"applied": {
		"plain":     "%[1]d of %[2]d applied",
		"failed":    "%[1]d of %[2]d applied, %[3]d failed",
		"cancelled": "%[1]d of %[2]d applied, %[4]d cancelled",
		"both":      "%[1]d of %[2]d applied, %[3]d failed, %[4]d cancelled",
	},
}

// msgLogError is the line that opens the log of a failed job, or ends the log of a job that kept an error.
func msgLogError(reason string) string { return fmt.Sprintf("Error: %s", reason) }

// txTitle names what a transaction does: "Update to Tasmota 14.3.0", "Make compliant · TelePeriod",
// "Back up 58 devices", "Send Status 5". The command is the redacted text (it may hold a secret).
func txTitle(j model.Job, devices int) string {
	switch {
	case j.IsPolicy():
		if s := policySettings(j.Commands); s != "" {
			return "Make compliant · " + s
		}
		return "Make compliant"
	case j.IsCommand():
		return txTarget(j)
	case j.IsBackup():
		return msgBackupTitle(devices)
	case j.IsTemplate():
		return msgTemplateTitle(devices)
	case j.TargetCustom != "":
		return "Update to custom firmware " + j.TargetRelease
	}
	return "Update to Tasmota " + j.TargetRelease
}

// policySettings lists the settings a "Make compliant" job changes, in the order of its commands:
// the first word of each command line ("TelePeriod 300" -> "TelePeriod").
func policySettings(commands string) string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(commands, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || seen[f[0]] {
			continue
		}
		seen[f[0]] = true
		out = append(out, f[0])
	}
	return strings.Join(out, ", ")
}

// txResult is the result badge of a transaction: Running, Succeeded, Cancelled, Failed, or what
// came of the devices when they differ ("30 succeeded · 1 failed").
func txResult(done, running, queued, failed, canceled int) (string, ui.Tone) {
	total := done + running + queued + failed + canceled
	switch {
	case running+queued > 0:
		return label("running"), ui.ToneAccent
	case done == total:
		return label(model.JobSucceeded), ui.ToneOK
	case canceled == total:
		return label(model.JobCancelled), ui.ToneNeutral
	case failed == total:
		return label(model.JobFailed), ui.ToneDanger
	}
	if failed > 0 {
		return resultCounts(done, failed, canceled), ui.ToneDanger
	}
	return resultCounts(done, failed, canceled), ui.ToneNeutral
}

// jobBadge is the short state of one device of a transaction, the word of its badge: what the
// device is doing now. The OtaUrl step is the start of the device's download, the Upgrade step
// its download and flash in one pass (Tasmota writes the image while it receives it).
func jobBadge(j model.Job) (string, ui.Tone) {
	if j.CancelRequested && !j.State.Terminal() {
		return "Cancelling", ui.ToneNeutral // a flash cannot be stopped: the job ends after this step
	}
	switch j.State {
	case model.JobScheduled:
		return "Planned", ui.ToneNeutral // waits for its start time (#603), not queued for a slot; the transaction as a whole reads "Scheduled"
	case model.JobQueued:
		return label(model.JobQueued), ui.ToneNeutral
	case model.JobPreflight:
		return "Checking", ui.ToneAccent
	case model.JobBackup:
		return "Backing up", ui.ToneAccent
	case model.JobSetOtaURL:
		return "Downloading", ui.ToneAccent
	case model.JobUpgradeIssued:
		return "Flashing", ui.ToneAccent
	case model.JobSafebootSwitch:
		return "Restarting into safeboot", ui.ToneAccent
	case model.JobSafebootRecover:
		return "Switching back", ui.ToneAccent
	case model.JobAwaitReboot:
		return "Rebooting", ui.ToneAccent
	case model.JobVerify:
		return "Verifying", ui.ToneAccent
	case model.JobRestoreOtaURL:
		return "Restoring", ui.ToneAccent
	case model.JobApplying:
		return "Applying", ui.ToneAccent
	case model.JobSucceeded:
		return "Done", ui.ToneOK
	case model.JobFailed:
		return "Failed", ui.ToneDanger
	case model.JobCancelled:
		if j.NotStarted {
			return "Not started", ui.ToneWarn // its start time passed while TasmoFleet was down (#603)
		}
		return "Cancelled", ui.ToneNeutral
	}
	return label(string(j.State)), ui.ToneNeutral
}

// changeBadge is the state of one change of a "Make compliant" device card.
func changeBadge(s model.JobState) (string, ui.Tone) {
	switch s { //nolint:exhaustive // every other state is the job at work
	case model.JobSucceeded:
		return "Applied", ui.ToneOK
	case model.JobFailed:
		return "Failed", ui.ToneDanger
	case model.JobCancelled:
		return "Cancelled", ui.ToneNeutral
	case model.JobQueued:
		return label(model.JobQueued), ui.ToneNeutral
	}
	return "Applying", ui.ToneAccent
}

// chipName is a chip family as the datasheets write it: "ESP8266", "ESP32", "ESP32-C3".
func chipName(f model.ChipFamily) string {
	s := strings.ToUpper(string(f))
	if rest, ok := strings.CutPrefix(s, "ESP32"); ok && rest != "" {
		return "ESP32-" + rest
	}
	return s
}

// updatePerDevice is the time one device's update typically takes on a LAN (preflight, backup,
// download and flash, reboot, verify). It is for the estimate on the update pages only; the
// state machine's timeouts are the limits.
const updatePerDevice = time.Minute

// updateEstimate is how long n devices take when parallel of them update at a time: one round per
// parallel devices, worded in whole minutes ("6 min").
func updateEstimate(n, parallel int) string {
	if n <= 0 {
		return "–"
	}
	if parallel < 1 {
		parallel = 1
	}
	rounds := (n + parallel - 1) / parallel
	return strconv.Itoa(int((time.Duration(rounds) * updatePerDevice).Minutes())) + " min"
}

// chipNameOf is chipName for a family held as text (the picker's quick selection).
func chipNameOf(f string) string { return chipName(model.ChipFamily(f)) }

// healthDot is the colour of a device's status dot in the update picker.
func healthDot(s model.HealthState) ui.Tone {
	switch s {
	case model.HealthOnline:
		return ui.ToneOK
	case model.HealthOffline, model.HealthAuthFailed:
		return ui.ToneDanger
	case model.HealthStale:
		return ui.ToneWarn
	case model.HealthUnknown:
	}
	return ui.ToneNeutral
}

// upstreamFile is the upstream file the release would install on a device as it runs now, ""
// when that cannot be said (unknown identity, an upload). The preview decides for real.
func upstreamFile(id model.Identity, release string) string {
	if release == "" || strings.HasPrefix(release, customReleasePrefix) || id.Family == model.ChipUnknown {
		return ""
	}
	sel, err := fwselect.Select(id, fwselect.Choice{Release: release, Policy: model.PolicyReinstall})
	if err != nil {
		return ""
	}
	return sel.Filename
}

// releaseOptions are the release cards of the new update: the newest two upstream releases ("Latest"
// on the first, with the release date), every upload, and the older releases apart (folded). A built image is labelled
// with its profile (#897). Every image card carries its chip family (data-image-family), which select.js compares with
// the checked devices (C3).
func releaseOptions(rels []firmware.Release, uploads []firmware.CustomImage, chosen string) (cards, older []ui.Option) {
	for i, rel := range rels {
		o := ui.Option{Value: rel.Version, Label: "Tasmota " + rel.Version, Checked: rel.Version == chosen}
		lead := ""
		if i == 0 {
			lead = "Latest"
		}
		if rel.Published.IsZero() {
			o.Text = lead
		} else {
			if lead != "" {
				lead += " · "
			}
			o.TextStamp = ui.Stamped{Lead: lead, At: rel.Published, Stamp: ui.StampDate}
		}
		if i < 2 || o.Checked {
			cards = append(cards, o)
		} else {
			older = append(older, o)
		}
	}
	for _, img := range uploads {
		v := customReleasePrefix + img.Artifact.Custom
		o := ui.Option{Value: v, Label: "Custom firmware " + img.Artifact.Release, Checked: v == chosen,
			TextStamp: ui.Stamped{Lead: img.Label + " · uploaded ", At: img.UploadedAt, Stamp: ui.StampDate},
			Attrs:     templ.Attributes{"data-image-family": string(img.Artifact.Family)}}
		if img.BuildID != 0 {
			o.Label = fmt.Sprintf("Built: %s (%s)", img.ProfileName, img.Artifact.Release)
			if img.Development {
				// A build of the newest commit: its own label, and never checked unless the person came from its
				// build page (chosen), like every other image (C11).
				o.Label = fmt.Sprintf("Built (development): %s (%s)", img.ProfileName, img.Artifact.Release)
			}
			o.TextStamp.Lead = img.Label + " · built "
		}
		cards = append(cards, o)
	}
	return cards, older
}

// linkedFirst moves the card of the newest build of each profile in linked (the profiles the preselected devices run,
// #897) to the front of the image cards; the rest keep their newest-first order. It only orders the cards, it never
// checks one (C11).
func linkedFirst(cards []ui.Option, uploads []firmware.CustomImage, linked map[model.BuildProfileID]bool) []ui.Option {
	lead := map[string]bool{}
	seen := map[model.BuildProfileID]bool{}
	for _, img := range uploads { // newest first, so the first image of a profile is its newest build
		if img.ProfileID != 0 && linked[img.ProfileID] && !seen[img.ProfileID] {
			seen[img.ProfileID] = true
			lead[customReleasePrefix+img.Artifact.Custom] = true
		}
	}
	if len(lead) == 0 {
		return cards
	}
	var plain, first, rest []ui.Option
	for _, c := range cards {
		switch {
		case !strings.HasPrefix(c.Value, customReleasePrefix):
			plain = append(plain, c)
		case lead[c.Value]:
			first = append(first, c)
		default:
			rest = append(rest, c)
		}
	}
	return append(append(plain, first...), rest...)
}

// otaParallel is how many devices update at a time: the system setting OTA_PARALLEL, else the
// engine's default of 2.
func (h *handler) otaParallel() int {
	if h.d.SysConfig != nil {
		for _, f := range h.d.SysConfig.State() {
			if f.Key == "OTA_PARALLEL" {
				if n, err := strconv.Atoi(f.Value); err == nil && n > 0 {
					return n
				}
			}
		}
	}
	return 2
}

func bid(id model.BatchID) string { return strconv.FormatInt(int64(id), 10) }
func jid(id model.JobID) string   { return strconv.FormatInt(int64(id), 10) }

func joinComma(s []string) string { return strings.Join(s, ", ") }

// txListView is the Updates page: the running transactions as cards, then every transaction.
type txListView struct {
	Base     string
	CSRF     string // the Cancel dialog of a plan
	CanStart bool   // updates are switched on
	Running  []ui.TxnData
	History  []txHistRow
	// Scheduled are the plans that wait for their start, soonest first (#604).
	Scheduled []txSchedRow
	// Device is the name of the device the list is limited to ("" for the whole fleet); Self is
	// the list's own address, so the live refresh keeps the filter.
	Device, Self string
}

// txHistRow is one transaction of the history: id, title, devices, result, who and when.
type txHistRow struct {
	ID, Title, Devices, Result, By, When, At, Href string
	Tone                                           ui.Tone
	// A planned update's "when" (#604): WhenLabel ("was due ") is written before the time and Suffix ("· scheduled")
	// after it; Due, when set, is the time shown instead of the creation time: the planned start, or the real one once the update began.
	WhenLabel, Suffix string
	Due               time.Time
}

// txnPage is one transaction: header, progress, then its devices with the open log, or for a
// "Make compliant" transaction (Policy) one card per device with its changes.
type txnPage struct {
	Base, CSRF, LiveURL string
	Batch               model.BatchID
	ID, Title, Sub      string
	Status              string // a Make compliant job's line under the title (role=status): what it is doing, in words
	State               string
	StateTone           ui.Tone
	Policy              bool
	Active              bool
	// A planned update (#604): Sched is its story (nil for every other transaction), Waiting says that nothing of it
	// has run yet and it waits for its start, NeverRan that nothing of it ever will (not started, cancelled).
	Sched    *txnSched
	Waiting  bool
	NeverRan bool
	Planned  int // devices that wait for their start

	Bar                                                           ui.TxnData
	Total, Done, Running, Queued, Failed, Canceled, CancelPending int
	RetryN                                                        int // failed and cancelled devices: "Retry failed (N)"
	RetryOf                                                       model.BatchID
	RetriedBy                                                     []model.BatchID
	CancelText                                                    string

	Rows  []txnRow
	Sel   *txnSel
	Cards []fixCard
	// Live is the sentence of the page's live region (#txn-live): the counts in words, "4 of 18 done, 1 failed".
	// It changes with the counts only, so a screen reader hears it when something finished, never for a refresh.
	Live string
	// FirstFailed is the row of the first failed device ("1 failed" links to it); 0 when none failed.
	FirstFailed model.JobID

	// Template: an "Apply GPIO template" transaction (#327): one card per device with its four steps.
	Template   bool
	SubPre     string // "started from GPIO templates by adam on "
	SubAt      time.Time
	SubPost    string
	TCards     []tmplCard
	CheckAgain *checkAgain // "Check again…" (nil = none)

	// HideFullLinks: Simple mode (#1051) hides Policy and the GPIO templates, so a policy or template transaction's
	// page leaves out "Check again…" and "Back to policy" / "Back to GPIO templates" and offers "Back to activity" instead.
	HideFullLinks bool
}

// policyStatus is the line under a Make compliant job's title (#1139): what it is doing, in words. Running,
// "done" counts the devices whose job has ended, whatever the end (the counts below say how it went); finished,
// the number is the devices that were changed.
func policyStatus(active bool, total, changed, ended int) string {
	if active {
		return msgPolicyRunning(total, changed+ended)
	}
	return msgPolicyFinished(total, changed)
}

// policyBackKind is the kind of "Back to policy" on a Make compliant job's page: primary only once the job
// has finished; while it runs the primary slot stays empty, so nothing invites leaving the work or stopping it.
func policyBackKind(active bool) string {
	if active {
		return ""
	}
	return "primary"
}

// txnRow is one device of a transaction: the row selects the device's log (Href), the device's name opens the device
// (DeviceHref, empty once the device is gone: the name is then plain text).
type txnRow struct {
	JobID          model.JobID
	Name, From, To string
	DeviceHref     string
	Err            string // the reason an ended job gives, under its version (#1147)
	Upload         bool   // the image is pushed to the device (push where possible)
	Build          string // the chip build the user chose (ESP32-S2), "" if none
	Badge          string
	Tone           ui.Tone
	Bar            bool // a running device shows its progress
	Pct            int
	Href           string
	Selected       bool
}

// RowsBefore are the rows down to the selected one and RowsAfter the rest; the log stands between the two, so on a phone
// it opens directly under its row (#1147) and in the document order a screen reader reads. Without a selected row all
// rows are before.
func (p txnPage) RowsBefore() []txnRow {
	for i, r := range p.Rows {
		if r.Selected {
			return p.Rows[:i+1]
		}
	}
	return p.Rows
}

func (p txnPage) RowsAfter() []txnRow {
	for i, r := range p.Rows {
		if r.Selected {
			return p.Rows[i+1:]
		}
	}
	return nil
}

// Shape names the skeleton the live refresh keeps: the parts it swaps one by one are the same elements as long as the
// shape is. A plan that starts or ends, or a log that appears, is another shape and the page is drawn again as a whole.
func (p txnPage) Shape() string {
	switch {
	case p.Template:
		return "template"
	case p.Policy:
		return "policy"
	case p.Sel == nil:
		return "rows"
	}
	return "rows-log"
}

// txnSel is the device whose log is open.
type txnSel struct {
	JobID     model.JobID
	DeviceID  model.DeviceID
	Name      string
	CanCancel bool
	CanRetry  bool
	Log       []logLine
}

// fixCard is one device of a "Make compliant" transaction: its changes and their state.
type fixCard struct {
	Name, Href, Reason string
	Note               string // the read-back found drift (#947)
	Tone               ui.Tone
	Changes            []fixChange
}

// fixChange is one line of the card. Have is the device's own value when its read-back differs; Note says more
// where the badge alone does not (#947).
type fixChange struct {
	Text, Label string
	Tone        ui.Tone
	Have, Note  string
}

// errEvents are the job events that report a failure: their log lines are drawn in red.
var errEvents = map[string]bool{"command_failed": true, "guard_refused": true, "timeout": true, "backup_failed": true}

// retryRunningWhy is what stands under "Retry failed" while devices of the transaction still run: the engine would
// refuse a retry then (ErrBatchRunning), so the button says when it comes back (#1072).
const retryRunningWhy = "Retry becomes available when every device has finished."

// vpart draws one part of the transaction page that a refresh swaps on its own: the element with the given attributes
// around the body, and data-v, a hash of the body's HTML. batch.js compares it with the one on the page and leaves a
// part that did not change alone. The hash is of the markup the server draws, never of what the page's scripts did to
// it afterwards, so a time that time.js rewrote does not make a part look changed.
func vpart(tag string, attrs templ.Attributes, body templ.Component) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		var buf bytes.Buffer
		if err := body.Render(ctx, &buf); err != nil {
			return err
		}
		sum := fnv.New64a()
		_, _ = sum.Write(buf.Bytes()) // a hash.Hash never fails to write
		a := maps.Clone(attrs)
		a["data-v"] = strconv.FormatUint(sum.Sum64(), 36)
		if _, err := io.WriteString(w, "<"+tag); err != nil {
			return err
		}
		keys := slices.Sorted(maps.Keys(a))
		for _, k := range keys {
			switch v := a[k].(type) {
			case string:
				if _, err := io.WriteString(w, " "+k+`="`+html.EscapeString(v)+`"`); err != nil {
					return err
				}
			case bool:
				if v {
					if _, err := io.WriteString(w, " "+k); err != nil {
						return err
					}
				}
			}
		}
		if _, err := io.WriteString(w, ">"); err != nil {
			return err
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		_, err := io.WriteString(w, "</"+tag+">")
		return err
	})
}
