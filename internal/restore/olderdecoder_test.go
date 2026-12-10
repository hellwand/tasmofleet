package restore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/transport"
)

const (
	devBuild     = "15.6.0.3" // the device's development build
	olderRelease = "15.6.0.0" // the decoder: older in the build part only
)

// olderDecoder is a decoder older than devBuild in the build part only (#1334), so the backups it decodes carry
// backup.DecodedByOlder. Its copies differ from the device in no MQTT setting. With exact set it knows devBuild.
type olderDecoder struct{ exact atomic.Bool }

func (d *olderDecoder) Version(context.Context) (string, error) {
	if d.exact.Load() {
		return devBuild, nil
	}
	return olderRelease, nil
}

func (d *olderDecoder) Decode(_ context.Context, dmp []byte) ([]byte, error) {
	return []byte(fmt.Sprintf(`{"header":{"data":{"hardware":"ESP82xx","version":{"name":%q}}},"cfg_crc":%d,"tele_period":%d,"hostname":"plug"}`, devBuild, dmp[0], dmp[1])), nil
}

func (d *olderDecoder) DecodeIgnoringWarnings(ctx context.Context, dmp []byte) ([]byte, error) {
	return d.Decode(ctx, dmp)
}

// olderFlow is a flow whose device runs devBuild, with one backup of dumpA that olderDecoder decoded.
func olderFlow(t *testing.T) (*flowEnv, *olderDecoder, model.Backup) {
	t.Helper()
	dec := &olderDecoder{}
	e := newFlowWith(t, devBuild, dec)
	a := e.dumpBackup(t, e.dumpA)
	all, err := e.bk.List(t.Context(), e.dev)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(all, backup.DecodedByOlder) {
		t.Fatalf("the backup has no copy of an older decoder, the test would show nothing: %+v", all)
	}
	e.sim.SetConfigDump(e.dumpB)
	return e, dec, a
}

// Why (#1334, R28): while HTTP is silent a restore over MQTT that cannot be compared with the device asks for the
// lockout acceptance. A copy whose settings layout the decoder does not know shows no difference when the settings it
// read are other bytes than it thinks, so it must not take that question away. It counts as not decoded.
func TestACopyOfAnOlderDecoderStillAsksForTheLockoutAcceptance(t *testing.T) {
	t.Parallel()
	e, _, a := olderFlow(t)
	e.httpDown.Store(true)
	u := &fakeUploader{e: e, apply: true}
	m := e.mqttManager(t, u, transport.MQTT)
	_, err := m.StartWith(t.Context(), "alice", a.ID, StartOptions{AllowUnknownFamily: true})
	var need *OverrideError
	if !errors.As(err, &need) || !need.Lockout || !strings.Contains(need.Detail, "cannot be read") {
		t.Fatalf("want the lockout question of a backup that cannot be read, got %v", err)
	}
	if as, err := m.Assess(t.Context(), a.ID); err != nil || !as.Lockout {
		t.Errorf("the confirmation page does not ask: %+v %v", as, err)
	}
	if u.calls != 0 {
		t.Errorf("uploaded %d times without the acceptance", u.calls)
	}
}

// Why (#1334, T16): while HTTP answers nobody is asked, but the same risk marks the device after the upload, so its
// next commands go over HTTP instead of into a topic it may have left. Without the mark they would be lost.
func TestACopyOfAnOlderDecoderStillMarksTheDeviceAfterTheUpload(t *testing.T) {
	t.Parallel()
	e, _, a := olderFlow(t)
	m := e.mqttManager(t, &fakeUploader{e: e, apply: true}, transport.MQTT)
	job, err := m.StartWith(t.Context(), "alice", a.ID, StartOptions{AllowUnknownFamily: true})
	if err != nil {
		t.Fatal(err)
	}
	if done := e.finish(t, job.ID); done.State != store.RestoreDone {
		t.Fatalf("job: %+v", done)
	}
	if got := e.marks(); !slices.Equal(got, []model.DeviceID{e.dev}) {
		t.Errorf("marks %v: the upload of a backup that cannot be compared must mark the device once", got)
	}
}

// Why (#1334, R13, R19): a family mismatch is final because a dump of the other chip family bricks the device. A
// header read with a layout the decoder does not know proves no family, so the admin's own tick stays.
func TestACopyOfAnOlderDecoderStillAsksForTheFamilyTick(t *testing.T) {
	t.Parallel()
	e, _, a := olderFlow(t)
	_, err := e.m.Start(t.Context(), "alice", a.ID)
	var need *OverrideError
	if !errors.As(err, &need) || !need.Family {
		t.Fatalf("want the family tick, got %v", err)
	}
	if f, err := e.m.backupFamily(t.Context(), a); err != nil || f != familyUnknown {
		t.Errorf("family %v %v, want unknown", f, err)
	}
}

// Why (#1334): the replace preview lists what the dump sets on the new device (address, topic, GPIOs). Read with a
// layout the decoder does not know the list could name settings that are not in the dump, and the person decides by it.
func TestACopyOfAnOlderDecoderDoesNotSayWhatTheDumpCarries(t *testing.T) {
	t.Parallel()
	e, _, a := olderFlow(t)
	if c := e.m.carries(t.Context(), a); c.Known || c.Hostname != "" {
		t.Errorf("%+v, want Carries{Known: false}", c)
	}
}

