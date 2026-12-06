package mqttbus

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The broker ACL guide (docs/mqtt-broker-acl.md, #840) tells people which topics to open for TasmoFleet. If it is
// wrong the way that hurts is silent: a rule too narrow and TasmoFleet's reads, commands or backups stop working; a rule
// too wide and the ACL the page promises keeps nobody out. These tests read the guide's ACL blocks as they stand and
// hold them against the topics this package really subscribes to and publishes to, and against what the page says
// Home Assistant never gets. (tools/mqtt-acl-check.sh runs the same blocks against a real broker.)

type aclRule struct{ access, topic string } // access: read, write, readwrite, deny

// guideBlock returns the content of the fenced block of the guide with the given info string.
func guideBlock(t *testing.T, info string) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/mqtt-broker-acl.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "\n```"+info+"\n")
	if !ok {
		t.Fatalf("docs/mqtt-broker-acl.md has no ```%s block", info)
	}
	block, _, _ := strings.Cut(after, "\n```")
	return block
}

// guideACL returns the rules per login of the fenced block with the given info string.
func guideACL(t *testing.T, info string) map[string][]aclRule {
	t.Helper()
	block := guideBlock(t, info)
	rules := map[string][]aclRule{}
	user := ""
	for line := range strings.SplitSeq(block, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		switch f[0] {
		case "user":
			user = f[1]
		case "topic":
			if user == "" || len(f) != 3 {
				t.Fatalf("%s: %q is not a rule of a user", info, line)
			}
			rules[user] = append(rules[user], aclRule{f[1], f[2]})
		case "pattern":
			// applies to every login with %u as its name: not a rule of one user
		default:
			t.Fatalf("%s: unknown line %q", info, line)
		}
	}
	return rules
}

// covers reports whether the ACL topic pattern allows everything the MQTT filter f can match.
func covers(pat, f []string) bool {
	switch {
	case len(pat) == 0:
		return len(f) == 0
	case pat[0] == "#":
		return true
	case len(f) == 0 || f[0] == "#":
		return false
	case pat[0] == "+":
		return covers(pat[1:], f[1:])
	case f[0] == "+":
		return false
	}
	return pat[0] == f[0] && covers(pat[1:], f[1:])
}

// allows reports whether the login may do access (read or write) on the topic or filter: some rule of the right kind
// covers it and no deny rule does.
func allows(rules []aclRule, access, topic string) bool {
	f := strings.Split(topic, "/")
	ok := false
	for _, r := range rules {
		if !covers(strings.Split(r.topic, "/"), f) {
			continue
		}
		if r.access == "deny" {
			return false
		}
		if r.access == access || r.access == "readwrite" {
			ok = true
		}
	}
	return ok
}

func TestGuideACLCoversExactlyWhatTasmoFleetSubscribesAndPublishes(t *testing.T) {
	codec, _ := NewTopicCodec("", [3]string{})
	for _, info := range guideVariants {
		can := guideCan(t, info)
		for _, filter := range codec.Filters() {
			if !can("tasmofleet", "read", filter) {
				t.Errorf("%s: TasmoFleet subscribes to %q but the guide's rules do not allow reading it", info, filter)
			}
		}
		for _, cmd := range []string{"Power", "FileDownload", "FileUpload", "Backlog", "WebPassword"} {
			if topic := codec.Command("kitchen", cmd); !can("tasmofleet", "write", topic) {
				t.Errorf("%s: TasmoFleet publishes to %q but the guide's rules do not allow writing it", info, topic)
			}
		}
		// it never reads commands, so the guide must not hand it that (least privilege)
		if can("tasmofleet", "read", "cmnd/kitchen/Power") || can("tasmofleet", "read", "#") {
			t.Errorf("%s: the guide lets TasmoFleet read commands or everything", info)
		}
	}
}

