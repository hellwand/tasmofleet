package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// RestoreService is the part of restore.Service the UI uses. Optional: the
// restore pages exist only when it is set.
type RestoreService interface {
	StartWith(ctx context.Context, actor string, backup model.BackupID, o restore.StartOptions) (restore.Job, error)
	Assess(ctx context.Context, backup model.BackupID) (restore.Assessment, error)
	Get(ctx context.Context, id store.RestoreID) (restore.Job, error)
	List(ctx context.Context, device model.DeviceID, limit int) ([]restore.Job, error)
	// FilesProgress is the per-file progress of a job the service ran in this process (#324).
	FilesProgress(id store.RestoreID) (restore.FilesProgress, bool)
}

func (h *handler) registerRestore(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	route("GET /backups/{id}/restore", adm, h.restoreConfirm)
	route("POST /backups/{id}/restore", adm, h.restoreStart)
	route("GET /restores/{id}", adm, h.restoreJob)
	route("GET /restores/{id}/status", adm, h.restoreStatus)
}

type confirmPage struct {
	Backup      model.Backup
	Device      model.Device
	Rows        []diffRow
	HasPreview  bool
	WifiChange  bool
	Secrets     bool // the preview holds changed secrets: they come back
	Error       string
	Refused     bool   // the live checks refuse this restore: no form
	NeedMajor   bool   // the backup is from another firmware major version
	NeedFamily  bool   // the chip family of the backup could not be checked
	NeedLockout bool   // a restore over MQTT that changes the device's MQTT settings while its HTTP API does not answer
	MACUnknown  bool   // the inventory has no MAC: the one the device reports is recorded
	LiveMAC     string // that MAC, shown and confirmed
	LiveAddr    string
	LiveChip    string
	Detail      string // why the risks above apply
	ViaMQTT     bool   // the restore goes over MQTT (FileUpload)
	PathNote    string // how it reaches the device, as the transport choice words it
	Files       restore.FilesPlan

	OlderDecoder bool // a side of the preview was made by an older decoder

	// What a refused post carried, so the page it comes back to keeps the ticks and says which box is missing (#1128).
	ConfirmTicked bool // the post ticked the one acknowledgement
	FamilyTicked  bool // the post ticked the chip family box
	FamilyMissing bool // the refusal is about the chip family box alone
}

// confirmData fills the page shared by the GET and the refusals. The live
// checks run here, so the one confirmation names every risk up front and a
// restore that would be refused never shows a form.
func (h *handler) confirmData(r *http.Request, b model.Backup, d model.Device) confirmPage {
	p := confirmPage{Backup: b, Device: d}
	pre := h.previewRestore(r, b)
	p.Rows, p.HasPreview, p.WifiChange, p.Secrets, p.OlderDecoder = pre.Rows, pre.Shown, pre.Wifi, pre.Secrets, pre.OlderDecoder
	a, err := h.d.Restore.Assess(r.Context(), b.ID)
	if err != nil {
		p.Refused, p.Error = true, assessText(err)
		if !isRefusal(err) {
			h.log.WarnContext(r.Context(), "restore: assess", "err", err)
		}
		return p
	}
	p.NeedMajor, p.NeedFamily, p.NeedLockout, p.MACUnknown, p.Detail = a.Major, a.Family, a.Lockout, a.MACUnknown, a.Detail
	p.LiveMAC, p.LiveAddr, p.LiveChip = a.LiveMAC, a.Address, a.Chip
	p.ViaMQTT, p.PathNote = a.ViaMQTT, a.PathNote
	p.Files = a.Files
	return p
}

func isRefusal(err error) bool {
	for _, t := range []error{restore.ErrIdentity, restore.ErrFamilyMismatch, restore.ErrVersionUnknown, restore.ErrNewerBackup,
		restore.ErrNotDump, restore.ErrNoAddress, restore.ErrBusy, restore.ErrOTAActive, restore.ErrNoPath, restore.ErrNotConfigured} {
		if errors.Is(err, t) {
			return true
		}
	}
	return false
}

