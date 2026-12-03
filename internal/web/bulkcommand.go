package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// Bulk "Send command": an admin sends one command line (a Backlog included) to
// the selected devices. The same command policy and the same confirmation texts
// as the console apply; the preview is the confirmation. The send runs as a
// transaction (per-device result, "Retry failed", audit), see
// ota.Engine.SubmitCommand.

func (h *handler) registerBulkCommand(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.CommandBatch == nil || h.d.DeviceCmd == nil {
		return
	}
	route("POST /devices/bulk/command", adm, h.bulkCommandPage)
	route("POST /devices/bulk/command/run", adm, h.bulkCommandRun)
}

// bulkCommandPage shows the scope page with the command box (the bar's post, a "×" on a row, a
// refused command), or, for a command the policy allows, its preview: the command, who gets it
// and the consequence of a destructive or lock-out command (spec 14.1: a preview step whose
// token binds the command and the devices). Nothing is sent here.
func (h *handler) bulkCommandPage(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	sv, ready, err := h.bulkScope(r, bulkCmd, "/devices/bulk/command", "/devices/bulk/command")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// "Wait up to 5 s for each response" starts checked, as in the prototype.
	sv.Wait, sv.Serial = firstVisit(r) || r.PostFormValue("wait") == "1", r.PostFormValue("serial") == "1"
	cmd := r.PostFormValue("command")
	if cmd == "" || dropping(r) || sv.Error != "" {
		sv.Command = safeInput(cmd)
		h.showBulkScope(w, r, sv)
		return
	}
	shown := cmdpolicy.Redacted(cmd)
	p, _ := auth.FromContext(r.Context())
	v, err := cmdpolicy.Authorize(cmd, p.Role)
	switch {
	case err != nil:
		_, sv.CommandError = consoleError(err)
	case v.Redact:
		sv.CommandError = "Credential commands are not sent to several devices at once. Use the console of each device."
	}
	canon, cerr := cmdpolicy.Canonical(cmd)
	if sv.CommandError == "" && cerr != nil {
		_, sv.CommandError = consoleError(cerr)
	}
	if sv.CommandError != "" {
		sv.Command = safeInput(cmd)
		h.showBulkScope(w, r, sv)
		return
	}
	if h.d.KnownMQTTOnly != nil && cmdpolicy.CutsMQTTOff(cmd) && h.d.KnownMQTTOnly(r.Context(), ready...) {
		// The consent of a confirmation is for one device and one person's eyes on it; a transaction of
		// jobs carries none, so the router would refuse the send anyway. Say so before anything is queued.
		sv.CommandError = "This command can cut a device off that TasmoFleet reaches over MQTT only. Use the console of each device, which asks to confirm."
		sv.Command = safeInput(cmd)
		h.showBulkScope(w, r, sv)
		return
	}
	var heldRows []ui.KVRow
	devicesFact := sv.Summary()
	if cmdpolicy.StartsFirmware(cmd) {
		held, err := h.updateHeld(r.Context(), ready...)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		// Only these devices are refused: the rest of the bulk still goes.
		free := ready[:0:0]
		for _, id := range ready {
			if !held[id] {
				free = append(free, id)
				continue
			}
			for _, row := range sv.Rows {
				if row.ID == id {
					heldRows = append(heldRows, ui.KVRow{Key: "Refused", Value: row.Name + ": a TasmoFleet update job holds this device"})
				}
			}
		}
		ready, sv.RunN = free, len(free)
		// the offline note of the scope page counts offline devices only; held ones speak in their own rows
		devicesFact = fmt.Sprintf("%s run · %d skipped", plural(sv.RunN, "device"), sv.SkipN+len(heldRows))
		if len(ready) == 0 {
			sv.CommandError = updateJobHoldsText
			sv.Command = safeInput(cmd)
			h.showBulkScope(w, r, sv)
			return
		}
	}
	consequence, restart := v.Confirm, false
	if consequence == "" && strings.EqualFold(v.Name, "restart") {
		// Restart 1 is harmless enough for operators, but the devices still drop offline: say so, like the Restart button of the bulk bar does
		restart = true
		consequence = "Each device is offline for a few seconds while it reboots, and its health shows offline until it reports again."
	}
	// A command whose arguments the audit hides names the transport it takes, per transport with how many devices
	// (#826); each device's send keeps to the transport named for it.
	routes, routeRows, notice := h.bulkRoute(r.Context(), canon, ready...)
	verb := "Send to " + plural(len(ready), "device")
	if restart {
		verb = "Restart " + plural(len(ready), "device")
	}
	token := h.cmds.add(h.d.Clock.Now(), pendingCmd{binding: h.bindingOf(r), cmd: canon, ids: ready, routes: routes, notice: notice})
	fields := []ui.KVRow{{Key: "token", Value: token}}
	for _, o := range []string{"wait", "serial"} {
		if r.PostFormValue(o) == "1" {
			fields = append(fields, ui.KVRow{Key: o, Value: "1"})
		}
	}
	for _, id := range h.formIDs(r) {
		fields = append(fields, ui.KVRow{Key: "id", Value: strconv.FormatInt(int64(id), 10)}) // the result lists the skipped ones
	}
	view := h.view(r, bulkTitle, "devices", nil)
	view.Crumbs = bulkCrumbs
	h.show(w, r, http.StatusOK, "bulk_command", view, ui.ConfirmPage(ui.ConfirmData{
		Title: sv.Title(), Heading: "Send " + shown + " to " + plural(len(ready), "device") + "?",
		Text:    "Devices that are not online are left out. The result page lists the answer of every device.",
		Warning: consequence,
		Facts:   append(append([]ui.KVRow{{Key: "Command", Value: shown, Mono: true}, {Key: "Devices", Value: devicesFact}}, routeRows...), heldRows...),
		Action:  view.Base + "/devices/bulk/command/run", CSRF: view.CSRF, Fields: fields,
		Verb: verb, Danger: consequence != "", CancelHref: view.Base + "/devices", CancelLabel: "Cancel", ACL: h.aclFor(routes),
	}))
}

