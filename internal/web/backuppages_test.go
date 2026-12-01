package web

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
)

// markBackups is the backup service of the compare-mark tests: the stored rows of one device, the decoded files
// as JSON, and files that were deleted by hand.
type markBackups struct {
	*keepBackups
	gone map[model.BackupID]bool
}

func (m *markBackups) FileMissing(b model.Backup) bool { return m.gone[b.ID] }
func (m *markBackups) Open(ctx context.Context, id model.BackupID) ([]byte, model.Backup, error) {
	if m.gone[id] {
		return nil, model.Backup{ID: id, DeviceID: 1}, backup.ErrFileMissing
	}
	return m.keepBackups.Open(ctx, id)
}

const (
	whyOutdated   = "Can’t be compared: newer than the decoder"
	whyWasOutdate = "Can’t be compared: it was newer than the decoder when it was taken"
	whyFailed     = "Can’t be compared: the decoder could not read it"
	whyNoCopy     = "Can’t be compared: it has no decoded copy"
	whyNoDump     = "Can’t be compared: it has no settings dump"
	whyCopyGone   = "Can’t be compared: its decoded copy is missing"
)

// The runs of the mixed list. A run is its dump (id) and, when it was decoded, a decoded copy (id+1).
const (
	runGood     = 10 // decoded
	runGood2    = 20 // decoded
	runOutdated = 30 // "decoder outdated", then the files sentence
	runFailed   = 40 // "decode failed"
	runFailedV  = 50 // "decode failed: version"
	runNoNote   = 60 // no decode note at all (a run taken without a decoder, or imported)
	runNoDump   = 70 // a snapshot only
	runGone     = 80 // decoded, but the decoded copy's file was deleted by hand
	runLenient  = 90 // decoded by an older decoder (#1334): comparable
)

// markEnv serves the mixed list of one device. decoder is the decoder version the app runs with ("" for none).
func markEnv(t *testing.T, decoder string) (*env, *markBackups) {
	t.Helper()
	ab := &adminBackups{}
	mb := &markBackups{keepBackups: &keepBackups{adminBackups: ab, deviceOf: 1}, gone: map[model.BackupID]bool{runGone + 1: true}}
	ab.files = map[model.BackupID][]byte{}
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Hour) }
	dump := func(id int, i int, note string) model.Backup {
		return model.Backup{ID: model.BackupID(id), DeviceID: 1, Kind: model.BackupConfigDump, TakenAt: at(i), Version: "16.0.0", Size: 4096, Note: note,
			Path: fmt.Sprintf("backups/1/%d.dmp", id)}
	}
	copyOf := func(id int, i int, note string) model.Backup {
		ab.files[model.BackupID(id)] = []byte(fmt.Sprintf(`{"tele_period":%d,"topic":"kitchen"}`, 300+i))
		return model.Backup{ID: model.BackupID(id), DeviceID: 1, Kind: model.BackupDecoded, TakenAt: at(i), Version: "16.0.0", DecoderVersion: "16.0.0", Note: note}
	}
	ab.list = []model.Backup{
		dump(runLenient, 9, ""), copyOf(runLenient+1, 9, backup.NoteOlderDecoder),
		dump(runGone, 8, ""), copyOf(runGone+1, 8, ""),
		{ID: runNoDump, DeviceID: 1, Kind: model.BackupSnapshot, TakenAt: at(7), Version: "16.0.0"},
		dump(runNoNote, 6, ""),
		dump(runFailedV, 5, backup.NoteDecodeFailed+": version"),
		dump(runFailed, 4, backup.NoteDecodeFailed),
		dump(runOutdated, 3, backup.NoteDecoderOutdated+"; "+backup.NoteFilesPrefix+"they need HTTP"),
		dump(runGood2, 2, ""), copyOf(runGood2+1, 2, ""),
		dump(runGood, 1, ""), copyOf(runGood+1, 1, ""),
	}
	e := setupWith(t, func(d *Deps) {
		d.Backups = mb
		d.DecoderVersion = decoder
	})
	return e, mb
}

