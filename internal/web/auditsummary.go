package web

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The audit table shows an action as a readable label, the target as a name,
// the result as a status badge, and one short "Summary" that says what the
// row is about without repeating the label or the target. The summary is a
// sentence built from the details, or nothing (the page draws "-"): it never
// dumps field names (#1118). The raw action, target and JSON stay available
// in Details. The user page's Recent activity reads the same label and summary.

// auditSummaryMax is the longest summary in characters. A sentence the page generates is never cut: the limit is
// the longest sentence for three changed device fields (TestAuditSummaryLimitFitsThreeChangedFields measures it),
// and a longer list of names is shortened by words that say so ("and 3 more", listSentence). Only text somebody
// typed or a device sent (a command, a reason, a long name) is cut, at a word boundary with an ellipsis; the full
// text is the tooltip.
const auditSummaryMax = 66

// auditLabels turn the dotted action keys into names a person reads.
var auditLabels = map[string]string{ //nolint:gosec // G101: words for action keys such as "device.mqtt_password", not credentials
	"auth.login.local": "Signed in", "auth.login.oidc": "Signed in with SSO", "auth.logout": "Signed out", "auth.login.header": "Signed in by the proxy", "auth.login.ingress": "Opened from Home Assistant",
	"auth.session.recheck": "Session re-check",
	"account.stepup":       "Confirm identity", "sysconfig.stepup": "Confirm identity", "restore.stepup": "Confirm identity", "import.stepup": "Confirm identity",
	"account.password.change": "Password change", "account.manage": "Manage user",
	"account.create": "Create user", "account.role": "Change user role", "account.disable": "Disable user",
	"account.enable": "Enable user", "account.password": "Reset password", "account.delete": "Delete user",
	"backup.create": "Backup", "backup.download": "Backup download",
	"backup.prune_now": "Prune backups now", "backup.delete_orphans": "Delete backups of deleted devices", "backup.delete_unreferenced": "Delete unreferenced files",
	"command.send": "Console command", "command.rejected": "Console command refused",
	"device.power": "Power", "device.create": "Add device", "device.update": "Edit device",
	"device.delete": "Delete device", "device.upsert": "Device seen", "settings.set": "Device setting",
	"location.create": "Add location", "location.rename": "Rename location", "location.update": "Edit location", "location.delete": "Delete location",
	"policy.live": "Policy check", "policy.live.pause": "Pause policy check", "policy.live.resume": "Resume policy check", "policy.fix.start": "Make compliant", "policy.fix": "Make compliant (device)", "policy.rules.save": "Save policy rules", "policy.rules.revert": "Revert policy rules",
	"sysconfig.update": "System settings", "sysconfig.reset": "Settings reset", "sysconfig.mqtt_test": "MQTT test", "sysconfig.sso_test": "SSO check", "account.sessions.end": "End sessions", "sysconfig.env_import": "Settings from environment",
	"snapshot.download": "Database snapshot download", "snapshot.scheduled": "Database snapshot", "snapshot.delete": "Database snapshot deleted", "snapshot.create": "Database snapshot created",
	"restore.start": "Restore", "restore.finish": "Restore finished", "restore.download": "Restore download",
	"discovery.scan_start": "Network scan", "discovery.scan_end": "Network scan finished", "discovery.scan_cancel": "Network scan cancelled",
	"discovery.scan_refused": "Network scan refused", "discovery.accept": "Accept discovered device",
	"discovery.dismiss": "Ignore discovered device", "discovery.undismiss": "Show discovered device again",
	"firmware.delete": "Delete firmware file", "firmware.prune": "Prune firmware cache", "firmware.prefetch": "Download firmware",
	"firmware.custom.upload": "Upload firmware", "firmware.custom.use": "Use uploaded firmware",
	"firmware.builder.profile.create": "Add build profile", "firmware.builder.profile.update": "Change build profile", "firmware.builder.profile.delete": "Delete build profile",
	"firmware.builder.build.start": "Start firmware build", "firmware.builder.build.cancel": "Cancel firmware build", "firmware.builder.build.end": "Firmware build ended",
	"firmware.builder.build.rebuild": "Rebuild for a new Tasmota release",
	"firmware.builder.shared.create": "Add shared part", "firmware.builder.shared.update": "Change shared part", "firmware.builder.shared.delete": "Delete shared part",
	"backup.bulk.start": "Start backups", "command.bulk.start": "Start command run",
	"import.tasmoadmin": "TasmoAdmin import", "import.tasmoadmin.plan": "TasmoAdmin import check", "transaction.retry": "Retry job", "transaction.start": "Start update",
	"transaction.scheduled_start": "Scheduled start", "transaction.cancel": "Cancel job",
	"setup.account": "Set up the first admin", "account.otp": "One-time password", "account.profile": "Edit user profile",
	"account.display_name": "Change display name", "account.display_name.clear": "Clear display name", "account.session.end": "End session",
	"backup.keep": "Keep backup", "backup.release": "Release backup", "backup.delete": "Delete backup", "backup.prune": "Prune backups of a device",
	"command.bulk.refused": "Command run step refused",
	"device.fwreach":       "Firmware reachability check", "device.mqtt_password": "Device MQTT password", "device.mqtt_password_bulk": "Set device MQTT passwords",
	"device.mqtt_password_test": "MQTT password test", "device.mac_adopted": "Device MAC adopted", "device.mac_bound": "Device MAC recorded",
	"device.name_kept": "Keep device name", "device.topic_changed": "Device topic changed", "device.topic_kept": "Device topic kept",
	"device.address_changed": "Device address changed", "device.build_forgotten": "Forget firmware build", "device.refresh_refused": "Device refresh refused",
	"discovery.identify": "Ask a topic for its MAC", "discovery.identify_refused": "Identity check refused", "discovery.identify_unverified": "Identity check unverified",
	"discovery.reprobe": "Probe a device that came online", "identity.mqtt_ask": "Ask device for its firmware over MQTT",
	"policy.copy": "Copy policy value", "policy.template": "Apply template (device)", "policy.template.start": "Apply template",
	"push.subscribe": "Push subscribed", "push.unsubscribe": "Push unsubscribed", "push.remove": "Push subscription removed", "push.test": "Push test",
	"user.add": "Add local user", "user.passwd": "Set password", "user.role": "Change role", "user.disable": "Deactivate user",
	"user.enable": "Reactivate user", "user.delete": "Delete user", "sessions.revoke_user": "End user's sessions", "sessions.revoke_all": "End all sessions",
	"replace.start": "Replace device", "replace.finish": "Replace device finished",
}

