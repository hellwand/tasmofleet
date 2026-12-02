package web

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// racingInv is the real inventory; before and after run once around its compare-and-set update, the two ends of the
// window between reading the device and writing its MQTT password (a save can hold a network probe in there).
type racingInv struct {
	*inventory.Manager
	before, after func()
	getErr        error // what Get answers instead, when set
}

func (i *racingInv) Get(ctx context.Context, id model.DeviceID) (model.Device, error) {
	if i.getErr != nil {
		return model.Device{}, i.getErr
	}
	return i.Manager.Get(ctx, id)
}

func (i *racingInv) UpdateIf(ctx context.Context, actor string, expected, next model.Device) error {
	if f := i.before; f != nil {
		i.before = nil
		f()
	}
	err := i.Manager.UpdateIf(ctx, actor, expected, next)
	if f := i.after; f != nil {
		i.after = nil
		f()
	}
	return err
}

// raceEnv is the edit form on the real store and inventory with one device in the given state.
func raceEnv(t *testing.T, mode model.MQTTPasswordMode, plain string, refused bool) (*env, *store.SQLite, *racingInv, *fakeAudit, model.DeviceID) {
	t.Helper()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "tasmofleet.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	aud := &fakeAudit{}
	m, err := inventory.New(inventory.Options{Store: st, Audit: aud, Networks: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.Create(t.Context(), "seed", model.Device{Name: "porch", Address: "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMQTTPassword(t.Context(), id, mode, plain); err != nil {
		t.Fatal(err)
	}
	if refused {
		if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	inv := &racingInv{Manager: m}
	e := setupWith(t, func(d *Deps) { d.Inventory, d.MQTTPasswords, d.Recorder, d.Audit = inv, st, aud, aud })
	aud.mu.Lock()
	aud.events = nil
	aud.mu.Unlock()
	return e, st, inv, aud, id
}

func passwordRows(aud *fakeAudit) (rows []model.AuditEvent) {
	aud.mu.Lock()
	defer aud.mu.Unlock()
	for _, ev := range aud.events {
		if ev.Action == "device.mqtt_password" {
			rows = append(rows, ev)
		}
	}
	return rows
}

func shownAs(mode, shown string, more ...string) url.Values {
	v := url.Values{"mqtt_password_mode": {mode}, "mqtt_password_mode_shown": {shown}, "notes": {"edited-notes"}}
	for i := 0; i+1 < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return v
}

// Why (#1122): "Retry the stored MQTT password" and a blank own password choose no value, so they must never write one:
// the copy read when the request started can be older than what another admin or the learner stored meanwhile, and
// writing it back restores a removed password, loses a new one, or makes the next transfer publish TasmoFleet's broker
// password on the device's topic. A refusal that arrives meanwhile must stay. When the facts changed the person is told
// so (409, the form of the fresh record), never "saved", and the audit log does not claim a cleared mark. The change
// lands on either side of the update of the other fields, which is saved either way.
func TestKeepingTheStoredMQTTPasswordNeverWritesAnOlderOne(t *testing.T) {
	const oldPW, newPW = "older-own-pw-1", "newer-own-pw-2"
	retry := func(mode string) url.Values { return shownAs(mode, mode, "retry_mqtt_password", "1") }
	setTo := func(mode model.MQTTPasswordMode, pw string) func(*testing.T, *store.SQLite, model.DeviceID) {
		return func(t *testing.T, st *store.SQLite, id model.DeviceID) {
			if err := st.SetMQTTPassword(t.Context(), id, mode, pw); err != nil {
				t.Error(err)
			}
		}
	}
	learn := func(t *testing.T, st *store.SQLite, id model.DeviceID) {
		if ok, err := st.ApplyMQTTPasswordFromBackup(t.Context(), id, model.MQTTPasswordOwn, newPW, time.Now().Add(time.Second)); err != nil || !ok {
			t.Errorf("learner: applied %v, %v", ok, err)
		}
	}
	refuse := func(t *testing.T, st *store.SQLite, id model.DeviceID) {
		if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
			t.Error(err)
		}
	}
	accept := func(t *testing.T, st *store.SQLite, id model.DeviceID) {
		d, _ := st.GetDevice(t.Context(), id)
		if err := st.MarkMQTTPasswordOK(t.Context(), id, d.MQTTPasswordSetAt, time.Now().Add(time.Second)); err != nil {
			t.Error(err)
		}
	}
	clearMark := func(t *testing.T, st *store.SQLite, id model.DeviceID) {
		d, _ := st.GetDevice(t.Context(), id)
		if err := st.ClearMQTTPasswordBad(t.Context(), id, d.MQTTPasswordMode, d.MQTTPasswordSetAt, d.MQTTPasswordBadAt); err != nil {
			t.Error(err)
		}
	}
	broker, own, none := model.MQTTPasswordBroker, model.MQTTPasswordOwn, model.MQTTPasswordNone
	for _, c := range []struct {
		name    string
		start   model.MQTTPasswordMode
		startPW string
		refused bool
		post    url.Values
		mid     func(*testing.T, *store.SQLite, model.DeviceID)
		want    model.MQTTPasswordMode
		wantPW  string
		wantBad bool
		message string // "" when what was asked for holds: saved, nothing left to write, no audit row
	}{
		{"retry, the learner stores the own password", broker, "", true, retry("broker"), learn, own, newPW, false, msgMQTTNotRetried},
		{"retry, another admin chooses Not set", own, oldPW, true, retry("own"), setTo(none, ""), none, "", false, msgMQTTNotRetried},
		{"retry, another admin types a new password", own, oldPW, true, retry("own"), setTo(own, newPW), own, newPW, false, msgMQTTNotRetried},
		{"retry, a fresh refusal", own, oldPW, true, retry("own"), refuse, own, oldPW, true, msgMQTTRefusedAgain},
		{"retry, the device accepted it", own, oldPW, true, retry("own"), accept, own, oldPW, false, ""},
		{"retry, a second retry was faster", own, oldPW, true, retry("own"), clearMark, own, oldPW, false, ""},
		{"retry of broker, a second retry was faster", broker, "", true, retry("broker"), clearMark, broker, "", false, ""},
		{"blank own with the retry tick, a fresh refusal", own, oldPW, true, shownAs("own", "broker", "retry_mqtt_password", "1"), refuse, own, oldPW, true, msgMQTTRefusedAgain},
		{"blank own with the retry tick, the first refusal", own, oldPW, false, shownAs("own", "broker", "retry_mqtt_password", "1"), refuse, own, oldPW, true, msgMQTTRefusedAgain},
		{"blank own, the first refusal", own, oldPW, false, shownAs("own", "broker"), refuse, own, oldPW, true, ""},
		{"blank own, another admin chooses Not set", own, oldPW, false, shownAs("own", "broker"), setTo(none, ""), none, "", false, msgMQTTNotKept},
		{"blank own, another admin types a new password", own, oldPW, false, shownAs("own", "broker"), setTo(own, newPW), own, newPW, false, msgMQTTNotKept},
		{"blank own on a refused password, Not set", own, oldPW, true, shownAs("own", "broker"), setTo(none, ""), none, "", false, msgMQTTNotKept},
		{"blank own on a refused password, a fresh refusal", own, oldPW, true, shownAs("own", "broker"), refuse, own, oldPW, true, ""},
		{"blank own on a refused password, the device accepted it", own, oldPW, true, shownAs("own", "broker"), accept, own, oldPW, false, ""},
		{"blank own on a refused password, a second retry was faster", own, oldPW, true, shownAs("own", "broker"), clearMark, own, oldPW, false, ""},
	} {
		for _, when := range []string{"before", "after"} {
			t.Run(c.name+", "+when+" the update", func(t *testing.T) {
				e, st, inv, aud, id := raceEnv(t, c.start, c.startPW, c.refused)
				post := withDrawnState(t, e, id, c.post) // the change lands after the page was drawn and read
				var changed model.Device
				hook := func() {
					c.mid(t, st, id)
					changed, _ = st.GetDevice(t.Context(), id)
				}
				if when == "before" {
					inv.before = hook
				} else {
					inv.after = hook
				}
				res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(post))
				got, err := st.GetDevice(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if got.MQTTPasswordMode != c.want || got.MQTTPassword != c.wantPW || got.MQTTPasswordBadAt.IsZero() == c.wantBad {
					sent, _ := model.FilePassword(got, "BROKER-SECRET")
					t.Errorf("stored %q/%q refused %v, the next transfer sends %q; want %q/%q refused %v", got.MQTTPasswordMode, got.MQTTPassword,
						!got.MQTTPasswordBadAt.IsZero(), sent, c.want, c.wantPW, c.wantBad)
				}
				if !got.MQTTPasswordOKAt.Equal(changed.MQTTPasswordOKAt) {
					t.Errorf("test result %v, want %v", got.MQTTPasswordOKAt, changed.MQTTPasswordOKAt)
				}
				if got.MQTTPasswordSource != changed.MQTTPasswordSource || !got.MQTTPasswordSetAt.Equal(changed.MQTTPasswordSetAt) || !got.MQTTPasswordBadAt.Equal(changed.MQTTPasswordBadAt) {
					t.Errorf("source %q set %v bad %v, want what the other writer left: %q %v %v", got.MQTTPasswordSource, got.MQTTPasswordSetAt, got.MQTTPasswordBadAt,
						changed.MQTTPasswordSource, changed.MQTTPasswordSetAt, changed.MQTTPasswordBadAt)
				}
				if c.message == "" {
					if res.StatusCode != 303 || !strings.Contains(res.Header.Get("Location"), "ok=saved") || got.Notes != "edited-notes" {
						t.Errorf("status %d, notes %q: the stored password is the one asked for", res.StatusCode, got.Notes)
					}
					if rows := passwordRows(aud); len(rows) != 0 {
						t.Errorf("audit rows %+v for a save that wrote no password fact", rows)
					}
					return
				}
				if res.StatusCode != 409 || res.Header.Get("Location") != "" || !strings.Contains(body, c.message) {
					t.Fatalf("status %d, location %q: the password part was not applied and the page does not say so", res.StatusCode, res.Header.Get("Location"))
				}
				if got.Notes != "edited-notes" || !strings.Contains(body, "edited-notes") {
					t.Errorf("notes %q: the page says the other changes were saved", got.Notes)
				}
				if sel, shown := selectedMode(t, body), shownMode(t, body); sel != string(c.want) || shown != string(c.want) {
					t.Errorf("the redraw selects %q and shows %q, want the fresh %q for both", sel, shown, c.want)
				}
				if (postedValue(body, "retry_mqtt_password") != "") != c.wantBad || strings.Contains(body, `value="1" checked`) {
					t.Error("the redraw does not offer the retry box as the fresh record has it, unticked")
				}
				rows := passwordRows(aud)
				if len(rows) != 1 || auditStatus(rows[0]) != auditRefused || !strings.Contains(rows[0].Detail, `"cleared_refused_mark":false`) {
					t.Errorf("audit rows %+v, want one refused row that claims no cleared mark", rows)
				}
				if again := len(rows) == 1 && strings.Contains(rows[0].Result, "refused the MQTT password again"); again != (c.message == msgMQTTRefusedAgain) {
					t.Errorf("audit rows %+v do not give the reason the page gives", rows)
				}
				for _, secret := range []string{oldPW, newPW} {
					if strings.Contains(body, secret) || len(rows) > 0 && strings.Contains(rows[0].Detail+rows[0].Result, secret) {
						t.Errorf("%q is in the page or the audit row", secret)
					}
				}
			})
		}
	}
}

// Why: the predicates must not cost the plain case. Retry without a race clears the mark and leaves mode, value, source
// and set time alone: a new set time would make the learner ignore every backup taken before it. A guard for the
// success path of #1405 too: the form posts the state it showed, and that state clears the mark and is audited.
func TestRetryClearsOnlyTheRefusedMark(t *testing.T) {
	for _, c := range []struct {
		name  string
		mode  model.MQTTPasswordMode
		plain string
		post  url.Values
	}{
		{"retry, own", model.MQTTPasswordOwn, storedOwnPW, shownAs("own", "own", "retry_mqtt_password", "1")},
		{"retry, broker", model.MQTTPasswordBroker, "", shownAs("broker", "broker", "retry_mqtt_password", "1")},
		{"blank own chosen again", model.MQTTPasswordOwn, storedOwnPW, shownAs("own", "broker")},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, st, _, aud, id := raceEnv(t, c.mode, c.plain, true)
			was, _ := st.GetDevice(t.Context(), id)
			time.Sleep(3 * time.Millisecond) // a rewritten set time differs (stored in milliseconds)
			res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(withDrawnState(t, e, id, c.post)))
			got, _ := st.GetDevice(t.Context(), id)
			if res.StatusCode != 303 || !strings.Contains(res.Header.Get("Location"), "ok=saved") || !got.MQTTPasswordBadAt.IsZero() {
				t.Fatalf("status %d, mark %v", res.StatusCode, got.MQTTPasswordBadAt)
			}
			if got.MQTTPasswordMode != was.MQTTPasswordMode || got.MQTTPassword != was.MQTTPassword || got.MQTTPasswordSource != was.MQTTPasswordSource || !got.MQTTPasswordSetAt.Equal(was.MQTTPasswordSetAt) {
				t.Errorf("retry rewrote the password facts: %+v, was %+v", got, was)
			}
			rows := passwordRows(aud)
			if len(rows) != 1 || rows[0].Result != "ok" || !strings.Contains(rows[0].Detail, `"cleared_refused_mark":true`) {
				t.Fatalf("audit rows %+v", rows)
			}
			if s := auditSummary(rows[0]); s != "Refused mark cleared, password unchanged" {
				t.Errorf("the log says %q for a save that stored no password", s)
			}
		})
	}
}

