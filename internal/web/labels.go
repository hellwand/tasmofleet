package web

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// labels is the one place where machine values (health states, job states,
// decisions, kinds) get the wording the UI shows. Anything not listed falls
// back to humanLabel, so a new enum value is readable before it is listed.
var labels = map[string]string{
	// device health
	"online": "Online", "stale": "Stale", "offline": "Offline",
	"auth_failed": "Auth failed", "unknown": "Unknown",
	// relay states
	"ON": "On", "OFF": "Off",
	// OTA job states
	"queued": "Waiting", "running": "Running", "skipped": "Skipped", "preflight": "Checking", "backup": "Backing up",
	"set_ota_url": "Preparing", "upgrade_issued": "Flashing", "await_reboot": "Rebooting", "safeboot_switch": "Restarting into safeboot", "safeboot_recover": "Switching back",
	"applying": "Applying", "apply": "Sending the commands", "done": "Done", "verify": "Verifying", "restore_ota_url": "Cleaning up",
	"succeeded": "Succeeded", "failed": "Failed", "cancelled": "Cancelled",
	// OTA stages
	"final": "Final image", "minimal": "Minimal image",
	// update decisions
	"upgrade": "Upgrade", "reinstall": "Reinstall", "downgrade": "Downgrade", "skip": "Skip",
	// backup kinds
	"dmp": "Config file", "snapshot": "Snapshot", "decoded": "Decoded JSON",
	// discovery proposals
	"new": "New device", "address-change": "Known device – address changed", "conflict": "Conflict",
	// import plan actions
	"create": "Create", "merge": "Merge",
}

// humanLabel turns "set_ota_url" into "Set ota url" for values without an entry.
func humanLabel(v string) string {
	if v == "" {
		return ""
	}
	s := strings.NewReplacer("_", " ", "-", " ").Replace(v)
	return strings.ToUpper(s[:1]) + s[1:]
}

// label returns the display text of an enum-like value of any string type.
func label(v any) string {
	s := asString(v)
	if l, ok := labels[s]; ok {
		return l
	}
	return humanLabel(s)
}

// resultCounts is the result of a transaction whose devices ended differently: the counts in the result
// words, "30 succeeded · 1 failed". A word with no device is left out. The words come from labels, so the
// counts and the badge of a single device name an outcome the same way.
func resultCounts(succeeded, failed, cancelled int) string {
	var parts []string
	for _, p := range []struct {
		n     int
		state model.JobState
	}{{succeeded, model.JobSucceeded}, {failed, model.JobFailed}, {cancelled, model.JobCancelled}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, strings.ToLower(label(p.state))))
		}
	}
	return strings.Join(parts, " · ")
}

// tones maps values to the design system tone the badge is drawn in: ok, warn, danger, accent (in progress)
// or neutral. Tone always comes with a glyph and the text, never colour alone.
var tones = map[string]ui.Tone{
	"online": ui.ToneOK, "succeeded": ui.ToneOK, "upgrade": ui.ToneOK, "create": ui.ToneOK,
	"stale": ui.ToneWarn, "reinstall": ui.ToneWarn, "downgrade": ui.ToneWarn, "conflict": ui.ToneWarn, "address-change": ui.ToneWarn, "merge": ui.ToneWarn,
	"offline": ui.ToneDanger, "auth_failed": ui.ToneDanger, "failed": ui.ToneDanger, "skip": ui.ToneNeutral,
	"created": ui.ToneOK, "updated": ui.ToneWarn, "skipped": ui.ToneNeutral, // import result lines (the plan says create, merge, skip)
	"queued": ui.ToneNeutral, "cancelled": ui.ToneNeutral, "unknown": ui.ToneNeutral,
	"done": ui.ToneOK, "sending": ui.ToneAccent, "waiting": ui.ToneAccent, "verifying": ui.ToneAccent,
	"applying": ui.ToneAccent, "preflight": ui.ToneAccent, "backup": ui.ToneAccent, "set_ota_url": ui.ToneAccent, "upgrade_issued": ui.ToneAccent, "safeboot_switch": ui.ToneAccent, "safeboot_recover": ui.ToneAccent,
	"await_reboot": ui.ToneAccent, "verify": ui.ToneAccent, "restore_ota_url": ui.ToneAccent, "new": ui.ToneAccent,
}

