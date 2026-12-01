package web

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
)

func resetDrift() {
	driftMu.Lock()
	clear(driftLast)
	driftMu.Unlock()
}

// driftBody reads the Changes page of device 1 as an admin from a fresh live read.
func driftBody(t *testing.T, e *env, query string) (int, string) {
	t.Helper()
	resetDrift()
	resp, body := e.do(t, "GET", "/devices/1/drift"+query, "admin", nil)
	return resp.StatusCode, body
}

const (
	status3 = `"Status3":{"StatusLOG":{"SerialLog":0}}`
	// Status 9 exists only on devices with energy monitoring: the others answer {"Command":"Error"}. The
	// backup stores that as an _error marker; over MQTT the live read can hold the raw answer instead.
	storedStatus9Error = `"Status9":{"_error":"tasmota: unparsable response: device answered Command Error"}`
	liveStatus9Raw     = `"Status9":{"Command":"Error","Input":"STATUS 9"}`
)

// Why (#1083): a section the device could not be read for is not a setting that changed. The page
// told a person with a healthy plug that three settings differed, and showed the Go error text.
func TestAFailedStatusReadIsNotAChangedSetting(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.files[5] = []byte(`{` + status3 + `,` + storedStatus9Error + `}`)
	bk.live = []byte(`{` + status3 + `,` + liveStatus9Raw + `}`)
	status, body := driftBody(t, e, "")
	if status != http.StatusOK {
		t.Fatalf("status %d\n%s", status, body)
	}
	if n := strings.Count(body, `devdrift-row is-changed`); n != 0 {
		t.Errorf("%d rows count as changed, the unread section is not a change:\n%s", n, body)
	}
	for _, want := range []string{"Part of the device could not be read (Status 9). Those settings are not compared.", `role="status"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"_error", "unparsable response", "Command Error", "STATUS 9", "(absent)"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page shows %q, a read error is not shown as a setting:\n%s", bad, body)
		}
	}
	if strings.Contains(body, "Everything matches the last backup") {
		t.Errorf("a page that could not compare a part must not claim that everything matches:\n%s", body)
	}
	_, all := driftBody(t, e, "?all=1")
	if strings.Contains(all, "Status9") || !strings.Contains(all, "Show changed only") || !strings.Contains(all, "SerialLog") {
		t.Errorf("Show all lists the compared settings only (Status 3 here), none of the unread Status 9:\n%s", all)
	}
	if rows := strings.Count(all, `class="devdrift-row"`); rows != 1 {
		t.Errorf("Show all lists %d unchanged rows, want 1:\n%s", rows, all)
	}
}

// Why: a read that failed live while the backup holds the section is no deletion of those settings
// either; it is the unread part that is named.
func TestASectionTheLiveReadFailedOnIsNamedNotShownAsAbsent(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.files[5] = []byte(`{` + status3 + `,"Status5":{"StatusNET":{"Hostname":"lamp"}}}`)
	bk.live = []byte(`{` + status3 + `,"Status5":{"_error":"tasmota: timeout"}}`)
	_, body := driftBody(t, e, "")
	if !strings.Contains(body, "Part of the device could not be read (Status 5).") || strings.Contains(body, "Hostname") || strings.Contains(body, "tasmota: timeout") {
		t.Errorf("the unread Status 5 is named and none of its settings or the error is shown:\n%s", body)
	}
	if strings.Contains(body, `devdrift-row is-changed`) {
		t.Errorf("no row changed:\n%s", body)
	}
}

// Why: Status 9 answers Command Error on every device without energy monitoring, by design. Both reads
// say so; nothing is missing, and a banner on every such plug would teach people to ignore it. The two
// sides may word the error differently (HTTP and MQTT wrap it differently), so it is the structure that
// decides, never the text.
func TestAnErrorBothSidesHoldIsNotReportedWhateverItsText(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.files[5] = []byte(`{` + status3 + `,` + storedStatus9Error + `}`)
	bk.live = []byte(`{` + status3 + `,"Status9":{"_error":"tasmota: command error"}}`)
	_, body := driftBody(t, e, "")
	if strings.Contains(body, "could not be read") || strings.Contains(body, "_error") || strings.Contains(body, `devdrift-row is-changed`) {
		t.Errorf("a section both sides could not read is neither a banner nor a change:\n%s", body)
	}
	if !strings.Contains(body, "Everything matches the last backup") {
		t.Errorf("the compared settings match:\n%s", body)
	}
	_, all := driftBody(t, e, "?all=1")
	if strings.Contains(all, "Status9") || strings.Contains(all, "_error") || !strings.Contains(all, "Show changed only") {
		t.Errorf("Show all does not list the unread section:\n%s", all)
	}
}

// Why: when the device answered none of the sections the page has nothing to compare; it must say
// so and offer the retry, not list every stored setting as removed.
func TestAPageWhoseLiveReadAnsweredNothingSaysSoAndOffersTryAgain(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.files[5] = []byte(`{` + status3 + `,"Status5":{"StatusNET":{"Hostname":"lamp"}}}`)
	bk.live = []byte(`{"Status3":{"_error":"tasmota: timeout: dial tcp 10.0.0.9:80"},"Status5":{"_error":"tasmota: timeout: dial tcp 10.0.0.9:80"}}`)
	status, body := driftBody(t, e, "")
	if status != http.StatusBadGateway || !strings.Contains(body, "The device could not be read.") || !strings.Contains(body, ">Try again<") {
		t.Fatalf("status %d, want 502 with the read banner and Try again:\n%s", status, body)
	}
	for _, bad := range []string{"devdrift-tbl", "10.0.0.9", "timeout", "Hostname", "Everything matches"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page shows %q:\n%s", bad, body)
		}
	}
	// A failed read is not kept like a good one: a reload inside the interval is throttled, it does not
	// show the failure again as if it were fresh data.
	resp, retry := e.do(t, "GET", "/devices/1/drift", "admin", nil)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(retry, "queried a moment ago") {
		t.Errorf("a reload of a failed read: %d\n%s", resp.StatusCode, retry)
	}
}

// Why: a failed whole read used to print the Go error chain ("dial tcp ...") on the page; the page keeps
// the class sentence only (safety rule 4: nothing of the device's answer or of its address in the page).
func TestAFailedWholeReadShowsTheClassSentenceNotTheErrorChain(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.liveErr = errString("dial tcp 10.9.9.9:80: connect: connection refused")
	resetDrift()
	resp, body := e.do(t, "GET", "/devices/1/drift", "admin", nil)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "The device could not be read.") || strings.Contains(body, "10.9.9.9") || strings.Contains(body, "dial tcp") {
		t.Errorf("status %d, the error chain must not reach the page:\n%s", resp.StatusCode, body)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// Why: nothing differs is an answer; an empty table under a count of zero read like a page that failed.
func TestDriftWithNoDifferenceSaysEverythingMatches(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	bk.files[5] = []byte(`{` + status3 + `}`)
	bk.live = []byte(`{` + status3 + `}`)
	_, body := driftBody(t, e, "")
	if !strings.Contains(body, "Everything matches the last backup") || strings.Contains(body, "devdrift-tbl") || strings.Contains(body, "No setting changed") {
		t.Errorf("no difference: the sentence, no table:\n%s", body)
	}
}

// Why: the tab's job is "what differs from the last backup"; "Drift" is a developer's word. The
// route stays, so bookmarks keep working.
func TestTheDeviceTabIsCalledChanges(t *testing.T) {
	e, _, _ := newDiffEnv(t)
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if !strings.Contains(body, `/devices/1/drift"`) || !strings.Contains(body, ">Changes</a>") || strings.Contains(body, ">Drift</a>") {
		t.Errorf("the tab reads Changes and keeps its route:\n%s", body)
	}
}

