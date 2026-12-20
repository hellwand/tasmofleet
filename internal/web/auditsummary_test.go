package web

import (
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// Why: the audit table is read by people. Each action type gets a short
// summary that adds information (a count, a version, a command) and never
// repeats what the Action and Target columns already say; failures show their
// reason there, because the Result column is only a status badge.
func TestAuditSummaryPerActionType(t *testing.T) {
	ev := func(action, target, result, detail string) model.AuditEvent {
		return model.AuditEvent{Action: action, Target: target, Result: result, Detail: detail}
	}
	cases := []struct {
		name   string
		e      model.AuditEvent
		label  string
		status string
		want   string
	}{
		{"login local", ev("auth.login.local", "", "ok", ""), "Signed in", "ok", ""},
		{"login sso", ev("auth.login.oidc", "", "ok", `{"user":"alice","role":"admin"}`), "Signed in with SSO", "ok", "Signed in as admin"},
		{"login sso denied", ev("auth.login.oidc", "", "denied: no matching group", `{"user":"x"}`), "Signed in with SSO", "refused", "No matching group"},
		{"logout", ev("auth.logout", "", "ok", ""), "Signed out", "ok", ""},
		{"recheck role", ev("auth.session.recheck", "", "role changed", `{"role":"operator"}`), "Session re-check", "ok", "Role is now operator"},
		{"recheck ended", ev("auth.session.recheck", "", "denied: refresh failed", ""), "Session re-check", "refused", "Refresh failed"},
		{"stepup password", ev("account.stepup", "", "ok", ""), "Confirm identity", "ok", "via password"},
		{"stepup sso", ev("account.stepup", "", "ok", `{"method":"oidc"}`), "Confirm identity", "ok", "via SSO"},
		{"stepup wrong", ev("account.stepup", "", "denied: wrong password", ""), "Confirm identity", "refused", "Wrong password"},
		{"password change", ev("account.password.change", "", "ok", ""), "Password change", "ok", ""},
		{"user create", ev("account.create", "", "ok", `{"user":"alice"}`), "Create user", "ok", "alice"},
		{"user delete", ev("account.delete", "", "ok", `{"user":"bob"}`), "Delete user", "ok", "bob"},
		{"backup", ev("backup.create", "device:1", "ok", `{"files":3,"firmware":"16.0.0"}`), "Backup", "ok", "3 files · 16.0.0"},
		{"bulk backup start", ev("backup.bulk.start", "transaction:5", "ok", `{"devices":[1,2],"skipped":1,"keep":false,"label":""}`), "Start backups", "ok", "2 devices · 1 left out"},
		{"bulk backup kept", ev("backup.bulk.start", "transaction:5", "ok", `{"devices":[1],"skipped":0,"keep":true,"label":"before 16"}`), "Start backups", "ok", "1 device · kept · label before 16"},
		{"bulk command start", ev("command.bulk.start", "transaction:6", "ok", `{"devices":[1,2,3],"skipped":0}`), "Start command run", "ok", "3 devices"},
		{"prune now", ev("backup.prune_now", "fleet", "ok", `{"runs":8,"files":24}`), "Prune backups now", "ok", "8 backups"},
		{"delete deleted devices' backups", ev("backup.delete_orphans", "orphans", "ok", `{"runs":1,"files":3}`), "Delete backups of deleted devices", "ok", "1 backup"},
		{"delete unreferenced", ev("backup.delete_unreferenced", "unreferenced", "ok", `{"files":5}`), "Delete unreferenced files", "ok", "5 files"},
		{"backup one file", ev("backup.create", "device:1", "ok", `{"files":1,"firmware":"15.1.0"}`), "Backup", "ok", "1 file · 15.1.0"},
		{"backup failed", ev("backup.create", "device:1", "tasmota: timeout", `{"files":0}`), "Backup", "failed", "The device did not answer in time"},
		{"backup download", ev("backup.download", "backup:12", "ok", `{"device":1,"kind":"snapshot"}`), "Backup download", "ok", "Snapshot"},
		{"command", ev("command.send", "device:1", "ok", `{"command":"Status 2","class":"read"}`), "Console command", "ok", "Status 2"},
		{"command refused", ev("command.rejected", "device:1", "refused: not allowed for operators", `{"command":"Reset 1"}`), "Console command refused", "refused", "Not allowed for operators"},
		{"power", ev("device.power", "device:1", "ok", `{"relay":2,"action":"ON","via":"mqtt","state":"ON"}`), "Power", "ok", "relay 2 on · mqtt"},
		{"device create", ev("device.create", "device:1", "ok", `{"name":"x","address":"172.31.13.5"}`), "Add device", "ok", "172.31.13.5"},
		{"device create upsert", ev("device.create", "device:1", "ok", `{"address":"172.31.13.5","via":"upsert"}`), "Add device", "ok", "172.31.13.5 · upsert"},
		{"device update names", ev("device.update", "device:1", "ok", `{"changed":["notes","ota_excluded"]}`), "Edit device", "ok", "Changed the notes and the update exclusion"},
		{"device update one field", ev("device.update", "device:1", "ok", `{"changed":["name"]}`), "Edit device", "ok", "Changed the name"},
		{"device update two fields", ev("device.update", "device:1", "ok", `{"changed":["name","tags"]}`), "Edit device", "ok", "Changed the name and the tags"},
		{"device update three fields", ev("device.update", "device:1", "ok", `{"changed":["name","notes","topic"]}`), "Edit device", "ok", "Changed the name, the notes and the topic"},
		{"device update every word", ev("device.update", "device:1", "ok", `{"changed":["mac","port","full_topic","credentials","mqtt"]}`), "Edit device", "ok", "Changed the MAC address, the port, the full topic, the web login and the MQTT setting"},
		{"device update credentials", ev("device.update", "device:1", "ok", `{"changed":["credentials"]}`), "Edit device", "ok", "Changed the web login"},
		{"device update unknown field", ev("device.update", "device:1", "ok", `{"changed":["foo_bar"]}`), "Edit device", "ok", "Changed the foo bar"},
		{"device update nothing (recorded as null)", ev("device.update", "device:1", "ok", `{"changed":null}`), "Edit device", "ok", "Nothing changed"},
		{"device update nothing (upsert)", ev("device.update", "device:1", "ok", `{"changed":null,"via":"upsert"}`), "Edit device", "ok", "Nothing changed"},
		{"device update nothing (empty list)", ev("device.update", "device:1", "ok", `{"changed":[]}`), "Edit device", "ok", "Nothing changed"},
		{"device update address", ev("device.update", "device:1", "ok", `{"changed":["address"],"address_from":"172.31.13.5","address_to":"172.31.13.6"}`), "Edit device", "ok", "172.31.13.5 → 172.31.13.6"},
		{"device moved to another location (#1341)", ev("device.update", "device:1", "ok", `{"changed":["location"],"location_from":"Home base","location_to":"Shed"}`), "Edit device", "ok", "Changed the location"},
		{"location create (#1341)", ev("location.create", "location:3", "ok", `{"name":"Shed"}`), "Add location", "ok", ""},
		{"location rename (#1341)", ev("location.rename", "location:3", "ok", `{"from":"Shed","to":"Garden shed","name":"Garden shed"}`), "Rename location", "ok", "Shed → Garden shed"},
		{"location renamed (#1342)", ev("location.update", "location:3", "ok", `{"changed":["name"],"from":"Shed","to":"Garden shed","name":"Garden shed"}`), "Edit location", "ok", "Shed → Garden shed"},
		{"location values (#1342)", ev("location.update", "location:3", "ok", `{"changed":["broker","ranges"],"name":"Shed"}`), "Edit location", "ok", "Changed the broker host and the IP ranges"},
		{"location renamed and changed (#1342)", ev("location.update", "location:3", "ok", `{"changed":["name","timezone"],"from":"Shed","to":"Hut","name":"Hut"}`), "Edit location", "ok", "Changed the name and the time zone"},
		{"location delete (#1341)", ev("location.delete", "location:3", "ok", `{"name":"Shed"}`), "Delete location", "ok", ""},
		{"device delete", ev("device.delete", "device:1", "ok", `{"name":"x","address":"172.31.13.5"}`), "Delete device", "ok", "172.31.13.5"},
		{"upsert refused", ev("device.upsert", "device:1", "inventory: matching device has a different MAC", `{"refused":"identity"}`), "Device seen", "refused", "address change – review"},
		{"upsert gone", ev("device.upsert", "device:1", "gone", `{"refused":"gone"}`), "Device seen", "refused", "device was removed meanwhile"},
		{"device setting", ev("settings.set", "device:1", "ok", `{"command":"SetOption4 1"}`), "Device setting", "ok", "SetOption4 1"},
		{"policy check", ev("policy.live", "fleet", "", `{"devices_read":12,"throttled":false}`), "Policy check", "ok", "12 devices read"},
		{"fix start", ev("policy.fix.start", "transaction:5", "ok", `{"devices":[1,2,3],"skipped":1}`), "Make compliant", "ok", "3 devices · 1 left out"},
		{"fix device", ev("policy.fix", "device:1", "ok", `{"transaction":5,"job":9,"commands":["PowerOnState 0","SetOption0 0"]}`), "Make compliant (device)", "ok", "PowerOnState 0; SetOption0 0 · TX-0005"},
		{"fix device drift", ev("policy.fix", "device:1", "ok", `{"transaction":5,"commands":["PowerOnState 0","SetOption0 0"],"differs":["SetOption0"]}`), "Make compliant (device)", "ok", "PowerOnState 0; SetOption0 0 · differs: SetOption0 · TX-0005"},
		{"fix device failed", ev("policy.fix", "device:1", "the device is unreachable", `{"transaction":5,"commands":["SaveData 0"]}`), "Make compliant (device)", "failed", "The device is unreachable"},
		{"rules save", ev("policy.rules.save", "policy:rules", "ok", `{"version":7,"revert_of":0,"rules":12,"changes":[{"kind":"added"},{"kind":"removed"}]}`), "Save policy rules", "ok", "v7 · 12 rules · 2 changes"},
		{"rules revert", ev("policy.rules.revert", "policy:rules", "ok", `{"version":8,"revert_of":3,"rules":10,"changes":[]}`), "Revert policy rules", "ok", "v8 from v3 · 10 rules · 0 changes"},
		{"sysconfig", ev("sysconfig.update", "settings:system", "ok", `{"changes":[{"key":"BACKUP_KEEP","old":"5","new":"7"},{"key":"POLL_INTERVAL"}]}`), "System settings", "ok", "Changed settings: Backups kept per device, HTTP check interval"},
		{"sysconfig reset", ev("sysconfig.reset", "settings:system", "ok", `{"changes":[{"key":"BACKUP_KEEP","old":"4","new":"10"}]}`), "Settings reset", "ok", "Changed setting: Backups kept per device"},
		{"sysconfig denied", ev("sysconfig.update", "settings:system", "denied: step-up required", `{"changes":[]}`), "System settings", "refused", "Step-up required"},
		{"snapshot download with key", ev("snapshot.download", "database", "ok", `{"with_key":true,"file":"tasmofleet-20261031-0300.tar","bytes":10}`), "Database snapshot download", "ok", "tasmofleet-20261031-0300.tar · with secret.key"},
		{"env import", ev("sysconfig.env_import", "settings:system", "ok", `{"keys":["MQTT_URL"]}`), "Settings from environment", "ok", "From the environment: Broker URL"},
		{"restore start", ev("restore.start", "device:1", "ok", `{"restore":4,"info":"backup 9 (16.0.0)"}`), "Restore", "ok", "backup 9 (16.0.0)"},
		{"restore finish", ev("restore.finish", "device:1", "ok", `{"restore":4,"info":"settings restored"}`), "Restore finished", "ok", "settings restored"},
		{"restore download", ev("restore.download", "device:1", "ok", `{"restore":4}`), "Restore download", "ok", "served once"},
		{"scan start", ev("discovery.scan_start", "scan:s1", "ok", `{"cidrs":["172.31.13.0/24"],"probes":254}`), "Network scan", "ok", "172.31.13.0/24 · 254 probes"},
		{"scan end", ev("discovery.scan_end", "scan:s1", "ok", `{"state":"done","hits":3}`), "Network scan finished", "ok", "Found 3 devices"},
		{"scan refused", ev("discovery.scan_refused", "", "refused: outside device networks", `{"cidrs":["10.0.0.0/8"]}`), "Network scan refused", "refused", "Outside device networks"},
		{"accept", ev("discovery.accept", "proposal:5", "ok", `{"kind":"address-change","mac":"aa","address":"172.31.13.9"}`), "Accept discovered device", "ok", "Known device – address changed · 172.31.13.9"},
		{"dismiss", ev("discovery.dismiss", "proposal:5", "ok", `{"kind":"new","name":"Lamp","mac":"aa","address":"172.31.13.9"}`), "Ignore discovered device", "ok", "New device · 172.31.13.9"},
		{"undismiss", ev("discovery.undismiss", "proposal:5", "ok", `{"kind":"address-change","name":"Lamp","mac":"aa","address":"172.31.13.9"}`), "Show discovered device again", "ok", "Known device – address changed · 172.31.13.9"},
		{"dismiss before the detail existed", ev("discovery.dismiss", "proposal:5", "ok", `{}`), "Ignore discovered device", "ok", ""},
		{"firmware delete", ev("firmware.delete", "artifact:7", "ok", `{"release":"16.0.0","file":"tasmota.bin.gz","size":1}`), "Delete firmware file", "ok", "16.0.0 · tasmota.bin.gz"},
		{"firmware delete refused", ev("firmware.delete", "artifact:7", "refused: needed by transaction #3", `{}`), "Delete firmware file", "refused", "Needed by transaction #3"},
		{"prefetch", ev("firmware.prefetch", "release:16.0.0", "ok", `{"files":5}`), "Download firmware", "ok", "5 files"},
		{"custom upload", ev("firmware.custom.upload", "firmware:1.2.3/tasmota.bin", "ok", `{"label":"my build","release":"1.2.3"}`), "Upload firmware", "ok", "my build · 1.2.3"},
		{"builder profile", ev("firmware.builder.profile.create", "build-profile:3", "ok", `{"name":"garage","tasmota":"v15.0.1","files":["user_config_override.h"]}`), "Add build profile", "ok", "garage · v15.0.1"},
		{"builder profile changed", ev("firmware.builder.profile.update", "build-profile:3", "ok", `{"name":"garage","tasmota":"v15.1.0"}`), "Change build profile", "ok", "garage · v15.1.0"},
		{"builder profile deleted", ev("firmware.builder.profile.delete", "build-profile:3", "ok", `{"name":"garage","tasmota":"v15.1.0"}`), "Delete build profile", "ok", "garage · v15.1.0"},
		{"builder start", ev("firmware.builder.build.start", "build:7", "ok", `{"profile":"garage","tasmota":"v15.1.0"}`), "Start firmware build", "ok", "garage · v15.1.0"},
		{"builder rebuild for a release", ev("firmware.builder.build.rebuild", "build:8", "ok", `{"profile":"garage","tasmota":"v16.0.0","from":"v15.1.0","env":"tasmota"}`), "Rebuild for a new Tasmota release", "ok", "garage · v16.0.0"},
		{"shared part", ev("firmware.builder.shared.create", "build-profile:4", "ok", `{"name":"home","fields":["mqtt_host","mqtt_password"]}`), "Add shared part", "ok", "home"},
		{"shared part changed", ev("firmware.builder.shared.update", "build-profile:4", "ok", `{"name":"home","fields":["sta_pass1"]}`), "Change shared part", "ok", "home"},
		{"shared part deleted", ev("firmware.builder.shared.delete", "build-profile:4", "ok", `{"name":"home"}`), "Delete shared part", "ok", "home"},
		{"builder cancel", ev("firmware.builder.build.cancel", "build:7", "ok", `{"profile":"garage"}`), "Cancel firmware build", "ok", "garage"},
		{"builder end", ev("firmware.builder.build.end", "build:7", "ok", `{"profile":"garage","label":"garage #7","release":"15.1.0","artifact":12}`), "Firmware build ended", "ok", "garage #7 · 15.1.0"},
		{"builder end failed", ev("firmware.builder.build.end", "build:7", "failed", `{"profile":"garage","state":"failed","reason":"the build failed: exit 1"}`), "Firmware build ended", "failed", "the build failed: exit 1"},
		{"builder save refused", ev("firmware.builder.profile.create", "", "refused", `{"name":"garage","reason":"A profile with that name exists. Choose another name."}`), "Add build profile", "refused", "A profile with that name exists. Choose another name."},
		{"custom upload refused", ev("firmware.custom.upload", "", "refused", `{"reason":"not a Tasmota image"}`), "Upload firmware", "refused", "not a Tasmota image"},
		{"custom use", ev("firmware.custom.use", "transaction:3", "ok", `{"label":"my build","devices":2}`), "Use uploaded firmware", "ok", "my build · 2 devices"},
		{"import", ev("import.tasmoadmin", "inventory", "ok", `{"rows":30,"created":27,"updated":3,"failed":0}`), "TasmoAdmin import", "ok", "Imported 30 devices: 27 new, 3 updated"},
		{"retry", ev("transaction.retry", "transaction:3", "ok", `{"retry_of":3,"batch":4,"devices":[1,2]}`), "Retry job", "ok", "2 devices · as TX-0004"},
		{"start", ev("transaction.start", "transaction:12", "ok", `{"devices":5,"release":"16.1.0"}`), "Start update", "ok", "5 devices · 16.1.0"},
		{"an unknown type has no summary: its details are not dumped as key=value (#1118)", ev("thing.happened", "x:1", "ok", `{"b":2,"a":"x","nested":{"k":1}}`), "Thing happened", "ok", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := auditLabel(c.e.Action); got != c.label {
				t.Errorf("label = %q, want %q", got, c.label)
			}
			if got := auditStatus(c.e); got != c.status {
				t.Errorf("status = %q, want %q", got, c.status)
			}
			if got := auditSummary(c.e); got != c.want {
				t.Errorf("summary = %q, want %q", got, c.want)
			}
			short := auditShort(c.e)
			if utf8.RuneCountInString(short) > auditSummaryMax || strings.ContainsAny(short, "\n\r") {
				t.Errorf("short summary %q breaks the one-line limit", short)
			}
			if c.status == auditOK && short != "" && (strings.EqualFold(short, c.label) || strings.EqualFold(short, auditTargetName(c.e.Target))) {
				t.Errorf("summary %q repeats the action or target", short)
			}
		})
	}
}

