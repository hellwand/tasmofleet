package restore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// The files step of a restore and a replace (#324): the files of the backup's files archive go
// back onto the device's flash file system before the settings, so that the one restart of the
// settings restore already loads autoexec.be and the Berry scripts. Nothing on the device is
// deleted. Every upload is a flash write on the device: files go one after the other, an upload is
// never repeated in a loop, and the writes are counted for the summary.

// FileArchives is the part of backup.Manager the files step reads. Optional: without it a restore
// puts back settings only.
type FileArchives interface {
	OpenFilesArchive(ctx context.Context, id model.BackupID) (*backup.FilesArchive, error)
	RunFiles(ctx context.Context, id model.BackupID) (backup.RunFiles, error)
}

// PlannedFile is one file a restore would write.
type PlannedFile struct {
	Path       string // device path with the leading slash
	Size       int64
	PrivateKey bool // /tlskey: the page marks it, content is never shown
}

// Name is the path the pages show (as Tasmota's file manager does, without the leading slash).
func (f PlannedFile) Name() string { return strings.TrimPrefix(f.Path, "/") }

// FilesPlan is what a restore does with the backup's files.
type FilesPlan struct {
	Files []PlannedFile
	Bytes int64
	// NotStored are files the backup lists but does not hold (over the size limit): they stay as
	// they are on the device.
	NotStored []backup.ManifestSkip
	// Why says, when files exist in the backup but this restore will not write them, the reason
	// ("files need HTTP, and the device's HTTP API does not answer", "the device has no file system", a damaged
	// archive). Empty: they are written.
	Why string
	// Note says why the backup holds no files at all (its run note); empty when it has files or
	// predates the files step.
	Note string
	// OverMQTT: the files go to the device on its topic when its firmware takes them there, else over HTTP (#1066).
	// Only the run finds out which. NoHTTP then says, on the confirmation page, why HTTP could not carry them.
	OverMQTT bool
	NoHTTP   string
	archive  *backup.FilesArchive
}

// Restores reports whether the files step writes anything.
func (p FilesPlan) Restores() bool { return p.Why == "" && len(p.Files) > 0 }

// FileState is where one file of the files step stands.
type FileState string

// The states of a file in the progress list.
const (
	FileWaiting FileState = "waiting"
	FileWriting FileState = "writing"
	FileWritten FileState = "written"
	FileSame    FileState = "same"    // the device already holds this content: no write
	FileSkipped FileState = "skipped" // not written; Why says why (folder missing)
	FileFailed  FileState = "failed"  // the upload failed; the old file was put back, see Lost
)

// FileProgress is one file of the files step.
type FileProgress struct {
	PlannedFile
	State FileState
	Why   string
}

// FilesProgress is the live view of the files step of a job.
type FilesProgress struct {
	Files []FileProgress
	// NotStored are the files the backup lists but does not hold; they stay as they are on the device.
	NotStored []backup.ManifestSkip
	// OverMQTT: the files went to the device on its topic (#1066), not over HTTP.
	OverMQTT bool
	// Writes counts the uploads that reached the device (each is a flash write there), put-backs included.
	Writes int
	// NotUndone names files that were not written because the backup taken before did not hold their
	// current content, so overwriting them could not have been undone.
	NotUndone []string
	// Summary is what the files step did (or why it did nothing), for the page while later steps run.
	Summary string
	// Lost names files that could not be put back after a failed upload: their old content is gone
	// from the device.
	Lost []string
}

// Count returns how many files are in the given state.
func (p FilesProgress) Count(s FileState) int {
	n := 0
	for _, f := range p.Files {
		if f.State == s {
			n++
		}
	}
	return n
}

// progressKeep bounds the memory the per-file progress of finished jobs takes.
const progressKeep = 32

// FilesProgress returns the per-file progress of a job this process ran. It is not stored: after
// a restart of TasmoFleet only the summary in the job's Detail is left.
func (m *Manager) FilesProgress(id store.RestoreID) (FilesProgress, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.progress[id]
	if !ok {
		return FilesProgress{}, false
	}
	return p.snapshot(), true
}

type progress struct {
	m  *Manager
	id store.RestoreID
	p  FilesProgress
}

