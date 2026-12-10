package web

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/store"
)

// registerReplace adds the "Replace device" wizard. It needs the restore
// service to implement restore.Replacer.
func (h *handler) registerReplace(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if _, ok := h.d.Restore.(restore.Replacer); !ok {
		return
	}
	route("GET /devices/{id}/replace", adm, h.replaceStart)
	route("GET /devices/{id}/replace/preview", adm, h.replacePreview)
	route("POST /devices/{id}/replace", adm, h.replaceRun)
}

func (h *handler) replacer() restore.Replacer {
	r, _ := h.d.Restore.(restore.Replacer)
	return r
}

// candidate is a device the network showed that is online and not in the
// inventory.
type candidate struct {
	Address string
	Port    int
	MAC     string
}

type replacePage struct {
	Device     model.Device
	Candidates []candidate
	Address    string
	Port       string
	Error      string
	Link       replaceLink // the banner's one action for Error
	// Preview step
	Preview *restore.ReplacePreview
	Backup  model.BackupID
}

// replaceCandidates lists the proposals discovery holds for devices that are
// not in the inventory, kept to those that answer right now.
func (h *handler) replaceCandidates(r *http.Request) []candidate {
	if h.d.Discovery == nil {
		return nil
	}
	props, err := h.d.Discovery.Proposals(r.Context())
	if err != nil {
		h.log.ErrorContext(r.Context(), "replace: proposals", "err", err)
		return nil
	}
	var eps []restore.Endpoint
	for _, p := range props {
		if p.Kind == discovery.KindNew && p.Device.Address != "" && len(eps) < 30 {
			eps = append(eps, restore.Endpoint{Address: p.Device.Address, Port: p.Device.Port})
		}
	}
	var out []candidate
	for _, ep := range h.replacer().Candidates(r.Context(), eps) {
		out = append(out, candidate{Address: ep.Address, Port: ep.Port, MAC: ep.MAC})
	}
	return out
}

func (h *handler) replaceStart(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	p := replacePage{Device: d, Candidates: h.replaceCandidates(r)}
	h.renderReplace(w, r, http.StatusOK, p)
}

// replaceReq reads the replacement address, port and chosen backup.
func replaceReq(d model.Device, get func(string) string) (restore.ReplaceRequest, replacePage, string) {
	p := replacePage{Device: d, Address: strings.TrimSpace(get("address")), Port: strings.TrimSpace(get("port"))}
	// A device chosen from the list ("target", host:port) unless an address was typed.
	if t := strings.TrimSpace(get("target")); t != "" && p.Address == "" {
		if host, port, err := net.SplitHostPort(t); err == nil {
			p.Address, p.Port = host, port
		} else {
			p.Address = t
		}
	}
	req := restore.ReplaceRequest{Device: d.ID, Address: p.Address}
	if p.Address == "" || len(p.Address) > 253 || strings.ContainsAny(p.Address, " /@#?") {
		return req, p, "Enter the address of the new device."
	}
	if p.Port != "" {
		n, err := strconv.Atoi(p.Port)
		if err != nil || n < 1 || n > 65535 {
			return req, p, "The port must be a number between 1 and 65535."
		}
		req.Port = n
	}
	if b := get("backup"); b != "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n <= 0 {
			return req, p, "Choose one of the listed backups."
		}
		req.Backup, p.Backup = model.BackupID(n), model.BackupID(n)
	}
	return req, p, ""
}

func (h *handler) replacePreview(w http.ResponseWriter, r *http.Request) {
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	req, p, msg := replaceReq(d, q.Get)
	h.replaceShow(w, r, d, req, p, msg, linkNone)
}

// replaceShow runs the live checks and renders the preview, or the start page
// with the reason.
func (h *handler) replaceShow(w http.ResponseWriter, r *http.Request, d model.Device, req restore.ReplaceRequest, p replacePage, msg string, link replaceLink) {
	if msg == "" {
		pv, err := h.replacer().PreviewReplace(r.Context(), req)
		if err == nil {
			p.Preview = &pv
			h.renderReplace(w, r, http.StatusOK, p)
			return
		}
		status, text, link := replaceRefusal(err)
		if status == http.StatusInternalServerError {
			h.fail(w, r, err)
			return
		}
		p.Candidates, p.Error, p.Link = h.replaceCandidates(r), text, link
		h.renderReplace(w, r, status, p)
		return
	}
	p.Candidates, p.Error, p.Link = h.replaceCandidates(r), msg, link
	h.renderReplace(w, r, http.StatusUnprocessableEntity, p)
}