// Why: the browser tab, the history and a bookmark name the page by its title. #1083 renamed the tab
// to Changes because "Drift" is a developer's word; a title that still says drift contradicts the tab
// the person just clicked. The route /drift stays (#1211).
func TestChangesPageTitleSaysChanges(t *testing.T) {
	e, _, _ := newDiffEnv(t)
	_, body := e.do(t, "GET", "/devices/1/drift", "admin", nil)
	title := strings.TrimPrefix(sliceBetween(body, "<title>", "</title>"), "<title>")
	if !strings.HasSuffix(title, " changes - TasmoFleet") || strings.Contains(strings.ToLower(title), "drift") {
		t.Errorf("the Changes page's title must say changes and not drift, got %q", title)
	}
}

// keepRuns drops every stored file of the mixed list (markEnv) except those of the named runs: the dump (or snapshot)
// with the id, and its decoded copy with id+1.
func keepRuns(mb *markBackups, ids ...model.BackupID) {
	mb.list = slices.DeleteFunc(mb.list, func(b model.Backup) bool {
		return !slices.Contains(ids, b.ID) && !slices.Contains(ids, b.ID-1)
	})
}

// firmwareOf sets the firmware version the stored dump of a run was taken with.
func firmwareOf(mb *markBackups, id model.BackupID, version string) {
	for i := range mb.list {
		if mb.list[i].ID == id {
			mb.list[i].Version = version
		}
	}
}