// Why (#1125): Compare was found out to be impossible only after it was pressed. Which backups can be compared is a
// fact of each run, so the row says so before anything is ticked: the reason in words, and a mark on the box that the
// bar reads. The box stays enabled, because Delete selected uses it too, and devices on development firmware pile up
// exactly these backups.
func TestARunThatCannotBeComparedSaysWhyOnItsRow(t *testing.T) {
	const decoder = "15.6.0" // older than the firmware 16.0.0 of the runs
	e, _ := markEnv(t, decoder)
	for _, role := range []string{"admin", "operator"} {
		_, body := e.do(t, "GET", "/devices/1/backups", role, nil)
		for _, tc := range []struct {
			name  string
			id    int
			why   string
			shown bool // on the row, not in the Details fold (always: the list holds runs that can be compared)
		}{
			{"newer than the decoder", runOutdated, whyOutdated, true},
			{"the decoder failed", runFailed, whyFailed, true},
			{"the decoder's version was unreadable", runFailedV, whyFailed, true},
			{"decoded copy deleted by hand", runGone, whyCopyGone, true},
			{"no decode note", runNoNote, whyNoCopy, true},
			{"no settings dump", runNoDump, whyNoDump, true},
		} {
			row := rowOf(t, body, tc.id)
			if !strings.Contains(row, `data-no-compare="`+tc.why+`"`) {
				t.Errorf("%s, %s: the box lacks the mark %q:\n%s", role, tc.name, tc.why, row)
			}
			if box := regexp.MustCompile(`<input type="checkbox"[^>]*>`).FindString(row); strings.Contains(box, "disabled") {
				t.Errorf("%s, %s: the box is disabled, but Delete selected needs it:\n%s", role, tc.name, box)
			}
			if got := strings.Contains(row, `class="bk-reason is-warn bk-nocmp"`); got != tc.shown {
				t.Errorf("%s, %s: reason on the row = %v, want %v:\n%s", role, tc.name, got, tc.shown, row)
			}
			if n := strings.Count(row, tc.why[len("Can’t be compared: "):]); n < 1 {
				t.Errorf("%s, %s: the reason is not in the row's text at all:\n%s", role, tc.name, row)
			}
		}
		for _, id := range []int{runGood, runGood2, runLenient} {
			if row := rowOf(t, body, id); strings.Contains(row, "data-no-compare") || strings.Contains(row, "Can’t be compared") {
				t.Errorf("%s: backup %d can be compared and says it cannot:\n%s", role, id, row)
			}
		}
	}
}

// Why (#1125): the audit's finding was that the list never marks which backups can be compared. Where runs of the
// device can be compared, a run that cannot looks like all the others unless its row says so, also when the absence is
// plain (a decoder that was installed later leaves the older runs with no decoded copy). Where no run can be
// compared, the same sentence on every row would say nothing (#1124): it stays in the Details fold, and the bar still
// gives it when such a box is ticked.
func TestAPlainAbsenceIsOnTheRowOnlyBesideRunsThatCanBeCompared(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	_, mixed := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if row := rowOf(t, mixed, runNoNote); !strings.Contains(row, `class="bk-reason is-warn bk-nocmp"`) || !strings.Contains(row, "it has no decoded copy") {
		t.Errorf("beside comparable runs the row says it has no decoded copy:\n%s", row)
	}
	for _, id := range []int{runGood, runGood2, runLenient} { // the line marks the runs that cannot be compared, not the others
		if row := rowOf(t, mixed, id); strings.Contains(row, "bk-nocmp") {
			t.Errorf("run %d can be compared and its row carries the no-compare line:\n%s", id, row)
		}
	}
	keepRuns(mb, runNoNote, runNoDump) // nothing of the device can be compared now
	_, none := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	for _, id := range []int{runNoNote, runNoDump} {
		row := rowOf(t, none, id)
		if strings.Contains(row, "bk-nocmp") {
			t.Errorf("run %d: with no comparable run the row repeats the reason on every backup:\n%s", id, row)
		}
		if !strings.Contains(row, `data-no-compare="Can’t be compared: it has no`) || !strings.Contains(row, `id="bk-nc-`+fmt.Sprint(id)+`"`) {
			t.Errorf("run %d: the reason stays in the fold and on the box:\n%s", id, row)
		}
	}
}

