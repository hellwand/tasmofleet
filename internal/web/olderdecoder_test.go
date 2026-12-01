package web

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/transport"
)

const olderHint = "Decoded by an older decoder:</b> values may be off if the settings layout changed, so the comparison shows which settings differ, and of its values only those an exact copy holds too."

// markOlder makes the decoded copies ids ones that an older decoder made.
func markOlder(list []model.Backup, ids ...model.BackupID) {
	for i := range list {
		for _, id := range ids {
			if list[i].ID == id {
				list[i].Note, list[i].DecoderVersion = backup.NoteOlderDecoder, "15.6.0"
			}
		}
	}
}

// onlyDevice1 drops the other device's backup, which the fake lists for every device.
func onlyDevice1(bk *diffBackups) {
	bk.list = slices.DeleteFunc(bk.list, func(b model.Backup) bool { return b.DeviceID != 1 })
}

// Why (#1334): a backup whose values may be misread must not look like every other one. The mark is on the decoded
// copy, which is no row, so it is taken from the run it belongs to; the other runs of the device, and another run of
// the same list without a mark, stay as they are. The relation is written only when it is the one that led to the
// mark: a firmware version that came from the inventory can read "16.0.0.0 < 15.6.0".
func TestABackupRowSaysThatAnOlderDecoderDecodedIt(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, firmware, want string
	}{
		{"the build part", "16.0.0.7", "Decoded with older decoder (16.0.0.0 &lt; 16.0.0.7)"},
		{"a version the device did not report", "15.6.0", "Decoded with older decoder"},
		{"no version", "", "Decoded with older decoder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ab, _ := newAdminEnv(t)
			ab.list[0].Version = tc.firmware
			// the copy stands before its dump: a list has no order inside a run
			ab.list = append([]model.Backup{{ID: 6, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: t0.Add(time.Hour), Version: tc.firmware,
				DecoderVersion: "16.0.0.0", Note: backup.NoteOlderDecoder}}, ab.list...)
			ab.list = append(ab.list, model.Backup{ID: 3, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: t0, DecoderVersion: "16.0.0.0"})
			for _, role := range []string{"admin", "operator"} {
				_, body := e.do(t, "GET", "/devices/1/backups", role, nil)
				row := rowOf(t, body, 4)
				if !strings.Contains(row, `class="bdg t-warn bk-older"`) || !strings.Contains(row, ">"+tc.want+"</span>") {
					t.Errorf("%s: the row lacks the badge %q:\n%s", role, tc.want, row)
				}
				if strings.Count(body, "Decoded with older decoder") != 1 {
					t.Errorf("%s: an exact backup carries the badge", role)
				}
			}
		})
	}
}

// Why (#1334): a wrong value in the comparison looks like a changed setting. The page must say it whichever side the
// copy is on, once, and stay quiet for an exact pair.
func TestCompareHintsAtACopyOfAnOlderDecoder(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []model.BackupID
		n    int
	}{{"older side", []model.BackupID{3}, 1}, {"newer side", []model.BackupID{6}, 1}, {"both", []model.BackupID{3, 6}, 1}, {"neither", nil, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			e, bk, _ := newDiffEnv(t)
			markOlder(bk.list, tc.ids...)
			_, body := e.do(t, "GET", "/devices/1/backups/diff?a=3&b=6", "operator", nil)
			if got := strings.Count(body, olderHint); got != tc.n {
				t.Errorf("%d hints, want %d:\n%s", got, tc.n, body)
			}
		})
	}
}

// Why (#1334, D1 to D4): a comparison that may be misread shows no more than an exact one. Secrets stay masked for
// both roles on the hinted page, and an operator sees no rule or script body.
func TestAHintedComparisonMasksLikeAnExactOne(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	markOlder(bk.list, 3, 6)
	for _, role := range []string{"admin", "operator"} {
		for _, q := range []string{"", "&all=1"} {
			_, body := e.do(t, "GET", "/devices/1/backups/diff?a=3&b=6"+q, role, nil)
			if !strings.Contains(body, olderHint) {
				t.Fatalf("%s: the page is not hinted", role)
			}
			for _, n := range secretNeedles {
				if strings.Contains(strings.ReplaceAll(body, fakeTelegramFingerprint, ""), n) { // a fingerprint is compared and shown (D1)
					t.Errorf("%s%s: the page shows %q", role, q, n)
				}
			}
		}
	}
	bk.files[3] = []byte(`{"rules":["on power1#state do mem1 old endon"],"mems":["MEMKEY_OLD"]}`)
	bk.files[6] = []byte(`{"rules":["on power1#state do mem1 new endon"],"mems":["MEMKEY_NEW"]}`)
	if _, op := e.do(t, "GET", "/devices/1/backups/diff?a=3&b=6", "operator", nil); !strings.Contains(op, olderHint) ||
		strings.Contains(op, "do mem1") || strings.Contains(op, "MEMKEY") || !strings.Contains(op, "visible to admins only") {
		t.Errorf("an operator sees a body on the hinted page:\n%s", op)
	}
}