func (h *handler) replaceRun(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	d, ok := h.device(w, r)
	if !ok {
		return
	}
	req, p, msg := replaceReq(d, r.PostFormValue)
	if msg != "" {
		h.replaceShow(w, r, d, req, p, msg, linkNone)
		return
	}
	if r.PostFormValue("confirm") != "1" {
		pv, err := h.replacer().PreviewReplace(r.Context(), req)
		if err != nil {
			text, link := h.replaceStartRefusal(r, err)
			h.replaceShow(w, r, d, req, p, text, link)
			return
		}
		p.Preview, p.Error = &pv, needConfirm
		h.renderReplace(w, r, http.StatusUnprocessableEntity, p)
		return
	}
	opt := restore.StartOptions{AllowMajorChange: r.PostFormValue("major_ok") == "1", AllowUnknownFamily: r.PostFormValue("family_ok") == "1", ConfirmedFiles: formCount(r.PostFormValue("files")),
		ExpectMAC: r.PostFormValue("expect_mac")}
	job, err := h.replacer().StartReplace(r.Context(), actor(r), req, opt)
	var need *restore.OverrideError
	switch {
	case err == nil:
		redirect(w, r, "/restores/"+strconv.FormatInt(int64(job.ID), 10))
	case errors.As(err, &need):
		pv, perr := h.replacer().PreviewReplace(r.Context(), req)
		if perr != nil { // no preview to confirm: name the refusal, not a device "below" that cannot be drawn
			text, link := h.replaceStartRefusal(r, perr)
			h.replaceShow(w, r, d, req, p, text, link)
			return
		}
		p.Preview = &pv
		p.Error = "Something changed since the page was shown: confirm the risk named below."
		if need.MAC != "" { // a confirmation without the previewed MAC (a page from before the binding)
			p.Error = "Something changed since the page was shown: check the new device and its MAC below, then confirm again."
		}
		h.renderReplace(w, r, http.StatusUnprocessableEntity, p)
	default:
		text, link := h.replaceStartRefusal(r, err)
		h.replaceShow(w, r, d, req, p, text, link)
	}
}

// replaceStartRefusal words a refusal of the preview or the start as the text and the action of the banner. An
// error that is no refusal is logged here and shown as one generic sentence: device error text never reaches the
// page, and the log has the cause.
func (h *handler) replaceStartRefusal(r *http.Request, err error) (string, replaceLink) {
	_, text, link := replaceRefusal(err)
	if text == "" {
		h.log.ErrorContext(r.Context(), "replace: not started", "err", err)
		return "The replacement could not be started.", linkNone
	}
	return text, link
}

// replaceLink is the one action a refusal banner offers (design system: a banner has at most one).
type replaceLink int

const (
	linkNone    replaceLink = iota
	linkBackups             // "Open Backups": the tab where a backup is chosen, made or restored
	linkOther               // "Open the entry at this address": the one inventory entry stored at the new device's address (not proven to be the refused device)
)

// oldAnswers is the refusal for an old device that still answers. The page's one bold line says the same rule
// beforehand ("must stay switched off"); this is the refusal that it was ignored, with what clashes.
const oldAnswers = "The old device still answers at its address. Two identical devices on one network would clash (same hostname, MQTT topic and static IP). Switch it off or disconnect it, then try again."

// replaceRefusal maps a refusal to a status, a fixed sentence and the banner's action. Errors that are not
// refusals map to 500 with no text: device error text never reaches the page.
func replaceRefusal(err error) (int, string, replaceLink) {
	switch {
	case errors.Is(err, restore.ErrReplaceOff):
		return http.StatusNotFound, "Replace is not available on this installation.", linkNone
	case errors.Is(err, restore.ErrBusy), errors.Is(err, restore.ErrOTAActive):
		return http.StatusConflict, "Another operation on this device is running. Try again when it has finished.", linkNone
	case errors.Is(err, restore.ErrOldReachable):
		return http.StatusUnprocessableEntity, oldAnswers, linkNone
	case errors.Is(err, restore.ErrCandidateIsOld):
		return http.StatusUnprocessableEntity, "That is the device being replaced itself. To put a backup back onto it, use Restore.", linkBackups
	case errors.Is(err, restore.ErrCandidateBound):
		return http.StatusUnprocessableEntity, "That device (or its address) already belongs to an entry in the inventory. Only a device that is not in the inventory can take over.", linkOther
	case errors.Is(err, restore.ErrCandidateOutside):
		return http.StatusUnprocessableEntity, "That address is outside the configured device networks.", linkNone
	case errors.Is(err, restore.ErrCandidateOffline):
		return http.StatusUnprocessableEntity, "The new device did not answer. Check that it is powered, on the network and that the address is right.", linkNone
	case errors.Is(err, restore.ErrCandidateLocked):
		return http.StatusUnprocessableEntity, "The new device asks for a password. Use a device with a factory configuration (no web password).", linkNone
	case errors.Is(err, restore.ErrCandidateUnusable):
		return http.StatusUnprocessableEntity, "The new device could not be identified (MAC, chip family or firmware). Check that it runs Tasmota.", linkNone
	case errors.Is(err, restore.ErrNoBackup):
		return http.StatusUnprocessableEntity, "This device has no backup to restore. Without a backup there is nothing to put on the new device.", linkBackups
	case errors.Is(err, restore.ErrNotDump):
		return http.StatusUnprocessableEntity, "Choose one of this device’s own backups.", linkBackups
	case errors.Is(err, restore.ErrFamilyMismatch):
		return http.StatusUnprocessableEntity, "The new device has another chip family than the old one (or than the backup). A configuration cannot move between chip families.", linkNone
	case errors.Is(err, restore.ErrVersionUnknown):
		return http.StatusUnprocessableEntity, "The firmware version of the new device or of the backup is unknown.", linkNone
	case errors.Is(err, restore.ErrNewerBackup):
		return http.StatusUnprocessableEntity, "The backup comes from newer firmware than the new device runs. Update the new device first, or use an older backup of this device.", linkBackups
	case errors.Is(err, restore.ErrNoAddress):
		return http.StatusUnprocessableEntity, "The address does not resolve to exactly one IP address.", linkNone
	case errors.Is(err, restore.ErrIdentity): // only the start refuses with it: the board at the address is not the one the preview named
		return http.StatusUnprocessableEntity, "Another device answers at this address now, not the one the preview showed. Nothing was changed. Choose the new device again.", linkNone
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound, "Not found.", linkNone
	}
	return http.StatusInternalServerError, "", linkNone
}