// Why (#1125): only a decoded copy that is still there makes the rest of the list "differ". A device whose only
// decoded copy was deleted by hand has nothing comparable, so a plain absence beside it stays in the fold (the rule of
// settingsOnlyRuns); the deleted copy itself is news and says so on its own row.
func TestADeletedDecodedCopyDoesNotMakeThePlainAbsencesNews(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	keepRuns(mb, runGone, runNoNote)
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if row := rowOf(t, body, runGone); !strings.Contains(row, `class="bk-reason is-warn bk-nocmp"`) || !strings.Contains(row, "its decoded copy is missing") {
		t.Errorf("a deleted decoded copy is news on its own row:\n%s", row)
	}
	if row := rowOf(t, body, runNoNote); strings.Contains(row, "bk-nocmp") || !strings.Contains(row, "it has no decoded copy") {
		t.Errorf("a decoded copy that is gone does not make the rest of the list comparable; the plain absence stays in the fold:\n%s", row)
	}
}

// Why (#1125): a run whose dump file was deleted says so on its row already, once; its reason must not appear there a
// second time. It goes to the fold, and the box's aria-describedby must point at the element that holds it.
func TestADeletedDumpKeepsTheReasonInTheFoldAndOnTheBox(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	mb.gone[runOutdated] = true
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	row := rowOf(t, body, runOutdated)
	if strings.Contains(row, "bk-nocmp") {
		t.Errorf("the row of a deleted file says it a second time:\n%s", row)
	}
	if !strings.Contains(row, `data-no-compare="`+whyOutdated+`"`) || !strings.Contains(row, `aria-describedby="bk-nc-30"`) {
		t.Errorf("the box keeps the mark and points at the reason:\n%s", row)
	}
	if !strings.Contains(row, `<p id="bk-nc-30">`) {
		t.Errorf("the reason is in the fold under the id the box points at:\n%s", row)
	}
}

// Why (#1125): the decode note is said once. It used to sit in the closed Details fold as "Decoder outdated."; the row
// says it now, in words, and the fold keeps the run's own note and the files sentence.
func TestTheDecodeNoteIsNotSaidTwice(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	for i := range mb.list {
		if mb.list[i].ID == runOutdated {
			mb.list[i].Note = "kept before the move; " + backup.NoteDecoderOutdated + "; " + backup.NoteFilesPrefix + "they need HTTP"
		}
	}
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	row := rowOf(t, body, runOutdated)
	if strings.Contains(row, "Decoder outdated") {
		t.Errorf("the fold repeats the decode note:\n%s", row)
	}
	if !strings.Contains(row, "Kept before the move.") || !strings.Contains(row, whyOutdated) {
		t.Errorf("the run's own note stays and the row gives the reason:\n%s", row)
	}
}

// Why (#1125): the mark and Compare must never disagree, or the page promises what the button refuses. The rule that
// decides is comparePair's (a decoded copy with the run's time); the row asks the same code. Every run of a mixed list
// is compared with a good one through the real handler, and the row is marked exactly when no comparison page comes.
func TestTheMarkAndCompareAgree(t *testing.T) {
	e, _ := markEnv(t, "15.6.0")
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	for _, id := range []int{runGood, runGood2, runOutdated, runFailed, runFailedV, runNoNote, runNoDump, runGone, runLenient} {
		marked := strings.Contains(rowOf(t, body, id), "data-no-compare")
		partner := runGood2 // the good run to compare with
		if id == runGood2 {
			partner = runGood
		}
		q := url.Values{"id": {fmt.Sprint(id), fmt.Sprint(partner)}}
		_, page := e.do(t, "GET", "/devices/1/backups/diff?"+q.Encode(), "admin", nil)
		compared := strings.Contains(page, `class="cmp-controls"`)
		if marked == compared {
			t.Errorf("run %d: marked = %v but the comparison page shows = %v", id, marked, compared)
		}
	}
}

