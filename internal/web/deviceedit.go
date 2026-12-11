package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/netaddr"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// deviceForm is the device edit form (the Add manually tab is addManualView).
type deviceForm struct {
	Device model.Device
	// HasPassword says whether the STORED record has a web password (never the posted one: a typed password is
	// not stored until the save succeeds, and the form is drawn again without it).
	HasPassword bool
	// ClearPassword redraws a ticked "Remove the stored web password" after a refused save; false when a new password
	// was typed with it (the typed one wins, and it is not in the page).
	ClearPassword bool
	// RetryMQTT redraws a ticked "Retry the stored MQTT password" after a refused save; false when an MQTT password
	// was typed with it (the typed one wins, and it is not in the page), or when the record the redraw shows is not
	// the one the form showed: the tick was for another refusal than the one now on the page (#1405).
	RetryMQTT bool
	TagsText  string
	Error     string
	ErrField  string // input the Error belongs to; empty: a page-level error
	// Unverified is set when the new address could not prove the device's MAC
	// and the stored password would be sent there: the stronger confirmation.
	Unverified *unverifiedMove
	// Stored is the device's name as saved: the edit page's subtitle and trail while the form
	// carries the name being typed.
	Stored string
	// MQTTMode is the MQTT password mode shown selected: the stored one, or the one just posted.
	MQTTMode model.MQTTPasswordMode
	// MQTTShown is the mode the form first showed, posted back hidden: a select left alone is no change even when
	// the learner changed the stored mode meanwhile (#609).
	MQTTShown model.MQTTPasswordMode
	// MQTTSection says whether the form has the MQTT password section (admin with the store wired).
	MQTTSection bool
	// HasMQTTPassword: an own MQTT password is stored (its value is never rendered).
	HasMQTTPassword bool
	MQTTRefused     bool // the device answered Error 1 to the stored password
	// MQTTRetype: an own password was typed but the page is shown again, so it must be typed again.
	MQTTRetype bool
	// ACL shows the help line on the broker ACL under the password source (#1078: a line, not the notice); false
	// without a configured broker or after the warning was hidden (#853, #880).
	ACL bool
}

// unverifiedMove is the stronger confirmation for sending a stored password to
// an address that did not prove the device's MAC. The token is held on the
// server and tied to this target, like the console confirmation.
type unverifiedMove struct {
	Target, Token string
	ProposalID    int64
	Version       string
	Name          string
}

func (h *handler) renderForm(w http.ResponseWriter, r *http.Request, status int, f deviceForm) {
	f.HasMQTTPassword = f.Device.MQTTPasswordMode == model.MQTTPasswordOwn && f.Device.MQTTPassword != ""
	f.MQTTRefused = !f.Device.MQTTPasswordBadAt.IsZero()
	f.MQTTSection = h.d.MQTTPasswords != nil
	f.ACL = h.brokerACLOpen()
	f.Device.HTTPPassword, f.Device.MQTTPassword = "", "" // never rendered
	f.TagsText = strings.Join(f.Device.Tags, ", ")
	v := h.view(r, "Edit "+f.Stored, "device", nil)
	v.Crumbs = []ui.Crumb{{Label: f.Stored, Path: devPath(f.Device.ID, "")}, {Label: "Edit"}}
	h.show(w, r, status, "device_form", v, editPage(f, v.Base, v.CSRF))
}

var (
	errBadPort   = errors.New("web: bad port")
	errAddrSpace = errors.New("web: address with spaces")
)