// Why (#1378): a long command must never widen the row, so text somebody typed is cut with an ellipsis and
// the full text stays in the tooltip. It is cut after a whole word: "Delay 1…" reads like a command that
// was never meant, "Delay…" reads as cut. A single word longer than the limit has no boundary and is cut inside.
func TestAuditSummaryIsClippedToOneLine(t *testing.T) {
	const cmd = "Backlog Power1 1; Delay 10; Power1 0; Delay 10; Power2 1; Delay 10; Power2 0; Delay 10; Power3 1"
	long := model.AuditEvent{Action: "command.send", Result: "ok", Detail: `{"command":"` + cmd + `"}`}
	short := auditShort(long)
	if utf8.RuneCountInString(short) > auditSummaryMax || !strings.HasSuffix(short, "…") {
		t.Fatalf("short = %q", short)
	}
	cut := strings.TrimSuffix(short, "…")
	if !strings.HasPrefix(cmd, cut+" ") {
		t.Errorf("the cut %q does not end at a word boundary of the command", cut)
	}
	if !strings.Contains(auditSummary(long), "Power3 1") {
		t.Fatal("the full text must stay available")
	}
	if got := clip(strings.Repeat("x", 100), 10); got != strings.Repeat("x", 9)+"…" {
		t.Errorf("one long word is cut inside: %q", got)
	}
}