// Why: choosing "own" with a blank field on a password that nobody refused asks for nothing to be written. It is saved,
// writes no password fact, and the log claims no password change.
func TestBlankOwnWithoutARefusalWritesNothing(t *testing.T) {
	e, st, _, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, false)
	was, _ := st.GetDevice(t.Context(), id)
	time.Sleep(3 * time.Millisecond)
	res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(withDrawnState(t, e, id, shownAs("own", "broker"))))
	got, _ := st.GetDevice(t.Context(), id)
	if res.StatusCode != 303 || got.MQTTPassword != storedOwnPW || !got.MQTTPasswordSetAt.Equal(was.MQTTPasswordSetAt) {
		t.Fatalf("status %d, stored %+v, was %+v", res.StatusCode, got, was)
	}
	if rows := passwordRows(aud); len(rows) != 0 {
		t.Fatalf("audit rows %+v for a save that wrote no password", rows)
	}
}

// Why: a device deleted between the update and the password part is gone, not "changed meanwhile", not a server error,
// and never "saved".
func TestKeepingThePasswordOfADeletedDeviceIsNotFound(t *testing.T) {
	for name, refused := range map[string]bool{"with a refused mark": true, "without one": false} {
		t.Run(name, func(t *testing.T) {
			e, st, inv, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, refused)
			post := withDrawnState(t, e, id, shownAs("own", "broker"))
			inv.after = func() {
				if err := st.DeleteDevice(t.Context(), id); err != nil {
					t.Error(err)
				}
			}
			res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(post))
			if res.StatusCode != 404 || !strings.Contains(body, "This device doesn’t exist") {
				t.Fatalf("status %d", res.StatusCode)
			}
			if rows := passwordRows(aud); len(rows) != 1 || auditStatus(rows[0]) != auditRefused {
				t.Fatalf("audit rows %+v, want one refused row", rows)
			}
		})
	}
}

