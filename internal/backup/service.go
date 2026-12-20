package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// Notes set on stored backups.
const (
	NoteDecoderOutdated = "decoder outdated"
	NoteDecodeFailed    = "decode failed"
	// NoteOlderDecoder is on the decoded file itself, not on the dump: see DecodedByOlder.
	NoteOlderDecoder = "decoded with an older decoder"
)

// ErrFileMissing is returned by Open when the row's file is not in the data
// directory any more (deleted by hand). The row is returned with it, so the
// caller can still offer to remove it.
var ErrFileMissing = errors.New("backup: the file is missing from the data directory")

// ErrIntegrity is returned by Open when a file no longer matches its SHA-256.
var ErrIntegrity = errors.New("backup: stored file does not match its checksum")

const defaultKeep = 10

// outFile is one file of a backup run.
type outFile struct {
	kind    model.BackupKind
	ext     string
	data    []byte
	note    string
	decoder string
}

// snapshotCommands are queried one at a time. Status 0 is never sent (heap
// bursts corrupt ESP8266 replies) and Status 12 is skipped.
var snapshotCommands = []struct{ key, cmnd string }{
	{"Status1", "Status 1"}, {"Status2", "Status 2"}, {"Status3", "Status 3"}, {"Status4", "Status 4"},
	{"Status5", "Status 5"}, {"Status6", "Status 6"}, {"Status7", "Status 7"}, {"Status8", "Status 8"},
	{"Status9", "Status 9"}, {"Status10", "Status 10"}, {"Status11", "Status 11"},
	{"Template", "Template"}, {"Module", "Module"},
	{"Rule1", "Rule1"}, {"Rule2", "Rule2"}, {"Rule3", "Rule3"}, {"Timers", "Timers"},
}

// Publisher receives backup events (satisfied by *events.Hub).
type Publisher interface {
	Publish(e events.Event)
}

// DeviceGetter is the part of store.DeviceStore the service needs.
type DeviceGetter interface {
	GetDevice(ctx context.Context, id model.DeviceID) (model.Device, error)
}

// Options configure the service.
type Options struct {
	DataDir string // backups live in <DataDir>/backups/<hostname>/ (layout.go)
	Devices DeviceGetter
	Store   store.BackupStore
	Client  tasmota.Client
	Decoder Decoder // optional; nil disables decoded backups
	Keep    int     // newest runs kept per device, default 10
	MaxAge  time.Duration
	Audit   audit.Recorder // optional
	Events  Publisher      // optional
	Clock   clock.Clock    // default clock.Real
	Log     *slog.Logger   // default slog.Default()
}

// Manager implements Service.
type Manager struct {
	o     Options
	ret   atomic.Pointer[retention] // keep and max age in force; replaced by SetRetention
	mu    sync.Mutex
	locks map[model.DeviceID]*sync.Mutex
	// dirMu is held from the choice of a run's directory until its first file
	// is indexed, so two runs cannot claim one hostname directory, and while
	// the layout migration or an empty-directory cleanup runs.
	dirMu sync.Mutex
	// flushDir makes a directory's entries durable (syncDir); a test replaces it to see when it runs.
	flushDir func(dir string) error
	// noDirSync holds the directories whose file system cannot sync a directory and that were logged already.
	noDirSync sync.Map
}

var _ Service = (*Manager)(nil)

// New returns the backup service.
func New(o Options) (*Manager, error) {
	if o.DataDir == "" || o.Devices == nil || o.Store == nil || o.Client == nil {
		return nil, errors.New("backup: DataDir, Devices, Store and Client are required")
	}
	if o.Keep <= 0 {
		o.Keep = defaultKeep
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	m := &Manager{o: o, locks: map[model.DeviceID]*sync.Mutex{}, flushDir: syncDir}
	m.ret.Store(&retention{keep: o.Keep, maxAge: o.MaxAge})
	return m, nil
}

type retention struct {
	keep   int
	maxAge time.Duration
}

// SetRetention changes the pruning rule while the service runs (the settings
// page). keep < 1 is ignored. It applies from the next pruning.
func (m *Manager) SetRetention(keep int, maxAge time.Duration) {
	if keep < 1 {
		return
	}
	m.ret.Store(&retention{keep: keep, maxAge: maxAge})
}

func (m *Manager) deviceLock(id model.DeviceID) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	return l
}