// formProblem says which input of the device form a rejected save is about and
// what to tell the person. Errors that are about no single input come back
// with an empty field (they stay in the page banner).
func formProblem(err error) (field, msg string) {
	switch {
	case errors.Is(err, errBadPort):
		return "port", "Use a port number between 1 and 65535, or leave it empty for 80."
	case errors.Is(err, errAddrSpace):
		return "address", "Enter an IP address or host name without spaces, e.g. 192.168.1.80"
	case errors.Is(err, inventory.ErrOutsideNetwork):
		return "address", "That address is outside the configured device networks."
	case errors.Is(err, inventory.ErrConflict):
		return "", "The device changed while you were saving. Nothing was saved; check the values and save again."
	case errors.Is(err, inventory.ErrInvalid):
		detail := strings.TrimPrefix(err.Error(), inventory.ErrInvalid.Error()+": ")
		switch {
		case detail == "address is empty":
			return "address", "Enter the IP address or host name of the device."
		case detail == "address too long":
			return "address", "That address is too long."
		case strings.HasPrefix(detail, "address "):
			return "address", "Use an IP address or host name, without http://, a port or a path."
		case strings.HasPrefix(detail, "name "):
			return "name", "Use a name of 1 to 100 printable characters."
		case strings.HasPrefix(detail, "port "):
			return "port", "Use a port number between 1 and 65535, or leave it empty for 80."
		case strings.HasPrefix(detail, "notes "):
			return "notes", "The notes are too long."
		case strings.HasPrefix(detail, "tag "), strings.Contains(detail, " tags"):
			return "tags", "Use at most 32 tags of up to 50 characters each, without control characters."
		case strings.HasPrefix(detail, "environment "):
			return "environment", "Choose Production, Development or Lab."
		}
	}
	return "", errText(err)
}

// probeProblem says which input a failed probe of a new device is about, what to
// tell the person, and whether "add without probing" can work: it cannot for an
// address outside the device networks (the inventory refuses it too). The Go
// error chain goes to the log, never to the browser.
func (h *handler) probeProblem(r *http.Request, err error) (field, msg string, fallback bool) {
	switch {
	case errors.Is(err, tasmota.ErrForbiddenAddr), errors.Is(err, inventory.ErrOutsideNetwork):
		return "address", "That address is outside the configured device networks.", false
	case errors.Is(err, tasmota.ErrAuth):
		return "http_password", "The device asked for a web password. Enter the web user and password of the device.", true
	case errors.Is(err, tasmota.ErrHTTPAPIRefused):
		return "address", "The device answers: " + reasonAPIOff, true
	case errors.Is(err, tasmota.ErrUnreachable):
		return "address", "No device answered at this address. Check that it is on and on the network, or add it without probing.", true
	case errors.Is(err, tasmota.ErrTimeout):
		return "address", "The device took too long to answer. Try again, or add it without probing.", true
	case errors.Is(err, tasmota.ErrBadResponse):
		return "address", "Something answered, but it does not look like a Tasmota device.", true
	}
	h.log.WarnContext(r.Context(), "probe of a new device failed", "err", err)
	return "", "The device could not be probed. The server log has the details.", true
}

// applyForm copies the editable fields of the posted form onto d. The stored
// password is kept unless a new one is typed or "remove" is ticked.
func applyForm(r *http.Request, d model.Device) (model.Device, error) {
	d.Name = strings.TrimSpace(r.PostFormValue("name"))
	d.Address = strings.TrimSpace(r.PostFormValue("address"))
	d.HTTPUser = strings.TrimSpace(r.PostFormValue("http_user"))
	switch pw := r.PostFormValue("http_password"); {
	case pw != "":
		d.HTTPPassword = pw
	case r.PostFormValue("clear_password") == "1":
		d.HTTPPassword = ""
	}
	d.Tags = nil
	for t := range strings.SplitSeq(r.PostFormValue("tags"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			d.Tags = append(d.Tags, t)
		}
	}
	d.Notes = strings.TrimSpace(r.PostFormValue("notes"))
	d.OTAExcluded = r.PostFormValue("ota_excluded") == "1"
	// A post without the field keeps the device's environment: the Add page has none (a new device is production),
	// and neither has a form from before #1335. The inventory refuses a value that is not one of the three.
	if v, ok := r.PostForm["environment"]; ok && len(v) > 0 {
		d.Environment = model.Environment(v[0])
	}
	// The port is read and refused last: a refused post redraws the form from the returned device, so every
	// field the person typed must be on it already (#1130). A bad port leaves it 0, the form's "empty".
	d.Port = 0
	if p := strings.TrimSpace(r.PostFormValue("port")); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 65535 {
			return d, errBadPort
		}
		d.Port = n
	}
	return d, nil
}