// tone returns the badge tone of a value (neutral when not listed).
func tone(v any) ui.Tone {
	if t, ok := tones[asString(v)]; ok {
		return t
	}
	return ui.ToneNeutral
}

// asString accepts plain and named string types (model.HealthState, ...).
func asString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// jobSteps is the number of steps of the progress bar of an update.
const jobSteps = 8

// jobStep places a job on the progress bar: check, backup, minimal image
// (staged ESP8266 only), reboot, final image, verify, restore settings,
// done. It never goes backwards along either flow, so the bar of a
// running update only ever grows. Failed and cancelled jobs show no progress
// (the step they stopped at is not recorded on the job).
func jobStep(state model.JobState, stage model.Stage) (int, string) {
	minimal := stage == model.StageMinimal
	switch state {
	case model.JobScheduled:
		return 0, "Scheduled" // waits for its start time (#603): no slot, no progress yet
	case model.JobQueued:
		return 0, "Waiting for a free slot"
	case model.JobPreflight:
		return 1, "Checking the device"
	case model.JobBackup:
		return 2, "Backing up the configuration"
	case model.JobSetOtaURL, model.JobUpgradeIssued:
		if minimal {
			return 3, "Installing the minimal image"
		}
		return 5, "Installing the firmware"
	case model.JobSafebootSwitch:
		return 5, "Restarting the device into safeboot"
	case model.JobSafebootRecover:
		return 5, "Switching the device back from safeboot"
	case model.JobAwaitReboot:
		if minimal {
			return 4, "Rebooting into the minimal image"
		}
		return 5, "Rebooting"
	case model.JobVerify:
		return 6, "Verifying the new version"
	case model.JobRestoreOtaURL:
		return 7, "Restoring settings"
	case model.JobApplying:
		return 0, "Applying"
	case model.JobSucceeded:
		return jobSteps, "Done"
	case model.JobFailed:
		return 0, "Failed"
	case model.JobCancelled:
		return 0, "Cancelled"
	}
	return 0, label(string(state))
}

// policyStep places a "Make compliant" job on the same bar: commands sent,
// values read back, done.
func policyStep(state model.JobState) (int, string) {
	switch state { //nolint:exhaustive // an update state never occurs on a policy job; the default words it
	case model.JobQueued:
		return 0, "Waiting for a free slot"
	case model.JobApplying:
		return 3, "Sending the commands and saving"
	case model.JobVerify:
		return 6, "Reading the values back"
	case model.JobSucceeded:
		return jobSteps, "Done"
	case model.JobFailed:
		return 0, "Failed"
	case model.JobCancelled:
		return 0, "Cancelled"
	}
	return 0, label(string(state))
}

// commandStep places a "Send command" job on the same bar: out, done.
// backupStep words the steps of a bulk backup job.
func backupStep(state model.JobState) (int, string) {
	if state == model.JobApplying {
		return 5, "Backing up"
	}
	return commandStep(state)
}

func commandStep(state model.JobState) (int, string) {
	switch state { //nolint:exhaustive // an update state never occurs on a command job; the default words it
	case model.JobQueued:
		return 0, "Waiting for a free slot"
	case model.JobApplying:
		return 5, "Sending the command"
	case model.JobSucceeded:
		return jobSteps, "Done"
	case model.JobFailed:
		return 0, "Failed"
	case model.JobCancelled:
		return 0, "Cancelled"
	}
	return 0, label(string(state))
}