const emptyStateGeneral = "Comparing needs two decoded backups."

// Why (#1125): "Nothing to compare yet. Comparing needs two decoded backups" left the person with a word, a decoder,
// and a link to About. When the decoder is older than the firmware that made the backups, that is the whole reason,
// and the page names both versions. The version of the run the comparison is stuck on is named: with one good and
// one bad run it is the bad one's, and with two bad ones the newer one's, so the page says the same thing every time.
func TestTheEmptyComparisonNamesTheDecoderThatIsOlderThanTheFirmware(t *testing.T) {
	const decided = "These backups can’t be compared. The decoder (v15.6.0) is older than the firmware (%s). Update TasmoFleet to compare them."
	for _, tc := range []struct {
		name, query string
		keep        []model.BackupID
		firmware    map[model.BackupID]string
		want        string
	}{
		{"no choice, one bad run", "", []model.BackupID{runOutdated}, map[model.BackupID]string{runOutdated: "16.0.0"}, fmt.Sprintf(decided, "16.0.0")},
		{"one good and one bad run", "?id=30&id=10", []model.BackupID{runOutdated, runGood}, map[model.BackupID]string{runOutdated: "16.2.0"}, fmt.Sprintf(decided, "16.2.0")},
		{"two bad runs: the newer one", "?id=30&id=60", []model.BackupID{runOutdated, runNoNote}, map[model.BackupID]string{runOutdated: "16.2.0", runNoNote: "16.1.0"}, fmt.Sprintf(decided, "16.1.0")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, mb := markEnv(t, "15.6.0")
			for i := range mb.list {
				if mb.list[i].ID == runNoNote {
					mb.list[i].Note = backup.NoteDecoderOutdated
				}
			}
			keepRuns(mb, tc.keep...)
			for id, v := range tc.firmware {
				firmwareOf(mb, id, v)
			}
			for _, role := range []string{"admin", "operator"} {
				resp, body := e.do(t, "GET", "/devices/1/backups/diff"+tc.query, role, nil)
				if resp.StatusCode != 200 || !strings.Contains(body, "Nothing to compare yet") || !strings.Contains(body, tc.want) || strings.Contains(body, emptyStateGeneral) {
					t.Errorf("%s: %d, want the text %q:\n%s", role, resp.StatusCode, tc.want, body)
				}
			}
		})
	}
}

// Why (#1125): a decoder that is older only in the build part decodes new backups since #1334, so "Update TasmoFleet"
// would send the person after something that changes nothing. For these runs a new backup is the way.
func TestTheEmptyComparisonOfABuildGapAsksForANewBackup(t *testing.T) {
	e, mb := markEnv(t, "16.0.0.0")
	keepRuns(mb, runOutdated)
	firmwareOf(mb, runOutdated, "16.0.0.7")
	_, body := e.do(t, "GET", "/devices/1/backups/diff", "admin", nil)
	const want = "These backups can’t be compared. The decoder (v16.0.0.0) is older than the firmware (16.0.0.7). Take a new backup to compare."
	if !strings.Contains(body, want) || strings.Contains(body, "Update TasmoFleet") {
		t.Errorf("want %q:\n%s", want, body)
	}
}