// assessText words a failed assessment: the fixed refusal sentence, or for a
// device that did not answer a plain "try again" (device errors never reach
// the page).
func assessText(err error) string {
	switch {
	case errors.Is(err, restore.ErrBusy), errors.Is(err, restore.ErrOTAActive):
		return "Another operation on this device is running. Try again when it has finished."
	case isRefusal(err):
		return refusalText(err)
	default:
		return "The device could not be checked right now (it did not answer as expected). Nothing was changed. Check that it is online and try again."
	}
}

// restoreTarget loads the dump backup of the URL and its device.
func (h *handler) restoreTarget(w http.ResponseWriter, r *http.Request) (model.Backup, model.Device, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || n <= 0 {
		h.notFound(w, r)
		return model.Backup{}, model.Device{}, false
	}
	_, b, err := h.d.Backups.Open(r.Context(), model.BackupID(n))
	if errors.Is(err, backup.ErrFileMissing) && b.Kind == model.BackupConfigDump {
		h.backupFileMissing(w, r, b)
		return b, model.Device{}, false
	}
	if err != nil || b.Kind != model.BackupConfigDump {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			h.log.ErrorContext(r.Context(), "restore: open backup", "err", err)
		}
		h.notFound(w, r)
		return b, model.Device{}, false
	}
	d, err := h.d.Inventory.Get(r.Context(), b.DeviceID)
	if err != nil {
		h.notFound(w, r)
		return b, d, false
	}
	return b, d, true
}

// restorePreview is what the restore would roughly change.
type restorePreview struct {
	Rows          []diffRow
	Shown         bool // there are two copies to compare
	Wifi, Secrets bool // the warnings of the changes
	OlderDecoder  bool // a side was made by a decoder older than the firmware
}

// previewRestore compares the backup to restore with the newest other decoded
// backup of the device: what the restore would roughly change. A copy an older
// decoder made takes part, because the rows are for a person to read, but it
// takes no warning away: the warnings of the newest exact copy stay, too.
func (h *handler) previewRestore(r *http.Request, b model.Backup) restorePreview {
	list, err := h.d.Backups.List(r.Context(), b.DeviceID)
	if err != nil {
		return restorePreview{}
	}
	var target, current, exact *model.Backup
	for i := range list {
		if list[i].Kind != model.BackupDecoded {
			continue
		}
		if list[i].TakenAt.Equal(b.TakenAt) {
			target = &list[i]
			continue
		}
		if current == nil {
			current = &list[i]
		}
		if exact == nil && !backup.DecodedByOlder(list[i]) {
			exact = &list[i]
		}
	}
	if target == nil || current == nil {
		return restorePreview{}
	}
	p := h.previewOf(r, *target, *current)
	if exact != nil && exact != current && !backup.DecodedByOlder(*target) {
		e := h.previewOf(r, *target, *exact)
		p.Wifi, p.Secrets = p.Wifi || e.Wifi, p.Secrets || e.Secrets
	}
	return p
}

// previewOf is the preview of restoring target over current; the zero value when they cannot be read or compared.
func (h *handler) previewOf(r *http.Request, target, current model.Backup) restorePreview {
	dt, _, err1 := h.d.Backups.Open(r.Context(), target.ID)
	dc, _, err2 := h.d.Backups.Open(r.Context(), current.ID)
	if err1 != nil || err2 != nil {
		return restorePreview{}
	}
	changes, err := backup.Diff(dc, dt)
	if err != nil {
		return restorePreview{}
	}
	changes = backup.FilterVolatile(changes)
	changes = backup.HideMisread(changes, backup.DecodedByOlder(current), backup.DecodedByOlder(target)) // old is current, new is target
	p := restorePreview{Rows: toRows(changes), Shown: true, OlderDecoder: backup.DecodedByOlder(target) || backup.DecodedByOlder(current)}
	for _, c := range changes {
		if strings.HasPrefix(c.Path, "sta_") || c.Path == "hostname" || strings.HasPrefix(c.Path, "ip_address") {
			p.Wifi = true
		}
		p.Secrets = p.Secrets || c.Secret
	}
	return p
}