// Why (#1125): the reason is worded from the stored note, never copied from it. A label is free text, so it may
// hold quotes, markup or the very words of a decode note; none of it may reach the attribute, and a label that merely
// reads like a decode note must not decide anything: the decoded copy does.
func TestTheReasonIsWordedNotCopiedFromTheNote(t *testing.T) {
	e, mb := markEnv(t, "15.6.0")
	label := `x" onmouseover="y"><script>alert(1)</script>`
	for i := range mb.list {
		switch mb.list[i].ID {
		case runOutdated:
			mb.list[i].Note = label + "; " + backup.NoteDecoderOutdated + "; " + backup.NoteFilesPrefix + "they need HTTP"
		case runFailed:
			mb.list[i].Note = "decode failed yesterday" // a label, not the decode note
		case runGood:
			mb.list[i].Note = "x; " + backup.NoteDecoderOutdated // a decoded run labelled like a note
		case runNoNote:
			mb.list[i].Note = "a label; " + backup.NoteFilesPrefix + "one; " + backup.NoteFilesPrefix + "two" // cuts at the last sentence
		}
	}
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	row := rowOf(t, body, runOutdated)
	if m := regexp.MustCompile(`data-no-compare="[^"]*"`).FindString(row); m != `data-no-compare="`+whyOutdated+`"` {
		t.Errorf("the mark is %q", m)
	}
	if strings.Contains(row, "<script>") || strings.Contains(row, `onmouseover="y"`) {
		t.Errorf("the label reached the markup:\n%s", row)
	}
	if !strings.Contains(row, "&lt;script&gt;") {
		t.Errorf("the label is shown, escaped, in the fold:\n%s", row)
	}
	if r := rowOf(t, body, runFailed); !strings.Contains(r, `data-no-compare="`+whyNoCopy+`"`) || !strings.Contains(r, "Decode failed yesterday.") {
		t.Errorf("a label that reads like a decode note decides nothing, and stays a label:\n%s", r)
	}
	if r := rowOf(t, body, runGood); strings.Contains(r, "data-no-compare") || !strings.Contains(r, "X; decoder outdated.") {
		t.Errorf("a decoded run keeps its label and has no mark:\n%s", r)
	}
	if r := rowOf(t, body, runNoNote); !strings.Contains(r, `data-no-compare="`+whyNoCopy+`"`) {
		t.Errorf("a note that holds the files sentence twice gives the neutral reason, no claim:\n%s", r)
	}
}

// Why (#1125): "newer than the decoder" is a statement about now. After an update of the decoder, or with no decoder
// to ask, the stored runs are still not decoded, but the row must not say that the decoder is too old; it says what
// was true when the backup was taken.
func TestTheReasonFollowsTheDecoderTheAppRunsNow(t *testing.T) {
	for _, tc := range []struct{ name, decoder, want string }{
		{"still older", "15.6.0", whyOutdated},
		{"updated since", "16.0.0.5", whyWasOutdate},
		{"no decoder now", "", whyWasOutdate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := markEnv(t, tc.decoder)
			_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
			if row := rowOf(t, body, runOutdated); !strings.Contains(row, `data-no-compare="`+tc.want+`"`) {
				t.Errorf("want %q:\n%s", tc.want, row)
			}
		})
	}
}

// Why (#1125): the Compare button of the bar is the only place a pair is sent from, and the note that explains a
// disabled Compare lives in the bar. Without the note element the script has nowhere to say why.
func TestTheSelectionBarHasANoteForADisabledCompare(t *testing.T) {
	e, _ := markEnv(t, "15.6.0")
	_, body := e.do(t, "GET", "/devices/1/backups", "admin", nil)
	if !strings.Contains(body, `id="bk-compare-note"`) || !strings.Contains(body, "data-pair-note") || !strings.Contains(body, `role="status"`) {
		t.Errorf("the bar has no note for Compare:\n%s", body)
	}
	if strings.Count(body, `id="bk-compare-note"`) != 1 {
		t.Errorf("the note's id must be unique on the page")
	}
}