// auditLabel is the readable name of an action; an unknown key becomes
// "Some thing" from "some.thing".
func auditLabel(action string) string {
	if l, ok := auditLabels[action]; ok {
		return l
	}
	return humanLabel(strings.NewReplacer(".", " ").Replace(action))
}

// auditEventName is how an audit row is named for a screen reader (the Details button): the action, and the
// target in parentheses when the row has one. Two rows of one action in the same second (a bulk run) are told
// apart by their target, which the visible columns do by sitting side by side.
func auditEventName(ev auditRow) string {
	if ev.TargetText == "" {
		return ev.Label
	}
	return ev.Label + " (" + ev.TargetText + ")"
}

// Status values of an audit row: the Result column shows only this.
const (
	auditOK      = "ok"
	auditFailed  = "failed"
	auditRefused = "refused"
)

// auditStatus classifies the free-text result of an event.
func auditStatus(e model.AuditEvent) string {
	l := strings.ToLower(e.Result)
	switch {
	case l == "ok" || l == "" || l == "role changed":
		return auditOK
	case strings.Contains(l, "refus") || strings.Contains(l, "denied") || strings.Contains(l, "forbidden") || detailOf(e.Detail)["refused"] != nil:
		return auditRefused
	}
	return auditFailed
}

// auditBadge is the Result badge of a status of auditStatus: the design system's tone and the word of its
// result table. The Result column of the audit log and the activity of a user page both read it, so a
// word and its colour cannot disagree.
func auditBadge(status string) (ui.Tone, string) {
	switch status {
	case auditOK:
		return ui.ToneOK, "Succeeded"
	case auditRefused:
		return ui.ToneWarn, "Refused"
	}
	return ui.ToneDanger, "Failed"
}

func detailOf(raw string) map[string]any {
	var m map[string]any
	if raw == "" || json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	return m
}

func dStr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

// dTx is the job id ("TX-0143") of a batch number stored in the detail; empty when the key is missing.
func dTx(m map[string]any, k string) string {
	n, ok := m[k].(float64)
	if !ok {
		return ""
	}
	return model.BatchID(n).TxID()
}

func dInt(m map[string]any, k string) (int, bool) {
	v, ok := m[k].(float64)
	return int(v), ok
}