// deviceCreate adds a device from the Add manually tab. With test=1 ("Test connection") it only
// probes the address and shows what answered; nothing is stored.
func (h *handler) deviceCreate(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	d, err := applyForm(r, model.Device{})
	if err == nil && strings.ContainsAny(d.Address, " \t") {
		err = errAddrSpace // caught before the probe, which would only say that nothing answered
	}
	// The fleet default password (N20) only goes to an address the admin typed: a form filled
	// from a discovered device does not use it (security review 2026-10-22).
	if pw := h.defaultPasswordFor(r); pw != "" && d.HTTPPassword == "" && r.PostFormValue("prefilled") == "" {
		d.HTTPPassword = pw // a typed password wins; the user stays empty (Tasmota's admin)
	}
	form := addManualView{Device: d}
	if r.PostFormValue("prefilled") != "" {
		form.Prefill = &addPrefill{Source: r.PostFormValue("prefilled"), Address: netaddr.Display(d.Address, d.Port, "http")}
	}
	if err != nil {
		form.ErrField, form.Error = formProblem(err)
		h.renderAdd(w, r, http.StatusUnprocessableEntity, form, nil)
		return
	}
	if r.PostFormValue("test") == "1" || r.PostFormValue("skip_probe") != "1" {
		probed, perr := h.d.Prober.Describe(r.Context(), d)
		if perr != nil {
			form.ErrField, form.Error, form.Fallback = h.probeProblem(r, perr)
			h.renderAdd(w, r, http.StatusUnprocessableEntity, form, nil)
			return
		}
		if r.PostFormValue("test") == "1" {
			probed.HTTPPassword = ""
			form.Tested = &probed
			h.renderAdd(w, r, http.StatusOK, form, nil)
			return
		}
		d = probed
	}
	id, err := h.d.Inventory.Create(r.Context(), actor(r), d)
	if err != nil {
		form.ErrField, form.Error = formProblem(err)
		h.renderAdd(w, r, http.StatusUnprocessableEntity, form, nil)
		return
	}
	redirect(w, r, "/devices/"+strconv.FormatInt(int64(id), 10)+"?ok=added")
}

func (h *handler) deviceEditForm(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	h.renderForm(w, r, http.StatusOK, deviceForm{Device: d, HasPassword: d.HTTPPassword != "", Stored: d.Name, MQTTMode: d.MQTTPasswordMode, MQTTShown: d.MQTTPasswordMode})
}