func (p *progress) snapshot() FilesProgress {
	out := p.p
	out.Files = append([]FileProgress(nil), p.p.Files...)
	out.Lost = append([]string(nil), p.p.Lost...)
	out.NotUndone = append([]string(nil), p.p.NotUndone...)
	return out
}

// track registers the progress of job id, with every planned file waiting.
func (m *Manager) track(id store.RestoreID, plan FilesPlan) *progress {
	pr := &progress{m: m, id: id}
	pr.p.NotStored, pr.p.OverMQTT = plan.NotStored, plan.OverMQTT
	for _, f := range plan.Files {
		pr.p.Files = append(pr.p.Files, FileProgress{PlannedFile: f, State: FileWaiting})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.progress == nil {
		m.progress = map[store.RestoreID]*progress{}
	}
	m.progress[id] = pr
	m.progressOrder = append(m.progressOrder, id)
	for len(m.progressOrder) > progressKeep {
		delete(m.progress, m.progressOrder[0])
		m.progressOrder = m.progressOrder[1:]
	}
	return pr
}

func (pr *progress) set(i int, s FileState, why string) {
	pr.m.mu.Lock()
	defer pr.m.mu.Unlock()
	pr.p.Files[i].State, pr.p.Files[i].Why = s, why
}

func (pr *progress) wrote() {
	pr.m.mu.Lock()
	defer pr.m.mu.Unlock()
	pr.p.Writes++
}

func (pr *progress) notUndone(name string) {
	pr.m.mu.Lock()
	defer pr.m.mu.Unlock()
	pr.p.NotUndone = append(pr.p.NotUndone, name)
}

func (pr *progress) setSummary(s string) {
	pr.m.mu.Lock()
	defer pr.m.mu.Unlock()
	pr.p.Summary = s
}

func (pr *progress) lost(name string) {
	pr.m.mu.Lock()
	defer pr.m.mu.Unlock()
	pr.p.Lost = append(pr.p.Lost, name)
}

// filesVia says how the files of a restore travel: over HTTP, except for a restore whose settings go over MQTT, whose
// files go there too when the firmware can take them (#1066, filesmqtt.go). For such a restore (#607) an HTTP that cannot be used leaves the files out with the reason instead of failing the run; noHTTP says
// why HTTP cannot even be asked. sameHost is the HTTP identity check (unauthenticated first) that comes before the
// first file call of such a restore, so the stored web password goes only to a host that reports this device's MAC.
type filesVia struct {
	settingsOverMQTT bool
	noHTTP           string
	sameHost         func(context.Context) error
	dev              model.Device // the device on its topic, for the files over MQTT
	page             bool         // the confirmation page asks: it also says whether HTTP could carry the files
}

// filesGate is the Router's check whether file calls for a device go out at all (transport.Router.FilesUsable).
type filesGate interface {
	FilesUsable(t tasmota.Target) error
}

// Why the files of a restore over MQTT are not written; fixed sentences (error text can carry device URLs).
const (
	whyFilesNoAddress = "files need HTTP, and the device's address does not resolve to one IP, so only the settings are restored"
	whyFilesNoHTTP    = "files need HTTP, and the device's HTTP API does not answer, so only the settings are restored"
	whyFilesOtherHost = "files need HTTP, and the device at its address is not this device, so only the settings are restored"
)

// planFiles decides what the restore of backup id does with the backup's files. t is the device
// (bare for replacement hardware), version reads its firmware (asked only when needed). A device that cannot be asked is an
// error (the caller must not guess), except for a restore whose settings go over MQTT, which then leaves the files out;
// everything else that stops the files is a reason in Why. Such a restore asks the file system question on the
// device's topic first and over HTTP only when the topic leaves it unanswered (#875). When the topic answered and no SD
// card is mounted the files go over MQTT if the firmware can (FilesPlan.OverMQTT); HTTP is then asked only for the page,
// and by the run once the device said that it cannot (filesStep).
func (m *Manager) planFiles(ctx context.Context, id model.BackupID, t tasmota.Target, version func(context.Context) (string, error), via filesVia) (FilesPlan, error) {
	if m.o.Files == nil {
		return FilesPlan{}, nil
	}
	arc, err := m.o.Files.OpenFilesArchive(ctx, id)
	switch {
	case errors.Is(err, backup.ErrNoFilesArchive):
		rf, rerr := m.o.Files.RunFiles(ctx, id)
		if rerr != nil {
			return FilesPlan{}, nil //nolint:nilerr // no archive and no note: the page says nothing about files
		}
		return FilesPlan{Note: rf.Note}, nil
	case errors.Is(err, backup.ErrBadArchive), errors.Is(err, backup.ErrIntegrity), errors.Is(err, backup.ErrFileMissing):
		// Nothing of a damaged archive is used. The settings are still restorable, and the page says so.
		return FilesPlan{Why: "the files archive of this backup is damaged or missing, so only the settings are restored"}, nil
	case err != nil:
		return FilesPlan{}, err
	}
	plan := FilesPlan{NotStored: arc.Manifest.Skipped, archive: arc}
	for _, f := range arc.Manifest.Files {
		plan.Files = append(plan.Files, PlannedFile{Path: f.Path, Size: f.Size, PrivateKey: f.PrivateKey})
		plan.Bytes += f.Size
	}
	if len(plan.Files) == 0 {
		return plan, nil
	}
	known := false // the device answered the file system question on its topic
	if via.settingsOverMQTT {
		// The device on its topic says whether it can hold the files at all (#875, as the backup since #855): no web
		// password goes with the question, and a device without a file system is asked nothing over HTTP. Files that go
		// over HTTP do so after the HTTP identity check (noFilesOverHTTP) and another one right before the first write.
		info, err := tasmota.ReadFSInfo(transport.WithPath(ctx, transport.MQTT), m.o.Client, t)
		switch {
		case err == nil:
			why, err := filesUnsupported(ctx, version, info)
			if err != nil {
				return FilesPlan{}, err
			}
			if why != "" {
				plan.Why = why
				return plan, nil
			}
			known = true
			// FileUpload Type 8 and UfsList would reach a mounted SD card, not the flash, as for a backup.
			if m.o.MQTTFiles != nil && !info.HasSD {
				plan.OverMQTT = true
				if via.page {
					plan.NoHTTP = m.noFilesOverHTTP(ctx, t, via)
				}
				return plan, nil
			}
		case ctx.Err() != nil:
			return FilesPlan{}, ctx.Err()
		default: // asked over HTTP below, after the identity check, as a read MQTT left unanswered (T2)
			m.o.Log.Info("restore: file system not read over MQTT", "component", "restore", "err", err)
		}
	}
	if plan.Why = m.noFilesOverHTTP(ctx, t, via); plan.Why != "" || known {
		return plan, nil
	}
	info, err := m.o.Client.(tasmota.FileSystem).FSInfo(ctx, t) // noFilesOverHTTP checked the client
	if err != nil {
		if via.settingsOverMQTT || errors.Is(err, transport.ErrFilesNeedHTTP) {
			m.o.Log.Info("restore: files left out, HTTP does not answer", "component", "restore", "err", err)
			plan.Why = whyFilesNoHTTP
			return plan, nil
		}
		return FilesPlan{}, fmt.Errorf("reading the device's file system: %w", err)
	}
	if plan.Why, err = filesUnsupported(ctx, version, info); err != nil {
		return FilesPlan{}, err
	}
	return plan, nil
}

// noFilesOverHTTP says why HTTP cannot carry the files, "" when it can as far as is known before the first file call.
func (m *Manager) noFilesOverHTTP(ctx context.Context, t tasmota.Target, via filesVia) string {
	if via.noHTTP != "" {
		return via.noHTTP
	}
	if _, ok := m.o.Client.(tasmota.FileSystem); !ok {
		return "TasmoFleet has no file access to the device, so only the settings are restored"
	}
	if via.sameHost != nil {
		g, ok := m.o.Client.(filesGate)
		if failing := ok && g.FilesUsable(t) != nil; failing {
			return whyFilesNoHTTP // known to fail: asking would only wait for a timeout
		}
		if err := via.sameHost(ctx); err != nil {
			// Over MQTT a failed HTTP check leaves the files out with the reason; the settings go on.
			m.o.Log.Info("restore: files left out, the HTTP identity check failed", "component", "restore", "other_host", errors.Is(err, ErrIdentity))
			if errors.Is(err, ErrIdentity) {
				return whyFilesOtherHost
			}
			return whyFilesNoHTTP
		}
	}
	return ""
}

// filesUnsupported reads the firmware version and says why a device with file system info cannot take the files of a
// restore; "" when it can.
func filesUnsupported(ctx context.Context, version func(context.Context) (string, error), info tasmota.FSInfo) (string, error) {
	v, err := version(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the device's firmware version: %w", err)
	}
	switch {
	case tasmota.FilesSupported(v, info):
		return "", nil
	case !info.HasFlash():
		return "the device has no flash file system, so only the settings are restored", nil
	}
	return "the device's firmware is older than " + tasmota.MinFilesFirmware + ", so only the settings are restored", nil
}

// filesCheck is what the verification compares with the fresh backup: the files the device holds
// in the backup's version afterwards (written or already the same).
type filesCheck struct {
	want   map[string]string // device path -> SHA-256 hex of the backup's content
	missed []string          // files not written because the restore could not have been undone
	left   []string          // files not written because MQTT could not carry them or the device had no room
}

// filesOutcome is what the files step reports to the rest of the run.
type filesOutcome struct {
	wrote   bool // at least one upload reached the device: a later failure may not say "nothing was changed"
	plan    FilesPlan
	summary string // the sentence for the finished job; empty when there is nothing to say
	check   *filesCheck
}

// failedFiles is an error of the files step with the failure text to store.
type failedFiles struct{ text string }

func (e *failedFiles) Error() string { return e.text }

func display(p string) string { return strings.TrimPrefix(p, "/") }

// sizeOnDevice lists the file's folder and returns its size (the device says "Successful" after a
// short write, so every upload is checked).
func sizeOnDevice(ctx context.Context, fs fileAccess, t tasmota.Target, p string) (size int64, err error) {
	if f, ok := fs.(*mqttFiles); ok {
		// Also after a cancelled restore: the file is there by now, and the job must say what the device holds.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.settle+putBackTimeout)
		defer cancel()
		err = f.askAgain(func() error {
			e, found, err := f.entry(sctx, p)
			if err == nil && (!found || e.Dir) {
				err = tasmota.ErrFileNotFound
			}
			size = e.Size
			return err
		})
		return size, err
	}
	dir, name := path.Split(p)
	if dir != "/" {
		dir = strings.TrimSuffix(dir, "/")
	}
	list, err := fs.ListFiles(ctx, t, dir)
	if err != nil && !errors.Is(err, tasmota.ErrNamesSkipped) {
		return 0, err
	}
	for _, e := range list {
		if e.Name == name && !e.Dir {
			return e.Size, nil
		}
	}
	return 0, tasmota.ErrFileNotFound
}

// undoSet maps device paths to the SHA-256 of the file in the backup taken before the restore: the
// files that backup can give back.
type undoSet map[string]string

// undoable reads what the safety backup of this run holds of the device's files. A backup without
// files, or one that cannot be read, holds none: every file that would be overwritten is then skipped.
func (m *Manager) undoable(ctx context.Context, pre model.BackupID) undoSet {
	set := undoSet{}
	if m.o.Files == nil || pre == 0 {
		return set
	}
	rf, err := m.o.Files.RunFiles(ctx, pre)
	if err != nil || rf.Manifest == nil {
		return set
	}
	for _, f := range rf.Manifest.Files {
		set[f.Path] = f.SHA256
	}
	return set
}

// Why a file is not written; fixed sentences (error text can carry device URLs).
const (
	whyNoUndo   = "not in the backup taken before, so overwriting it could not be undone"
	whyNameLong = "the device cannot take this file name (49 byte limit for folder and name)"
	whyEmpty    = "an empty file cannot be sent over MQTT"
	whyNoRoom   = "not enough free space on the device: over MQTT the new file needs room next to the old one"
	whyNoFolder = "folder missing on the device; create it in the device's file manager"
)

// putBackTimeout bounds the put-back of an old file, plus the time its size needs (transferLimit); it runs even when the restore was cancelled,
// because a half-written file is worse than a slow shutdown.
const putBackTimeout = 2 * time.Minute

// writeFiles puts the plan's files on the device through fs, one after the other (see the package comment of
// this file). It returns what happened, or a *failedFiles whose text ends the restore with the
// settings unchanged.
func (m *Manager) writeFiles(ctx context.Context, j *Job, t tasmota.Target, fs fileAccess, plan FilesPlan) (*filesOutcome, error) {
	pr := m.track(j.ID, plan)
	undo := m.undoable(ctx, j.PreBackupID)
	out := &filesOutcome{plan: plan, check: &filesCheck{want: map[string]string{}}}
	total := len(plan.Files)
	fail := func(i int, state FileState, prefix, text string) (*filesOutcome, error) {
		pr.set(i, state, "")
		return nil, &failedFiles{prefix + text}
	}
	for i, f := range plan.Files {
		if err := ctx.Err(); err != nil {
			return fail(i, FileWaiting, m.filesPrefix(pr), err.Error())
		}
		m.step(ctx, j, store.RestoreFiles, fmt.Sprintf("writing %s (%d of %d)", display(f.Path), i+1, total))
		pr.set(i, FileWriting, "")
		skip := func(why string) {
			pr.set(i, FileSkipped, why)
		}
		if err := tasmota.CheckUploadPath(f.Path); err != nil {
			skip(whyNameLong)
			continue
		}
		data, err := plan.archive.Read(f.Path)
		if err != nil {
			return fail(i, FileFailed, m.filesPrefix(pr), display(f.Path)+": "+err.Error())
		}
		// Keep the device's current file: the upload deletes it first, and a failed upload must not
		// cost the person a file. A file that cannot be read cannot be put back, so none is written.
		old, err := fs.DownloadFile(ctx, t, f.Path, backup.MaxFileBytes)
		hasOld := err == nil
		switch {
		case err == nil:
			if bytes.Equal(old, data) {
				pr.set(i, FileSame, "")
				out.check.want[f.Path] = shaOf(data)
				continue
			}
			// A restore must be undoable: the file may be overwritten only when the backup taken
			// before holds exactly this content (it can be capped, incomplete or missing).
			if undo[f.Path] != shaOf(old) {
				skip(whyNoUndo)
				pr.notUndone(display(f.Path))
				out.check.missed = append(out.check.missed, display(f.Path))
				continue
			}
		case errors.Is(err, tasmota.ErrFileTooLarge):
			// Bigger than the safety backup holds (1 MiB): it could not be undone, so it stays.
			skip(whyNoUndo)
			pr.notUndone(display(f.Path))
			out.check.missed = append(out.check.missed, display(f.Path))
			continue
		case errors.Is(err, tasmota.ErrFileNotFound):
		case errors.Is(err, tasmota.ErrNotAFile):
			skip("a folder of this name exists on the device")
			continue
		default:
			return fail(i, FileFailed, m.filesPrefix(pr), display(f.Path)+" on the device could not be read first, so it was not overwritten: "+err.Error())
		}

		err = fs.UploadFile(ctx, t, f.Path, data)
		notSent := errors.Is(err, tasmota.ErrNotSent)
		if !notSent {
			pr.wrote()
		}
		switch {
		case errors.Is(err, tasmota.ErrFolderNotFound), errors.Is(err, tasmota.ErrNotAFolder):
			skip(whyNoFolder)
			continue
		case errors.Is(err, errEmptyOverMQTT):
			skip(whyEmpty)
			out.check.left = append(out.check.left, display(f.Path))
			continue
		case errors.Is(err, mqttcmd.ErrNoRoom):
			skip(whyNoRoom)
			out.check.left = append(out.check.left, display(f.Path))
			continue
		case notSent:
			// Nothing reached the file: no put-back, no write counted, the old file is intact.
			return fail(i, FileFailed, m.filesPrefix(pr), display(f.Path)+" was not written, the file on the device is untouched: "+err.Error())
		}
		if err == nil {
			var n int64
			if n, err = sizeOnDevice(ctx, fs, t, f.Path); err == nil && n != int64(len(data)) {
				err = fmt.Errorf("the device holds %d bytes after the upload, not %d", n, len(data))
			}
		}
		if errors.Is(err, errContentUnknown) {
			text := display(f.Path) + ": " + err.Error()
			if hasOld {
				text += "; the automatic backup taken before this restore holds the old file"
			}
			return fail(i, FileFailed, failFilesPartly, text)
		}
		if err != nil {
			why := m.putBack(ctx, fs, t, pr, f.Path, old, hasOld)
			pr.set(i, FileFailed, "")
			return nil, &failedFiles{failFilesPartly + display(f.Path) + ": " + err.Error() + "; " + why}
		}
		pr.set(i, FileWritten, "")
		out.check.want[f.Path] = shaOf(data)
	}
	snap := pr.snapshot()
	out.wrote = snap.Writes > 0
	out.summary = filesSummary(snap)
	pr.setSummary(out.summary)
	return out, nil
}

// filesPrefix is the failure prefix for a failure that happens before a file is touched: "unchanged"
// as long as nothing was written, "partly written" after.
func (m *Manager) filesPrefix(pr *progress) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pr.p.Writes > 0 {
		return failFilesPartly
	}
	return failFilesNone
}

