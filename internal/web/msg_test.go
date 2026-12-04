package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Why (#1513): a count text is one whole sentence per count form, so a later translation (#1465) gets complete
// texts and "1 devices" or "The 1 waiting devices are skipped" cannot be built by gluing a suffix on. The tests
// compare the full sentence: a fragment check would pass while the pieces drift apart.
func TestCancelRemainingIsOneSentencePerCountForm(t *testing.T) {
	const lead = "Devices that are already flashing finish their update, the others stop after their current step. "
	for n, want := range map[int]string{
		0: lead + "The 0 waiting devices are skipped.",
		1: lead + "The 1 waiting device is skipped.",
		7: lead + "The 7 waiting devices are skipped.",
	} {
		if got := msgCancelRemaining(n); got != want {
			t.Errorf("%d waiting: %q, want %q", n, got, want)
		}
	}
	for n, want := range map[int]string{
		1: "The device being changed finishes its current step; the 1 waiting device will not be started.",
		3: "The device being changed finishes its current step; the 3 waiting devices will not be started.",
	} {
		if got := msgCancelRemainingTemplate(n); got != want {
			t.Errorf("template, %d waiting: %q, want %q", n, got, want)
		}
	}
}

// Why (#1513): the title of a transaction is what the Activity list, the page and the notice call it; a backup of
// one device must not read "Back up 1 devices", and the same title is the name a cancel dialog gives the plan.
func TestTransactionTitlesAreOneSentencePerCountForm(t *testing.T) {
	backup := model.Job{Kind: model.KindBackup}
	template := model.Job{Kind: model.KindTemplate}
	for _, c := range []struct {
		j    model.Job
		n    int
		want string
	}{
		{backup, 1, "Back up 1 device"},
		{backup, 58, "Back up 58 devices"},
		{template, 1, "Apply GPIO template to 1 device"},
		{template, 4, "Apply GPIO template to 4 devices"},
		{model.Job{TargetRelease: "14.3.0"}, 9, "Update to Tasmota 14.3.0"},
	} {
		if got := txTitle(c.j, c.n); got != c.want {
			t.Errorf("txTitle(%d devices) = %q, want %q", c.n, got, c.want)
		}
	}
	if got := msgPlanTitle("Update to Tasmota 16.1.0", 1); got != "Update to Tasmota 16.1.0 (1 device)" {
		t.Errorf("one device: %q", got)
	}
	if got := msgPlanTitle("Update to Tasmota 16.1.0", 7); got != "Update to Tasmota 16.1.0 (7 devices)" {
		t.Errorf("several devices: %q", got)
	}
}

// Why (#1513): the line under a Make compliant job says how far it is, in the count form of its devices.
func TestPolicyStatusIsOneSentencePerCountForm(t *testing.T) {
	for _, c := range []struct {
		active                bool
		total, changed, ended int
		want                  string
	}{
		{true, 1, 0, 0, "Changing 1 device · 0 done"},
		{true, 5, 2, 1, "Changing 5 devices · 3 done"},
		{false, 1, 1, 0, "Finished · 1 of 1 device changed"},
		{false, 5, 4, 1, "Finished · 4 of 5 devices changed"},
	} {
		if got := policyStatus(c.active, c.total, c.changed, c.ended); got != c.want {
			t.Errorf("%+v: %q, want %q", c, got, c.want)
		}
	}
}

// Why (#1513): a retention reads in words, one whole phrase per count form ("1 day", "36 hours").
func TestLongDurationUnitsAgreeWithTheCount(t *testing.T) {
	for d, want := range map[time.Duration]string{
		24 * time.Hour: "1 day", 48 * time.Hour: "2 days", time.Hour: "1 hour", 5 * time.Hour: "5 hours",
		time.Minute: "1 minute", 90 * time.Minute: "90 minutes",
	} {
		if got := longDuration(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// Why (#1513): a device whose cancel was requested while it flashes says so in its step ("a flash cannot be
// stopped: the job ends after this step"), as one text of its own, and a job nobody asked to cancel keeps the plain step.
func TestStepOfAJobWithACancelRequestSaysSo(t *testing.T) {
	e, _, jobs, _ := setupOTAAt(t, fixedClock{friday})
	jobs.jobs = []model.Job{
		{ID: 1, BatchID: 7, DeviceID: 1, State: model.JobUpgradeIssued, CancelRequested: true, CreatedAt: friday},
		{ID: 2, BatchID: 7, DeviceID: 2, State: model.JobUpgradeIssued, CreatedAt: friday},
	}
	h := &handler{d: Deps{Jobs: jobs, Inventory: e.inv}, log: slog.Default()}
	views, _, err := h.jobViews(httptest.NewRequest(http.MethodGet, "/transactions/7", nil), store.JobFilter{BatchID: 7})
	if err != nil || len(views) != 2 {
		t.Fatalf("%v %d", err, len(views))
	}
	byID := map[model.JobID]string{}
	for _, v := range views {
		byID[v.Job.ID] = v.StepLabel
	}
	if byID[1] != "Installing the firmware, cancel requested" || byID[2] != "Installing the firmware" {
		t.Errorf("step labels %q and %q", byID[1], byID[2])
	}
	if got := msgStepCancelRequested("Rebooting"); got != "Rebooting, cancel requested" {
		t.Errorf("msgStepCancelRequested = %q", got)
	}
}