// dList is the length of a JSON array.
func dList(m map[string]any, k string) (int, bool) {
	v, ok := m[k].([]any)
	return len(v), ok
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func join(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

// clip cuts s to max characters, ending in an ellipsis. It cuts after a whole word; only one word longer than the
// limit is cut inside.
func clip(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	cut := r[:max-1]
	if r[max-1] != ' ' {
		for i := len(cut) - 1; i > 0; i-- {
			if cut[i] == ' ' {
				cut = cut[:i]
				break
			}
		}
	}
	return strings.TrimRight(string(cut), " ") + "…"
}

// failureText is the reason of a failed or refused row without the status
// word in front of it.
func failureText(e model.AuditEvent) string {
	r := e.Result
	for _, p := range []string{"refused: ", "denied: ", "error: ", "interrupted: "} {
		r = strings.TrimPrefix(r, p)
	}
	if t, ok := knownReason(r); ok {
		return t
	}
	for _, p := range []string{"no build can be chosen: ", "select: ", "fwselect: ", "tasmota: ", "probe failed: "} {
		r = strings.TrimPrefix(r, p)
	}
	if r == "" {
		return ""
	}
	return strings.ToUpper(r[:1]) + r[1:] // keep hyphens: "step-up" stays "step-up"
}

// auditSummary is the full summary of an event; auditShort clips it. It never
// repeats the action label or the target name. A failed or refused row shows
// the reason instead. A row whose action has no sentence below has no summary
// ("" and the page draws "-"): its details are in the Details row, and a
// dump of field names is never made up from them (#1118).
func auditSummary(e model.AuditEvent) string { return auditSummaryWithin(e, 0) }

// auditSummaryWithin is auditSummary with the lists of names shortened to fit max characters (0: whole).
func auditSummaryWithin(e model.AuditEvent, max int) string {
	d := detailOf(e.Detail)
	if st := auditStatus(e); st != auditOK {
		if e.Action == "device.upsert" {
			switch dStr(d, "refused") {
			case "identity":
				return "address change – review"
			case "gone":
				return "device was removed meanwhile"
			}
		}
		if (e.Action == "firmware.custom.upload" || strings.HasPrefix(e.Action, "firmware.builder.")) && dStr(d, "reason") != "" {
			return dStr(d, "reason")
		}
		if e.Action == "device.mqtt_password_test" {
			if s := passwordTestText(dStr(d, "result")); s != "" {
				return s // the outcome is the answer; the badge only says the test did not pass
			}
		}
		return repeatsBadge(failureText(e))
	}
	s, _ := summaryOK(e, d, max)
	return s
}

// repeatsBadge drops a failure text that only says what the Result badge says ("Failed", "Refused").
func repeatsBadge(text string) string {
	switch strings.ToLower(text) {
	case "failed", "failure", "refused", "denied", "error", "ok":
		return ""
	}
	return text
}

// passwordTestText words the outcome of a device's MQTT password test.
func passwordTestText(outcome string) string {
	switch outcome {
	case "accepted":
		return "Password accepted"
	case "refused":
		return "Password refused"
	case "blocked":
		return "Test not possible"
	case "error":
		return "Test did not finish"
	}
	return ""
}

func auditShort(e model.AuditEvent) string {
	return clip(auditSummaryWithin(e, auditSummaryMax), auditSummaryMax)
}

func summaryOK(e model.AuditEvent, d map[string]any, max int) (string, bool) {
	switch e.Action {
	case "auth.login.local", "auth.logout", "account.password.change", "discovery.scan_cancel",
		"restore.stepup", "import.stepup", "sysconfig.stepup":
		return "", true
	case "auth.login.oidc":
		return roleSentence("Signed in as", dStr(d, "role")), true
	case "auth.session.recheck":
		return roleSentence("Role is now", dStr(d, "role")), true
	case "account.stepup":
		if dStr(d, "method") == "oidc" {
			return "via SSO", true
		}
		return "via password", true
	case "user.add":
		return roleSentence("Added as", dStr(d, "role")), true
	case "user.role":
		return roleSentence("Role changed to", dStr(d, "role")), true
	case "sessions.revoke_user", "sessions.revoke_all":
		n, _ := dInt(d, "sessions")
		return count(n, "session", "sessions"), true
	case "account.manage", "account.create", "account.role", "account.disable", "account.enable", "account.password", "account.delete", "account.otp":
		return dStr(d, "user"), true
	case "backup.create":
		n, _ := dInt(d, "files")
		return join(count(n, "file", "files"), dStr(d, "firmware")), true
	case "backup.download":
		return label(dStr(d, "kind")), true
	case "backup.prune_now", "backup.delete_orphans":
		n, _ := dInt(d, "runs")
		return count(n, "backup", "backups"), true
	case "backup.delete_unreferenced":
		n, _ := dInt(d, "files")
		return count(n, "file", "files"), true
	case "command.send", "command.rejected":
		return dStr(d, "command"), true
	case "device.power":
		n, _ := dInt(d, "relay")
		return join(fmt.Sprintf("relay %d %s", n, strings.ToLower(dStr(d, "action"))), dStr(d, "via")), true
	case "device.create", "device.upsert":
		return join(dStr(d, "address"), dStr(d, "via")), true
	case "device.update", "device.address_changed":
		if from, to := dStr(d, "address_from"), dStr(d, "address_to"); from != "" {
			return from + " → " + to, true
		}
		return changedSentence(d, deviceFieldWords, max), true
	case "device.delete":
		return join(dStr(d, "address")), true
	case "location.rename":
		if from, to := dStr(d, "from"), dStr(d, "to"); from != "" && to != "" {
			return from + " → " + to, true
		}
		return "", true
	case "location.update":
		// A save that renames and changes values says both as a list; only a plain rename reads as "from → to".
		changed, _ := d["changed"].([]any)
		if from, to := dStr(d, "from"), dStr(d, "to"); from != "" && to != "" && len(changed) <= 1 {
			return from + " → " + to, true
		}
		return changedSentence(d, locationFieldWords, max), true
	case "location.create", "location.delete":
		return "", true // the target cell names the location (auditTargetWithName)
	case "settings.set", "policy.copy":
		return dStr(d, "command"), true
	case "policy.live":
		if dStr(d, "throttled") == "true" {
			return "skipped (recent read)", true
		}
		n, _ := dInt(d, "devices_read")
		return count(n, "device read", "devices read"), true
	case "policy.rules.save", "policy.rules.revert":
		n, _ := dInt(d, "rules")
		c, _ := dList(d, "changes")
		v := "v" + dStr(d, "version")
		if rv := dStr(d, "revert_of"); rv != "" && rv != "0" {
			v += " from v" + rv
		}
		return join(v, count(n, "rule", "rules"), count(c, "change", "changes")), true
	case "sysconfig.update", "sysconfig.reset":
		return settingsSentence("Changed", settingLabels(d, "changes"), max), true
	case "sysconfig.env_import":
		if names := settingLabels(d, "keys"); len(names) > 0 {
			return listSentence("From the environment: ", names, false, max), true
		}
		return "", true
	case "sysconfig.mqtt_test":
		if h := dStr(d, "host"); h != "" {
			return "Broker " + h, true
		}
		return "", true
	case "sysconfig.sso_test":
		if i := dStr(d, "issuer"); i != "" {
			return "Issuer " + i, true
		}
		return "", true
	case "snapshot.download", "snapshot.scheduled", "snapshot.delete", "snapshot.create":
		if dStr(d, "with_key") == "true" {
			return join(dStr(d, "file"), "with secret.key"), true
		}
		return dStr(d, "file"), true
	case "restore.start", "restore.finish":
		return dStr(d, "info"), true
	case "restore.download":
		return "served once", true
	case "discovery.scan_start", "discovery.scan_refused":
		cidrs, _ := d["cidrs"].([]any)
		var cs []string
		for _, c := range cidrs {
			if s, ok := c.(string); ok {
				cs = append(cs, s)
			}
		}
		n, _ := dInt(d, "probes")
		if n > 0 {
			return join(strings.Join(cs, ", "), count(n, "probe", "probes")), true
		}
		return strings.Join(cs, ", "), true
	case "discovery.scan_end":
		n, _ := dInt(d, "hits")
		if st := dStr(d, "state"); st != "done" { // a state that is not "done" is news; "done" repeats the OK badge
			return join(label(st), fmt.Sprintf("%d found", n)), true
		}
		if n == 0 {
			return "No devices found", true
		}
		return "Found " + count(n, "device", "devices"), true
	case "discovery.accept", "discovery.dismiss", "discovery.undismiss":
		return join(label(dStr(d, "kind")), dStr(d, "address")), true // older dismiss rows have an empty detail: ""
	case "firmware.delete":
		return join(dStr(d, "release"), dStr(d, "file")), true
	case "firmware.prune":
		n, _ := dInt(d, "files")
		b, _ := dInt(d, "bytes")
		return join(count(n, "file", "files"), humanBytes(int64(b))+" freed"), true
	case "firmware.prefetch":
		n, _ := dInt(d, "files")
		return count(n, "file", "files"), true
	case "firmware.custom.upload":
		return join(dStr(d, "label"), dStr(d, "release")), true
	case "firmware.builder.profile.create", "firmware.builder.profile.update", "firmware.builder.profile.delete":
		return join(dStr(d, "name"), dStr(d, "tasmota")), true
	case "firmware.builder.shared.create", "firmware.builder.shared.update", "firmware.builder.shared.delete":
		return dStr(d, "name"), true
	case "firmware.builder.build.start", "firmware.builder.build.rebuild":
		return join(dStr(d, "profile"), dStr(d, "tasmota")), true
	case "firmware.builder.build.cancel":
		return dStr(d, "profile"), true
	case "firmware.builder.build.end":
		return join(dStr(d, "label"), dStr(d, "release")), true
	case "firmware.custom.use":
		n, _ := dInt(d, "devices")
		return join(dStr(d, "label"), count(n, "device", "devices")), true
	case "import.tasmoadmin":
		c, _ := dInt(d, "created")
		u, _ := dInt(d, "updated")
		f, _ := dInt(d, "failed")
		sk, _ := dInt(d, "skipped")
		return "Imported " + count(c+u, "device", "devices") + importParts(": ", c, "new", u, "updated", f, "failed", sk, "skipped"), true
	case "import.tasmoadmin.plan":
		n, _ := dInt(d, "rows")
		c, _ := dInt(d, "create")
		m, _ := dInt(d, "merge")
		sk, _ := dInt(d, "skip")
		return "Checked " + count(n, "device", "devices") + importParts(": ", c, "new", m, "to merge", sk, "skipped"), true
	case "device.fwreach":
		switch dStr(d, "state") {
		case "yes":
			return "Device reaches the firmware server", true
		case "no":
			return "Device cannot reach the firmware server", true
		}
		return "Not known, will be tried again", true
	case "device.mqtt_password_test":
		return passwordTestText(dStr(d, "result")), true
	case "device.mqtt_password":
		if d["kept"] == true {
			return "Refused mark cleared, password unchanged", true
		}
		mode := ""
		switch dStr(d, "mode") {
		case string(model.MQTTPasswordBroker):
			mode = "Uses the broker password"
		case string(model.MQTTPasswordOwn):
			mode = "Own password stored"
		case string(model.MQTTPasswordEmpty):
			mode = "Empty password"
		}
		if dStr(d, "source") == string(model.MQTTPasswordFromBackup) {
			return join(mode, "from the backup"), true
		}
		return mode, true
	case "device.mqtt_password_bulk":
		n, _ := dList(d, "applied")
		sk, _ := dList(d, "skipped")
		out := count(n, "device", "devices")
		if sk > 0 {
			out = join(out, fmt.Sprintf("%d skipped", sk))
		}
		return out, true
	case "device.topic_changed":
		if from, to := dStr(d, "old"), dStr(d, "new"); from != "" && to != "" {
			return from + " → " + to, true
		}
		return "", true
	case "backup.keep", "backup.release":
		n, _ := dInt(d, "files")
		return count(n, "file", "files"), true
	case "backup.delete", "backup.prune":
		n, _ := dInt(d, "runs")
		return count(n, "backup", "backups"), true
	case "discovery.identify_refused", "discovery.identify_unverified":
		return capital(dStr(d, "reason")), true
	case "transaction.retry":
		n, _ := dList(d, "devices")
		return join(count(n, "device", "devices"), "as "+dTx(d, "batch")), true
	case "policy.fix.start", "policy.template.start":
		n, _ := dList(d, "devices")
		s, _ := dInt(d, "skipped")
		out := count(n, "device", "devices")
		if s > 0 {
			out = join(out, fmt.Sprintf("%d left out", s))
		}
		return out, true
	case "backup.bulk.start":
		n, _ := dList(d, "devices")
		s, _ := dInt(d, "skipped")
		out := count(n, "device", "devices")
		if dStr(d, "keep") == "true" {
			out = join(out, "kept")
		}
		if l := dStr(d, "label"); l != "" {
			out = join(out, "label "+l)
		}
		if s > 0 {
			out = join(out, fmt.Sprintf("%d left out", s))
		}
		return out, true
	case "command.bulk.start":
		n, _ := dList(d, "devices")
		s, _ := dInt(d, "skipped")
		out := count(n, "device", "devices")
		if s > 0 {
			out = join(out, fmt.Sprintf("%d left out", s))
		}
		return out, true
	case "policy.fix":
		var cmds []string
		list, _ := d["commands"].([]any)
		for _, c := range list {
			if s, ok := c.(string); ok {
				cmds = append(cmds, s)
			}
		}
		var differs []string // the read-back found these values differ (#947): drift, the job still succeeded
		list, _ = d["differs"].([]any)
		for _, c := range list {
			if s, ok := c.(string); ok {
				differs = append(differs, s)
			}
		}
		drift := ""
		if len(differs) > 0 {
			drift = "differs: " + strings.Join(differs, ", ")
		}
		return join(strings.Join(cmds, "; "), drift, dTx(d, "transaction")), true
	case "transaction.start":
		n, _ := dInt(d, "devices")
		return join(count(n, "device", "devices"), dStr(d, "release")), true
	case "transaction.scheduled_start":
		late, _ := dInt(d, "late_seconds")
		out := join(dStr(d, "device"), plannedSummary(d))
		if late >= 60 {
			out = join(out, fmt.Sprintf("%d min late", late/60))
		}
		return out, true
	case "transaction.cancel":
		n, _ := dInt(d, "devices")
		running, _ := dInt(d, "running")
		out := join(count(n, "device", "devices"), plannedSummary(d))
		if _, one := d["job"]; one {
			// One job of the transaction, not the whole transaction: say which device.
			dev := dStr(d, "device")
			if dev == "" {
				dev = "#" + dStr(d, "device_id")
			}
			out = join("1 device of the job: "+dev, plannedSummary(d))
		}
		if running > 0 {
			out = join(out, fmt.Sprintf("%d running, stops after its step", running))
		}
		return out, true
	}
	return "", false
}

// importParts is ": 27 new, 3 updated" from value and word pairs; a pair of zero is left out, and nothing is
// left of the lead when every pair is zero.
func importParts(lead string, pairs ...any) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		if n := pairs[i].(int); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, pairs[i+1]))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return lead + strings.Join(parts, ", ")
}