// Why: the page's promise is that Home Assistant may send commands but never reads one, and never receives the dump of
// a backup or restore. A line that gives it back `#` or `cmnd/#` would leave the page's check passing nowhere and the
// secrets readable by every automation in Home Assistant.
func TestGuideACLKeepsHomeAssistantAwayFromCommandsAndTransfers(t *testing.T) {
	for _, info := range guideVariants {
		can := guideCan(t, info)
		if !can("homeassistant", "write", "cmnd/kitchen/Power") {
			t.Errorf("%s: Home Assistant cannot send commands", info)
		}
		for _, topic := range []string{"cmnd/kitchen/WebPassword", "cmnd/#", "#", "stat/kitchen/FILEDOWNLOAD", "stat/kitchen/FILEUPLOAD"} {
			if can("homeassistant", "read", topic) {
				t.Errorf("%s: Home Assistant may read %q", info, topic)
			}
		}
		for _, topic := range []string{"tele/#", "stat/kitchen/RESULT", "tasmota/discovery/AABBCCDDEEFF/config"} {
			if !can("homeassistant", "read", topic) {
				t.Errorf("%s: the Tasmota integration needs to read %q", info, topic)
			}
		}
	}
}

// Why: the devices' login reads commands, and nothing else; if it could read all of stat/ or tele/ one stolen device
// would see every device's replies.
func TestGuideACLDevicesReadOnlyCommands(t *testing.T) {
	dev := guideACL(t, "acl")["tasmota"]
	if !allows(dev, "read", "cmnd/kitchen/#") || !allows(dev, "write", "stat/kitchen/RESULT") || !allows(dev, "write", "tele/kitchen/LWT") ||
		!allows(dev, "write", "tasmota/discovery/AABBCCDDEEFF/config") {
		t.Error("the devices' login lacks what Tasmota needs")
	}
	for _, topic := range []string{"stat/#", "tele/#", "#"} {
		if allows(dev, "read", topic) {
			t.Errorf("the devices' login may read %q", topic)
		}
	}
	for _, topic := range []string{"cmnd/kitchen/Power"} {
		if allows(dev, "write", topic) {
			t.Errorf("the devices' login may write %q", topic)
		}
	}
}

func TestCoversTopicPatterns(t *testing.T) {
	for _, tc := range []struct {
		pat, f string
		want   bool
	}{
		{"tele/#", "tele/+/#", true}, {"tele/#", "tele/a/LWT", true}, {"tele/#", "#", false}, {"tele/#", "tele", true},
		{"tasmota/discovery/+/config", "tasmota/discovery/+/config", true}, {"tasmota/discovery/+/config", "tasmota/discovery/+/sensors", false},
		{"+/a", "+/a", true}, {"x/a", "+/a", false}, {"#", "cmnd/#", true},
	} {
		if got := covers(strings.Split(tc.pat, "/"), strings.Split(tc.f, "/")); got != tc.want {
			t.Errorf("covers(%q, %q) = %v, want %v", tc.pat, tc.f, got, tc.want)
		}
	}
}

// ---- Dynamic Security (the guide's dynsec blocks) ----
//
// The guide gives the same rules as ctrl commands for the Dynamic Security plugin of the broker (version 2.1). Only the
// SHAPE is read here (which role holds which ACL, at which priority, what the defaults are); what the broker really
// does with them is tried by tools/mqtt-acl-check.sh against a real broker, so the broker's own rules are not
// copied into this test.

// guideVariants are the blocks of the guide that must give TasmoFleet and Home Assistant the same rights.
var guideVariants = []string{"acl", "acl-strict", "dynsec", "dynsec-strict"}

type dynACL struct {
	typ, topic string
	allow      bool
	prio       int
}

type dynGuide struct {
	defaults map[string]bool     // setDefaultACLAccess: publishClientSend, publishClientReceive, subscribe, unsubscribe
	roles    map[string][]dynACL // createRole + addRoleACL
	clients  map[string][]string // createClient + addClientRole
	removed  map[string][]string // removeRoleACL: role -> "type topic"
}

// ctrlTool is the broker's control tool; the linter's word list takes its first half for a misspelling.
const ctrlTool = "mosquitto_ctrl" //nolint:misspell // the tool's real name

// dynSecBlocks is what each variant loads, in the order the guide says to run it.
var dynSecBlocks = map[string][]string{
	"dynsec":        {"dynsec", "dynsec-devices"},
	"dynsec-strict": {"dynsec", "dynsec-strict"},
}

