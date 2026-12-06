package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/snapshot"
)

// SnapshotService is the database snapshots of System -> Snapshots (*snapshot.Manager implements
// it). Optional: without it that page and its routes are absent.
type SnapshotService interface {
	Export(ctx context.Context, withKey bool) (*snapshot.Export, error)
	List() ([]snapshot.Info, error)
	Open(name string) (*os.File, snapshot.Info, error)
	Delete(name string) error
	Status() snapshot.Status
	Dir() string
}

// snapPath is the System -> Snapshots page; the stored snapshots' downloads and deletes live below it.
const snapPath = sysPath + "/snapshots"

// onSnapshots says whether the request is for the Snapshots page, something below it, or the download its
// Download button posts to (/settings/system/snapshot), so the shared settings handlers answer with that
// page (its save, its step-up) and not with the Settings page.
func onSnapshots(r *http.Request) bool {
	return r.URL.Path == snapPath || strings.HasPrefix(r.URL.Path, snapPath+"/") || r.URL.Path == sysPath+"/snapshot"
}

func (h *handler) registerSnapshots(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.Snapshots == nil {
		return
	}
	route("GET "+snapPath, adm, h.sysPage)
	route("POST "+snapPath, adm, h.sysSave)
	route("POST "+snapPath+"/stepup", adm, h.sysStepUpPost)
	if h.d.SnapshotNow != nil {
		route("POST "+snapPath+"/create", adm, h.snapCreate)
	}
	route("POST "+sysPath+"/snapshot", adm, h.snapDownload)
	route("GET "+snapPath+"/{name}/download", adm, h.snapStoredDownload)
	route("POST "+snapPath+"/{name}/download", adm, h.snapStoredDownload) // the confirmation of a proxy-header sign-in
	route("GET "+snapPath+"/{name}/delete", adm, h.snapDeleteConfirm)
	route("POST "+snapPath+"/{name}/delete", adm, h.snapDelete)
}

// snapAckText is the checkbox a proxy-header sign-in ticks instead of a password: it has nothing
// to confirm itself with (sysStepUp), but the file holds every user's password hash and the
// encrypted device and broker secrets, so the download is never one click.
const snapAckText = "I understand this file holds secrets."

// snapIsHeader says whether the sign-in is a proxy header or Home Assistant ingress: no step-up possible.
func snapIsHeader(r *http.Request) bool {
	p, _ := auth.FromContext(r.Context())
	return auth.NoStepUp(p)
}

// snapStepUpWhat is what the confirmation on the Snapshots page is for: a download changes no field, so the dialog
// says the whole action ("To download a snapshot of the database, TasmoFleet asks ..."), after a wrong password too.
const snapStepUpWhat = "download a snapshot of the database"

// snapStepUp asks for the password (local account) or a new sign-in at the identity provider
// before a snapshot leaves the server; same confirmation as for the sign-in settings (five
// minutes per session, package auth). A proxy-header principal cannot do that, so it confirms on
// a page with a checkbox (ack=1 in a CSRF-protected POST). It answers the page and returns false
// when the download must not go ahead yet. action is the POST path (without the base) the
// confirmation posts to, fields its hidden values.
func (h *handler) snapStepUp(w http.ResponseWriter, r *http.Request, action string, fields ...confirmField) bool {
	if snapIsHeader(r) {
		if r.Method == http.MethodPost && r.PostForm.Get("ack") == "1" {
			return true
		}
		h.renderActionConfirm(w, r, "snapshots", actionConfirm{
			Title: "Download a database snapshot?", Text: "The file holds every user's password hash and the encrypted device, broker and sign-in secrets. Keep it like a password. Your sign-in comes from the proxy, so it cannot be asked for a password; confirm instead.",
			Last:   "Download snapshot",
			Action: action, Fields: fields, Ack: snapAckText, Verb: "Download", CancelHref: snapPath, CancelLabel: "Cancel",
			NoBusy: true, // the confirmed POST answers with the file, so no next page clears the busy state (#538)
		})
		return false
	}
	if !h.needsStepUp(r) {
		return true
	}
	p := h.sysData(r, nil, nil)
	p.Active, p.NeedStepUp = sysSnapshotsSlug, true // the dialog says what it is for from the page (snapStepUpWhat)
	h.sysRender(w, r, http.StatusForbidden, p)
	return false
}