func (h *handler) restoreConfirm(w http.ResponseWriter, r *http.Request) {
	b, d, ok := h.restoreTarget(w, r)
	if !ok {
		return
	}
	h.renderConfirm(w, r, http.StatusOK, h.confirmData(r, b, d))
}

func (h *handler) restoreStart(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	b, d, ok := h.restoreTarget(w, r)
	if !ok {
		return
	}
	if r.PostFormValue("confirm") != "1" {
		p := h.confirmData(r, b, d)
		p.Error = needConfirm
		p.FamilyTicked = r.PostFormValue("family_ok") == "1" // a box the person ticked stays ticked
		h.renderConfirm(w, r, http.StatusUnprocessableEntity, p)
		return
	}
	opt := restore.StartOptions{AllowMajorChange: r.PostFormValue("major_ok") == "1", AllowUnknownFamily: r.PostFormValue("family_ok") == "1", AllowMQTTLockout: r.PostFormValue("lockout_ok") == "1",
		ExpectMAC: r.PostFormValue("expect_mac"), ConfirmedFiles: formCount(r.PostFormValue("files"))}
	job, err := h.d.Restore.StartWith(r.Context(), actor(r), b.ID, opt)
	var need *restore.OverrideError
	switch {
	case errors.As(err, &need):
		p := h.confirmData(r, b, d)
		p.FamilyTicked = r.PostFormValue("family_ok") == "1"
		if need.Family && !need.Major && !need.Lockout && need.MAC == "" && p.NeedFamily && !p.FamilyTicked {
			// The page showed the chip family box and it was not ticked (a post without JavaScript): nothing changed
			// since the page was shown, one box is missing. The rule itself stays Start's.
			p.ConfirmTicked, p.FamilyMissing = true, true
			h.renderConfirm(w, r, http.StatusUnprocessableEntity, p)
			return
		}
		// Start names only the risks not yet allowed; merge them into the assessed ones so a risk the admin already
		// accepted stays on the form (#1415).
		p.NeedMajor, p.NeedFamily, p.NeedLockout = p.NeedMajor || need.Major, p.NeedFamily || need.Family, p.NeedLockout || need.Lockout
		// Assess runs with empty StartOptions, so its text usually names the risk Start just reported: add the
		// refusal's text only when the page does not already say it.
		switch {
		case need.Detail == "" || strings.Contains(p.Detail, need.Detail):
		case p.Detail == "":
			p.Detail = need.Detail
		default:
			p.Detail += "; " + need.Detail
		}
		p.MACUnknown = p.MACUnknown || need.MAC != ""
		p.Error = "Something changed since the page was shown: confirm the risk named below."
		h.renderConfirm(w, r, http.StatusUnprocessableEntity, p)
	case errors.Is(err, restore.ErrBusy), errors.Is(err, restore.ErrOTAActive):
		h.message(w, r, http.StatusConflict, h.deviceMessageView(r, d, "Restore not started", "Another operation on this device is running. Try again when it has finished."))
	case isRefusal(err):
		h.message(w, r, http.StatusUnprocessableEntity, h.deviceMessageView(r, d, "Restore not started", refusalText(err)))
	case err != nil:
		h.fail(w, r, err)
	default:
		redirect(w, r, "/restores/"+strconv.FormatInt(int64(job.ID), 10))
	}
}

