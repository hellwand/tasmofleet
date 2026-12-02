package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// MQTTPasswords stores how a device's MqttPassword is found (D6 of the 0.20.0 plan; store.SQLite).
// Optional: without it the edit form has no MQTT password section. Only FileDownload and
// FileUpload (backup and restore over MQTT) need the password.
type MQTTPasswords interface {
	// SetMQTTPassword stores the mode and, for mode own, the sealed password; it clears the
	// "device refused" mark.
	SetMQTTPassword(ctx context.Context, id model.DeviceID, mode model.MQTTPasswordMode, plain string) error
	// ClearMQTTPasswordBad clears the refused mark only while mode, set time and mark are the given ones
	// (store.ErrNotFound otherwise); it writes no password.
	ClearMQTTPasswordBad(ctx context.Context, id model.DeviceID, mode model.MQTTPasswordMode, setAt, badAt time.Time) error
}

const (
	fieldMQTTMode      = "mqtt_password_mode"
	fieldMQTTModeShown = "mqtt_password_mode_shown" // the mode the form showed (hidden)
	fieldMQTTPassword  = "mqtt_password"
	maxMQTTPassword    = 128

	// The set time and refused mark of the record the form showed (hidden, Unix milliseconds, "0" for none; #1405).
	fieldMQTTSetAtShown = "mqtt_password_set_at_shown"
	fieldMQTTBadAtShown = "mqtt_password_bad_at_shown"
)

// What the edit form says when the MQTT password part of a save was not applied (#1122).
const (
	msgMQTTNotRetried   = "The other changes were saved. The MQTT password changed meanwhile, so it was not retried."
	msgMQTTNotKept      = "The other changes were saved. The MQTT password changed meanwhile, so your choice was not applied."
	msgMQTTRefusedAgain = "The other changes were saved. The device refused the MQTT password again meanwhile, so it was not retried."
	msgMQTTOutOfDate    = "The other changes were saved. This page was out of date, so the MQTT password option was not changed."
)

// Why the MQTT password part was not applied; nothing was written. The text is the reason in the audit log.
var (
	errMQTTChanged      = errors.New("the MQTT password or the device changed meanwhile")
	errMQTTRefusedAgain = errors.New("the device refused the MQTT password again meanwhile")
	errMQTTOutOfDate    = errors.New("the form was out of date")
)

// mqttNotApplied is what the form says for err; "" when err is another error.
func mqttNotApplied(err error, c mqttChange) string {
	switch {
	case errors.Is(err, errMQTTChanged):
		return c.changedMsg
	case errors.Is(err, errMQTTRefusedAgain):
		return msgMQTTRefusedAgain
	case errors.Is(err, errMQTTOutOfDate):
		return msgMQTTOutOfDate
	}
	return ""
}

// mqttChange is what the posted edit form asks for. apply is false when the form carries no mode
// field or nothing changes; the stored value is then left alone. shown is the mode a re-rendered
// form posts back as the one it showed. keep means that the person chose no value (Retry, or a blank own
// password): the stored password stays as it is, at most its refused mark is cleared. changedMsg is what the
// form says when that password changed meanwhile, retry that its refusal was to be taken back, and outOfDate that the
// form cannot say what it showed but asks for another mode: nothing is written. For a keep, shownSetAt and shownBadAt
// are the set time and refused mark the form showed (#1405); stateKnown is false when it did not post them readably.
type mqttChange struct {
	mode  model.MQTTPasswordMode
	plain string
	apply bool
	shown model.MQTTPasswordMode

	keep, retry, outOfDate bool
	changedMsg             string

	shownSetAt, shownBadAt time.Time
	stateKnown             bool
}

// shownMS is how the form carries a password time: Unix milliseconds, the precision the store keeps, "0" for none.
func shownMS(t time.Time) string {
	if t.IsZero() {
		return "0"
	}
	return strconv.FormatInt(t.UnixMilli(), 10)
}