// plannedSummary words the planned start of a scheduled update's entry: "planned Sat, Nov 7 at 03:00"; "" when
// the entry has none (an update that was not planned).
func plannedSummary(d map[string]any) string {
	t, err := time.Parse(time.RFC3339, dStr(d, "planned_start"))
	if err != nil {
		return ""
	}
	return "planned " + plannedAt(t)
}

// roleSentence says what happened to a role ("Signed in as admin"); no role recorded gives "" (the page draws "-").
func roleSentence(lead, role string) string {
	if role == "" {
		return ""
	}
	return lead + " " + role
}

// deviceFieldWords names the device fields that updateDetail (internal/inventory) records, as the edit form
// names them. A name that is not here (a field added later) stays as stored, with "_" as a space.
var deviceFieldWords = map[string]string{
	"name":         "name",
	"address":      "address",
	"port":         "port",
	"mac":          "MAC address",
	"topic":        "topic",
	"full_topic":   "full topic",
	"tags":         "tags",
	"notes":        "notes",
	"credentials":  "web login",
	"ota_excluded": "update exclusion",
	"mqtt":         "MQTT setting",
	"location":     "location",
}

// locationFieldWords names what location.update records as changed (#1342): the name and the fields of locexpect.
var locationFieldWords = map[string]string{
	"name":                     "name",
	locexpect.FieldBroker:      "broker host",
	locexpect.FieldAliases:     "broker’s other names",
	locexpect.FieldRanges:      "IP ranges",
	locexpect.FieldGroupTopics: "group topics",
	locexpect.FieldTimezone:    "time zone",
	locexpect.FieldNTP:         "time servers",
	locexpect.FieldLatitude:    "latitude",
	locexpect.FieldLongitude:   "longitude",
	locexpect.FieldOTABase:     "firmware address",
}