func (h *handler) deviceUpdate(w http.ResponseWriter, r *http.Request) {
	old, ok := h.device(w, r)
	if !ok {
		return
	}
	limitBody(w, r)
	d, err := applyForm(r, old) // starts from the stored record, so the password and identity survive
	form := deviceForm{Device: d, HasPassword: old.HTTPPassword != "", ClearPassword: r.PostFormValue("clear_password") == "1" && r.PostFormValue("http_password") == "",
		RetryMQTT: r.PostFormValue("retry_mqtt_password") == "1" && r.PostFormValue(fieldMQTTPassword) == "" && showsState(r, old),
		Stored:    old.Name, MQTTMode: old.MQTTPasswordMode, MQTTShown: old.MQTTPasswordMode}
	var mq mqttChange
	if h.d.MQTTPasswords != nil {
		var msg string
		mq, form.MQTTMode, msg = mqttFormChange(r, old)
		form.MQTTShown = mq.shown
		form.MQTTRetype = r.PostFormValue(fieldMQTTPassword) != "" // never echoed: a re-render drops it
		if err == nil && msg != "" {                               // nothing is saved: the other fields stay as typed
			form.ErrField, form.Error = fieldMQTTPassword, msg
			h.renderForm(w, r, http.StatusUnprocessableEntity, form)
			return
		}
	}
	if err == nil {
		ctx := r.Context()
		if token := r.PostFormValue("token"); token != "" {
			pc, ok := h.cmds.take(h.d.Clock.Now(), token, h.bindingOf(r))
			if want := "edit:" + strconv.FormatInt(int64(old.ID), 10) + ":"; ok && strings.HasPrefix(pc.cmd, want) {
				ctx = inventory.WithUnverifiedMoveConfirmed(ctx, strings.TrimPrefix(pc.cmd, want))
			}
		}
		err = h.saveEdit(ctx, r, old, d)
		var um *inventory.UnverifiedMoveError
		if errors.As(err, &um) {
			token := h.cmds.put(h.d.Clock.Now(), h.bindingOf(r), "edit:"+strconv.FormatInt(int64(old.ID), 10)+":"+um.Target, nil)
			form.Unverified = &unverifiedMove{Target: um.Target, Token: token}
			h.renderForm(w, r, http.StatusConflict, form)
			return
		}
	}
	if err != nil {
		form.ErrField, form.Error = formProblem(err)
		if errors.Is(err, store.ErrNotFound) {
			h.notFoundDevice(w, r)
			return
		}
		h.renderForm(w, r, http.StatusUnprocessableEntity, form)
		return
	}
	if err := h.saveMQTTPassword(r, d.ID, old, mq); err != nil {
		if msg := mqttNotApplied(err, mq); msg != "" {
			h.renderMQTTNotApplied(w, r, d.ID, msg)
			return
		}
		if errors.Is(err, store.ErrNotFound) { // an explicit choice, and the device was deleted meanwhile
			h.notFoundDevice(w, r)
			return
		}
		h.fail(w, r, err) // the other fields are saved; the log has the cause
		return
	}
	redirect(w, r, "/devices/"+strconv.FormatInt(int64(d.ID), 10)+"?ok=saved")
}

// renderMQTTNotApplied answers a save whose MQTT password part was not applied (409): the form of the fresh record, with
// nothing left of the post, because its other fields are saved and its password part was about an older record.
func (h *handler) renderMQTTNotApplied(w http.ResponseWriter, r *http.Request, id model.DeviceID, msg string) {
	d, err := h.d.Inventory.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFoundDevice(w, r)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.renderForm(w, r, http.StatusConflict, deviceForm{Device: d, HasPassword: d.HTTPPassword != "", Stored: d.Name,
		MQTTMode: d.MQTTPasswordMode, MQTTShown: d.MQTTPasswordMode, Error: msg})
}

// editTries bounds how often a save is applied again onto a record that changed under it.
const editTries = 3

// saveEdit writes the edited device d, which applyForm built from base (the record read when the
// request started), only if the stored record is still base (compare-and-set). The form edits
// some fields; the rest are written by the application meanwhile: onMQTTSeen sets the MQTT
// capability once per device and run, discovery learns topic and MAC. A plain Update would put
// the old copy of them back, and a lost MQTT flag stays lost until a restart (#502). When the
// record changed, the form is applied again onto the fresh one, so the admin's input wins for
// the fields it edits and the others keep what the application recorded.
func (h *handler) saveEdit(ctx context.Context, r *http.Request, base, d model.Device) error {
	cas, ok := h.d.Inventory.(interface {
		UpdateIf(ctx context.Context, actor string, expected, next model.Device) error
	})
	if !ok {
		h.log.ErrorContext(ctx, "save device: the inventory has no compare-and-set update")
		return errors.New("the device could not be saved, the server log has the details")
	}
	for try := 1; ; try++ {
		err := cas.UpdateIf(ctx, actor(r), base, d)
		if !errors.Is(err, inventory.ErrConflict) || try == editTries {
			return err
		}
		fresh, gerr := h.d.Inventory.Get(ctx, d.ID)
		if gerr != nil {
			return gerr
		}
		next, aerr := applyForm(r, fresh)
		if aerr != nil {
			return aerr
		}
		base, d = fresh, next
	}
}