// Backup takes a dump + snapshot (+ decoded JSON) of one device. The dump is
// authoritative: if it cannot be fetched nothing is stored and an error is
// returned. Snapshot and decoding problems never fail the run; they are
// flagged in the Note of the stored backups. Runs for one device are
// serialised (ESP8266 web servers are single-threaded).
func (m *Manager) Backup(ctx context.Context, actor string, id model.DeviceID) ([]model.Backup, error) {
	l := m.deviceLock(id)
	l.Lock()
	defer l.Unlock()

	dev, err := m.o.Devices.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	return m.finishBackup(ctx, actor, dev, dev, "")
}

// NoteReplacementHardware marks the dump of replacement hardware taken before
// "Replace device" restored another device's configuration onto it. The
// backup is filed under the entry it is about to join, but it is not a
// backup of the broken device: Replace never offers it as that device's
// newest configuration.
const NoteReplacementHardware = "replacement hardware, before replace"

// BackupOf backs up src, which need not be (or not yet be) the inventory
// entry owner, and files the result under owner. Used by "Replace device":
// the replacement hardware is backed up before it receives the old
// configuration, and the result belongs to the entry that takes it over. note
// is stored on the dump record. Runs for one owner are serialised like Backup.
func (m *Manager) BackupOf(ctx context.Context, actor string, owner model.DeviceID, src model.Device, note string) ([]model.Backup, error) {
	l := m.deviceLock(owner)
	l.Lock()
	defer l.Unlock()
	o, err := m.o.Devices.GetDevice(ctx, owner)
	if err != nil {
		return nil, err
	}
	return m.finishBackup(ctx, actor, o, src, note)
}

// finishBackup runs a backup of dev filed under owner, audits it and prunes.
// A failed run is recorded as an attempt (shown as a "Failed" row). The
// caller holds the device lock.
func (m *Manager) finishBackup(ctx context.Context, actor string, owner, dev model.Device, note string) ([]model.Backup, error) {
	id := owner.ID
	run := runOf(ctx)
	if run.Label != "" {
		note = strings.TrimSuffix(strings.TrimSpace(run.Label+"; "+note), ";")
	}
	ctx, tr := transport.WithTrace(ctx) // which transports the run used, for the audit entry
	var rep runReport
	out, version, err := m.backup(ctx, owner, dev, note, run, &rep)
	via := rep.via // the transport of the dump and its snapshot; the HTTP calls beside a dump over MQTT are listed apart
	if via == "" {
		via = tr.Via()
	}
	if err == nil {
		Record(ctx, via, rep.files) // the caller words the result from what was measured here, not from its own trace (#926)
	}
	detail := map[string]any{"files": len(out), "firmware": version, "trigger": run.Trigger, "via": via}
	if len(rep.httpSide) > 0 {
		detail["http_side"] = rep.httpSide // files MQTT could not carry: the MAC check, the file system and the files over HTTP
	}
	if rep.filesErr != "" {
		detail["files_error"] = rep.filesErr // the files archive could not be written or indexed; the run succeeded
	}
	if run.Keep {
		detail["kept"] = true
	}
	for _, b := range out {
		if b.Note != "" {
			detail["note_"+string(b.Kind)] = b.Note
		}
	}
	if m.o.Audit != nil {
		e := model.AuditEvent{Actor: actor, Action: "backup.create", Target: fmt.Sprintf("device:%d", id), Result: "ok"}
		if b, merr := json.Marshal(detail); merr == nil {
			e.Detail = string(b)
		}
		if err != nil {
			e.Result = err.Error()
		}
		m.o.Audit.Record(ctx, e)
	}
	if err != nil {
		m.recordFailure(ctx, id, run, version, dev, rep, err)
		return out, err
	}
	m.prune(ctx, id, run.Protect)
	if _, err := m.dropSettled(ctx, id); err != nil { // like the retention: logged, never a failed backup
		m.o.Log.Error("backup retention: failed attempts not removed", "component", "backup", "device", id, "err", err)
	}
	if m.o.Events != nil {
		for _, b := range out {
			m.o.Events.Publish(events.Event{Topic: events.TopicBackup, At: m.o.Clock.Now().UTC(), Payload: b})
		}
	}
	return out, nil
}