// eventText words a persisted job event for the log. While an update runs the
// device is silent on purpose (it downloads the image, then reboots), so a
// missed probe in those phases is progress, not a timeout to show in red;
// the detail of such a probe is dropped. The same holds for a command that
// timed out while the engine kept waiting (to await_reboot): the device is
// busy flashing. Real failures keep the engine's text. The job gives the
// outcome and the target version their words, pr turns the subject of a
// cancel into a name, and minimal says the event belongs to the first stage
// of a staged update (see eventStageMinimal).
func eventText(e model.JobEvent, j model.Job, pr *principalDir, minimal bool) string {
	if t, ok := silentText(e, j, minimal); ok {
		return t
	}
	if t, ok := restoreAfterFailureText(e, j); ok {
		return t
	}
	switch {
	case e.Event == "command_failed" && e.To == model.JobAwaitReboot:
		return "Device busy, still flashing..."
	case e.Event == "identity" && e.From == model.JobVerify, e.Event == "command_ok" && e.To == model.JobSucceeded && e.From != model.JobApplying:
		if t, ok := outcomeText(e, j); ok {
			return t
		}
	}
	switch {
	case e.Event == "done" && j.IsPolicy():
		return policyDoneText(e.Detail) // the read-back's checks are JSON (#947): the log says what they mean
	case e.Event == "start" && e.Detail == "" && j.IsUpdate():
		return "Start: " + updatePathText(j) // the path the job pinned for its whole life (#608)
	case e.Event == "start_due":
		return startedText(e, j) // a scheduled job reached its start (#604)
	case e.Event == "not_started":
		return "Not started: " + e.Detail // TasmoFleet was down for the whole late-start window
	case e.Event == "guard_refused" && e.From == model.JobScheduled:
		if t, ok := scheduledRefusalText(e.Detail); ok {
			return t // the device, not the firmware check, said no at the start
		}
	}
	if who, ok := strings.CutPrefix(e.Detail, "cancelled by "); ok && e.Event == "cancel" {
		who = pr.Text(who) // a person's name, never the id
		// not "Cancel cancelled by adam": the event and its detail said the same thing
		if e.To == model.JobCancelled {
			return "Cancelled by " + who
		}
		return "Cancel requested by " + who // the device is flashing; the job ends after this step
	}
	return strings.TrimSpace(label(e.Event) + " " + e.Detail)
}

// jobErrorText is the reason a job gives, in words: its last error, the engine's refusal of a scheduled start
// worded (scheduledRefusalText). The device row of an ended job shows it under the version and the log opens with it;
// the one place that words the reason, so the two never differ (#1147).
func jobErrorText(j model.Job) string {
	if t, ok := scheduledRefusalText(j.LastError); ok {
		return t
	}
	return j.LastError
}

// updatePathText says which way an update job reaches its device, from what the job stored at Submit (Transport,
// Delivery and ViaSafeboot never change afterwards): the sentence of its path, the one the preview and the device page
// show (transport.Path.Describe). The mapping is the inverse of ota's choosePath (mqttpath.go), which turns the chosen
// path into those fields: a download over MQTT stores Transport mqtt and pull; a push over HTTP stores push, through
// safeboot with ViaSafeboot. An upload over MQTT (push with Transport mqtt) is refused today, but is mapped to its own
// path so that a future one is not worded as a download.
func updatePathText(j model.Job) string {
	switch {
	case j.Transport == model.TransportMQTT && j.Delivery == model.DeliveryPush:
		return transport.PushMQTT.Describe()
	case j.Transport == model.TransportMQTT:
		return transport.DownloadMQTT.Describe()
	case j.Delivery == model.DeliveryPush && j.ViaSafeboot:
		return transport.PushSafeboot.Describe()
	case j.Delivery == model.DeliveryPush:
		return transport.PushHTTP.Describe()
	}
	return transport.DownloadHTTP.Describe()
}

// loaderOf is the intermediate image ("safeboot", "minimal") that the note of an identity event says the device runs.
func loaderOf(detail string) (string, bool) {
	rest, ok := strings.CutPrefix(detail, ota.NoteRunsLoaderPrefix)
	if !ok {
		return "", false
	}
	v, ok := strings.CutSuffix(rest, " image")
	return v, ok && v != ""
}

// stillRunsText words the rest of a "device still runs" note: the version, then the variant and the language when
// the engine read them. The firmware the device had is named with all of them, because an update to the same
// version in another build or language is a real update, and "still runs 16.0.0" on an update to 16.0.0 would
// contradict the target. The minimal or safeboot image of a staged update's final stage is no firmware it had.
func stillRunsText(rest string) string {
	f := strings.Fields(rest)
	if len(f) < 2 {
		return rest
	}
	if f[1] == "minimal" || f[1] == "safeboot" {
		return strings.Join(f, " ")
	}
	return "the firmware it had (" + strings.Join(f, " ") + ")"
}