// Why: a database error is not "the password changed": it stays a server error, and the log must not claim that the
// mark was cleared.
func TestAFailedRetryIsAnErrorAndClaimsNothing(t *testing.T) {
	d := ownDevice()
	d.MQTTPasswordBadAt = time.Now()
	e, pw := mqttEnv(t, d)
	pw.clearErr = errors.New("disk full")
	res, _ := e.do(t, "POST", "/devices/7", "admin", editPost(withDrawnState(t, e, 7, shownAs("own", "own", "retry_mqtt_password", "1"))))
	if res.StatusCode != 500 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if rows := passwordRows(e.aud); len(rows) != 1 || rows[0].Result != "error" || !strings.Contains(rows[0].Detail, `"cleared_refused_mark":false`) {
		t.Fatalf("audit rows %+v", rows)
	}
}

// Why (#609): a form without the hidden mode it showed (a tab from before that field) cannot say whether its select was
// touched. Reading a difference from the stored mode as a choice would undo what the learner stored after the form was
// drawn, and the next transfer would publish TasmoFleet's broker password. Only a typed own password is a choice there. The
// person who did change the select is told that it was not taken over, instead of "saved".
func TestAFormWithoutTheShownModeLeavesTheSelectUntouched(t *testing.T) {
	const own, broker = model.MQTTPasswordOwn, model.MQTTPasswordBroker
	for _, c := range []struct {
		stored       model.MQTTPasswordMode
		pw           string
		mode, typed  string
		retry, stale bool
	}{
		{own, "learned-pw-3", "own", "", false, false},
		{own, "learned-pw-3", "broker", "", false, true},
		{own, "learned-pw-3", "broker", "", true, true}, // the tick is not acted on either: the page is out of date
		{own, "learned-pw-3", "broker", "typed-pw-4", false, true},
		{own, "learned-pw-3", "empty", "", false, true},
		{own, "learned-pw-3", "", "", false, true},
		{own, "learned-pw-3", "surprise", "", false, true}, // unknown: no choice either, and never written or logged
		{broker, "", "broker", "", false, false},
		{broker, "", "own", "", false, true},
	} {
		e, st, _, aud, id := raceEnv(t, c.stored, c.pw, true)
		was, _ := st.GetDevice(t.Context(), id)
		form := url.Values{"mqtt_password_mode": {c.mode}, "mqtt_password": {c.typed}, "notes": {"x"}}
		if c.retry {
			form.Set("retry_mqtt_password", "1")
		}
		res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
		got, _ := st.GetDevice(t.Context(), id)
		rows := passwordRows(aud)
		if got.Notes != "x" || got.MQTTPasswordMode != c.stored || got.MQTTPassword != c.pw || !got.MQTTPasswordSetAt.Equal(was.MQTTPasswordSetAt) || !got.MQTTPasswordBadAt.Equal(was.MQTTPasswordBadAt) {
			t.Errorf("%+v: stored %q/%q, notes %q, mark %v", c, got.MQTTPasswordMode, got.MQTTPassword, got.Notes, got.MQTTPasswordBadAt)
		}
		if !c.stale {
			if res.StatusCode != 303 || len(rows) != 0 {
				t.Errorf("%+v: status %d, rows %+v for a select left alone", c, res.StatusCode, rows)
			}
			continue
		}
		if res.StatusCode != 409 || !strings.Contains(body, msgMQTTOutOfDate) || strings.Contains(body, "typed-pw-4") {
			t.Errorf("%+v: status %d, the page does not say that the option was not changed (or echoes the password)", c, res.StatusCode)
			continue
		}
		if sel, shown := selectedMode(t, body), shownMode(t, body); sel != string(c.stored) || shown != string(c.stored) {
			t.Errorf("%+v: the redraw selects %q and shows %q", c, sel, shown)
		}
		if len(rows) != 1 || auditStatus(rows[0]) != auditRefused || !strings.Contains(rows[0].Result, "out of date") ||
			!strings.Contains(rows[0].Detail, `"cleared_refused_mark":false`) || strings.Contains(rows[0].Detail, "surprise") {
			t.Errorf("%+v: audit rows %+v", c, rows)
		}
	}
	// Text typed beside another mode is no own password; with "own" it is one, also over a stored own one.
	e, st, _, _, id := raceEnv(t, model.MQTTPasswordOwn, "learned-pw-3", false)
	for _, c := range []struct{ mode, want string }{{"broker", "learned-pw-3"}, {"own", "typed-pw-4"}} {
		e.do(t, "POST", devPath(id, ""), "admin", editPost(url.Values{"mqtt_password_mode": {c.mode}, "mqtt_password": {"typed-pw-4"}}))
		if got, _ := st.GetDevice(t.Context(), id); got.MQTTPassword != c.want || got.MQTTPasswordMode != model.MQTTPasswordOwn {
			t.Errorf("mode %q: stored %q/%q, want own/%q", c.mode, got.MQTTPasswordMode, got.MQTTPassword, c.want)
		}
	}
}

