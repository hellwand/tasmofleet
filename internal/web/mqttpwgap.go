package web

import (
	"context"
	"fmt"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// PasswordGap says why a device has no MqttPassword from its backups (#609). It is a reason code and nothing
// else: the type cannot carry a password, so the card that lists the devices without one never holds a value.
// The learner (package app) decides it; the card only words it.
type PasswordGap string

// The reasons. GapNone is "no reason known": a device the learner has nothing to say about.
const (
	GapNone         PasswordGap = ""
	GapOff          PasswordGap = "off"          // taking passwords from backups is switched off
	GapNoBackup     PasswordGap = "nobackup"     // the device has no backup of its own yet
	GapDmpOnly      PasswordGap = "dmponly"      // its newest backup is a .dmp without a decoded copy
	GapOlderDecoder PasswordGap = "olderdecoder" // its newest decoded copy was made by a decoder older than its firmware
	GapNotProven    PasswordGap = "notproven"    // its newest backup's snapshot does not show one of its MACs
	GapUnreadable   PasswordGap = "unreadable"   // the newest decoded copy could not be read
	GapNoField      PasswordGap = "nofield"      // the newest decoded copy holds no MqttPassword
	GapPending      PasswordGap = "pending"      // a usable backup exists that is not applied yet
)

// Text is the sentence under the device's name on the card.
func (g PasswordGap) Text() string {
	switch g {
	case GapOff:
		return "Taking passwords from backups is off."
	case GapNoBackup:
		return "No backup yet, so there is no password to take. It is read after the next backup."
	case GapDmpOnly:
		return "Its newest backup is kept as a .dmp file only, without a decoded copy to read the password from."
	case GapOlderDecoder:
		return "Its newest backup was decoded by a decoder older than its firmware, so its password is not taken from it."
	case GapNotProven:
		return "Its newest backup is not proven to be this device's (its snapshot shows no MAC of the device), so its password is not taken."
	case GapUnreadable:
		return "Its newest decoded backup could not be read."
	case GapNoField:
		return "Its newest decoded backup holds no MQTT password."
	case GapPending:
		return "A backup with its password exists; it is taken in a moment."
	case GapNone:
	}
	return "TasmoFleet has no password for it."
}

// gapMQTTOnlyText is what the device page's row says of a device without a backup whose HTTP fails.
const gapMQTTOnlyText = "TasmoFleet reaches it only over MQTT, so no backup can bring its password: enter it, or use the broker password."

// pwGapKey is the reason a device is listed under on the card: the learner's reason code, with the one fact the
// learner does not know. A device that TasmoFleet reaches only over MQTT (its HTTP fails) never gets a backup of its
// own before it has a password, so "read after the first backup" would promise what cannot happen: it is "mqttonly".
func pwGapKey(g PasswordGap, f transport.Facts) string {
	switch {
	case g == GapNoBackup && f.HTTP.State == transport.HTTPFailing:
		return "mqttonly"
	case g == GapNone:
		return "none"
	}
	return string(g)
}

// gapText is Text with that fact. The device page's row and the card's one-device rows share it.
func gapText(g PasswordGap, f transport.Facts) string {
	if pwGapKey(g, f) == "mqttonly" {
		return gapMQTTOnlyText
	}
	return g.Text()
}

// pwReason is one reason the card groups devices by (#1117): the sentence of a group (One for a single device, Many
// with the count) and whether the administrator has to act. A reason that resolves by itself (the first backup, a
// backup that is taken in a moment, a test) is not an action: its devices are a closed fold of names. The group
// sentences sit next to the one-device sentences of Text so a change to one shows beside the other in review.
type pwReason struct {
	Key       string
	Action    bool
	One, Many string // Many takes the count
}

// pwReasons are the groups in the order the card draws them: what needs an action first. The first nine are the
// reasons a device has no password (the keys of pwGapKey); the rest are what a device with a password can be.
var pwReasons = []pwReason{
	{"off", true, "Taking passwords from backups is off: 1 device needs its password entered.", "Taking passwords from backups is off: %d devices need their password entered."},
	{"mqttonly", true, "1 device is reached only over MQTT, so no backup can bring its password: enter it, or use the broker password.", "%d devices are reached only over MQTT, so no backup can bring their password: enter it, or use the broker password."},
	{"dmponly", true, "1 device has its newest backup as a .dmp file only, without a decoded copy to read the password from.", "%d devices have their newest backup as a .dmp file only, without a decoded copy to read the password from."},
	{"olderdecoder", true, "The newest backup of 1 device was decoded by a decoder older than its firmware, so its password is not taken.", "The newest backups of %d devices were decoded by a decoder older than their firmware, so no password is taken."},
	{"notproven", true, "The newest backup of 1 device is not proven to be its own (its snapshot shows none of its MACs), so its password is not taken.", "The newest backups of %d devices are not proven to be their own (their snapshots show none of their MACs), so no password is taken."},
	{"unreadable", true, "The newest decoded backup of 1 device could not be read.", "The newest decoded backups of %d devices could not be read."},
	{"nofield", true, "The newest decoded backup of 1 device holds no MQTT password.", "The newest decoded backups of %d devices hold no MQTT password."},
	{"none", true, "TasmoFleet has no password for 1 device.", "TasmoFleet has no password for %d devices."},
	{"refused", true, "1 device refused its password, so backups and restores over MQTT are off for it: enter the device's own password.", "%d devices refused their password, so backups and restores over MQTT are off for them: enter the device's own password."},
	{"unusable", true, "1 device has a password TasmoFleet cannot send.", "%d devices have a password TasmoFleet cannot send."},
	{"nobackup", false, "1 device has no backup yet, so its password is read after the first backup.", "%d devices have no backup yet, so their password is read after the first backup."},
	{"pending", false, "1 device has a backup with its password; it is taken in a moment.", "%d devices have a backup with their password; it is taken in a moment."},
	{"nottested", false, "1 device has a password it has not accepted yet. The next backup over MQTT tests it, or open the device and press Test.", "%d devices have a password they have not accepted yet. The next backup over MQTT tests them, or open a device and press Test."},
	{"works", false, "1 device has a password that works.", "%d devices have a password that works."},
}

// Sentence is the group's sentence for n devices.
func (r pwReason) Sentence(n int) string {
	if n == 1 {
		return r.One
	}
	return fmt.Sprintf(r.Many, n)
}

// MQTTPasswordFleet is the fleet side of the device MQTT passwords (#609; package app implements it): why devices
// have none from a backup, the bulk "use the broker password" and the tests that follow it. Optional: without it
// the card shows the switch only.
type MQTTPasswordFleet interface {
	// Gaps says why each of ids has no password from a backup. It reads the stored backups, never a device.
	Gaps(ctx context.Context, ids []model.DeviceID) map[model.DeviceID]PasswordGap
	// UseBroker sets broker mode on those of ids that are still not set (the store checks it per device, in one
	// transaction) and returns the ids it wrote. With test it then queues a password test for each of them; a run
	// that is busy takes them in its queue, so the set is never applied without its tests. actor is the admin who
	// confirmed it.
	UseBroker(ctx context.Context, actor string, ids []model.DeviceID, test bool) (applied []model.DeviceID, err error)
	// Testing is the number of devices whose test is queued or running (0: idle).
	Testing() int
}

// PasswordTester runs the password test of one device (transport.Router.TestMQTTPassword): synchronous, over
// MQTT only, nothing returned or logged holds the password.
type PasswordTester interface {
	TestMQTTPassword(ctx context.Context, id model.DeviceID) error
}
