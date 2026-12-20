package web

import (
	"fmt"

	"github.com/hellwand/tasmofleet/internal/locexpect"
)

// The count messages of the web package: one whole sentence (or phrase) per count form, so a later
// translation (#1465) gets complete texts, never a noun with an "s" glued on (ground-rules.md, "Text shown
// to people"). New text that depends on a count goes here, with a sentence for one and a sentence for the
// other forms; plural() is not used for it (internal/web/plural_ratchet_test.go counts its remaining calls).

// msgDays, msgHours and msgMinutes are a whole number of units of time in words ("1 day", "36 hours").
func msgDays(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

func msgHours(n int) string {
	if n == 1 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", n)
}

func msgMinutes(n int) string {
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}

// msgCancelRemaining is what "Cancel remaining" does, in the dialog and on its page without JavaScript.
func msgCancelRemaining(queued int) string {
	if queued == 1 {
		return "Devices that are already flashing finish their update, the others stop after their current step. The 1 waiting device is skipped."
	}
	return fmt.Sprintf("Devices that are already flashing finish their update, the others stop after their current step. The %d waiting devices are skipped.", queued)
}

// msgCancelRemainingTemplate is the same for a GPIO template: its devices are changed one at a time.
func msgCancelRemainingTemplate(queued int) string {
	if queued == 1 {
		return "The device being changed finishes its current step; the 1 waiting device will not be started."
	}
	return fmt.Sprintf("The device being changed finishes its current step; the %d waiting devices will not be started.", queued)
}

// msgStepCancelRequested is the step of a device whose cancel was requested while it works: a flash cannot be
// stopped, so the job ends after this step.
func msgStepCancelRequested(step string) string {
	return fmt.Sprintf("%s, cancel requested", step)
}

// msgBackupTitle and msgTemplateTitle name a transaction that backs up devices or applies a GPIO template.
func msgBackupTitle(devices int) string {
	if devices == 1 {
		return "Back up 1 device"
	}
	return fmt.Sprintf("Back up %d devices", devices)
}

func msgTemplateTitle(devices int) string {
	if devices == 1 {
		return "Apply GPIO template to 1 device"
	}
	return fmt.Sprintf("Apply GPIO template to %d devices", devices)
}

// msgPlanTitle is the plan a cancel dialog names: the title of its transaction and the devices that would not start.
func msgPlanTitle(title string, devices int) string {
	if devices == 1 {
		return fmt.Sprintf("%s (1 device)", title)
	}
	return fmt.Sprintf("%s (%d devices)", title, devices)
}

// msgPolicyRunning and msgPolicyFinished are the line under a Make compliant job's title: while it works, the
// devices it works on and how many of them have ended; afterwards, how many were changed.
func msgPolicyRunning(total, ended int) string {
	if total == 1 {
		return fmt.Sprintf("Changing 1 device · %d done", ended)
	}
	return fmt.Sprintf("Changing %d devices · %d done", total, ended)
}

func msgPolicyFinished(total, changed int) string {
	if total == 1 {
		return fmt.Sprintf("Finished · %d of 1 device changed", changed)
	}
	return fmt.Sprintf("Finished · %d of %d devices changed", changed, total)
}

// The Locations page (#1341): the device count of a location, the page's subtitle and the refusal of a delete,
// each one whole phrase per count form.
func msgLocationDevices(n int) string {
	switch n {
	case 0:
		return "No devices"
	case 1:
		return "1 device"
	}
	return fmt.Sprintf("%d devices", n)
}

func msgLocationsSubtitle(locations, devices int) string {
	l, d := fmt.Sprintf("%d locations", locations), fmt.Sprintf("%d devices", devices)
	if locations == 1 {
		l = "1 location"
	}
	if devices == 1 {
		d = "1 device"
	}
	return "Every device is in exactly one location. " + l + ", " + d + "."
}

func msgLocationInUse(devices int) string {
	if devices == 1 {
		return "1 device is in it now. Move it to another location first, then delete the location."
	}
	return fmt.Sprintf("%d devices are in it now. Move them to another location first, then delete the location.", devices)
}

func msgShowLocationDevices(devices int) string {
	if devices == 1 {
		return "Show its device"
	}
	return fmt.Sprintf("Show its %d devices", devices)
}

// msgMoveToDelete is why a location that holds devices cannot be deleted, on its row and on its blocked Delete.
func msgMoveToDelete(devices int) string {
	if devices == 1 {
		return "Move the device to another location to delete this one."
	}
	return "Move the devices to another location to delete this one."
}

// The refusals of the Locations page that depend on no count.
const (
	msgLocationNameTaken   = "A location with this name already exists."
	msgLocationNameInvalid = "Use a name of 1 to 64 printable characters."
	msgLocationEditGone    = "Couldn’t save that location."
	msgLocationDeleteGone  = "Couldn’t delete that location."
	msgLocationGone        = "That location no longer exists. The list below is up to date."
	msgLocationIsDefault   = "The default location can’t be deleted."
	msgLocationEmptyNow    = "A device was in it a moment ago. It is empty now, so you can try again."
)

// msgLocationValueInvalid is the rule of one expected value (#1342) as its input says it, by the fields of locexpect.
func msgLocationValueInvalid(field string) string {
	switch field {
	case locexpect.FieldBroker:
		return "Enter a host name or an IP address, without a port. The other names need it too."
	case locexpect.FieldAliases:
		return "Enter up to 16 host names or IP addresses, separated by commas."
	case locexpect.FieldRanges:
		return "Enter up to 16 ranges such as 192.168.40.0/24, separated by commas."
	case locexpect.FieldGroupTopics:
		return "Enter up to 4 topics without spaces, slashes, + or #, separated by commas."
	case locexpect.FieldTimezone:
		return "Enter 99, or an offset between -13:59 and +13:59 such as +01:00."
	case locexpect.FieldNTP:
		return "Enter up to 3 host names or IP addresses, separated by commas."
	case locexpect.FieldLatitude:
		return "Enter a number from -90 to 90. Latitude and longitude belong together."
	case locexpect.FieldLongitude:
		return "Enter a number from -180 to 180. Latitude and longitude belong together."
	}
	return "Enter an address that starts with http:// or https://, without a login."
}

// The badge and the fold of the Location card of a device (#1342).
func msgExpectDiffer(n int) string {
	if n == 1 {
		return "1 differs"
	}
	return fmt.Sprintf("%d differ", n)
}

func msgExpectOK(n int) string { return fmt.Sprintf("%d as expected", n) }

func msgIPRanges(n int) string {
	if n == 1 {
		return "IP range"
	}
	return fmt.Sprintf("%d IP ranges", n)
}

func msgLocationNotDeleted(name string) string {
	return fmt.Sprintf("Couldn’t delete %s.", name)
}

// The bulk Edit dialog (#1621): its titles, its button and what becomes of the devices, a whole sentence per count form.
func msgBulkEditTitle(devices int) string {
	if devices == 1 {
		return "Edit 1 device"
	}
	return fmt.Sprintf("Edit %d devices", devices)
}

func msgBulkEditPreviewTitle(devices int) string {
	if devices == 1 {
		return "Edit 1 device: preview"
	}
	return fmt.Sprintf("Edit %d devices: preview", devices)
}

func msgBulkEditSaved(devices int) string {
	if devices == 1 {
		return "Saved 1 device"
	}
	return fmt.Sprintf("Saved %d devices", devices)
}

func msgBulkEditSave(devices int) string {
	if devices == 1 {
		return "Save 1 device"
	}
	return fmt.Sprintf("Save %d devices", devices)
}

// msgBulkEditIntro says that devices that are not online (offline, unknown or refusing the sign-in) are edited too.
func msgBulkEditIntro(notOnline int) string {
	switch notOnline {
	case 0:
		return "Changes what TasmoFleet stores about them. Nothing is sent to the devices. You see every change before it is saved."
	case 1:
		return "Changes what TasmoFleet stores about them. Nothing is sent to the devices, so the 1 that is not online is included. You see every change before it is saved."
	}
	return fmt.Sprintf("Changes what TasmoFleet stores about them. Nothing is sent to the devices, so the %d that are not online are included. You see every change before it is saved.", notOnline)
}

func msgBulkEditWouldChange(change, total int) string {
	switch {
	case total == 1:
		return fmt.Sprintf("%d of 1 device changes.", change)
	case change == 1:
		return fmt.Sprintf("1 of %d devices changes.", total)
	}
	return fmt.Sprintf("%d of %d devices change.", change, total)
}

func msgBulkEditSame(devices int) string {
	if devices == 1 {
		return "1 device has nothing to change."
	}
	return fmt.Sprintf("%d devices have nothing to change.", devices)
}

func msgBulkEditRefused(devices int) string {
	if devices == 1 {
		return "1 device is refused."
	}
	return fmt.Sprintf("%d devices are refused.", devices)
}

func msgBulkEditChanged(devices int) string {
	if devices == 1 {
		return "1 device changed meanwhile."
	}
	return fmt.Sprintf("%d devices changed meanwhile.", devices)
}

func msgBulkEditDeleted(devices int) string {
	if devices == 1 {
		return "1 device was deleted."
	}
	return fmt.Sprintf("%d devices were deleted.", devices)
}

func msgBulkEditFailed(devices int) string {
	if devices == 1 {
		return "1 device could not be saved."
	}
	return fmt.Sprintf("%d devices could not be saved.", devices)
}

func msgBulkEditTagTwice(tag string) string {
	return fmt.Sprintf("%s is in both Add tags and Remove tags.", tag)
}

const (
	msgBulkEditNothingYet    = "Nothing is saved yet, and nothing is sent to the devices."
	msgBulkEditAudited       = "Each saved device has one entry in the audit log."
	msgBulkEditNothingSent   = "Nothing was sent to the devices."
	msgBulkEditDeviceDeleted = "This device was deleted."
	msgBulkEditLocationGone  = "The chosen location no longer exists. Choose another one."
)