// Why (#1122): without a refused mark no row is written, so the comparison with a fresh read is all that tells "kept"
// from "changed meanwhile". Each fact decides on its own: two writes can share a millisecond, and a mode, a date or a
// value alone can differ. A device that refuses the same password meanwhile did not change it: the choice was kept.
func TestABlankOwnPasswordIsKeptOnlyWhileEveryFactIsTheSame(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*model.Device)
		status int
	}{
		{"nothing", func(*model.Device) {}, 303},
		{"mode", func(d *model.Device) { d.MQTTPasswordMode = model.MQTTPasswordBroker }, 409},
		{"set time", func(d *model.Device) { d.MQTTPasswordSetAt = d.MQTTPasswordSetAt.Add(time.Millisecond) }, 409},
		{"value", func(d *model.Device) { d.MQTTPassword = "same-millisecond-pw" }, 409},
		{"a refusal of the same password", func(d *model.Device) { d.MQTTPasswordBadAt = time.Now() }, 303},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, pw := mqttEnv(t, ownDevice())
			post := withDrawnState(t, e, 7, shownAs("own", "broker"))
			ran := false
			e.inv.beforeUpdateIf = func() { // the conflict makes the save read the device again and apply the form again
				if ran {
					return
				}
				ran = true
				e.inv.mu.Lock()
				defer e.inv.mu.Unlock()
				d := e.inv.devs[7]
				c.change(&d)
				e.inv.devs[7] = d
			}
			res, _ := e.do(t, "POST", "/devices/7", "admin", editPost(post))
			if res.StatusCode != c.status || !ran {
				t.Fatalf("status %d (changed %v), want %d", res.StatusCode, ran, c.status)
			}
			if len(pw.got())+len(pw.cleared()) != 0 {
				t.Fatalf("wrote %+v %+v", pw.got(), pw.cleared())
			}
		})
	}
}