// putBack writes the old content of a file whose upload failed back, once, and says how it went.
func (m *Manager) putBack(ctx context.Context, fs fileAccess, t tasmota.Target, pr *progress, p string, old []byte, hasOld bool) string {
	if !hasOld {
		return display(p) + " did not exist before and may now be partly written"
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), putBackLimit(fs, len(old)))
	defer cancel()
	if f, ok := fs.(*mqttFiles); ok { // the one put-back must not be wasted on a device that is away for a moment
		_ = f.askAgain(func() error { _, err := f.ListFiles(bctx, t, "/"); return err }) // no answer: the put-back says so itself
	}
	err := fs.UploadFile(bctx, t, p, old)
	if !errors.Is(err, tasmota.ErrNotSent) {
		pr.wrote()
	}
	if err == nil {
		var n int64
		if n, err = sizeOnDevice(bctx, fs, t, p); err == nil && n != int64(len(old)) {
			err = errors.New("size differs after the put-back")
		}
	}
	if errors.Is(err, errContentUnknown) {
		return display(p) + " was sent back, but " + err.Error()
	}
	if err != nil {
		pr.lost(display(p))
		return "FILE LOST: " + display(p) + " could not be put back and is lost on the device; restore the automatic backup taken before this restore to get it back"
	}
	return display(p) + " was put back as it was"
}

