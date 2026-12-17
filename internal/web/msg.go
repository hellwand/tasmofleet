package web

import "fmt"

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

func msgRenameLocation(devices int) string {
	switch devices {
	case 0:
		return "Lists, filters and the audit log show the new name."
	case 1:
		return "Lists, filters and the audit log show the new name. Its device stays in it."
	}
	return fmt.Sprintf("Lists, filters and the audit log show the new name. Its %d devices stay in it.", devices)
}