// Why: an explicit choice on a device that was deleted between the update and the password part has nothing to write to.
// That is the 404 every other path answers, not a server error.
func TestAnExplicitChoiceOnADeletedDeviceIsNotFound(t *testing.T) {
	for _, form := range []url.Values{shownAs("broker", "own"), shownAs("own", "broker", "mqtt_password", "typed-pw-4")} {
		e, st, inv, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, true)
		inv.after = func() {
			if err := st.DeleteDevice(t.Context(), id); err != nil {
				t.Error(err)
			}
		}
		res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
		if res.StatusCode != 404 || !strings.Contains(body, "This device doesn’t exist") {
			t.Errorf("%v: status %d", form, res.StatusCode)
		}
		if rows := passwordRows(aud); len(rows) != 1 || auditStatus(rows[0]) == auditOK || !strings.Contains(rows[0].Detail, `"cleared_refused_mark":false`) {
			t.Errorf("%v: audit rows %+v claim a stored password", form, rows)
		}
	}
}

// Why: the read that words a refused clear is a second query and can fail on its own. Then nothing is known, so the
// answer is an error, never "saved".
func TestAFailedReadAfterARefusedClearIsAnError(t *testing.T) {
	e, st, inv, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, true)
	post := withDrawnState(t, e, id, shownAs("own", "own", "retry_mqtt_password", "1"))
	inv.after = func() {
		if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
			t.Error(err)
		}
		inv.getErr = errors.New("disk full")
	}
	res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(post))
	if res.StatusCode != 500 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if rows := passwordRows(aud); len(rows) != 1 || rows[0].Result != "error" {
		t.Fatalf("audit rows %+v", rows)
	}
}