// putBackLimit is transferLimit, plus the wait for a device that is away over MQTT.
func putBackLimit(fs fileAccess, n int) time.Duration {
	if f, ok := fs.(*mqttFiles); ok {
		return f.settle + transferLimit(n)
	}
	return transferLimit(n)
}

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// filesSummary is the sentence the finished job keeps for the files step.
func filesSummary(p FilesProgress) string {
	w, same, skipped := p.Count(FileWritten), p.Count(FileSame), p.Count(FileSkipped)
	via := "over HTTP"
	if p.OverMQTT {
		via = "over MQTT"
	}
	parts := []string{fmt.Sprintf("%s written (%s) %s", plural(w, "file", "files"), plural(p.Writes, "flash write", "flash writes"), via)}
	if same > 0 {
		parts = append(parts, fmt.Sprintf("%d already the same", same))
	}
	if skipped > 0 {
		sk := fmt.Sprintf("%d skipped", skipped)
		if n := len(p.NotUndone); n > 0 {
			sk += fmt.Sprintf(" (%d of them not written because the backup taken before does not hold the file as it is on the device, so it could not be undone)", n)
		}
		parts = append(parts, sk)
	}
	return strings.Join(parts, ", ")
}

// notWrittenSummary is the files part of a finished job that wrote no file although the backup holds some.
func notWrittenSummary(plan FilesPlan) string {
	switch {
	case plan.Why != "":
		return "Files not restored: " + plan.Why
	case plan.Note != "":
		return "This backup holds no files (" + plan.Note + ")"
	}
	return ""
}