// LiveSnapshot reads the Status 1..11 snapshot of a device without storing
// anything (the "changes since the last backup" view). It takes the same
// per-device lock as Backup, so it never overlaps a backup on the
// single-threaded device web server.
func (m *Manager) LiveSnapshot(ctx context.Context, id model.DeviceID) ([]byte, error) {
	l := m.deviceLock(id)
	l.Lock()
	defer l.Unlock()
	dev, err := m.o.Devices.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	if v := dev.Identity.Variant; v == "safeboot" || v == "minimal" { // answers none of the snapshot commands (#558)
		return nil, &LimitedFirmwareError{Variant: v}
	}
	data, _, _, err := m.snapshot(ctx, tasmota.TargetFor(dev))
	return data, err
}

// recordFailure stores a failed backup with the evidence the run read (rep). A
// run cut short by shutdown is not a failure of the device and is not recorded.
func (m *Manager) recordFailure(ctx context.Context, id model.DeviceID, run Run, version string, dev model.Device, rep runReport, err error) {
	if ctx.Err() != nil {
		return
	}
	if version == "" {
		version = dev.Identity.Version
	}
	a := model.BackupAttempt{DeviceID: id, At: m.o.Clock.Now().UTC(), Trigger: run.Trigger, TriggerRef: run.Ref, Version: version, Reason: AttemptReason(err),
		HeapKB: rep.heapKB, UptimeSec: rep.uptimeSec}
	if _, aerr := m.o.Store.AddBackupAttempt(ctx, a); aerr != nil {
		m.o.Log.Warn("backup: record failed attempt", "component", "backup", "device", id, "err", aerr)
	}
}

// runReport is what a backup run tells its caller besides the rows, for the audit entry.
type runReport struct {
	filesErr string   // the files archive could not be written or indexed; the run succeeded
	via      string   // the transport of the dump and its status snapshot ("" when the run ended before the dump)
	httpSide []string // the HTTP calls made beside a dump over MQTT (files that MQTT could not carry, #924)
	files    string   // the transport of the files archive, set only once the archive is stored ("" otherwise)
	// heapKB and uptimeSec: the device's free heap and uptime read after a failed dump (evidence), 0 when not read.
	heapKB    int
	uptimeSec int64
}

// filesLost records that the files archive could not be stored. The run goes on: the archive is
// best effort, and the dump is stored already. The reason is a fixed word, never the error text.
func (m *Manager) filesLost(id model.DeviceID, warn *string, step string, err error) {
	*warn = step
	m.o.Log.Error("backup: files archive not stored", "component", "backup", "device", int64(id), "step", step, "err", err)
}