// withDrawnState is v plus the set time and refused mark the edit form of id draws as hidden fields (#1405), read from
// the page as a browser posts them, never written by hand.
func withDrawnState(t *testing.T, e *env, id model.DeviceID, v url.Values) url.Values {
	t.Helper()
	_, body := e.do(t, "GET", devPath(id, "/edit"), "admin", nil)
	return withStateOf(body, v)
}

// withStateOf is a copy of v plus the hidden fields that say which password state the page in body showed; a page
// without them adds nothing.
func withStateOf(body string, v url.Values) url.Values {
	out := url.Values{}
	for k, vals := range v {
		out[k] = vals
	}
	for _, name := range []string{"mqtt_password_set_at_shown", "mqtt_password_bad_at_shown"} {
		if m := regexp.MustCompile(`<input[^>]*name="` + name + `"[^>]*value="([^"]*)"`).FindStringSubmatch(body); m != nil {
			out.Set(name, m[1])
		}
	}
	return out
}

// retryTicked says whether the page draws "Retry the stored MQTT password" ticked.
func retryTicked(body string) bool {
	return strings.Contains(regexp.MustCompile(`<input[^>]*name="retry_mqtt_password"[^>]*>`).FindString(body), "checked")
}

// wantOneRefusedRow asserts that the save left exactly one audit row for the password part (the last n rows when the
// test saved before): refused for reason, with no cleared mark claimed.
func wantOneRefusedRow(t *testing.T, aud *fakeAudit, skip int, reason string) {
	t.Helper()
	rows := passwordRows(aud)
	if len(rows) != skip+1 {
		t.Fatalf("audit rows %+v, want %d", rows, skip+1)
	}
	if r := rows[skip]; auditStatus(r) != auditRefused || !strings.Contains(r.Result, reason) || !strings.Contains(r.Detail, `"cleared_refused_mark":false`) {
		t.Errorf("audit row %+v, want one refused (%s) that claims no cleared mark", r, reason)
	}
}

// Why (#1405): Retry takes back the refusal the person saw, nothing else. A tab opened before another admin chose
// another password, which the device then refused too, must not clear that newer refusal: the refused password would
// go out again with the next transfer until the device refuses it once more. The person is told that the password
// changed, and the mark stays.
func TestAStaleTabNeverClearsANewerRefusal(t *testing.T) {
	e, st, _, aud, id := raceEnv(t, model.MQTTPasswordOwn, "older-own-pw-1", true)
	form := withDrawnState(t, e, id, shownAs("own", "own", "retry_mqtt_password", "1"))
	time.Sleep(3 * time.Millisecond) // the other admin's save gets a set time of its own (stored in milliseconds)
	if err := st.SetMQTTPassword(t.Context(), id, model.MQTTPasswordBroker, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	refused, _ := st.GetDevice(t.Context(), id)
	res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
	got, _ := st.GetDevice(t.Context(), id)
	if res.StatusCode != 409 || !strings.Contains(body, msgMQTTNotRetried) {
		t.Fatalf("status %d: the stale tab's retry was not refused with the changed-password words", res.StatusCode)
	}
	if got.MQTTPasswordBadAt.IsZero() || !got.MQTTPasswordBadAt.Equal(refused.MQTTPasswordBadAt) || got.MQTTPasswordMode != model.MQTTPasswordBroker {
		t.Errorf("stored %q refused %v, want broker with the newer refusal %v kept", got.MQTTPasswordMode, got.MQTTPasswordBadAt, refused.MQTTPasswordBadAt)
	}
	wantOneRefusedRow(t, aud, 0, "changed meanwhile")
}

// Why (#1405): a browser sends a form again (reload, back button). A retry that was applied once must not take back a
// refusal that came after it: the device refused the same password again, so it is wrong, and the person is told so.
func TestAResubmittedRetryNeverClearsALaterRefusal(t *testing.T) {
	e, st, _, aud, id := raceEnv(t, model.MQTTPasswordOwn, "older-own-pw-1", true)
	form := withDrawnState(t, e, id, shownAs("own", "own", "retry_mqtt_password", "1"))
	if res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(form)); res.StatusCode != 303 {
		t.Fatalf("status %d: the first retry was not applied", res.StatusCode)
	}
	if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	refused, _ := st.GetDevice(t.Context(), id)
	res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
	got, _ := st.GetDevice(t.Context(), id)
	if res.StatusCode != 409 || !strings.Contains(body, msgMQTTRefusedAgain) {
		t.Fatalf("status %d: the resubmitted retry was not refused", res.StatusCode)
	}
	if got.MQTTPasswordBadAt.IsZero() || !got.MQTTPasswordBadAt.Equal(refused.MQTTPasswordBadAt) {
		t.Errorf("refused %v, want the later refusal %v kept", got.MQTTPasswordBadAt, refused.MQTTPasswordBadAt)
	}
	wantOneRefusedRow(t, aud, 1, "refused the MQTT password again")
}