// verifyFiles compares the files a fresh backup read from the device with what the restore put
// there. A file the device rewrote itself (Zigbee data) shows up as a difference, named, never its
// content; a file the fresh backup could not read back (over the size limit, unreadable) is said
// separately, because "differs" would claim more than is known.
func (m *Manager) verifyFiles(ctx context.Context, fresh []model.Backup, fc *filesCheck) (string, bool) {
	var parts []string
	ok := true
	if n := len(fc.missed); n > 0 {
		parts = append(parts, fmt.Sprintf("%s not written because the backup taken before could not have undone it: %s", plural(n, "file", "files"), strings.Join(fc.missed, ", ")))
		ok = false
	}
	if n := len(fc.left); n > 0 {
		parts = append(parts, fmt.Sprintf("%s not written, still as before on the device: %s", plural(n, "file", "files"), strings.Join(fc.left, ", ")))
		ok = false
	}
	if len(fc.want) > 0 {
		var row *model.Backup
		for i := range fresh {
			if fresh[i].Kind == model.BackupFiles {
				row = &fresh[i]
			}
		}
		if row == nil || m.o.Files == nil {
			return strings.Join(append(parts, "the files could not be compared (the fresh backup holds no files)"), "; "), false
		}
		arc, err := m.o.Files.OpenFilesArchive(ctx, row.ID)
		if err != nil {
			return strings.Join(append(parts, "the files could not be compared (the fresh backup's files could not be read)"), "; "), false
		}
		have := map[string]string{}
		for _, f := range arc.Manifest.Files {
			have[f.Path] = f.SHA256
		}
		var diff, unread []string
		for p, sum := range fc.want {
			switch got, found := have[p]; {
			case !found:
				unread = append(unread, display(p))
			case got != sum:
				diff = append(diff, display(p))
			}
		}
		slices.Sort(diff)
		slices.Sort(unread)
		if len(diff) == 0 && len(unread) == 0 {
			parts = append(parts, fmt.Sprintf("the %s %s the backup", plural(len(fc.want), "file", "files"), verb(len(fc.want), "matches", "match")))
		}
		if len(diff) > 0 {
			parts = append(parts, fmt.Sprintf("%s %s from the backup: %s", plural(len(diff), "file", "files"), verb(len(diff), "differs", "differ"), strings.Join(diff, ", ")))
			ok = false
		}
		if len(unread) > 0 {
			parts = append(parts, fmt.Sprintf("%s could not be read back to compare: %s", plural(len(unread), "file", "files"), strings.Join(unread, ", ")))
			ok = false
		}
	}
	return strings.Join(parts, "; "), ok
}