// legOldImage is what eventLoader returns for the leg of a device that went quiet to download the image and
// answered again on the old one (see eventLoader).
const legOldImage = "old"

// eventLoader is the intermediate image the device was restarting into, or answering as, at evs[i]: the
// identity read that ends the leg (the next one) said the device runs it. Tasmota's own fallback goes through
// that image (the ESP8266 minimal firmware, the ESP32 safeboot image of a single-partition layout), so one
// Upgrade makes two restarts. Without this the first restart read "Rebooting into 16.0.0..." as well as the
// second, and the log repeated itself after one command (#825). "" for every event that is not a restart or
// answer of such a leg.
//
// legOldImage is the other source of the repeat: Tasmota keeps its web server up while it downloads and, after
// the download, answers on the old image for several seconds before it restarts. The probe that goes quiet
// during the download is therefore a download, not a reboot, and the device's answer after it is the old
// image, which the identity read that ends the leg says ("the device still runs <version>").
func eventLoader(evs []model.JobEvent, i int) string {
	if e := evs[i]; e.Event != "probe_offline" && e.Event != "probe_online" {
		return ""
	}
	for _, n := range evs[i+1:] {
		if n.Event != "identity" {
			continue
		}
		if n.From == model.JobVerify && n.To == model.JobAwaitReboot {
			if v, ok := loaderOf(n.Detail); ok {
				return v
			}
			if v, ok := strings.CutPrefix(n.Detail, ota.NoteStillOldPrefix); ok && v != "" {
				return legOldImage
			}
			return ""
		}
		return ""
	}
	return ""
}

// oldImageLegText words the events of a leg that eventLoader called legOldImage: the quiet probe is the
// download (the same words as the download step), and the answer after it is only "answers again".
func oldImageLegText(e model.JobEvent, j model.Job, minimal bool) (string, bool) {
	switch {
	case e.Event == "probe_offline" && e.To == model.JobAwaitReboot:
		e.To = model.JobUpgradeIssued
		return silentText(e, j, minimal)
	case e.Event == "probe_online" && e.To == model.JobVerify:
		return "Device answers again", true
	}
	return "", false
}

// loaderText words a restart or an answer of the leg into the safeboot image, which the event itself cannot
// say. (The minimal image has its own words, used through eventText's minimal flag.)
func loaderText(e model.JobEvent) (string, bool) {
	switch {
	case e.Event == "probe_offline" && e.To == model.JobAwaitReboot:
		return "Rebooting into the safeboot image...", true
	case e.Event == "probe_online" && e.To == model.JobVerify:
		return "Waiting for the safeboot image to answer...", true
	}
	return "", false
}

// eventStageMinimal reports whether evs[i] happened during the minimal stage of
// a staged update. The events carry no stage, but the engine switches stages in
// exactly one place (the verify of the minimal image ends in set_ota_url), so
// replaying the log tells. A job that was already on minimal firmware and
// skipped stage 1 cannot be told from the log and reads as final.
func eventStageMinimal(evs []model.JobEvent, i int, j model.Job) bool {
	if j.Plan != model.PlanStaged {
		return false
	}
	for _, p := range evs[:i] {
		if p.Event == "identity" && p.From == model.JobVerify && p.To == model.JobSetOtaURL {
			return false
		}
	}
	return true
}

// silentText words the quiet phases of an update, naming the firmware the log
// is waiting for: the minimal image, or the target version (direct updates
// name only the version).
func silentText(e model.JobEvent, j model.Job, minimal bool) (string, bool) {
	v := j.TargetRelease
	switch e.Event {
	case "probe_offline":
		switch e.To { //nolint:exhaustive // only the quiet phases are worded
		case model.JobSetOtaURL, model.JobUpgradeIssued:
			switch {
			case minimal:
				return "Downloading the minimal firmware...", true
			case v != "" && j.Plan == model.PlanStaged:
				return "Downloading the final firmware (" + v + ")...", true
			case v != "":
				return "Downloading firmware " + v + "...", true
			}
			return "Downloading firmware...", true
		case model.JobAwaitReboot:
			switch {
			case minimal:
				return "Rebooting into the minimal firmware...", true
			case v != "":
				return "Rebooting into " + v + "...", true
			}
			return "Rebooting...", true
		case model.JobVerify, model.JobRestoreOtaURL:
			return "Waiting for the device to come back...", true
		}
	case "probe_online":
		switch e.To { //nolint:exhaustive // only the quiet phases are worded
		case model.JobUpgradeIssued, model.JobAwaitReboot:
			return "Device answers again", true
		case model.JobVerify:
			switch {
			case minimal:
				return "Waiting for the minimal firmware to answer...", true
			case v != "":
				return "Waiting for " + v + " to answer...", true
			}
			return "Waiting for the new version...", true
		}
	}
	return "", false
}