// shownState reads the set time and refused mark the form showed. ok is false when either field is missing or is
// not a non-negative integer: the form then cannot say which refusal the person saw.
func shownState(r *http.Request) (setAt, badAt time.Time, ok bool) {
	var at [2]time.Time
	for i, name := range []string{fieldMQTTSetAtShown, fieldMQTTBadAtShown} {
		ms, err := strconv.ParseInt(r.PostFormValue(name), 10, 64)
		if err != nil || ms < 0 {
			return time.Time{}, time.Time{}, false
		}
		if ms > 0 {
			at[i] = time.UnixMilli(ms).UTC()
		}
	}
	return at[0], at[1], true
}

// showsState says whether the form posted exactly the set time and refused mark that d carries.
func showsState(r *http.Request, d model.Device) bool {
	return r.PostFormValue(fieldMQTTSetAtShown) == shownMS(d.MQTTPasswordSetAt) && r.PostFormValue(fieldMQTTBadAtShown) == shownMS(d.MQTTPasswordBadAt)
}

// mqttFormChange reads the MQTT password section of the edit form. The password is write-only:
// blank keeps the stored own password. The refused mark is cleared only by a touched section or
// the "Retry the stored MQTT password" box. errMsg is for the
// mqtt_password field; nothing is stored when it is set.
func mqttFormChange(r *http.Request, old model.Device) (c mqttChange, mode model.MQTTPasswordMode, errMsg string) {
	if _, present := r.PostForm[fieldMQTTMode]; !present {
		return mqttChange{shown: old.MQTTPasswordMode}, old.MQTTPasswordMode, ""
	}
	mode = model.MQTTPasswordMode(r.PostFormValue(fieldMQTTMode))
	pw := r.PostFormValue(fieldMQTTPassword)
	// The section is touched when the person changed the select from the mode the form showed, typed a password,
	// or asked to retry the stored one. The learner changes the stored mode without a person (#609), so the
	// comparison is with the mode shown, not the one stored now; a form without that field cannot say what it
	// showed, so only a typed own password counts there, and another mode than the stored one is answered as out of date. An untouched section writes nothing (no audit, no
	// refusal cleared) and shows the stored mode.
	shown, touched := old.MQTTPasswordMode, mode == model.MQTTPasswordOwn && pw != ""
	_, hasShown := r.PostForm[fieldMQTTModeShown]
	if hasShown {
		shown = model.MQTTPasswordMode(r.PostFormValue(fieldMQTTModeShown))
		touched = touched || mode != shown
	}
	if !touched && !hasShown && mode != old.MQTTPasswordMode {
		return mqttChange{mode: old.MQTTPasswordMode, shown: old.MQTTPasswordMode, apply: true, keep: true, outOfDate: true}, old.MQTTPasswordMode, ""
	}
	if !touched {
		// An untouched select. Only "Retry the stored MQTT password" does anything, and it retries what is STORED now:
		// the mode shown may be older than the stored one (the learner), and text typed beside an untouched select is
		// not a password to store. It is a retry even when this read finds no mark: a refusal or another password can
		// arrive before the password part, and only keepMQTTPassword, which compares with the state the form showed,
		// can tell "saved" from "not applied" (#1405).
		if r.PostFormValue("retry_mqtt_password") != "1" {
			return mqttChange{shown: old.MQTTPasswordMode}, old.MQTTPasswordMode, ""
		}
		// The shown mode is replaced too: a refused save draws this form again, and a select that then differs from
		// the mode it posts back would count as a touched one on the next save.
		c = mqttChange{mode: old.MQTTPasswordMode, shown: old.MQTTPasswordMode, apply: true, keep: true, retry: true, changedMsg: msgMQTTNotRetried}
		c.shownSetAt, c.shownBadAt, c.stateKnown = shownState(r)
		return c, old.MQTTPasswordMode, ""
	}
	switch mode {
	case model.MQTTPasswordNone, model.MQTTPasswordBroker, model.MQTTPasswordEmpty:
		c = mqttChange{mode: mode, shown: shown}
	case model.MQTTPasswordOwn:
		switch {
		case pw != "":
			if len(pw) > maxMQTTPassword || strings.ContainsAny(pw, "\"\\") || strings.ContainsFunc(pw, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return mqttChange{shown: shown}, mode, "Use up to 128 characters, without quotes, backslashes or control characters."
			}
			c = mqttChange{mode: mode, plain: pw, shown: shown}
		case old.MQTTPasswordMode == model.MQTTPasswordOwn && old.MQTTPassword != "":
			c = mqttChange{mode: mode, shown: shown, keep: true, retry: r.PostFormValue("retry_mqtt_password") == "1", changedMsg: msgMQTTNotKept} // blank keeps the stored one
		default:
			return mqttChange{shown: shown}, mode, "Enter the device's MQTT password."
		}
	default:
		return mqttChange{shown: shown}, old.MQTTPasswordMode, "Choose where the password comes from."
	}
	c.apply = true
	if c.keep {
		c.shownSetAt, c.shownBadAt, c.stateKnown = shownState(r)
	}
	return c, mode, ""
}