// safeInput is the command box's text after a redraw: only a command without a secret comes
// back into the page (cmdpolicy.ShownInFull: the audit log shows it as typed, nothing hidden).
func safeInput(cmd string) string {
	if !cmdpolicy.ShownInFull(cmd) {
		return ""
	}
	return cmd
}

// bulkCommandRun starts the transaction for what the preview showed: the
// command and the devices come from the server-held token, not from the form.
func (h *handler) bulkCommandRun(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	opts, valid := bulkOptionsOf(r)
	if !valid { // checked before the token is used up: the preview stays valid
		h.message(w, r, http.StatusUnprocessableEntity, h.view(r, "Command not sent", "devices", "Unknown number of devices at a time. Nothing was sent."))
		return
	}
	pc, ok := h.cmds.take(h.d.Clock.Now(), r.PostFormValue("token"), h.bindingOf(r))
	if !ok || len(pc.ids) == 0 {
		h.message(w, r, http.StatusConflict, h.view(r, "Command not sent", "devices", "The preview expired. Nothing was sent. Start again from the device list."))
		return
	}
	p, _ := auth.FromContext(r.Context())
	if _, err := cmdpolicy.Authorize(pc.cmd, p.Role); err != nil { // the role may have changed since the preview
		status, msg := consoleError(err)
		h.message(w, r, status, h.view(r, "Command not sent", "devices", msg))
		return
	}
	// The transport the preview named for each device, and its sentences, must still hold (#826); if the way to any
	// device or the broker URL changed, nothing is queued. The router refuses a send whose route changes after this.
	if routes, _, notice := h.bulkRoute(r.Context(), pc.cmd, pc.ids...); !sameRoutes(routes, pc.routes) || notice != pc.notice {
		h.message(w, r, http.StatusConflict, h.view(r, "Command not sent", "devices",
			"The way to the devices changed since the preview (HTTP or MQTT, or the broker), so the command would not go the way it said. Nothing was sent. Start again from the device list."))
		return
	}
	reqs := make([]ota.PolicyRequest, 0, len(pc.ids))
	for _, id := range pc.ids {
		if pc.routes != nil && pc.routes[id] == transport.None {
			continue // the preview said it is not sent to this device (#826)
		}
		reqs = append(reqs, ota.PolicyRequest{DeviceID: id, Commands: []string{pc.cmd}, Route: pc.routes[id]})
	}
	if len(reqs) == 0 {
		h.message(w, r, http.StatusConflict, h.view(r, "Command not sent", "devices",
			"MQTT does not carry this command and the chosen devices' HTTP is not known to work. Nothing was sent."))
		return
	}
	ctx := ota.WithBatchOptions(ota.WithActorKind(r.Context(), p.Method), opts)
	batch, skipped, err := h.d.CommandBatch.Submit(ctx, actor(r), reqs)
	switch {
	case errors.Is(err, ota.ErrNothingToFix):
		h.message(w, r, http.StatusConflict, h.view(r, "Nothing sent", "devices", "Nothing was sent. "+h.refusalText(r, skipped)))
	case err != nil:
		h.fail(w, r, err)
	case len(skipped) == 0:
		u := resultURL(batch, h.formIDs(r))
		if strings.Contains(u, "?") { // the page that follows the person's own send: history.js may keep the command
			u += "&sent=1"
		} else {
			u += "?sent=1"
		}
		redirect(w, r, u)
	default:
		h.message(w, r, http.StatusOK, h.view(r, "Command started", "devices",
			"Job "+batch.TxID()+" was started. Left out: "+h.refusalText(r, skipped)))
	}
}

// bulkReplyWait is the "Wait up to 5 s for each response" option.
const bulkReplyWait = 5 * time.Second

// bulkParallels are the choices of "Restart a few at a time" on the restart page.
var bulkParallels = []int{1, 3, 5}

// bulkOptionsOf reads the bulk options of the run form (design v2, N15):
// wait=1 ("Wait up to 5 s for each response"), serial=1 ("One device at a
// time") and parallel=1|3|5 ("Restart a few at a time", restart). Absent fields keep
// the defaults. ok is false for a parallel value that is not offered.
func bulkOptionsOf(r *http.Request) (o ota.BatchOptions, ok bool) {
	if r.PostFormValue("wait") == "1" {
		o.ReplyTimeout = bulkReplyWait
	}
	if r.PostFormValue("serial") == "1" {
		o.Parallel = 1
	}
	if v := r.PostFormValue("parallel"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || !slices.Contains(bulkParallels, n) {
			return ota.BatchOptions{}, false
		}
		if o.Parallel == 0 {
			o.Parallel = n // "One device at a time" wins when both are sent
		}
	}
	return o, true
}