// outcomeText words the identity read of the verify step, and the last step of
// an update, by what they decided.
func outcomeText(e model.JobEvent, j model.Job) (string, bool) {
	target := "the update"
	if j.TargetRelease != "" {
		target = j.TargetRelease
	}
	switch e.To { //nolint:exhaustive // only the outcomes of a verify read are worded; the rest keeps the generic text
	case model.JobSetOtaURL:
		return "Minimal firmware installed, installing " + target, true
	case model.JobRestoreOtaURL:
		return "New version verified, restoring the device's OtaUrl", true
	case model.JobAwaitReboot:
		// What the device ran is on the event (the engine stores it): without it the same words said both "on the
		// loader of Tasmota's own two-step update" and "never restarted" (#825).
		if v, ok := loaderOf(e.Detail); ok {
			return "Not on the new version yet: the device runs the " + v + " image, which continues the update by itself", true
		}
		if v, ok := strings.CutPrefix(e.Detail, ota.NoteStillOldPrefix); ok && v != "" {
			return "Not on the new version yet: the device still runs " + stillRunsText(v), true
		}
		return "Not on the new version yet", true
	case model.JobSucceeded:
		t := "Update verified"
		if j.TargetRelease != "" {
			t = "Updated to " + j.TargetRelease
		}
		if j.CancelRequested {
			t += ". Cancel came too late: the update had already been written"
		}
		return t, true
	}
	return "", false
}

// restoreAfterFailureText words the failure leg of restore_ota_url (#1546): a failed update that puts the device's own
// OtaUrl back before it ends failed. A job is on that leg when it ended failed after the state (the success leg always
// ends succeeded) or is in it now (ota.RestoreAfterFailure), so outcomeText's "New version verified" never shows there.
func restoreAfterFailureText(e model.JobEvent, j model.Job) (string, bool) {
	if e.To != model.JobRestoreOtaURL && e.From != model.JobRestoreOtaURL {
		return "", false
	}
	if j.State != model.JobFailed && !ota.RestoreAfterFailure(j) {
		return "", false
	}
	switch {
	case e.From != model.JobRestoreOtaURL:
		if e.Detail == "" {
			return "Update failed. Checking the device before putting its own OtaUrl back", true
		}
		return "Update failed: " + e.Detail + ". Checking the device before putting its own OtaUrl back", true
	case e.To == model.JobRestoreOtaURL:
		return "Putting the device's own OtaUrl back", true
	case e.Event == "command_failed" || e.Event == "timeout":
		if e.Detail != "" && e.Detail != j.LastError {
			return "Could not put the device's own OtaUrl back: " + e.Detail, true
		}
		return "Could not put the device's own OtaUrl back", true
	}
	return "Update failed: " + e.Detail, true
}

// humanReason turns an internal error or refusal text ("no build can be
// chosen: select: fwselect: unknown hardware, refusing to guess") into a
// sentence for people. The templates show it with the original as a tooltip,
// so nothing is lost for support.
func humanReason(s string) string {
	if t, ok := knownReason(s); ok {
		return t
	}
	for _, p := range []string{"no build can be chosen: ", "select: ", "fwselect: ", "tasmota: ", "probe failed: "} {
		s = strings.TrimPrefix(s, p)
	}
	return humanLabel(s)
}