// snapKeyParam is the query value that carries the choice "Include secret.key" through a step-up: only
// the boolean, never a secret (#387).
const snapKeyParam = "dlkey"

// snapKeyChosen says whether the person chose to include secret.key: in the download POST that the
// step-up interrupted, or in the address the step-up returned to.
func snapKeyChosen(r *http.Request) bool {
	return r.URL.Query().Get(snapKeyParam) == "1" || r.PostForm.Get("include_key") == "1"
}

// snapDownload makes a consistent copy of the live database for one download; with include_key
// the response is a .tar of the database and secret.key. The copy exists only for the response.
func (h *handler) snapDownload(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	for k := range r.PostForm {
		if k != "csrf" && k != "include_key" && k != "ack" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	withKey := r.PostForm.Get("include_key") == "1"
	var fields []confirmField
	if withKey {
		fields = append(fields, confirmField{"include_key", "1"})
	}
	if !h.snapStepUp(w, r, sysPath+"/snapshot", fields...) {
		return
	}
	ex, err := h.d.Snapshots.Export(r.Context(), withKey)
	if err != nil {
		h.snapAudit(r, "snapshot.download", "failed: "+snapReason(err), map[string]any{"with_key": withKey})
		h.fail(w, r, err)
		return
	}
	defer ex.Close() //nolint:errcheck // the scratch copy is removed best effort; the response is out
	h.snapAudit(r, "snapshot.download", "ok", map[string]any{"with_key": withKey, "file": ex.Name, "bytes": ex.Size})
	snapHeaders(w, ex.Name, ex.ContentType)
	http.ServeContent(w, r, ex.Name, ex.Taken, ex.File)
}

// snapCreate takes a snapshot now (#921) and stores it like a scheduled one. Nothing leaves the server, so
// it needs no step-up; it is the admin's click, audited as such. A failed copy deletes nothing (package
// snapshot), and the audit is written on a context the request's end does not cancel, so a tab closed
// during the copy still leaves its trace.
func (h *handler) snapCreate(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	for k := range r.PostForm {
		if k != "csrf" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	res, err := h.d.SnapshotNow(r.Context())
	actx := context.WithoutCancel(r.Context())
	if err != nil {
		reason := snapshot.ReasonOf(err)
		h.snapAuditCtx(actx, r, "snapshot.create", "failed: "+reason, map[string]any{})
		if r.Context().Err() != nil {
			h.fail(w, r, err) // the person left: nobody reads an answer
			return
		}
		p := h.sysData(r, nil, nil)
		p.Error = "The snapshot could not be created: " + reason + ". Nothing was deleted."
		h.sysRender(w, r, http.StatusInternalServerError, p)
		return
	}
	detail := map[string]any{"file": res.Info.Name, "bytes": res.Info.Size, "pruned": res.Pruned}
	if res.PruneErr != nil {
		reason := snapshot.ReasonOf(res.PruneErr)
		h.snapAuditCtx(actx, r, "snapshot.create", "ok, prune failed: "+reason, detail)
		// The snapshot is good; only the retention is behind.
		p := h.sysData(r, nil, nil)
		db, err := h.sysDBOf(r, p.Base)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		db.Warn = "The snapshot " + res.Info.Name + " was created, but old snapshots could not be deleted (" + reason + "). More snapshots than you keep stay until that works."
		p.DB = db
		h.sysRender(w, r, http.StatusOK, p)
		return
	}
	h.snapAuditCtx(actx, r, "snapshot.create", "ok", detail)
	redirect(w, r, snapPath+"?ok=snapshot-created")
}

// snapStoredDownload sends a stored snapshot. The name is looked up in the snapshots folder; it
// is never used as a path (package snapshot).
func (h *handler) snapStoredDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !snapshot.ValidName(name) {
		h.notFound(w, r)
		return
	}
	if r.Method == http.MethodPost {
		limitBody(w, r)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
	}
	if !h.snapStepUp(w, r, snapPath+"/"+name+"/download") {
		return
	}
	f, in, err := h.d.Snapshots.Open(name)
	if errors.Is(err, snapshot.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer f.Close()                  //nolint:errcheck // read-only handle
	if r.Method != http.MethodHead { // a HEAD sends no file
		h.snapAudit(r, "snapshot.download", "ok", map[string]any{"with_key": false, "file": in.Name, "bytes": in.Size, "stored": true})
	}
	snapHeaders(w, in.Name, "application/vnd.sqlite3")
	http.ServeContent(w, r, in.Name, in.Taken, f)
}

// snapExists says whether name is a stored snapshot.
func (h *handler) snapExists(name string) bool {
	list, err := h.d.Snapshots.List()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(in snapshot.Info) bool { return in.Name == name })
}

// snapDeleteConfirm is the confirmation of Delete as a page (no JavaScript).
func (h *handler) snapDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !h.snapExists(name) {
		h.notFound(w, r)
		return
	}
	h.renderActionConfirm(w, r, "snapshots", actionConfirm{
		Title: "Delete this snapshot?", Text: snapDeleteText(name),
		Last:   "Delete snapshot",
		Action: snapPath + "/" + name + "/delete", Verb: "Delete snapshot", CancelHref: snapPath, CancelLabel: "Cancel",
	})
}