// refusalText is the fixed sentence for a refusal; wrapped device errors
// never reach the page.
func refusalText(err error) string {
	switch {
	case errors.Is(err, restore.ErrIdentity):
		return "The device at this address is not the device in the inventory (or its MAC is not stored). Nothing was changed. Probe the device and try again."
	case errors.Is(err, restore.ErrFamilyMismatch):
		return "The backup comes from another chip family than this device. It cannot be restored."
	case errors.Is(err, restore.ErrVersionUnknown):
		return "The firmware version of the device or of the backup is unknown. Probe the device and try again."
	case errors.Is(err, restore.ErrNewerBackup):
		return "The backup comes from a newer firmware than the device runs. Update the device first, or restore an older backup."
	case errors.Is(err, restore.ErrNotDump):
		return "Only a config dump can be restored."
	case errors.Is(err, restore.ErrNoPath):
		return "TasmoFleet has no way to restore this device right now: " + strings.TrimPrefix(err.Error(), restore.ErrNoPath.Error()+": ")
	case errors.Is(err, restore.ErrNotConfigured):
		return "This installation cannot restore: its device client has no restore upload and MQTT restores are not set up."
	default:
		return "The device address does not resolve to exactly one IP address."
	}
}

type jobPage struct {
	Job       restore.Job
	Device    model.Device
	Base      string
	PreBackup model.BackupID
	Terminal  bool
}

func (h *handler) jobData(r *http.Request) (jobPage, bool, error) {
	n, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if perr != nil || n <= 0 {
		return jobPage{}, false, nil //nolint:nilerr // a malformed ID is "not found", not a server error
	}
	j, err := h.d.Restore.Get(r.Context(), store.RestoreID(n))
	if errors.Is(err, store.ErrNotFound) {
		return jobPage{}, false, nil
	}
	if err != nil {
		return jobPage{}, false, err
	}
	d, _ := h.d.Inventory.Get(r.Context(), j.DeviceID) // a deleted device shows an empty name
	return jobPage{Job: j, Device: d, Base: h.view(r, "", "", nil).Base, PreBackup: j.PreBackupID, Terminal: j.Terminal()}, true, nil
}

func (h *handler) restoreJob(w http.ResponseWriter, r *http.Request) {
	p, ok, err := h.jobData(r)
	switch {
	case err != nil:
		h.fail(w, r, err)
	case !ok:
		h.notFound(w, r)
	default:
		target, pre, preFiles, targetFiles := h.jobBackups(r, p.Job)
		jv := restoreJobOf(p.Base, p, target, pre, preFiles, targetFiles, h.filesProgress(p.Job.ID))
		v := h.view(r, jv.Title, "device", nil)
		v.Crumbs = []ui.Crumb{{Label: p.Device.Name, Path: devPath(p.Device.ID, "")}, {Label: lastCrumb(p.Job)}}
		h.show(w, r, http.StatusOK, "restore_job", v, restoreJobPage(jv))
	}
}

// lastCrumb names the job page in the trail.
func lastCrumb(j restore.Job) string {
	if j.Kind == store.KindReplace {
		return "Replace"
	}
	return "Restore"
}

func (h *handler) restoreStatus(w http.ResponseWriter, r *http.Request) {
	p, ok, err := h.jobData(r)
	switch {
	case err != nil:
		h.fail(w, r, err)
	case !ok:
		h.notFound(w, r)
	default:
		target, pre, preFiles, targetFiles := h.jobBackups(r, p.Job)
		_ = writeComponent(w, r, http.StatusOK, restoreStatusBody(restoreJobOf(p.Base, p, target, pre, preFiles, targetFiles, h.filesProgress(p.Job.ID)))) // a failed write means the client went away
	}
}

// filesProgress is the per-file progress of a job, nil when this process did not run it.
func (h *handler) filesProgress(id store.RestoreID) *restore.FilesProgress {
	if p, ok := h.d.Restore.FilesProgress(id); ok {
		return &p
	}
	return nil
}

// formCount reads the file count of a confirmation form; anything but a positive number is 0 (settings only).
func formCount(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