// verb is the form of a verb that agrees with the number it follows: "1 file matches", "3 files match".
func verb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// filesStep is the whole files step of a restore: plan, check the confirmation, check the identity,
// write. confirmed is the number of files the confirmation page promised (StartOptions.ConfirmedFiles):
// files are written only when the page showed exactly this plan. fo is never nil on success; a
// non-nil error is the failure text that ends the job.
func (m *Manager) filesStep(ctx context.Context, j *Job, t tasmota.Target, version func(context.Context) (string, error), via filesVia, identity func() error, confirmed int) (*filesOutcome, error) {
	if confirmed == 0 {
		// A settings-only restore never asks the device about its files: that check must not be able
		// to fail it. Only the stored backup is read, to say what is left out.
		out := &filesOutcome{plan: m.offlinePlan(ctx, j.BackupID)}
		out.summary = notWrittenSummary(out.plan)
		m.track(j.ID, FilesPlan{NotStored: out.plan.NotStored}).setSummary(out.summary)
		return out, nil
	}
	plan, err := m.planFiles(ctx, j.BackupID, t, version, via)
	if err != nil {
		return nil, &failedFiles{failFilesNone + err.Error()}
	}
	if plan.Why == "" && len(plan.Files) > 0 {
		switch {
		case confirmed != len(plan.Files):
			plan.Why = "the list of files changed since the confirmation, so only the settings are restored"
		}
	}
	if plan.Restores() && plan.OverMQTT {
		m.step(ctx, j, store.RestoreFiles, "asking the device whether it takes files over MQTT")
		// No identity question here: the router asks it on the topic before every upload.
		fs := &mqttFiles{c: m.o.MQTTFiles, dev: via.dev, read: map[string][]byte{},
			clock: m.o.Clock, poll: m.o.PollInterval, settle: m.o.RebootTimeout, stop: ctx.Done()}
		ok, err := fs.takesFiles(ctx, plan.Files[0].Path)
		if err != nil {
			return nil, &failedFiles{failFilesNone + err.Error()}
		}
		if ok {
			return m.writeFiles(ctx, j, t, fs, plan)
		}
		m.o.Log.Info("restore: the firmware takes no files over MQTT, writing them over HTTP", "component", "restore", "job", j.ID)
		plan.OverMQTT = false
		plan.Why = m.noFilesOverHTTP(ctx, t, via)
	}
	if !plan.Restores() {
		out := &filesOutcome{plan: plan, summary: notWrittenSummary(plan)}
		m.track(j.ID, FilesPlan{NotStored: plan.NotStored}).setSummary(out.summary)
		return out, nil
	}
	m.step(ctx, j, store.RestoreFiles, "checking the device before writing files")
	// The address may have changed hands since Start: the files of this device must never go to another one.
	if err := identity(); err != nil {
		if via.settingsOverMQTT {
			// The settings reach the device by its topic; only the files would have gone to the address.
			plan.Why = whyFilesNoHTTP
			if errors.Is(err, ErrIdentity) {
				plan.Why = whyFilesOtherHost
			}
			out := &filesOutcome{plan: plan, summary: notWrittenSummary(plan)}
			m.track(j.ID, FilesPlan{NotStored: plan.NotStored}).setSummary(out.summary)
			return out, nil
		}
		return nil, &failedFiles{failFilesNone + err.Error()}
	}
	return m.writeFiles(ctx, j, t, m.o.Client.(tasmota.FileSystem), plan) // noFilesOverHTTP checked the client
}