func (m *Manager) backup(ctx context.Context, owner, dev model.Device, note string, run Run, rep *runReport) ([]model.Backup, string, error) {
	id := owner.ID
	if v := dev.Identity.Variant; v == "safeboot" || v == "minimal" { // answers none of the snapshot commands (#558)
		return nil, "", &LimitedFirmwareError{Variant: v}
	}
	target := tasmota.TargetFor(dev)

	cctx, coreVia := transport.WithTrace(ctx) // the dump and its snapshot, apart from the files (filesStep has its own traces)
	defer func() { rep.via = coreVia.Via() }()
	dctx, dumpVia := transport.WithTrace(cctx) // the transport that carried the dump
	// The run's time is when the settings were read, not when its files are stored (#609).
	readAt := m.o.Clock.Now()
	dmp, err := m.o.Client.DownloadConfig(dctx, target)
	if err != nil {
		m.evidence(onDumpPath(cctx, dumpVia), target, dumpVia, err, rep)
		if errors.Is(err, mqttcmd.ErrEmptyData) {
			err = &LowMemoryError{Err: err}
		}
		return nil, "", fmt.Errorf("backup: download config: %w", err)
	}
	if len(dmp) == 0 {
		return nil, "", errEmptyDump
	}

	snap, failed, fwVersion, err := m.snapshot(onDumpPath(cctx, dumpVia), target)
	if err != nil {
		return nil, "", err
	}
	if fwVersion == "" {
		fwVersion = dev.Identity.Version
	}

	dmpNote, decoded, decoderVersion := m.decode(ctx, dmp, fwVersion)
	if note != "" {
		dmpNote = strings.TrimSpace(note + "; " + dmpNote)
		dmpNote = strings.TrimSuffix(dmpNote, ";")
	}

	// Files are best effort: the dump stays authoritative, so nothing here fails the run (only
	// shutdown does). Without an archive the reason is the last sentence of the dump note.
	overMQTT := dumpVia.Via() == "mqtt"
	var side *[]string // beside a dump over MQTT the HTTP calls of the files step are listed; after one over HTTP they are part of "via"
	if overMQTT {
		side = &rep.httpSide
	}
	fr, err := m.filesStep(ctx, dev, target, fwVersion, m.o.Clock.Now(), overMQTT, side)
	if err != nil {
		return nil, fwVersion, err
	}
	if fr.runNote != "" {
		if dmpNote != "" {
			dmpNote += "; "
		}
		dmpNote += fr.runNote
	}

	m.dirMu.Lock()
	unlock := sync.OnceFunc(m.dirMu.Unlock)
	defer unlock()
	relDir, base, err := m.resolveDir(ctx, owner)
	if err != nil {
		return nil, fwVersion, err
	}
	dir := filepath.Join(m.o.DataDir, filepath.FromSlash(relDir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fwVersion, fmt.Errorf("backup: %w", err)
	}
	taken := m.freeTimestamp(dir, base, readAt)

	files := []outFile{
		{model.BackupConfigDump, "dmp", dmp, dmpNote, ""},
		{model.BackupSnapshot, "json", snap, snapNote(failed), ""},
	}
	if decoded != nil {
		decodedNote := ""
		if OlderOnlyInBuild(decoderVersion, fwVersion) { // decode took the lenient way
			decodedNote = NoteOlderDecoder
		}
		files = append(files, outFile{model.BackupDecoded, "json", decoded, decodedNote, decoderVersion})
	}
	if fr.archive != nil {
		files = append(files, outFile{model.BackupFiles, "tar", fr.archive, fr.archiveNote, ""})
	}

	var stored []model.Backup
	for _, f := range files {
		name := fileName(taken.Format(stampLayout), base, f.kind)
		if err := m.writeAtomic(dir, name, f.data); err != nil {
			if f.kind == model.BackupFiles { // best effort: the dump is stored already
				m.filesLost(id, &rep.filesErr, "write", err)
				continue
			}
			return nil, fwVersion, m.abandonRun(ctx, id, stored, fmt.Errorf("backup: write %s: %w", f.kind, err))
		}
		sum := sha256.Sum256(f.data)
		b := model.Backup{
			DeviceID: id, DeviceName: owner.Name, DeviceMAC: owner.MAC, Kept: run.Keep, Trigger: run.Trigger, TriggerRef: run.Ref,
			Kind: f.kind, TakenAt: taken, Version: fwVersion,
			Path: path.Join(relDir, name), Size: int64(len(f.data)),
			SHA256: hex.EncodeToString(sum[:]), DecoderVersion: f.decoder, Note: f.note,
		}
		bid, err := m.o.Store.PutBackup(ctx, b)
		if err != nil {
			_ = os.Remove(filepath.Join(dir, name)) // unindexed file would never be pruned
			if f.kind == model.BackupFiles {
				m.filesLost(id, &rep.filesErr, "index", err)
				continue
			}
			return nil, fwVersion, m.abandonRun(ctx, id, stored, fmt.Errorf("backup: index %s: %w", f.kind, err))
		}
		b.ID = bid
		stored = append(stored, b)
		if f.kind == model.BackupFiles {
			rep.files = fr.via // the archive is stored: the result may name how it came
		}
		unlock() // the directory is claimed once a row points into it
	}
	return stored, fwVersion, nil
}

// abandonRun takes back the files of a run that failed on a required file and
// returns cause: a failed backup stores nothing, so a dump without its
// snapshot must not stay in the list as a restore point. A shutdown that
// cancelled the run must not stop the cleanup. A file that cannot be taken
// back is logged; cause is still what the caller reports.
func (m *Manager) abandonRun(ctx context.Context, id model.DeviceID, stored []model.Backup, cause error) error {
	if len(stored) == 0 {
		return cause
	}
	// Index rows are taken back after the first file went in, which also released dirMu.
	if err := m.removeFiles(context.WithoutCancel(ctx), stored); err != nil {
		m.o.Log.Error("backup: incomplete run could not be removed", "component", "backup", "device", int64(id), "err", err)
	}
	return cause
}

// freeTimestamp returns readAt (UTC, whole seconds), moved forward until no file of an earlier run in dir carries
// the same stamp. readAt is when the run read the device's settings: a password saved after that read is the newer
// fact, however long the snapshot and the files step took (#609).
func (m *Manager) freeTimestamp(dir, base string, readAt time.Time) time.Time {
	t := readAt.UTC().Truncate(time.Second)
	for {
		_, err := os.Stat(filepath.Join(dir, fileName(t.Format(stampLayout), base, model.BackupConfigDump)))
		if err != nil {
			return t
		}
		t = t.Add(time.Second)
	}
}

// onDumpPath pins the status snapshot of a backup run to the transport that carried its dump, so the dump and its
// snapshot never mix HTTP and MQTT: the dump goes MQTT first since #607, and HTTP only when MQTT cannot carry it,
// so a snapshot over the other transport would describe a device the dump's transport did not see. The files of the
// run take their own way (filesStep: over MQTT after a dump over MQTT where the firmware can, else over HTTP). A context that is pinned already (an update or a restore
// job) keeps its path.
func onDumpPath(ctx context.Context, dump *transport.Trace) context.Context {
	if _, pinned := transport.PathFrom(ctx); pinned {
		return ctx
	}
	if dump.Via() == "mqtt" {
		return transport.WithPath(ctx, transport.MQTT)
	}
	return transport.WithPath(ctx, transport.HTTP)
}

// evidence reads the device's free heap and uptime after a failed dump, so the failed attempt carries its own
// evidence (#887). It sends one Status 11 (never Status 0, safety rule 2), after the dump returned, over the
// transport that carried the dump, and only when the device answered the dump (dumpAnswered). A failed read
// leaves the values at 0; it is never retried.
func (m *Manager) evidence(ctx context.Context, t tasmota.Target, dump *transport.Trace, err error, rep *runReport) {
	if ctx.Err() != nil || !dumpAnswered(dump, err) {
		return
	}
	raw, cerr := m.o.Client.Command(ctx, t, "Status 11")
	if cerr != nil {
		// The error text is left out: a device error can carry its URL, and the URL the web password.
		m.o.Log.Info("backup: free heap after the failed dump not read", "component", "backup", "device", int64(t.DeviceID()))
		return
	}
	sts, perr := tasmota.ParseStatus11(raw)
	if perr != nil {
		return
	}
	rep.heapKB, rep.uptimeSec = sts.Heap, sts.UptimeSec
}

// dumpAnswered reports a failed dump that the device took part in: a file transfer over MQTT that went wrong
// after the device answered (not one that timed out), or an HTTP answer that could not be used. A dump that was
// refused before anything was sent, went to no device or got no answer is not one, and neither is a dump whose
// transport the trace does not name (refused: "none"; both: "http+mqtt").
func dumpAnswered(dump *transport.Trace, err error) bool {
	if v := dump.Via(); v != "mqtt" && v != "http" {
		return false
	}
	var blocked *transport.BackupBlockedError
	switch {
	case errors.Is(err, tasmota.ErrBadResponse): // an answer, also when it carries why MQTT could not take the backup (#997)
		return true
	case errors.As(err, &blocked), errors.Is(err, tasmota.ErrTimeout), errors.Is(err, tasmota.ErrUnreachable),
		errors.Is(err, tasmota.ErrForbiddenAddr):
		return false
	}
	return errors.Is(err, mqttcmd.ErrTransfer) || errors.Is(err, tasmota.ErrBadResponse)
}

// snapshot queries the status commands one by one. A failing command is
// recorded in place and listed in failed; context errors abort the run.
func (m *Manager) snapshot(ctx context.Context, t tasmota.Target) (data []byte, failed []string, fwVersion string, err error) {
	doc := map[string]json.RawMessage{}
	for _, c := range snapshotCommands {
		if err := ctx.Err(); err != nil {
			return nil, nil, "", err
		}
		raw, cerr := m.o.Client.Command(ctx, t, c.cmnd)
		switch {
		case c.key == "Status9" && errors.Is(cerr, tasmota.ErrCommandError):
			// StatusPTH exists only on devices with energy monitoring; the
			// others answer {"Command":"Error"} by design, so nothing is missing.
			doc[c.key] = errorValue(cerr)
		case cerr != nil:
			failed = append(failed, c.cmnd)
			doc[c.key] = errorValue(cerr)
		case !json.Valid(raw):
			failed = append(failed, c.cmnd)
			doc[c.key] = errorValue(tasmota.ErrBadResponse)
		default:
			doc[c.key] = raw
			if c.key == "Status2" {
				fwVersion = firmwareVersion(raw)
			}
		}
	}
	data, err = json.MarshalIndent(doc, "", "  ")
	return data, failed, fwVersion, err
}

func errorValue(err error) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"_error": err.Error()}) // map of strings cannot fail to encode
	return b
}

