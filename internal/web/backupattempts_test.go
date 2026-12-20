package web

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

func attemptEnv(t *testing.T) (*env, *keepBackups) {
	t.Helper()
	e, k := keepEnv(t)
	k.list = []model.Backup{dump(1, t0, "")}
	k.attempts = []model.BackupAttempt{
		{ID: 31, DeviceID: 1, At: t0.Add(time.Hour), Trigger: model.TriggerManual, Reason: "the device did not answer"},
		{ID: 30, DeviceID: 1, At: t0.Add(-time.Hour), Trigger: model.TriggerManual, Reason: "the device did not answer"},
	}
	k.attemptsGone = 1
	return e, k
}

// Why (#1717): a failed attempt had no way out of the list. Every failed row, the latest one too, can be ticked and
// deleted by an admin; an operator sees the rows without either.
func TestFailedAttemptsOfferDeleteToAdminsOnly(t *testing.T) {
	e, _ := attemptEnv(t)
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	for _, id := range []string{"30", "31"} {
		if !strings.Contains(body, `name="attempt" value="`+id+`"`) {
			t.Errorf("attempt %s has no checkbox", id)
		}
		if !strings.Contains(body, `href="/tf/devices/1/backups/delete?attempt=`+id+`"`) {
			t.Errorf("attempt %s has no Delete", id)
		}
	}
	// One settled attempt and no run to prune: Prune now is there and says what goes.
	if !strings.Contains(body, "Prune 1 failed attempt now?") || !strings.Contains(body, `name="attempts" value="settled"`) {
		t.Error("Prune now does not offer the settled attempt")
	}
	_, body = e.do(t, "GET", "/devices/1/backups", "operator", nil)
	if strings.Contains(body, `name="attempt"`) || strings.Contains(body, "?attempt=") || strings.Contains(body, "dlg-prune") {
		t.Error("an operator is offered the deletion of an attempt")
	}
}

// Why (#1717): the page names every attempt it would delete, with its reason; an id of another device names nothing
// here and is refused. The POST deletes only with the confirmation.
func TestDeleteFailedAttempts(t *testing.T) {
	e, k := attemptEnv(t)
	resp, body := e.do(t, "GET", "/devices/1/backups/delete?id=1&attempt=30", "admin", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "Delete 1 backup and 1 failed attempt?") ||
		!strings.Contains(body, "the device did not answer") || !strings.Contains(body, `name="attempt" value="30"`) {
		t.Errorf("confirmation: %d\n%s", resp.StatusCode, body)
	}
	for _, q := range []string{"attempt=99", "attempt=x"} {
		if resp, _ := e.do(t, "GET", "/devices/1/backups/delete?"+q, "admin", nil); resp.StatusCode != 404 {
			t.Errorf("%s: %d", q, resp.StatusCode)
		}
	}
	const path = "/devices/1/backups/delete"
	if resp, _ := e.do(t, "POST", path, "admin", url.Values{"attempt": {"30"}}); resp.StatusCode != 422 {
		t.Errorf("unconfirmed: %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", path, "operator", url.Values{"attempt": {"30"}, "confirm": {"1"}}); resp.StatusCode != 403 {
		t.Errorf("operator: %d", resp.StatusCode)
	}
	if len(k.attemptDels) != 0 {
		t.Fatalf("deleted without a confirmed admin request: %v", k.attemptDels)
	}
	resp, _ = e.do(t, "POST", path, "admin", url.Values{"attempt": {"30"}, "confirm": {"1"}})
	if loc := resp.Header.Get("Location"); resp.StatusCode != 303 || !strings.HasSuffix(loc, "?ok=deleted&n=0&attempts=1") {
		t.Errorf("delete: %d %q", resp.StatusCode, loc)
	}
	if len(k.attemptDels) != 1 || k.attemptDels[0] != 30 || len(k.selected) != 0 {
		t.Errorf("attempts %v, runs %v", k.attemptDels, k.selected)
	}
	if _, body = e.do(t, "GET", "/devices/1/backups?ok=deleted&n=0&attempts=1", "admin", nil); !strings.Contains(body, "1 failed attempt deleted.") {
		t.Error("the list does not say what went")
	}
	// Gone meanwhile: nothing was deleted, and the answer does not claim it.
	k.attemptsGone = 0
	resp, _ = e.do(t, "POST", path, "admin", url.Values{"attempt": {"30"}, "confirm": {"1"}})
	if loc := resp.Header.Get("Location"); strings.Contains(loc, "ok=deleted") {
		t.Errorf("gone attempt: %q", loc)
	}
}

// Why (#1717): Prune now removes the attempts a newer backup settled and leaves the failure after it, on the page
// without JavaScript as in the dialog.
func TestPruneNowTakesSettledAttempts(t *testing.T) {
	e, k := attemptEnv(t)
	_, body := e.do(t, "GET", "/devices/1/backups/prune", "admin", nil)
	if !strings.Contains(body, `name="attempt" value="30"`) || strings.Contains(body, `name="attempt" value="31"`) {
		t.Errorf("the page offers the wrong attempts:\n%s", body)
	}
	e.do(t, "POST", "/devices/1/backups/delete", "admin", url.Values{"attempts": {"settled"}, "confirm": {"1"}})
	if len(k.attemptPrunes) != 1 || k.attemptPrunes[0] != 1 || len(k.attemptDels) != 0 {
		t.Errorf("prunes %v, deletes %v", k.attemptPrunes, k.attemptDels)
	}
}