// Why (#1405, from the review of #1401): the form showed a refusal and the person ticked Retry beside an untouched
// select. When that mark was gone at the save's read and a new refusal, a new refused password or a delete arrived
// before the password part, the save answered "saved" with nothing written and no audit row: the person believes the
// password is retried while transfers stay blocked. It must say that the password part was not applied.
func TestAnUntouchedRetryIsNeverSavedOverALaterChange(t *testing.T) {
	for _, c := range []struct {
		name    string
		mid     func(*testing.T, *store.SQLite, model.DeviceID)
		status  int
		message string
		reason  string
	}{
		{"the device refuses it again", func(t *testing.T, st *store.SQLite, id model.DeviceID) {
			if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
				t.Error(err)
			}
		}, 409, msgMQTTRefusedAgain, "refused the MQTT password again"},
		{"another admin types a password the device refuses", func(t *testing.T, st *store.SQLite, id model.DeviceID) {
			if err := st.SetMQTTPassword(t.Context(), id, model.MQTTPasswordOwn, "newer-own-pw-2"); err != nil {
				t.Error(err)
			}
			if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
				t.Error(err)
			}
		}, 409, msgMQTTNotRetried, "changed meanwhile"},
		{"another admin deletes the device", func(t *testing.T, st *store.SQLite, id model.DeviceID) {
			if err := st.DeleteDevice(t.Context(), id); err != nil {
				t.Error(err)
			}
		}, 404, "This device doesn’t exist", "changed meanwhile"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, st, inv, aud, id := raceEnv(t, model.MQTTPasswordOwn, "older-own-pw-1", true)
			form := withDrawnState(t, e, id, shownAs("own", "own", "retry_mqtt_password", "1"))
			d, _ := st.GetDevice(t.Context(), id) // another retry was faster: the save reads no mark
			if err := st.ClearMQTTPasswordBad(t.Context(), id, d.MQTTPasswordMode, d.MQTTPasswordSetAt, d.MQTTPasswordBadAt); err != nil {
				t.Fatal(err)
			}
			var after model.Device
			inv.after = func() {
				c.mid(t, st, id)
				after, _ = st.GetDevice(t.Context(), id)
			}
			res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
			if res.StatusCode != c.status || !strings.Contains(body, c.message) {
				t.Fatalf("status %d, location %q: the password part was not applied and the page does not say so", res.StatusCode, res.Header.Get("Location"))
			}
			if got, err := st.GetDevice(t.Context(), id); err == nil && (got.MQTTPasswordBadAt.IsZero() || !got.MQTTPasswordBadAt.Equal(after.MQTTPasswordBadAt)) {
				t.Errorf("refused %v, want the later refusal %v kept", got.MQTTPasswordBadAt, after.MQTTPasswordBadAt)
			}
			wantOneRefusedRow(t, aud, 0, c.reason)
		})
	}
}

// Why (#1405): a blank own password keeps the stored one and takes back only a refusal the form showed. A refusal that
// came after the page was drawn is news the person has not seen: it stays, and the save of the rest is "saved".
func TestABlankOwnPasswordKeepsARefusalTheFormDidNotShow(t *testing.T) {
	e, st, _, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, false)
	form := withDrawnState(t, e, id, shownAs("own", "broker"))
	if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now()); err != nil {
		t.Fatal(err)
	}
	refused, _ := st.GetDevice(t.Context(), id)
	res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
	got, _ := st.GetDevice(t.Context(), id)
	if res.StatusCode != 303 || !strings.Contains(res.Header.Get("Location"), "ok=saved") {
		t.Fatalf("status %d", res.StatusCode)
	}
	if got.MQTTPasswordBadAt.IsZero() || !got.MQTTPasswordBadAt.Equal(refused.MQTTPasswordBadAt) {
		t.Errorf("refused %v, want the refusal the form did not show (%v) kept", got.MQTTPasswordBadAt, refused.MQTTPasswordBadAt)
	}
	if rows := passwordRows(aud); len(rows) != 0 {
		t.Errorf("audit rows %+v for a save that wrote no password fact", rows)
	}
}

// Why (#1405): the person picks "This device's own" with an empty field to keep the password the form showed. When the
// learner (#609) stored another own password after the page was drawn, the person never saw that one: the save says
// that the password changed meanwhile instead of "saved", and nothing is written.
func TestABlankOwnPasswordIsNotKeptForAPasswordTheFormDidNotShow(t *testing.T) {
	const learned = "learned-own-pw-5"
	e, st, _, aud, id := raceEnv(t, model.MQTTPasswordBroker, "", false)
	form := withDrawnState(t, e, id, shownAs("own", "broker"))
	if ok, err := st.ApplyMQTTPasswordFromBackup(t.Context(), id, model.MQTTPasswordOwn, learned, time.Now().Add(time.Second)); err != nil || !ok {
		t.Fatalf("learner: applied %v, %v", ok, err)
	}
	was, _ := st.GetDevice(t.Context(), id)
	res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
	got, _ := st.GetDevice(t.Context(), id)
	if res.StatusCode != 409 || !strings.Contains(body, msgMQTTNotKept) || strings.Contains(body, learned) {
		t.Fatalf("status %d: a password the form did not show was kept as the person's choice", res.StatusCode)
	}
	if got.MQTTPasswordMode != model.MQTTPasswordOwn || got.MQTTPassword != learned || !got.MQTTPasswordSetAt.Equal(was.MQTTPasswordSetAt) {
		t.Errorf("stored %q/%q set %v, want the learned password untouched", got.MQTTPasswordMode, got.MQTTPassword, got.MQTTPasswordSetAt)
	}
	wantOneRefusedRow(t, aud, 0, "changed meanwhile")
}