// Why (#1334, R11): the verification decides nothing about the device, and two copies of the same older decoder are
// compared consistently, so it compares them instead of answering "cannot be compared". But such a decoder cannot see
// the settings it does not know: the result must say so, whichever side the copy is on and whatever the comparison
// found, and an exact pair must not carry the sentence.
func TestTheVerificationComparesACopyOfAnOlderDecoderAndSaysSo(t *testing.T) {
	t.Parallel()
	const clause = "decoded by a decoder older than the firmware (" + olderRelease + "), so settings it does not know were not compared"
	for _, tc := range []struct {
		name                     string
		sourceExact, checkExact  bool
		after                    []byte
		want                     string
		wantVerified, wantClause bool
	}{
		{"both, nothing differs", false, false, dumpWith(9, 10), "restored and verified: no differences", true, true},
		{"both, a setting differs", false, false, dumpWith(1, 99), "1 setting(s) differ from the backup: tele_period", false, true},
		{"only the restored backup", false, true, dumpWith(9, 10), "restored and verified: no differences", true, true},
		{"only the check backup", true, false, dumpWith(9, 10), "restored and verified: no differences", true, true},
		{"neither", true, true, dumpWith(9, 10), "restored and verified: no differences", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dec := &olderDecoder{}
			dec.exact.Store(tc.sourceExact)
			e := newFlowWith(t, devBuild, dec)
			a := e.dumpBackup(t, e.dumpA)
			e.sim.SetConfigDump(e.dumpB)
			e.hb.hookOf = func(call int) {
				if call == 2 { // the check backup: the device holds what it made of the dump
					dec.exact.Store(tc.checkExact)
					e.sim.SetConfigDump(tc.after)
				}
			}
			job, err := e.m.StartWith(t.Context(), "alice", a.ID, StartOptions{AllowUnknownFamily: !tc.sourceExact})
			if err != nil {
				t.Fatal(err)
			}
			done := e.finish(t, job.ID)
			if done.State != store.RestoreDone || done.Verified != tc.wantVerified || !strings.Contains(done.Detail, tc.want) {
				t.Fatalf("job %+v, want %q, verified %v", done, tc.want, tc.wantVerified)
			}
			if got := strings.Count(done.Detail, clause); (got == 1) != tc.wantClause || got > 1 {
				t.Errorf("detail %q: %d times the older decoder's sentence, want it: %v", done.Detail, got, tc.wantClause)
			}
		})
	}
}

// misreadDecoder is olderDecoder with a password under a harmless name, as a shifted text list puts it.
type misreadDecoder struct{ olderDecoder }

func (d *misreadDecoder) Decode(_ context.Context, dmp []byte) ([]byte, error) {
	return []byte(fmt.Sprintf(`{"header":{"data":{"version":{"name":%q}}},"cfg_crc":%d,"tele_period":%d,"cors_domain":"FAKE-web-Zq8r-%d"}`, devBuild, dmp[0], dmp[1], dmp[1])), nil
}

func (d *misreadDecoder) DecodeIgnoringWarnings(ctx context.Context, dmp []byte) ([]byte, error) {
	return d.Decode(ctx, dmp)
}

// Why (#1334, D1): the verification stores its result for good, in the job and in the audit log, and every role reads
// the job. It names the settings that differ, so a misread password that differs must not come along as a value.
func TestTheVerificationStoresNoValueOfAMisreadCopy(t *testing.T) {
	t.Parallel()
	e := newFlowWith(t, devBuild, &misreadDecoder{})
	a := e.dumpBackup(t, e.dumpA)
	e.sim.SetConfigDump(e.dumpB)
	e.hb.hookOf = func(call int) {
		if call == 2 {
			e.sim.SetConfigDump(dumpWith(1, 99))
		}
	}
	job, err := e.m.StartWith(t.Context(), "alice", a.ID, StartOptions{AllowUnknownFamily: true})
	if err != nil {
		t.Fatal(err)
	}
	done := e.finish(t, job.ID)
	if !strings.Contains(done.Detail, "cors_domain, tele_period") {
		t.Fatalf("the difference was not found, the test would show nothing: %+v", done)
	}
	e.audit.waitFor(t, "restore.finish")
	if stored := fmt.Sprintf("%+v %+v", done, e.audit.events()); strings.Contains(stored, "Zq8r") {
		t.Errorf("a misread password is stored: %s", stored)
	}
}

// Why (#1334, #855): a dump whose row is gone (deleted or pruned meanwhile) has no readable copy, which is another
// answer than "no decoded copy": the verification tells the two apart, and neither lookup may pass it off as missing.
func TestALookupOfAGoneDumpIsAnError(t *testing.T) {
	t.Parallel()
	e, _, a := olderFlow(t)
	if err := e.st.DeleteBackup(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	if data, err := e.m.decodedOf(t.Context(), a.ID); err == nil {
		t.Errorf("decodedOf: %q and no error", data)
	}
	if data, _, err := e.m.decodedOfAny(t.Context(), a.ID); err == nil {
		t.Errorf("decodedOfAny: %q and no error", data)
	}
}