// changedSentence words the "changed" list of a device or location edit ("Changed the name and the tags") in the words of names. Only the names
// are read: the record holds no values, so notes and credentials never reach the page. A missing, null or empty
// list is a save that changed nothing (the upsert path records it that way).
func changedSentence(d map[string]any, names map[string]string, max int) string {
	ch, _ := d["changed"].([]any)
	var words []string
	for _, c := range ch {
		if name, ok := c.(string); ok {
			w, known := names[name]
			if !known {
				w = strings.ReplaceAll(name, "_", " ")
			}
			words = append(words, "the "+w)
		}
	}
	if len(words) == 0 {
		return "Nothing changed"
	}
	return listSentence("Changed ", words, true, max)
}

// settingLabels names the settings of a sysconfig audit record ({"changes":[{"key":..}]} or {"keys":[..]}) as
// the summary names them: the field's Noun where it has one (its Label is a sentence start such as "Keep audit
// entries for", #1698), else the label the settings page shows (sysconfig.Lookup, the same source). A key the code no longer knows stays as
// stored. Only the keys are read: the old and new values of the record are never shown here.
func settingLabels(d map[string]any, field string) []string {
	list, _ := d[field].([]any)
	var names []string
	for _, x := range list {
		key := ""
		switch v := x.(type) {
		case string:
			key = v
		case map[string]any:
			key = dStr(v, "key")
		}
		if key == "" {
			continue
		}
		if f, ok := sysconfig.Lookup(key); ok && f.Noun != "" {
			key = f.Noun
		} else if ok && f.Label != "" {
			key = f.Label
		}
		names = append(names, key)
	}
	return names
}