func snapNote(failed []string) string {
	if len(failed) == 0 {
		return ""
	}
	return "snapshot incomplete: " + strings.Join(failed, ", ")
}

// firmwareVersion extracts "16.0.0" from {"StatusFWR":{"Version":"16.0.0(release-tasmota)"}}.
func firmwareVersion(raw json.RawMessage) string {
	var v struct {
		StatusFWR struct {
			Version string `json:"Version"`
		} `json:"StatusFWR"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	s := v.StatusFWR.Version
	if i := strings.IndexByte(s, '('); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// decode returns the note for the dump record, the decoded JSON (nil if none)
// and the decoder version.
func (m *Manager) decode(ctx context.Context, dmp []byte, fwVersion string) (note string, decoded []byte, decoderVersion string) {
	if m.o.Decoder == nil {
		return "", nil, ""
	}
	dv, err := m.o.Decoder.Version(ctx)
	if err != nil {
		m.o.Log.Warn("decoder version unavailable", "component", "backup", "err", err)
		return NoteDecodeFailed + ": version", nil, ""
	}
	older := CheckDecoder(dv, fwVersion) != nil
	lenient, ok := m.o.Decoder.(LenientDecoder)
	if older && (!ok || !OlderOnlyInBuild(dv, fwVersion)) {
		m.o.Log.Info("decoder older than device firmware, keeping raw dump only", "component", "backup", "decoder", dv, "firmware", fwVersion)
		return NoteDecoderOutdated, nil, dv
	}
	decode := m.o.Decoder.Decode
	if older {
		decode = lenient.DecodeIgnoringWarnings
	}
	out, err := decode(ctx, dmp)
	if err != nil {
		m.o.Log.Warn("decoding failed", "component", "backup", "err", err)
		return NoteDecodeFailed, nil, dv
	}
	// fwVersion is what the device or the inventory said; the dump says itself which firmware wrote it. Without
	// decode-config's version warning this is the only check that the settings are of the decoder's release.
	if data := dataVersion(out); older && !sameRelease(dv, data) {
		m.o.Log.Info("settings newer than the decoder, keeping raw dump only", "component", "backup", "decoder", dv, "settings", data)
		return NoteDecoderOutdated, nil, dv
	}
	return "", out, dv
}

// writeAtomic writes data to dir/name with mode 0600 via temp file + rename,
// then syncs the directory: the caller indexes the file right after, and a
// row must not outlive the directory entry it points to. A file whose entry
// could not be synced is removed again, since it is never indexed. Any real
// error fails the write, unlike the firmware cache, which only warns: a cache
// is reproducible, a backup is not. A file system that cannot sync a
// directory at all (dirSyncUnsupported) is the one exception.
func (m *Manager) writeAtomic(dir, name string, data []byte) (err error) {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close() // already failing; the first error is reported
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	final := filepath.Join(dir, name)
	if err = os.Rename(tmp, final); err != nil {
		return err
	}
	if err = m.syncDirectory(dir); err != nil {
		_ = os.Remove(final) // not indexed, so nothing would ever prune it
		return err
	}
	return nil
}

// syncDirectory makes dir's entries durable through flushDir. A file system
// that cannot sync a directory (dirSyncUnsupported) is not an error: there is
// nothing to wait for, so the caller indexes as before; the limitation is
// logged once per directory. Any other error is returned.
func (m *Manager) syncDirectory(dir string) error {
	err := m.flushDir(dir)
	if err == nil || !dirSyncUnsupported(err) {
		return err
	}
	if _, seen := m.noDirSync.LoadOrStore(dir, true); !seen {
		m.o.Log.Warn("backup: directory sync not supported by this file system, backups are indexed without it",
			"component", "backup", "dir", dir, "err", err)
	}
	return nil
}

// dirSyncUnsupported reports whether err says the file system has no directory
// fsync (vboxsf, some 9p and SMB mounts answer EINVAL, ENOTSUP or ENOSYS). It
// is not a failed write, there is just nothing to wait for; EIO and the like
// still are.
func dirSyncUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) // ErrUnsupported: ENOSYS, ENOTSUP, EOPNOTSUPP
}

// prune applies the retention (Prunable) to the device's backups: the newest
// Keep runs plus every run younger than MaxAge stay, kept runs always stay and
// do not count. Runs named in protect (Run.Protect) stay this time. Failures
// are logged; they never fail the backup that triggered the pruning.
func (m *Manager) prune(ctx context.Context, id model.DeviceID, protect []time.Time) {
	all, err := m.o.Store.ListBackups(ctx, id) // newest first
	if err != nil {
		m.o.Log.Error("backup retention: list failed", "component", "backup", "device", id, "err", err)
		return
	}
	ret := m.ret.Load()
	var removed []string
	defer func() { m.removeEmptyDirs(removed...) }()
	for _, b := range Prunable(all, ret.keep, ret.maxAge, m.o.Clock.Now()) {
		if slices.ContainsFunc(protect, b.TakenAt.Equal) {
			continue
		}
		if full, ok := m.safePath(b.Path); ok {
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				m.o.Log.Error("backup retention: remove failed", "component", "backup", "device", id, "err", err)
				continue
			}
		}
		if err := m.o.Store.DeleteBackup(ctx, b.ID); err != nil {
			m.o.Log.Error("backup retention: delete failed", "component", "backup", "device", id, "err", err)
			continue
		}
		removed = append(removed, b.Path)
	}
}

// safePath resolves a stored relative path below the data directory.
func (m *Manager) safePath(rel string) (string, bool) {
	if rel == "" || path.IsAbs(rel) || path.Clean(rel) != rel || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.Join(m.o.DataDir, filepath.FromSlash(rel)), true
}

// List returns the stored backups of a device, newest first.
func (m *Manager) List(ctx context.Context, id model.DeviceID) ([]model.Backup, error) {
	return m.o.Store.ListBackups(ctx, id)
}

// Open returns the content of a stored backup after verifying its checksum.
func (m *Manager) Open(ctx context.Context, id model.BackupID) ([]byte, model.Backup, error) {
	b, err := m.o.Store.GetBackup(ctx, id)
	if err != nil {
		return nil, model.Backup{}, err
	}
	full, ok := m.safePath(b.Path)
	if !ok {
		return nil, model.Backup{}, fmt.Errorf("backup: refusing stored path %q", b.Path)
	}
	data, err := os.ReadFile(full) //nolint:gosec // full comes from safePath: relative, cleaned, below DataDir
	if errors.Is(err, os.ErrNotExist) {
		return nil, b, fmt.Errorf("%w (%s)", ErrFileMissing, b.Path)
	}
	if err != nil {
		return nil, model.Backup{}, fmt.Errorf("backup: %w", err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != b.SHA256 {
		return nil, model.Backup{}, ErrIntegrity
	}
	return data, b, nil
}