// Why (#1378): a sentence the page writes must never be cut: "Changed the full top…" is neither a sentence nor
// the data. auditSummaryMax is the longest sentence for three changed device fields, so any three read whole,
// and the limit is not a guess that a longer field word would quietly break: this test measures it, and
// fails when the limit is longer than the longest sentence (a stale limit) as well as shorter.
func TestAuditSummaryLimitFitsThreeChangedFields(t *testing.T) {
	var keys []string
	for k := range deviceFieldWords {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	longest := 0
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			for k := j + 1; k < len(keys); k++ {
				e := model.AuditEvent{Action: "device.update", Result: "ok", Detail: `{"changed":["` + keys[i] + `","` + keys[j] + `","` + keys[k] + `"]}`}
				full := auditSummary(e)
				longest = max(longest, utf8.RuneCountInString(full))
				if got := auditShort(e); got != full || strings.Contains(got, "more") {
					t.Errorf("three fields %v %v %v: short %q differs from %q", keys[i], keys[j], keys[k], got, full)
				}
			}
		}
	}
	if longest != auditSummaryMax {
		t.Errorf("the longest sentence for three fields has %d characters, auditSummaryMax is %d", longest, auditSummaryMax)
	}
}

// Why (#1378): more names than fit are shortened in words ("and 7 more"), never cut: the cell keeps every
// name it shows whole and says that there are more, and the tooltip (auditSummary) still lists all of them.
// The same holds for the settings list, whose names are the settings page's labels.
func TestAuditSummaryShortensLongListsInWords(t *testing.T) {
	var fields, keys []string
	for k := range deviceFieldWords {
		fields = append(fields, `"`+k+`"`)
	}
	sort.Strings(fields)
	for _, f := range sysconfig.Fields() {
		if len(keys) < 6 {
			keys = append(keys, `{"key":"`+f.Key+`"}`)
		}
	}
	var envKeys []string
	for _, f := range sysconfig.Fields() {
		envKeys = append(envKeys, `"`+f.Key+`"`)
	}
	for name, e := range map[string]model.AuditEvent{
		"device edit": {Action: "device.update", Result: "ok", Detail: `{"changed":[` + strings.Join(fields, ",") + `]}`},
		"settings":    {Action: "sysconfig.update", Result: "ok", Detail: `{"changes":[` + strings.Join(keys, ",") + `]}`},
		// Why: the environment import is a generated sentence of setting labels like the settings one, so it is
		// never cut in the middle of a label either.
		"environment import": {Action: "sysconfig.env_import", Result: "ok", Detail: `{"keys":[` + strings.Join(envKeys, ",") + `]}`},
	} {
		short, full := auditShort(e), auditSummary(e)
		if strings.Contains(short, "…") || utf8.RuneCountInString(short) > auditSummaryMax || !regexp.MustCompile(` and \d+ more$`).MatchString(short) {
			t.Errorf("%s: the cell reads %q, want whole names and \"and N more\" within %d characters", name, short, auditSummaryMax)
		}
		if strings.Contains(full, "more") || utf8.RuneCountInString(full) <= auditSummaryMax {
			t.Errorf("%s: the tooltip must name everything, got %q", name, full)
		}
	}
	// the list helper alone: one name, and a list that fits, are written whole
	if got := listSentence("Changed ", []string{"the name"}, true, 5); got != "Changed the name" {
		t.Errorf("one name is never shortened: %q", got)
	}
	if got := listSentence("Changed ", []string{"the name", "the tags"}, true, 0); got != "Changed the name and the tags" {
		t.Errorf("no limit writes everything: %q", got)
	}
}