// settingsSentence is "Changed setting: X" or "Changed settings: X, Y"; "" when the record names none.
func settingsSentence(lead string, names []string, max int) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return lead + " setting: " + names[0]
	}
	return listSentence(lead+" settings: ", names, false, max)
}

// listSentence is lead followed by the names, as "a, b and c" (and) or "a, b, c". With max above 0 it names as
// many as fit in max characters and ends in "and N more", so a sentence the page generates is shortened in words
// and never cut in the middle (#1378); the whole list stays in the Details and the tooltip. It is the one place
// that rule is written.
func listSentence(lead string, names []string, and bool, max int) string {
	whole := lead + strings.Join(names, ", ")
	if and {
		whole = lead + joinAnd(names)
	}
	if max <= 0 || utf8.RuneCountInString(whole) <= max || len(names) < 2 {
		return whole
	}
	for n := len(names) - 1; n >= 1; n-- {
		short := lead + strings.Join(names[:n], ", ") + " and " + strconv.Itoa(len(names)-n) + " more"
		if utf8.RuneCountInString(short) <= max || n == 1 {
			return short
		}
	}
	return whole
}

// auditNameMax is the longest device name shown in the target cell.
const auditNameMax = 30

// auditTargetWithName leads the target text of a "proposal:<id>" target with the device name when the
// entry records one (ignore and restore do, older rows do not): "Kitchen Lamp (#12)". The cell is
// narrow and cuts its end, so the name comes first. The name is text a device announced on the
// network; templ escapes it where the cell is drawn. A "location:<id>" target is the location's name as the
// entry records it (create, update: the new name, delete), #1341; without one it stays "Location #<id>".
func auditTargetWithName(e model.AuditEvent, text string) string {
	kind, id, _ := strings.Cut(e.Target, ":")
	if kind != "proposal" && kind != "location" {
		return text
	}
	name := clip(dStr(detailOf(e.Detail), "name"), auditNameMax)
	if name == "" {
		return text
	}
	if kind == "location" {
		return name
	}
	return name + " (#" + id + ")"
}

// auditTargetText is the target as a person reads it. Devices and
// transactions are resolved by auditTarget; the rest of the known kinds are
// named here, anything else is shown as it is.
func auditTargetName(target string) string {
	kind, id, _ := strings.Cut(target, ":")
	switch target {
	case "":
		return ""
	case "fleet":
		return "All devices"
	case "inventory":
		return "Inventory"
	case "settings:system":
		return "System settings"
	case "policy:rules":
		return "Policy rules"
	}
	switch kind {
	case "backup":
		return "Backup #" + id
	case "scan":
		return "Network scan"
	case "proposal":
		return "Discovered device #" + id
	case "location":
		return "Location #" + id
	case "artifact":
		return "Firmware file #" + id
	case "release":
		return "Release " + id
	case "firmware":
		if rel, file, ok := strings.Cut(id, "/"); ok {
			return file + " (" + rel + ")"
		}
	}
	return target
}