// shiftedCopy is the decoded document with what a shifted text list makes of it (proven with the real decoder,
// TestRealDecoderPutsPasswordsUnderOtherNamesWhenTheTextsShift): the four passwords under names that are no secret.
func shiftedCopy(t *testing.T, doc []byte, run string) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	m["cors_domain"], m["hostname"], m["mqtt_fulltopic"] = "FAKE-web-Zq8r-"+run, "FAKE-wifi2-Zq8r-"+run, "FAKE-mqtt-Zq8r-"+run
	texts, ok := m["state_text"].([]any)
	if !ok || len(texts) < 3 {
		t.Fatalf("the fixture has no state_text[2]: %v", m["state_text"])
	}
	texts[2] = "FAKE-wifi1-Zq8r-" + run
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Why (#1334, D1): a secret is never rendered, in either role. Masking goes by the name, and a misread copy has the
// passwords under other names, so no text of such a copy may reach a page: whichever side it is, in every view, also
// when both copies were misread the same way. The preview checks each side alone, which tells swapped sides apart. The
// exact side keeps its ordinary values, and the same documents without the mark are shown, so the pages are not empty.
func TestAMisreadPasswordIsNeverRendered(t *testing.T) {
	for _, tc := range []struct {
		name         string
		older, newer bool
	}{{"older side", true, false}, {"newer side", false, true}, {"both", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, bk, _ := newDiffEnv(t)
			onlyDevice1(bk)
			base := readSyn(t, "decoded.json")
			bk.files[3], bk.files[6] = base, base
			var ids []model.BackupID
			if tc.older {
				bk.files[3], ids = shiftedCopy(t, base, "a"), append(ids, 3)
			}
			if tc.newer {
				bk.files[6], ids = shiftedCopy(t, base, "b"), append(ids, 6)
			}
			pages := []struct{ role, path string }{{"admin", "/backups/1/restore"}}
			for _, role := range []string{"operator", "admin"} {
				for _, q := range []string{"", "&all=1", "&view=unified", "&all=1&view=unified"} {
					pages = append(pages, struct{ role, path string }{role, "/devices/1/backups/diff?a=3&b=6" + q})
				}
			}
			get := func(role, path string) string {
				resp, body := e.do(t, "GET", path, role, nil)
				if resp.StatusCode != 200 || !strings.Contains(body, "cors_domain") {
					t.Fatalf("%s %s: status %d, no row of cors_domain", role, path, resp.StatusCode)
				}
				return body
			}
			for _, p := range pages { // the control: without the mark the documents are on every page
				if !strings.Contains(get(p.role, p.path), "Zq8r") {
					t.Errorf("%s %s: the fixture does not reach the page", p.role, p.path)
				}
			}
			markOlder(bk.list, ids...)
			for _, p := range pages {
				body := get(p.role, p.path)
				if strings.Contains(body, "Zq8r") {
					t.Errorf("%s %s: a misread password is shown", p.role, p.path)
				}
				if !strings.Contains(body, "value not shown (older decoder)") {
					t.Errorf("%s %s: no row says that its value is not shown", p.role, p.path)
				}
				if exact := !tc.older || !tc.newer; exact && !strings.Contains(body, "synthetic-plug") {
					t.Errorf("%s %s: the exact side lost its hostname", p.role, p.path)
				}
			}
		})
	}
}

// Why (#1334, D1): two copies of the same older decoder prove nothing about each other, and a number can be a secret
// or bytes of one. So nothing of them is shown, in no view and to nobody; the page still says which settings differ.
func TestTwoCopiesOfAnOlderDecoderShowNoValue(t *testing.T) {
	e, bk, _ := newDiffEnv(t)
	onlyDevice1(bk)
	bk.files[3] = []byte(`{"hostname":"FAKE-one","tele_period":54321,"light":true,"same":77123,"list":[91827]}`)
	bk.files[6] = []byte(`{"hostname":"FAKE-two","tele_period":12345,"light":false,"same":77123,"list":[18273]}`)
	markOlder(bk.list, 3, 6)
	const cmp = "/devices/1/backups/diff?a=3&b=6"
	for _, p := range []struct{ role, path string }{{"operator", cmp}, {"operator", cmp + "&all=1"}, {"operator", cmp + "&all=1&view=unified"},
		{"admin", cmp}, {"admin", cmp + "&all=1"}, {"admin", cmp + "&all=1&view=unified"}, {"admin", "/backups/1/restore"}} {
		_, body := e.do(t, "GET", p.path, p.role, nil)
		for _, want := range []string{"hostname", "tele_period", "light", "list[0]", "value not shown (older decoder)"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s %s: the page lacks %q", p.role, p.path, want)
			}
		}
		for _, leak := range []string{"54321", "12345", "FAKE-", "77123", "91827", "18273"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s %s: the page shows %q", p.role, p.path, leak)
			}
		}
	}
}