// shellFields splits a line the way sh does for the lines of the guide: a word that starts with an unquoted # begins a
// comment, and single quotes group a word and vanish. A reader pastes these lines into a shell, so a `#` that is
// not quoted would reach the tool as nothing at all; splitting on white space alone cannot see that.
func shellFields(line string) []string {
	var fields []string
	var word strings.Builder
	inWord, quoted := false, false
	for _, r := range line {
		switch {
		case r == '\'':
			quoted, inWord = !quoted, true
		case quoted:
			word.WriteRune(r)
		case r == ' ' || r == '\t':
			if inWord {
				fields = append(fields, word.String())
				word.Reset()
				inWord = false
			}
		case r == '#' && !inWord:
			return fields
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		fields = append(fields, word.String())
	}
	return fields
}

func guideDynSec(t *testing.T, variant string) *dynGuide {
	t.Helper()
	// what `dynsec init` leaves: send and subscribe closed, receive and unsubscribe open
	g := &dynGuide{
		defaults: map[string]bool{"publishClientSend": false, "publishClientReceive": true, "subscribe": false, "unsubscribe": true},
		roles:    map[string][]dynACL{}, clients: map[string][]string{}, removed: map[string][]string{},
	}
	for _, info := range dynSecBlocks[variant] {
		for line := range strings.SplitSeq(guideBlock(t, info), "\n") {
			f := shellFields(line)
			if len(f) == 0 {
				continue
			}
			if len(f) < 3 || f[0] != ctrlTool || f[1] != "dynsec" {
				t.Fatalf("%s: %q is not a `%s dynsec ...` line", info, line, ctrlTool)
			}
			// the same set as tools/mqtt-acl-check.sh refuses; keep the two lists in step
			if strings.ContainsAny(line, "\"\\;&|$`<>()") {
				t.Fatalf("%s: %q: shellFields reads plain words and single quotes only; this is shell syntax", info, line)
			}
			args := f[3:]
			switch f[2] {
			case "setDefaultACLAccess":
				if len(args) != 2 || (args[1] != "allow" && args[1] != "deny") {
					t.Fatalf("%s: bad line %q", info, line)
				}
				g.defaults[args[0]] = args[1] == "allow"
			case "createRole":
				if len(args) < 1 {
					t.Fatalf("%s: bad line %q", info, line)
				}
				g.roles[args[0]] = nil
			case "addRoleACL":
				if len(args) < 4 || (args[3] != "allow" && args[3] != "deny") {
					t.Fatalf("%s: bad line %q", info, line)
				}
				a := dynACL{typ: args[1], topic: args[2], allow: args[3] == "allow"}
				if len(args) == 5 {
					if _, err := fmt.Sscanf(args[4], "%d", &a.prio); err != nil {
						t.Fatalf("%s: priority of %q: %v", info, line, err)
					}
				}
				g.roles[args[0]] = append(g.roles[args[0]], a)
			case "removeRoleACL":
				if len(args) != 3 {
					t.Fatalf("%s: bad line %q: removeRoleACL wants ROLE TYPE TOPIC", info, line)
				}
				g.removed[args[0]] = append(g.removed[args[0]], args[1]+" "+args[2])
			case "createClient":
				if len(args) < 1 {
					t.Fatalf("%s: bad line %q", info, line)
				}
				g.clients[args[0]] = nil
			case "addClientRole":
				if len(args) < 2 {
					t.Fatalf("%s: bad line %q", info, line)
				}
				g.clients[args[0]] = append(g.clients[args[0]], args[1])
			default:
				t.Fatalf("%s: unknown command in %q", info, line)
			}
		}
	}
	return g
}

// decide answers what the broker would answer for the client, in the broker's order: the ACL with the highest
// priority that matches decides, and the default access decides when none matches. typ is publishClientSend,
// publishClientReceive or subscribe (which covers subscribeLiteral and subscribePattern). %u is the client's name.
func (g *dynGuide) decide(client, typ, topic string) bool {
	var acls []dynACL
	for _, r := range g.clients[client] {
		for _, a := range g.roles[r] {
			if a.typ == typ || (typ == "subscribe" && (a.typ == "subscribePattern" || a.typ == "subscribeLiteral")) {
				a.topic = strings.ReplaceAll(a.topic, "%u", client)
				acls = append(acls, a)
			}
		}
	}
	sort.SliceStable(acls, func(i, j int) bool { return acls[i].prio > acls[j].prio })
	for _, a := range acls {
		if a.typ == "subscribeLiteral" && a.topic == topic || a.typ != "subscribeLiteral" && covers(strings.Split(a.topic, "/"), strings.Split(topic, "/")) {
			return a.allow
		}
	}
	return g.defaults[typ]
}

// guideCan returns the question "may this login read or write this topic or filter" for one block of the guide. Read
// is a SUBSCRIBE and the delivery to the subscriber: both must be open.
func guideCan(t *testing.T, variant string) func(user, access, topic string) bool {
	t.Helper()
	if _, ok := dynSecBlocks[variant]; ok {
		g := guideDynSec(t, variant)
		return func(user, access, topic string) bool {
			if access == "write" {
				return g.decide(user, "publishClientSend", topic)
			}
			return g.decide(user, "subscribe", topic) && g.decide(user, "publishClientReceive", topic)
		}
	}
	rules := guideACL(t, variant)
	return func(user, access, topic string) bool { return allows(rules[user], access, topic) }
}

// overlap reports whether some topic matches both filters.
func overlap(a, b []string) bool {
	switch {
	case len(a) > 0 && a[0] == "#", len(b) > 0 && b[0] == "#":
		return true
	case len(a) == 0 || len(b) == 0:
		return len(a) == len(b)
	case a[0] == "+" || b[0] == "+" || a[0] == b[0]:
		return overlap(a[1:], b[1:])
	}
	return false
}

// denyProblems lists the denies of a role that an overlapping allow of the same kind would beat (equal or higher
// priority): the broker takes the first match by priority, so such a deny does nothing.
func denyProblems(role string, acls []dynACL) []string {
	var out []string
	for _, d := range acls {
		if d.allow {
			continue
		}
		for _, a := range acls {
			if a.allow && a.typ == d.typ && a.prio >= d.prio && overlap(strings.Split(a.topic, "/"), strings.Split(d.topic, "/")) {
				out = append(out, fmt.Sprintf("%s: deny %s %s (priority %d) is not above allow %s (priority %d)", role, d.typ, d.topic, d.prio, a.topic, a.prio))
			}
		}
	}
	return out
}

// Why: what no ACL names falls to the defaults, and `dynsec init` leaves delivery open (publishClientReceive allow). A
// guide that does not set all three to deny turns every missing line into an open right, while the page promises the
// opposite: a login has nothing that it was not given.
func TestGuideDynSecClosesTheDefaults(t *testing.T) {
	for variant := range dynSecBlocks {
		g := guideDynSec(t, variant)
		for _, typ := range []string{"publishClientSend", "publishClientReceive", "subscribe"} {
			if g.defaults[typ] {
				t.Errorf("%s: the default access %s is not set to deny", variant, typ)
			}
		}
		// a login that no role names (and one with no rights) sees and sends nothing
		can := guideCan(t, variant)
		for _, access := range []string{"read", "write"} {
			if can("nobody", access, "cmnd/kitchen/WebPassword") || can("nobody", access, "#") {
				t.Errorf("%s: a client without a role may %s commands", variant, access)
			}
		}
	}
}

// Why: Dynamic Security takes the ACL with the highest priority that matches. A deny at the priority of the allow it
// overlaps (the default is 0) is ignored or decided by order, and Home Assistant would receive the backup dumps.
func TestGuideDynSecDenyOutranksOverlappingAllow(t *testing.T) {
	for variant := range dynSecBlocks {
		g := guideDynSec(t, variant)
		for client, roles := range g.clients {
			denies := false
			for _, r := range roles {
				for _, a := range g.roles[r] {
					denies = denies || !a.allow
				}
			}
			// The broker orders by role priority first, then by ACL priority inside the role. Keep every deny with
			// the allows it must beat in one role of a client that has only that role.
			if denies && len(roles) != 1 {
				t.Errorf("%s: client %s has a deny and %d roles: the priority of the ACLs is not comparable", variant, client, len(roles))
			}
		}
		for role, acls := range g.roles {
			for _, p := range denyProblems(role, acls) {
				t.Errorf("%s: %s", variant, p)
			}
		}
	}
	// the check itself: a deny at the allow's priority, or below it, is reported
	for _, prio := range []int{0, -1} {
		bad := []dynACL{{"publishClientReceive", "stat/#", true, 0}, {"publishClientReceive", "stat/+/FILEDOWNLOAD", false, prio}}
		if len(denyProblems("x", bad)) != 1 {
			t.Errorf("a deny at priority %d under an allow at 0 is not reported", prio)
		}
	}
	ok := []dynACL{{"publishClientReceive", "stat/#", true, 0}, {"publishClientReceive", "stat/+/FILEDOWNLOAD", false, 1}, {"publishClientSend", "stat/#", true, 0}}
	if p := denyProblems("x", ok); len(p) != 0 {
		t.Errorf("a deny above its allow is reported: %v", p)
	}
}

// Why: the default `admin` that `dynsec init` creates reads every message on the broker (`#`), commands and backup
// dumps included. The guide must take that away and keep what the control tool itself needs.
func TestGuideDynSecTrimsTheAdmin(t *testing.T) {
	for variant := range dynSecBlocks {
		g := guideDynSec(t, variant)
		have := strings.Join(g.removed["admin"], "|")
		for _, want := range []string{"publishClientReceive #", "subscribePattern #"} {
			if !strings.Contains("|"+have+"|", "|"+want+"|") {
				t.Errorf("%s: the guide does not remove %q from the admin role", variant, want)
			}
		}
		if strings.Contains(have, "$CONTROL") {
			t.Errorf("%s: the guide removes the control topic from the admin role: the control tool would get no answers", variant)
		}
	}
}

// Why: the page's "never reads commands" rule and the devices' reads must hold on Dynamic Security as well as on the
// file ACL; a device that can read another device's commands reads its passwords.
func TestGuideDynSecDevices(t *testing.T) {
	can := guideCan(t, "dynsec")
	if !can("tasmota", "read", "cmnd/kitchen/#") || !can("tasmota", "write", "stat/kitchen/RESULT") || !can("tasmota", "write", "tele/kitchen/LWT") ||
		!can("tasmota", "write", "tasmota/discovery/AABBCCDDEEFF/config") {
		t.Error("the devices' login lacks what Tasmota needs")
	}
	for _, topic := range []string{"stat/#", "tele/#", "#"} {
		if can("tasmota", "read", topic) {
			t.Errorf("the devices' login may read %q", topic)
		}
	}
	if can("tasmota", "write", "cmnd/kitchen/Power") {
		t.Error("the devices' login may write commands")
	}
}

// strictDevices returns the per-device logins of the acl-strict block: every login but the two named ones.
func strictDevices(t *testing.T) map[string][]aclRule {
	t.Helper()
	devs := map[string][]aclRule{}
	for user, rules := range guideACL(t, "acl-strict") {
		if user != "tasmofleet" && user != "homeassistant" {
			devs[user] = rules
		}
	}
	if len(devs) < 2 {
		t.Fatalf("acl-strict has %d per-device blocks, want at least 2 (one more than none shows that they differ)", len(devs))
	}
	return devs
}

var (
	macPart      = regexp.MustCompile(`^[0-9A-F]{12}$`)
	fallbackPart = regexp.MustCompile(`^DVES_[0-9A-F]{6}$`)
)

// Why: a device login that may write tasmota/discovery/# can announce itself as any device (forged discovery, T19);
// and Tasmota answers a command sent to its fallback topic on stat/<MqttClient>_fb, so a login with only
// stat/<topic> drops those answers and the device looks dead. Both are per device, as the broker allows %u only as a
// whole topic level.
func TestGuideStrictTiesDiscoveryAndFallbackToTheLogin(t *testing.T) {
	macs := map[string]bool{}
	for user, rules := range strictDevices(t) {
		var mac, fbRead, fbWrite string
		for _, r := range rules {
			parts := strings.Split(r.topic, "/")
			switch {
			case r.access == "write" && len(parts) > 2 && parts[0] == "tasmota" && parts[1] == "discovery":
				if len(parts) != 4 || parts[3] != "#" || !macPart.MatchString(parts[2]) {
					t.Errorf("%s: discovery rule %q is not tasmota/discovery/<12 upper-case hex MAC>/#", user, r.topic)
				}
				mac = parts[2]
			case r.access == "read" && len(parts) == 3 && parts[0] == "cmnd" && strings.HasSuffix(parts[1], "_fb"):
				fbRead = strings.TrimSuffix(parts[1], "_fb")
			case r.access == "write" && len(parts) == 3 && parts[0] == "stat" && strings.HasSuffix(parts[1], "_fb"):
				fbWrite = strings.TrimSuffix(parts[1], "_fb")
			}
		}
		if mac == "" {
			t.Errorf("%s: no tasmota/discovery/<MAC>/# rule", user)
			continue
		}
		if macs[mac] {
			t.Errorf("%s: MAC %s is used by another login", user, mac)
		}
		macs[mac] = true
		if !fallbackPart.MatchString(fbRead) || fbRead != fbWrite {
			t.Errorf("%s: fallback rules read cmnd/%s_fb/# and write stat/%s_fb/#: want the same DVES_xxxxxx name", user, fbRead, fbWrite)
		}
		if !strings.HasSuffix(mac, strings.TrimPrefix(fbRead, "DVES_")) {
			t.Errorf("%s: fallback %s_fb is not the default of MAC %s (the example should agree with itself)", user, fbRead, mac)
		}
		for _, topic := range []string{"tasmota/discovery/FFFFFFFFFFFF/config", "tasmota/discovery/#", "tasmota/discovery/+/config"} {
			if allows(rules, "write", topic) {
				t.Errorf("%s may write %q: that is another device's discovery", user, topic)
			}
		}
		for _, topic := range []string{"tasmota/discovery/" + mac + "/config", "tasmota/discovery/" + mac + "/sensors", "stat/" + fbWrite + "_fb/RESULT"} {
			if !allows(rules, "write", topic) {
				t.Errorf("%s may not write %q", user, topic)
			}
		}
		if !allows(rules, "read", "cmnd/"+fbRead+"_fb/Power") || allows(rules, "read", "cmnd/DVES_FFFFFF_fb/Power") {
			t.Errorf("%s: wrong fallback command rules", user)
		}
	}
}

// Why: the same per-device ties must hold on Dynamic Security; this is where a copy of the file rules drifts first.
func TestGuideDynSecStrictTiesDevicesToTheirLogin(t *testing.T) {
	can := guideCan(t, "dynsec-strict")
	g := guideDynSec(t, "dynsec-strict")
	for user, rules := range strictDevices(t) {
		var mac, fb string
		for _, r := range rules {
			if r.access == "write" && strings.HasPrefix(r.topic, "tasmota/discovery/") {
				mac = strings.Split(r.topic, "/")[2]
			}
			if r.access == "read" && strings.HasPrefix(r.topic, "cmnd/DVES_") {
				fb = strings.Split(r.topic, "/")[1]
			}
		}
		if _, ok := g.clients[user]; !ok {
			t.Errorf("dynsec-strict has no client %s, which acl-strict has", user)
			continue
		}
		for _, topic := range []string{"cmnd/" + user + "/#", "cmnd/tasmotas/#", "cmnd/" + fb + "/#"} {
			if !can(user, "read", topic) {
				t.Errorf("%s may not read %q", user, topic)
			}
		}
		for _, topic := range []string{"stat/" + user + "/RESULT", "tele/" + user + "/LWT", "stat/" + fb + "/RESULT", "tasmota/discovery/" + mac + "/config", "tasmota/discovery/" + mac + "/sensors"} {
			if !can(user, "write", topic) {
				t.Errorf("%s may not write %q", user, topic)
			}
		}
		for _, topic := range []string{"stat/DVES_FFFFFF_fb/RESULT", "stat/other-device/RESULT", "tasmota/discovery/FFFFFFFFFFFF/config", "tasmota/discovery/#"} {
			if can(user, "write", topic) {
				t.Errorf("%s may write %q", user, topic)
			}
		}
		for _, topic := range []string{"cmnd/other-device/#", "cmnd/DVES_FFFFFF_fb/#", "cmnd/#", "#", "stat/#"} {
			if can(user, "read", topic) {
				t.Errorf("%s may read %q", user, topic)
			}
		}
	}
}