// Why (#1125): the sentence about the decoder is true only while the decoder IS older and that is why the backups are
// not decoded. A current decoder, no decoder, an unknown firmware or a failed decode must keep the general text, and
// the row of the same run must give its own reason: the decoder is not blamed where it did not cause it.
func TestTheEmptyComparisonBlamesTheDecoderOnlyWhenItIsTheCause(t *testing.T) {
	for _, tc := range []struct {
		name, decoder, firmware, note, row string
	}{
		{"decoder is current", "16.0.0", "16.0.0", backup.NoteDecoderOutdated, whyWasOutdate},
		{"no decoder", "", "16.0.0", backup.NoteDecoderOutdated, whyWasOutdate},
		{"firmware unknown", "15.6.0", "", backup.NoteDecoderOutdated, whyWasOutdate},
		{"decoding failed", "15.6.0", "16.0.0", backup.NoteDecodeFailed, whyFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, mb := markEnv(t, tc.decoder)
			keepRuns(mb, runOutdated)
			firmwareOf(mb, runOutdated, tc.firmware)
			for i := range mb.list {
				if mb.list[i].ID == runOutdated {
					mb.list[i].Note = tc.note
				}
			}
			_, body := e.do(t, "GET", "/devices/1/backups/diff", "admin", nil)
			if !strings.Contains(body, emptyStateGeneral) || strings.Contains(body, "is older than the firmware") {
				t.Errorf("the general text is expected:\n%s", body)
			}
			_, list := e.do(t, "GET", "/devices/1/backups", "admin", nil)
			if row := rowOf(t, list, runOutdated); !strings.Contains(row, `data-no-compare="`+tc.row+`"`) {
				t.Errorf("the row must say %q:\n%s", tc.row, row)
			}
		})
	}
}

// Why (#1125): the sentence about the decoder is for the pair the person picked. A run that failed to decode, compared
// with a good one, is not the decoder's age, even when the device has another run the old decoder left raw: blaming the
// decoder there sends the person to an update that changes nothing for this pair.
func TestTheDecoderIsNotBlamedForAPairItDidNotAffect(t *testing.T) {
	e, _ := markEnv(t, "15.6.0") // the whole mixed list: run 30 is outdated and in it, runs 40 and 10 are the pair
	_, body := e.do(t, "GET", "/devices/1/backups/diff?id=40&id=10", "admin", nil)
	if !strings.Contains(body, "Nothing to compare yet") || !strings.Contains(body, emptyStateGeneral) || strings.Contains(body, "is older than the firmware") {
		t.Errorf("the general text is expected for a failed run and a good one:\n%s", body)
	}
}

// Why (#1125): the comparison page answers for this device's backups only. An id of another device stays a 404 even
// when the other id is undecoded: the empty state must not name a version or firmware of a run that is not this device's,
// nor say anything for a mixed pair.
func TestAForeignIdIsStillNotFoundBesideAnUndecodedRun(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	keepRuns(mb, runOutdated, runNoNote)
	if _, own := e.do(t, "GET", "/devices/1/backups/diff?id=30&id=60", "admin", nil); !strings.Contains(own, "is older than the firmware") {
		t.Fatalf("the run of this device is named (the contrast of the case below):\n%s", own)
	}
	mb.list = append(mb.list, model.Backup{ID: 99, DeviceID: 2, Kind: model.BackupConfigDump, TakenAt: mb.list[0].TakenAt, Version: "99.0.0"})
	resp, body := e.do(t, "GET", "/devices/1/backups/diff?id=30&id=99", "admin", nil)
	if resp.StatusCode != 404 || strings.Contains(body, "99.0.0") || strings.Contains(body, "older than the firmware") {
		t.Errorf("%d:\n%s", resp.StatusCode, body)
	}
}