// Why (#1405): a form that does not post the set time and mark it showed, or posts them garbled, cannot say which
// refusal the person meant (a page opened before this field, or a hand-made post). It clears nothing and says that the
// page was out of date, for Retry and for a blank own password alike.
func TestAKeepWithoutTheShownStateClearsNothing(t *testing.T) {
	for _, post := range []url.Values{shownAs("own", "own", "retry_mqtt_password", "1"), shownAs("own", "broker")} {
		for _, c := range []struct {
			name string
			edit func(url.Values)
		}{
			{"no set time", func(v url.Values) { v.Del("mqtt_password_set_at_shown") }},
			{"no mark", func(v url.Values) { v.Del("mqtt_password_bad_at_shown") }},
			{"neither", func(v url.Values) { v.Del("mqtt_password_set_at_shown"); v.Del("mqtt_password_bad_at_shown") }},
			{"a mark that is no number", func(v url.Values) { v.Set("mqtt_password_bad_at_shown", "abc") }},
			{"an empty mark", func(v url.Values) { v.Set("mqtt_password_bad_at_shown", "") }},
			{"a negative set time", func(v url.Values) { v.Set("mqtt_password_set_at_shown", "-1") }},
		} {
			t.Run(post.Get("mqtt_password_mode_shown")+", "+c.name, func(t *testing.T) {
				e, st, _, aud, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, true)
				form := withDrawnState(t, e, id, post)
				c.edit(form)
				was, _ := st.GetDevice(t.Context(), id)
				res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
				got, _ := st.GetDevice(t.Context(), id)
				if res.StatusCode != 409 || !strings.Contains(body, msgMQTTOutOfDate) {
					t.Fatalf("status %d: the page does not say that it was out of date", res.StatusCode)
				}
				if got.MQTTPasswordBadAt.IsZero() || !got.MQTTPasswordBadAt.Equal(was.MQTTPasswordBadAt) || got.Notes != "edited-notes" {
					t.Errorf("refused %v notes %q, want the mark kept and the other fields saved", got.MQTTPasswordBadAt, got.Notes)
				}
				wantOneRefusedRow(t, aud, 0, "out of date")
			})
		}
	}
}

// Why (#1405): a save refused for another reason (a bad port) draws the form again with the retry box ticked as it was
// posted, and the person then fixes the port and saves. When the device refused again meanwhile, the redraw shows that
// newer refusal, and a tick carried over would take it back unseen. So the box comes back ticked only while the record
// is the one the form showed, and the redraw carries the state it draws, so a fresh tick takes back what it shows.
func TestARefusedSaveDropsTheTickWhenTheRefusalChanged(t *testing.T) {
	e, st, _, _, id := raceEnv(t, model.MQTTPasswordOwn, storedOwnPW, true)
	form := withDrawnState(t, e, id, shownAs("own", "own", "retry_mqtt_password", "1", "port", "99999"))
	if res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form)); res.StatusCode != 422 || !retryTicked(body) {
		t.Fatalf("status %d, ticked %v: a refused save of the record the form showed lost the tick", res.StatusCode, retryTicked(body))
	}
	if err := st.MarkMQTTPasswordBad(t.Context(), id, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	res, body := e.do(t, "POST", devPath(id, ""), "admin", editPost(form))
	if res.StatusCode != 422 || !strings.Contains(body, "The device refused the stored MQTT password") {
		t.Fatalf("status %d: the redraw does not show the refusal", res.StatusCode)
	}
	if retryTicked(body) {
		t.Fatal("the redraw ticks Retry for a refusal the person has not seen")
	}
	again := withStateOf(body, shownAs("own", "own", "retry_mqtt_password", "1"))
	if res, _ := e.do(t, "POST", devPath(id, ""), "admin", editPost(again)); res.StatusCode != 303 {
		t.Fatalf("status %d: a tick on the redraw does not retry the refusal it shows", res.StatusCode)
	}
	if got, _ := st.GetDevice(t.Context(), id); !got.MQTTPasswordBadAt.IsZero() {
		t.Errorf("refused %v after a retry of the refusal the page showed", got.MQTTPasswordBadAt)
	}
}