// snapDelete removes one stored snapshot. Like deleting a device backup it acts at once; the
// confirmation is the dialog on the button.
func (h *handler) snapDelete(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name := r.PathValue("name")
	err := h.d.Snapshots.Delete(name)
	switch {
	case errors.Is(err, snapshot.ErrNotFound):
		h.notFound(w, r)
	case err != nil:
		h.snapAudit(r, "snapshot.delete", "failed: "+snapReason(err), map[string]any{"file": name})
		h.fail(w, r, err)
	default:
		h.snapAudit(r, "snapshot.delete", "ok", map[string]any{"file": name})
		redirect(w, r, snapPath+"?ok=snapshot-deleted")
	}
}

// snapHeaders marks the response as a file the browser saves and never caches or sniffs.
func snapHeaders(w http.ResponseWriter, name, ctype string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
}

// snapAudit records a download, delete or create. Nothing of the file's content, and no key, is in it.
func (h *handler) snapAudit(r *http.Request, action, result string, detail map[string]any) {
	h.snapAuditCtx(r.Context(), r, action, result, detail)
}

// snapAuditCtx is snapAudit on ctx, for an action that must be recorded although the request is over.
func (h *handler) snapAuditCtx(ctx context.Context, r *http.Request, action, result string, detail map[string]any) {
	if h.d.Recorder == nil {
		return
	}
	p, _ := auth.FromContext(r.Context())
	if p.Method != "" {
		detail["method"] = p.Method // how the admin signed in: local, oidc or header
	}
	d := ""
	if b, err := json.Marshal(detail); err == nil {
		d = string(b)
	}
	h.d.Recorder.Record(ctx, model.AuditEvent{
		At: h.d.Clock.Now(), Actor: actor(r), Action: action, Target: "database", Detail: d, Result: result,
		RemoteAddr: httpx.ClientIP(r.Context()).String(),
	})
}

// sysCreateHelp is the line next to "Create snapshot now": it says that it counts toward the retention, because
// one click can delete the oldest snapshot beyond it. Where it is saved is the card's note (#1119).
func sysCreateHelp(db sysDB) string {
	kept := "the number you keep"
	if db.Kept > 0 {
		kept = "the " + strconv.Itoa(db.Kept) + " kept"
	}
	return "Counts toward " + kept + ": the oldest beyond that is deleted. A second one in the same minute replaces the first."
}

func snapReason(err error) string {
	s := err.Error()
	return s[:min(len(s), 120)]
}

// sysDB is the Snapshots page: the download, the stored snapshots and the status of the schedule.
type sysDB struct {
	// KeepKey: the person ticked "Include secret.key" before the step-up; the box stays ticked (#387).
	KeepKey bool
	// FocusDownload: the page is the return from the step-up; the Download button takes the focus, so
	// Enter or Space finishes what the person started.
	FocusDownload bool
	LiveSize      string // about how big a download is; empty when unknown
	Hint          string // the line next to the download button
	Dir           string // the snapshots folder, as the server sees it
	DataDir       string // the data directory
	Files         []sysSnapshot
	Kept          int       // SNAPSHOT_KEEP
	On            bool      // a schedule is set (SNAPSHOT_DAYS has a weekday)
	Now           time.Time // the page's clock, for "today" and "tomorrow"
	Zone          string    // the server's time zone as the clock shows it ("CET"), for the note that times are on its clock
	Missed        time.Time // when the newest skipped snapshot was noticed, when that is newer than the last good one; else zero
	Status        sysSnapStatus
	CanDelete     bool
	ListErr       string // the snapshot folder cannot be listed: shown instead of the list (#399)
	CanCreate     bool   // "Create snapshot now" is wired (#921)
	Warn          string // a snapshot was created but the retention failed: shown as a warning above the page
}

