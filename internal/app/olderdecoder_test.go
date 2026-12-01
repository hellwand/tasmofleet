package app

import (
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/web"
)

// Why (#1334, safety rule 4): what the learner stores is sent to the broker with the next transfer. mqtt_pwd of a copy
// an older decoder made may be other bytes of the settings, the Wi-Fi password for one, so nothing is learned from it.
// An older exact run is not read instead: its password may be older than one the device has had since. The reason is
// its own: "a .dmp without a decoded copy" would be untrue, and a later exact backup teaches again.
func TestACopyOfAnOlderDecoderTeachesNoMQTTPassword(t *testing.T) {
	g := newPWRig(t)
	id, stored := g.device(t, "1"), g.device(t, "2")
	g.bk.add(stored, pwTaken, "", []byte(`{"mqtt_pwd":"exact-pw-1"}`))
	g.l.all(t.Context())
	g.bk.add(id, pwTaken, "", []byte(`{"mqtt_pwd":"exact-pw-1"}`))
	for _, d := range []model.DeviceID{id, stored} {
		g.bk.add(d, pwTaken.Add(time.Hour), backup.NoteOlderDecoder, []byte(`{"mqtt_pwd":"misread-pw-1"}`))
	}
	g.l.all(t.Context())
	if d := g.get(t, id); d.MQTTPasswordMode != model.MQTTPasswordNone || d.MQTTPassword != "" {
		t.Errorf("learned %q/%q behind a copy of an older decoder", d.MQTTPasswordMode, d.MQTTPassword)
	}
	if d := g.get(t, stored); d.MQTTPassword != "exact-pw-1" {
		t.Errorf("the stored password became %q", d.MQTTPassword)
	}
	if got := g.l.Gaps(t.Context(), []model.DeviceID{id})[id]; got != web.GapOlderDecoder {
		t.Errorf("reason %q, want %q", got, web.GapOlderDecoder)
	}
	if strings.Contains(g.logs.String(), "misread-pw-1") {
		t.Error("the value is in the log")
	}
	g.bk.add(id, pwTaken.Add(2*time.Hour), "", []byte(`{"mqtt_pwd":"exact-pw-2"}`))
	g.l.all(t.Context())
	if d := g.get(t, id); d.MQTTPassword != "exact-pw-2" {
		t.Errorf("an exact backup after it teaches %q/%q", d.MQTTPasswordMode, d.MQTTPassword)
	}
}

// Why (#1334): the policy report judges a device by its newest decoded backup when there is no live value, and "Copy
// from a device" turns that value into an expected value that Make compliant writes to the fleet. A misread value
// would flag a healthy device, or worse, be written everywhere. Both take the next older exact copy, with its date.
func TestThePolicyPassesOverACopyOfAnOlderDecoder(t *testing.T) {
	taken := time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
	older := model.Backup{ID: 11, Kind: model.BackupDecoded, TakenAt: taken.Add(time.Hour), Note: backup.NoteOlderDecoder}
	svc := fakeBackupSvc{
		list: map[model.DeviceID][]model.Backup{2: {older, {ID: 10, Kind: model.BackupDecoded, TakenAt: taken}}},
		data: map[model.BackupID]string{10: `{"tele_period":300}`, 11: `{"tele_period":17}`},
	}

	t.Run("findings", func(t *testing.T) {
		env := newReadEnv(t, svc)
		env.rep.rules = []policy.Rule{{Command: "TelePeriod", Want: "300"}}
		rep, err := env.rep.Report(t.Context(), "alice", false)
		if err != nil {
			t.Fatal(err)
		}
		if src := rep.Provenance[2]["teleperiod"]; src.Kind != "backup" || !src.At.Equal(taken) || rep.Values[2]["teleperiod"] != "300" {
			t.Errorf("value %q from %+v, want the exact copy of %v", rep.Values[2]["teleperiod"], src, taken)
		}
		for _, f := range rep.Findings {
			if f.DeviceID == 2 {
				t.Errorf("a healthy device is flagged: %+v", f)
			}
		}
	})
	t.Run("copied expected value", func(t *testing.T) {
		env := newReadEnv(t, svc)
		v, src, err := env.rep.ReadValue(t.Context(), "alice", 2, "TelePeriod")
		if err != nil || v != "300" || !src.At.Equal(taken) {
			t.Errorf("value %q from %+v, %v, want the exact copy of %v", v, src, err, taken)
		}
	})
	t.Run("no exact copy", func(t *testing.T) {
		env := newReadEnv(t, fakeBackupSvc{list: map[model.DeviceID][]model.Backup{2: {older}}, data: svc.data})
		if v, _, err := env.rep.ReadValue(t.Context(), "alice", 2, "TelePeriod"); err == nil {
			t.Errorf("copied %q from a copy of an older decoder", v)
		}
	})
}