// deviceDelete deletes a device. Its backups stay (they are listed under Devices -> Device backups
// with the device's name and MAC) unless the post says backups=delete, which deletes them first,
// kept ones included. That is the one box of the delete dialog and page, "Also delete its
// backups": an unticked box posts no field, so a missing or unknown value means keep. Backups are
// gone for good, so only an explicit request removes them. There is no acknowledgement: the dialog
// (or the page without JavaScript) is the confirmation, and the route stays admin-only.
func (h *handler) deviceDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := h.deviceID(w, r)
	if !ok {
		return
	}
	limitBody(w, r)
	if hold, err := h.deviceHeld(r.Context(), id); err != nil {
		h.fail(w, r, err)
		return
	} else if hold != nil {
		h.refuseDeleteBusy(w, r, id, hold)
		return
	}
	choice := "keep"
	if r.PostFormValue("backups") == "delete" {
		choice = "delete"
	}
	// Accepted: the backups and the device go together whether or not the browser still waits, or a request that
	// ended between the two steps would leave the device without its backups (#1534). The errors are logged with
	// this context too, so a real one keeps its level.
	ctx := bulkWork(r)
	backupsGone := false
	if choice == "delete" {
		if del, ok := h.backupBulkDeleter(); ok {
			if _, err := h.d.Inventory.Get(ctx, id); errors.Is(err, store.ErrNotFound) {
				h.notFoundDevice(w, r)
				return
			}
			if _, err := del.DeleteAll(ctx, actor(r), id); err != nil {
				h.fail(w, r.WithContext(ctx), err)
				return
			}
			backupsGone = true
		}
	}
	switch err := h.d.Inventory.DeleteWith(ctx, actor(r), id, inventory.DeleteOptions{Backups: choice}); {
	case errors.Is(err, store.ErrNotFound):
		h.notFoundDevice(w, r)
	case errors.Is(err, store.ErrDeviceBusy):
		// A job started between the look above and the delete; the store refused it (already audited
		// by the inventory). Say what holds the device now, or that something does.
		hold, herr := h.deviceHeld(r.Context(), id)
		if herr != nil || hold == nil {
			hold = &deviceHold{Text: holdRaceText}
		}
		if backupsGone { // the person ticked "Also delete its backups" and they went before the store refused
			held := *hold
			held.Text += " " + holdBackupsGoneText
			hold = &held
		}
		h.renderRefusedBusy(w, r, id, hold)
	case err != nil:
		h.fail(w, r.WithContext(ctx), err)
	default:
		redirect(w, r, "/devices?ok=deleted")
	}
}

// defaultPasswordFor returns the fleet default device password (N20) when the
// form asks for it (use_default_password=1, the prefill checkbox), else "".
// The password itself never goes to the browser: the form only shows whether
// a default exists, and the server fills it in here.
func (h *handler) defaultPasswordFor(r *http.Request) string {
	if r.PostFormValue("use_default_password") != "1" || h.d.DefaultDevicePassword == nil {
		return ""
	}
	return h.d.DefaultDevicePassword()
}

// refuseDeleteBusy answers a delete that a running job or restore holds: 409 with the reason, the
// refusal in the audit log, nothing deleted (the backups included).
func (h *handler) refuseDeleteBusy(w http.ResponseWriter, r *http.Request, id model.DeviceID, hold *deviceHold) {
	if h.d.Recorder != nil {
		h.d.Recorder.Record(r.Context(), model.AuditEvent{Actor: actor(r), Action: "device.delete", Target: "device:" + strconv.FormatInt(int64(id), 10),
			Result: "refused: " + hold.Text, RemoteAddr: httpx.ClientIP(r.Context()).String()})
	}
	h.renderRefusedBusy(w, r, id, hold)
}

func (h *handler) renderRefusedBusy(w http.ResponseWriter, r *http.Request, id model.DeviceID, hold *deviceHold) {
	d, err := h.d.Inventory.Get(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFoundDevice(w, r)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.renderDeviceDelete(w, r, http.StatusConflict, d, devDeleteView{Hold: hold})
}