// Why: the Result column carries one of three statuses and nothing else, so a
// failure is never mistaken for a refusal: a refused attempt is the system
// working as designed, a failure needs a look.
func TestAuditStatusSeparatesRefusedFromFailed(t *testing.T) {
	for result, want := range map[string]string{
		"ok": auditOK, "role changed": auditOK, "refused: no": auditRefused, "denied: rate limited": auditRefused,
		"forbidden": auditRefused, "tasmota: timeout": auditFailed, "error: boom": auditFailed, "interrupted: x": auditFailed,
	} {
		if got := auditStatus(model.AuditEvent{Result: result}); got != want {
			t.Errorf("status(%q) = %q, want %q", result, got, want)
		}
	}
}

// Why: the target column shows names, not keys, for every kind the audit log writes.
func TestAuditTargetNames(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "fleet": "All devices", "settings:system": "System settings", "backup:12": "Backup #12",
		"scan:abc": "Network scan", "proposal:5": "Discovered device #5", "artifact:7": "Firmware file #7",
		"firmware:16.0.0/tasmota.bin.gz": "tasmota.bin.gz (16.0.0)", "release:16.0.0": "Release 16.0.0", "weird": "weird",
		"location:3": "Location #3",
	} {
		if got := auditTargetName(in); got != want {
			t.Errorf("auditTargetName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Why (#1341): the audit log names a location by the name it had when the entry was written (a create, rename or
// delete records it), so a person reads "Shed", not an id; an entry without the name falls back to "Location #3".
// Other kinds of target are not touched.
func TestAuditTargetNamesTheLocation(t *testing.T) {
	for _, c := range []struct {
		e    model.AuditEvent
		want string
	}{
		{model.AuditEvent{Target: "location:3", Detail: `{"name":"Shed"}`}, "Shed"},
		{model.AuditEvent{Target: "location:3", Detail: `{"from":"Shed","to":"Garden shed","name":"Garden shed"}`}, "Garden shed"},
		{model.AuditEvent{Target: "location:3", Detail: `{}`}, "Location #3"},
		{model.AuditEvent{Target: "location:3", Detail: ``}, "Location #3"},
		{model.AuditEvent{Target: "backup:3", Detail: `{"name":"Shed"}`}, "Backup #3"},
	} {
		text, _ := auditTarget(c.e.Target, nil, "")
		if got := auditTargetWithName(c.e, text); got != c.want {
			t.Errorf("target of %+v = %q, want %q", c.e, got, c.want)
		}
	}
}