// keepMQTTPassword applies a change that keeps the stored password. It never writes a password: the copy in old may
// be older than what another admin or the learner stored since. It takes back only the refusal the form showed
// (#1405): the store clears the mark only while the set time and mark are still the shown ones, so a refusal that
// came after the page was drawn (a stale tab, a resubmitted form) or another password's mark stays.
// wrote is false when there was nothing to take back. The read after a refused clear only words the answer: nothing is
// written after it. A device that is gone counts as changed, the caller reads the device again anyway.
func (h *handler) keepMQTTPassword(ctx context.Context, old model.Device, c mqttChange) (wrote bool, err error) {
	if !c.stateKnown {
		return false, errMQTTOutOfDate // the form cannot say which refusal the person saw
	}
	if !c.shownBadAt.IsZero() {
		err = h.d.MQTTPasswords.ClearMQTTPasswordBad(ctx, old.ID, old.MQTTPasswordMode, c.shownSetAt, c.shownBadAt)
		if !errors.Is(err, store.ErrNotFound) {
			return err == nil, err
		}
	}
	now, err := h.d.Inventory.Get(ctx, old.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, errMQTTChanged
	case err != nil:
		return false, err
	case now.MQTTPasswordMode != old.MQTTPasswordMode || !now.MQTTPasswordSetAt.Equal(c.shownSetAt) || now.MQTTPassword != old.MQTTPassword:
		return false, errMQTTChanged
	case c.retry && !now.MQTTPasswordBadAt.IsZero():
		return false, errMQTTRefusedAgain
	}
	return false, nil // the password asked for is stored, and no refusal is left that the person wanted to take back
}

// saveMQTTPassword stores the change and audits it, as refused when it was not applied (mqttNotApplied). The password
// never reaches the audit entry.
func (h *handler) saveMQTTPassword(r *http.Request, id model.DeviceID, old model.Device, c mqttChange) error {
	if !c.apply || h.d.MQTTPasswords == nil {
		return nil
	}
	var err error
	cleared := false // whether a refused mark was taken back
	if c.outOfDate {
		err = errMQTTOutOfDate
	} else if c.keep {
		if cleared, err = h.keepMQTTPassword(r.Context(), old, c); err == nil && !cleared {
			return nil // nothing was written, so there is nothing to audit
		}
	} else {
		err = h.d.MQTTPasswords.SetMQTTPassword(r.Context(), id, c.mode, c.plain)
		cleared = err == nil && !old.MQTTPasswordBadAt.IsZero()
	}
	if h.d.Recorder != nil {
		facts := map[string]any{"mode": string(c.mode), "was": string(old.MQTTPasswordMode), "cleared_refused_mark": cleared}
		if c.keep {
			facts["kept"] = true
		}
		detail, jerr := json.Marshal(facts)
		if jerr != nil {
			detail = []byte("{}")
		}
		ev := model.AuditEvent{At: h.d.Clock.Now(), Actor: actor(r), Action: "device.mqtt_password", Target: "device:" + strconv.FormatInt(int64(id), 10), Detail: string(detail), Result: "ok", RemoteAddr: httpx.ClientIP(r.Context()).String()}
		switch {
		case mqttNotApplied(err, c) != "":
			ev.Result = "refused: " + err.Error() + ", nothing was written"
		case err != nil:
			ev.Result = "error"
		}
		h.d.Recorder.Record(r.Context(), ev)
	}
	return err
}