// offlinePlan is what the backup says about its files without asking the device: the reason files
// are left out when the confirmation did not include them, or the note why the backup has none.
func (m *Manager) offlinePlan(ctx context.Context, id model.BackupID) FilesPlan {
	if m.o.Files == nil {
		return FilesPlan{}
	}
	rf, err := m.o.Files.RunFiles(ctx, id)
	if err != nil {
		return FilesPlan{Why: "the files archive of this backup is damaged or missing, so only the settings are restored"}
	}
	if rf.Archive == nil || rf.Manifest == nil || len(rf.Manifest.Files) == 0 {
		return FilesPlan{Note: rf.Note}
	}
	return FilesPlan{Why: "the confirmation did not offer them, so only the settings are restored", NotStored: rf.Manifest.Skipped}
}

// afterFiles words a failure of a later step. When files were already written the device is not
// "unchanged": the text says the settings are, names the files, and the page offers the rollback.
// The step stays the upload step (FailedStep).
func (fo *filesOutcome) afterFiles(text string) string {
	if fo == nil || !fo.wrote {
		return text
	}
	text = strings.Replace(text, ", nothing was changed: ", ": ", 1)
	text = strings.TrimPrefix(text, failUnchanged)
	return failFilesWritten + text
}

// withSummary puts the files part in front of the verification sentence (see SplitDetail).
func (fo *filesOutcome) withSummary(detail string) string {
	if fo == nil || fo.summary == "" {
		return detail
	}
	return fo.summary + detailSep + detail
}

// FilesWritten reports whether the files part of a finished job's Detail says that files were
// written (the page then words the result as settings and files).
func FilesWritten(detail string) bool {
	f, _ := SplitDetail(detail)
	return strings.Contains(f, " written (") && !strings.HasPrefix(f, "0 files written")
}

// dumpFiles words, for the replace page's choice of backup, what each dump holds of the device's files.
func (m *Manager) dumpFiles(ctx context.Context, dumps []model.Backup) map[model.BackupID]string {
	if m.o.Files == nil {
		return nil
	}
	out := map[model.BackupID]string{}
	for i, b := range dumps {
		if i == 20 { // each one parses an archive; the newest are the ones people pick
			break
		}
		rf, err := m.o.Files.RunFiles(ctx, b.ID)
		switch {
		case err != nil:
			out[b.ID] = "files unreadable"
		case rf.Archive != nil:
			out[b.ID] = plural(len(rf.Manifest.Files), "file", "files")
		case rf.Note == "they need HTTP":
			out[b.ID] = "no files (HTTP did not answer)"
		case rf.Note != "":
			out[b.ID] = "no files (" + rf.Note + ")"
		}
	}
	return out
}