// knownReason words the technical reasons that have a plain sentence.
func knownReason(s string) (string, bool) {
	l := strings.ToLower(s)
	for _, r := range []struct{ contains, text string }{
		{"unknown hardware", "Unknown hardware, not updatable"},
		{"migration path", "This firmware is older than " + fwselect.PathFloor + ": Tasmota after " + fwselect.PathStep + " no longer migrates its settings; update it to " + fwselect.PathStep + " by hand first (Tasmota's migration path)"},
		{"no longer migrates", "This firmware is older than " + fwselect.MigrationFloor + ": Tasmota after " + fwselect.StepRelease + " no longer migrates its settings, so it must be updated to " + fwselect.StepRelease + " first"},
		{"authentication needed", "The device asked for a login, the stored credentials are missing or wrong"},
		{"credentials rejected", "The device rejected the stored credentials"},
		{"family mismatch", "The firmware does not fit this chip family"},
		{"safeboot", "The device runs safeboot firmware"},
		{"timeout", "The device did not answer in time"},
		{"unreachable", "The device is unreachable"},
	} {
		if strings.Contains(l, r.contains) {
			return r.text, true
		}
	}
	return "", false
}

// sentence turns the lowercase clause a service returns ("replaced; restored; verified") into a
// sentence for a page: first letter upper case, a full stop at the end.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "!") && !strings.HasSuffix(s, "?") {
		s += "."
	}
	return s
}

// needConfirm is the refusal of a confirmation form whose box was not ticked; the pages show it
// next to the box instead of at the top.
const needConfirm = "Tick the box to confirm."

// needFamilyConfirm is the same refusal for the chip family box of a restore (#1128).
const needFamilyConfirm = "Tick the box to confirm the chip family."

// testKind is how the outcome of one test is worded. A connection test (MQTT, sign-in provider) reads as a sentence:
// "Connected to ..." and "<Refused>: <reason>." The channel tests keep the name of the test in front ("Webhook test:
// sent, HTTP 200").
type testKind struct {
	What    string // the test's name in front of its message; empty for a test that words itself
	Refused string // the lead of a refusal, "Could not connect"; set for the tests that read as sentences
}

var (
	testMQTT    = testKind{Refused: "Could not connect"}
	testSignIn  = testKind{Refused: "Could not reach the sign-in provider"}
	testWebhook = testKind{What: "Webhook test"}
	testEmail   = testKind{What: "E-mail test"}
	testPush    = testKind{What: "Push test"}
)

// testNoteView is the result line of a test: its words and whether it is a refusal.
type testNoteView struct {
	Text   string
	Failed bool
}

// testNote builds the result line. sysconfig and the notifiers report a test that ran but did not succeed as the
// message "failed: <reason>" with no error (the audit row says the same), so the prefix is the contract between them
// and the page, and this is the only place that reads it: it picks the tone and is never shown. A failure must show in
// the error notice, never in the green success one. A reason may hold the words "failed" or "connected"; only the
// start of the message counts.
func testNote(k testKind, msg string) testNoteView {
	reason, failed := strings.CutPrefix(msg, "failed")
	if failed {
		reason = strings.TrimSpace(strings.TrimPrefix(reason, ":"))
	}
	switch {
	case k.Refused == "":
		return testNoteView{Text: k.What + ": " + msg, Failed: failed}
	case failed:
		return testNoteView{Text: k.Refused + ": " + endSentence(reason), Failed: true}
	}
	return testNoteView{Text: upperFirst(msg)}
}

// endSentence ends a reason with a full stop unless it ends a sentence already.
func endSentence(s string) string {
	if s == "" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "!") || strings.HasSuffix(s, "?") {
		return s
	}
	return s + "."
}

// stateTone is the design system tone of a state as a status badge draws it: ok, warn, danger or neutral. A state
// that is in progress (accent in tones) stays neutral here, as it always has.
func stateTone(v any) ui.Tone {
	if t := tone(v); t != ui.ToneAccent {
		return t
	}
	return ui.ToneNeutral
}

// chipLabel is a chip family as people write it: "esp32c3" is "ESP32-C3", "esp8266" "ESP8266".
func chipLabel(f model.ChipFamily) string {
	s := strings.ToUpper(string(f))
	if rest, ok := strings.CutPrefix(s, "ESP32"); ok && rest != "" {
		return "ESP32-" + rest
	}
	return s
}