// Why (#1334): the preview compares the backup with the newest other copy, and either can be the misread one. The hint
// is for the rows, so a preview that a live check refuses shows neither.
func TestTheRestorePreviewHintsAtACopyOfAnOlderDecoder(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  []model.BackupID
		n    int
	}{{"the backup to restore", []model.BackupID{3}, 1}, {"what the device has now", []model.BackupID{6}, 1}, {"both", []model.BackupID{3, 6}, 1}, {"neither", nil, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			e, bk, rs := newDiffEnv(t)
			onlyDevice1(bk)
			markOlder(bk.list, tc.ids...)
			_, body := e.do(t, "GET", "/backups/1/restore", "admin", nil)
			if got := strings.Count(body, olderHint); got != tc.n || !strings.Contains(body, "What will change") {
				t.Errorf("%d hints, want %d:\n%s", got, tc.n, body)
			}
			rs.assessErr = restore.ErrFamilyMismatch
			if _, body := e.do(t, "GET", "/backups/1/restore", "admin", nil); strings.Contains(body, olderHint) {
				t.Error("a refused restore shows the hint without the preview")
			}
		})
	}
}

// Why (#1334): the warnings above the one confirmation are what makes a person stop. A misread copy of the device's
// state can hide that the Wi-Fi or a secret changes, so it may add a warning but take none away: what the newest exact
// copy warns of stays. And it decides no tick: those come from the live checks.
func TestAMisreadPreviewTakesNoWarningAway(t *testing.T) {
	const wifi, secret = "The Wi-Fi or network settings differ", "Secret values differ"
	e, bk, rs := newDiffEnv(t)
	t0 := bk.list[0].TakenAt
	onlyDevice1(bk)
	bk.files[3] = []byte(`{"hostname":"plug","mqtt_pwd":"a","tele_period":300}`)
	bk.files[6] = []byte(`{"hostname":"other","mqtt_pwd":"b","tele_period":300}`) // the exact state: both warnings
	bk.list = append([]model.Backup{{ID: 8, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: t0.Add(time.Hour), Note: backup.NoteOlderDecoder}}, bk.list...)
	bk.files[8] = []byte(`{"hostname":"plug","mqtt_pwd":"a","tele_period":10}`) // misread: it looks like the backup
	rs.assess = restore.Assessment{Lockout: true, Family: true, Detail: "the backup cannot be read"}
	_, body := e.do(t, "GET", "/backups/1/restore", "admin", nil)
	for _, want := range []string{olderHint, "What will change (1 setting)", wifi, secret, `name="lockout_ok"`, `name="family_ok"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}

	// the other way round it adds them: the exact copy equals the backup, the misread one does not
	bk.files[6], bk.files[8] = bk.files[3], []byte(`{"hostname":"x","mqtt_pwd":"y","tele_period":300}`)
	if _, body := e.do(t, "GET", "/backups/1/restore", "admin", nil); !strings.Contains(body, wifi) || !strings.Contains(body, secret) {
		t.Errorf("the misread copy's own warnings are missing:\n%s", body)
	}
}

// Why (#1334): the card says why a device has no password and what to do. A device whose newest copy an older decoder
// made is its own group: it needs the password entered, and the sentence of a .dmp-only backup would be untrue. A
// device reached only over MQTT keeps this reason, because it does have a backup.
func TestThePasswordCardNamesAnOlderDecoder(t *testing.T) {
	e, _ := pwGroupsEnv(t, []pwDev{
		{dev: model.Device{Name: "dev-build"}, gap: GapOlderDecoder, httpOK: true},
		{dev: model.Device{Name: "dev-build-mqtt"}, gap: GapOlderDecoder},
		{dev: model.Device{Name: "dmp"}, gap: GapDmpOnly, httpOK: true},
	})
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	g := pwGroupByKey(pwGroupsOf(t, page), "olderdecoder")
	want := "The newest backups of 2 devices were decoded by a decoder older than their firmware, so no password is taken."
	if g == nil || g.Tag != "div" || g.Sentence != want || strings.Count(g.Block, ">Enter password<") != 2 || strings.Contains(g.Block, ">dmp<") {
		t.Errorf("group %+v, want open rows with %q", g, want)
	}
	for _, state := range []transport.HTTPState{{State: transport.HTTPFailing}, {State: transport.HTTPOK}} {
		f := transport.Facts{HTTP: state}
		if got := gapText(GapOlderDecoder, f); !strings.Contains(got, "older than its firmware") || pwGapKey(GapOlderDecoder, f) != "olderdecoder" {
			t.Errorf("%v: the device's row says %q", fmt.Sprint(state), got)
		}
	}
}