// sysSnapshot is one stored snapshot.
type sysSnapshot struct {
	Name, Size string
	Taken      time.Time
	Schema     int
	Latest     bool
	Download   string
	Delete     string
}

// sysSnapStatus is the last scheduled attempt as the cards show it. State is "none" (schedule on,
// nothing yet), "ok" or "fail".
type sysSnapStatus struct {
	State   string
	Taken   time.Time // the last good snapshot
	Attempt time.Time // the last failed attempt
	Next    time.Time // the next scheduled run; zero when off
	File    string
	Reason  string
	Count   int
}

// sysDBOf reads the stored snapshots and the schedule's state for the Snapshots page.
func (h *handler) sysDBOf(r *http.Request, base string) (*sysDB, error) {
	s := h.d.Snapshots
	list, err := s.List()
	db := &sysDB{Dir: s.Dir(), DataDir: filepath.Dir(s.Dir()), CanDelete: true, CanCreate: h.d.SnapshotNow != nil}
	if err != nil {
		// A broken snapshot folder must not take the whole Settings page down: the card says what is
		// wrong, and the scheduled snapshots fail with the same reason (#399).
		list = nil
		db.ListErr = "The snapshot folder cannot be read: " + snapshot.ReasonOf(err) + "."
		if errors.Is(err, syscall.ENOTDIR) {
			db.ListErr = "The snapshot folder is not a directory: " + s.Dir() + " is a file. Move or delete it; scheduled snapshots fail until then."
		}
	}
	db.KeepKey = snapKeyChosen(r)
	db.FocusDownload = r.Method == http.MethodGet && snapKeyChosen(r) // the return from the step-up, not the locked page itself
	if h.d.Database != nil {
		if info, err := h.d.Database.DBInfo(r.Context()); err == nil && info.Size > 0 {
			db.LiveSize = humanBytes(info.Size)
		}
	}
	db.Hint = "A consistent copy of the live database, made while TasmoFleet runs"
	if db.LiveSize != "" {
		db.Hint += " (about " + db.LiveSize + ")"
	}
	db.Hint += ". You are asked to confirm first (password, or your identity provider for SSO)."
	if snapIsHeader(r) {
		db.Hint = "A consistent copy of the live database, made while TasmoFleet runs. You are asked to confirm that the file holds secrets."
	}
	db.Kept, _ = strconv.Atoi(h.storedValue("SNAPSHOT_KEEP"))
	sched := h.scheduleOf("SNAPSHOT_DAYS", "SNAPSHOT_TIME")
	db.On, db.Now = !sched.Off(), h.d.Clock.Now()
	db.Zone, _ = db.Now.Zone()
	for i, in := range list {
		db.Files = append(db.Files, sysSnapshot{
			Name: in.Name, Size: humanBytes(in.Size), Taken: in.Taken, Schema: in.Schema, Latest: i == 0,
			Download: base + snapPath + "/" + in.Name + "/download",
			Delete:   base + snapPath + "/" + in.Name + "/delete",
		})
	}
	st := s.Status()
	db.Status = sysSnapStatus{State: "none", Taken: st.LastGood, Count: len(list)}
	if db.On {
		db.Status.Next = sched.Next(db.Now)
	}
	switch {
	case st.Failed:
		db.Status.State, db.Status.Attempt, db.Status.File, db.Status.Reason = "fail", st.Attempted, st.File, st.Reason
	case !st.LastGood.IsZero():
		db.Status.State = "ok"
	}
	if db.On && h.d.SnapshotMissed != nil {
		missed, err := h.d.SnapshotMissed(r.Context())
		if err != nil {
			return nil, err
		}
		if !missed.IsZero() && missed.After(st.LastGood) {
			db.Missed = missed
		}
	}
	return db, nil
}
