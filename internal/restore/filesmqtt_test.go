package restore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// type8FS is the Router of a device on its topic with its file calls over MQTT (#1066). The files are the simulator's,
// reached past the HTTP watch, so requests() holds only what the restore sent over HTTP.
type type8FS struct {
	*topicFS
	e        *flowEnv
	stock    bool                                     // built without USE_UFILESYS_MQTT: Error 3
	listErr  error                                    // every listing fails with it
	dlErr    error                                    // every file read fails with it
	upload   func(p string, data []byte, n int) error // instead of the n-th upload; nil lets it pass
	offline  func() bool                              // the device does not answer listings for now
	lists    int
	deadline func(time.Time) // of an upload
	reads    []string
	writes   []string
}

func (f *type8FS) MQTTListFiles(ctx context.Context, _ model.Device, dir string) ([]tasmota.FileEntry, error) {
	f.lists++
	if f.offline != nil && f.offline() {
		return nil, tasmota.ErrUnreachable
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.e.cl.fs.ListFiles(ctx, f.e.target(), dir)
}

func (f *type8FS) MQTTDownloadFile(ctx context.Context, _ model.Device, p string, max int64) ([]byte, error) {
	f.reads = append(f.reads, p)
	switch {
	case f.stock:
		return nil, fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, mqttcmd.ErrNoFileTransfer)
	case f.dlErr != nil:
		return nil, f.dlErr
	}
	b, err := f.e.cl.fs.DownloadFile(ctx, f.e.target(), p, max)
	if errors.Is(err, tasmota.ErrFileNotFound) {
		return nil, fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, mqttcmd.ErrFileUnavailable)
	}
	return b, err
}

func (f *type8FS) MQTTUploadFile(ctx context.Context, _ model.Device, p string, data []byte) error {
	f.writes = append(f.writes, p)
	if d, ok := ctx.Deadline(); ok && f.deadline != nil {
		f.deadline(d)
	}
	if f.upload != nil {
		if err := f.upload(p, data, len(f.writes)); err != nil {
			return err
		}
	}
	return f.e.cl.fs.UploadFile(ctx, f.e.target(), p, data)
}

func type8Flow(t *testing.T) (*flowEnv, *type8FS, model.Backup) {
	t.Helper()
	e, a := filesFlow(t)
	m := e.mqttManager(t, &fakeUploader{e: e, apply: true}, transport.MQTT)
	f := &type8FS{topicFS: watchTopicFS(t, e, m, ufsPass), e: e}
	m.o.MQTTFiles = f
	return e, f, a
}

// Why (#1066): a device that is reachable only through the broker used to get its settings back but not its files. One
// whose firmware takes files over MQTT gets both, without a single HTTP request in the run, and the result says how
// the files travelled.
func TestARestoreOverMQTTWritesTheFilesWithoutHTTP(t *testing.T) {
	t.Parallel()
	e, f, a := type8Flow(t)
	e.httpDown.Store(true)
	f.gated = true
	as, err := e.m.Assess(t.Context(), a.ID)
	if err != nil || !as.Files.Restores() || !as.Files.OverMQTT || as.Files.NoHTTP != whyFilesNoHTTP {
		t.Fatalf("confirmation page: %+v, %v", as.Files, err)
	}
	done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
	if done.State != store.RestoreDone || !strings.Contains(done.Detail, "3 files written (3 flash writes) over MQTT") {
		t.Fatalf("job: %+v", done)
	}
	for p, want := range backupFiles {
		if got := e.devFile(t, p); got != want {
			t.Errorf("%s holds %q", p, got)
		}
	}
	if got := f.requests(); len(got) != 0 {
		t.Errorf("asked over HTTP: %v", got)
	}
	if !FilesWritten(done.Detail) || !progressOf(t, e, done.ID).OverMQTT {
		t.Error("the page would not say that the files were written over MQTT")
	}
	assertNoSecret(t, e, done)
}

// Why (#1066): stock firmware says Error 3 once, before anything was sent; its files go over HTTP as before, or stay out
// with the reason when HTTP cannot be used. The settings are restored either way.
func TestAStockFirmwareIsAskedOnceAndGetsItsFilesOverHTTP(t *testing.T) {
	t.Parallel()
	for name, httpWorks := range map[string]bool{"HTTP answers": true, "HTTP known to fail": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, f, a := type8Flow(t)
			f.stock, f.gated = true, !httpWorks
			done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
			want, uploads := "3 files written (3 flash writes) over HTTP", 3
			if !httpWorks {
				want, uploads = "Files not restored: "+whyFilesNoHTTP, 0
			}
			if done.State != store.RestoreDone || !strings.Contains(done.Detail, want) || len(e.cl.uploads()) != uploads {
				t.Fatalf("job %+v, uploads %v", done, e.cl.uploads())
			}
			if len(f.reads) != 1 || len(f.writes) != 0 {
				t.Errorf("over MQTT: reads %v, writes %v, want one question", f.reads, f.writes)
			}
		})
	}
}

// Why (#1066): FileUpload Type 8 writes to a mounted SD card, not to the flash the files came from.
func TestAnSDCardKeepsTheFilesOnHTTP(t *testing.T) {
	t.Parallel()
	e, f, a := type8Flow(t)
	f.sd = true
	done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
	if done.State != store.RestoreDone || len(e.cl.uploads()) != 3 || len(f.reads)+len(f.writes) != 0 {
		t.Fatalf("job %+v, HTTP uploads %v, over MQTT %v %v", done, e.cl.uploads(), f.reads, f.writes)
	}
}

// Why (#1066, T2): a transfer that began over MQTT never moves to HTTP, or a file could be written twice by two ways. The
// firmware swaps a file in only after the MD5 matched, so a failure before that must say that the old file is
// untouched, and nothing is put back; after an unclear end the device is read, not guessed.
func TestAFailedUploadOverMQTTNeverMovesToHTTPAndKeepsTheOldFile(t *testing.T) {
	t.Parallel()
	mismatch := fmt.Errorf("%w: the device computed another MD5 than we sent", mqttcmd.ErrTransfer)
	notStored := fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, mqttcmd.ErrFileNotReplaced)
	for _, tc := range []struct {
		name   string
		upload func(e *flowEnv) func(string, []byte, int) error
		done   bool
		detail string
		writes int
		holds  string // what /autoexec.be holds afterwards
	}{
		{"MD5 mismatch", func(*flowEnv) func(string, []byte, int) error {
			return func(string, []byte, int) error { return mismatch }
		}, false, "autoexec.be was not written, the file on the device is untouched", 1, "drifted /autoexec.be"},
		{"the last answer was lost, the file is there", func(e *flowEnv) func(string, []byte, int) error {
			return func(p string, d []byte, n int) error {
				if n > 1 {
					return nil
				}
				if err := e.cl.fs.UploadFile(context.Background(), e.target(), p, d); err != nil {
					return err
				}
				return mqttcmd.ErrOutcomeUnknown
			}
		}, true, "3 files written (3 flash writes) over MQTT", 3, backupFiles["/autoexec.be"]},
		{"not stored, the old file is still there", func(*flowEnv) func(string, []byte, int) error {
			return func(string, []byte, int) error { return notStored }
		}, false, "autoexec.be was not written, the file on the device is untouched: ", 1, "drifted /autoexec.be"},
		{"not stored, the old file is gone", func(e *flowEnv) func(string, []byte, int) error {
			return func(p string, _ []byte, n int) error {
				if n > 1 {
					return nil // the put-back
				}
				if err := e.cl.fs.UploadFile(context.Background(), e.target(), p, []byte("half")); err != nil {
					return err
				}
				return notStored
			}
		}, false, "autoexec.be was put back as it was", 2, "drifted /autoexec.be"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f, a := type8Flow(t)
			f.upload = tc.upload(e)
			done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
			if (done.State == store.RestoreDone) != tc.done || !strings.Contains(done.Detail, tc.detail) || len(f.writes) != tc.writes {
				t.Fatalf("job %+v after writes %v, want %q", done, f.writes, tc.detail)
			}
			if got := e.devFile(t, "/autoexec.be"); got != tc.holds {
				t.Errorf("/autoexec.be holds %q, want %q", got, tc.holds)
			}
			if got := e.cl.uploads(); len(got) != 0 {
				t.Errorf("uploaded over HTTP: %v", got)
			}
		})
	}
}

// Why (#1066): a password the device refuses, or a device that does not answer the start, ends the restore with nothing
// changed. HTTP is not tried: the transfer was started.
func TestAStartedTransferThatFailsEndsTheRestoreUnchanged(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{mqttcmd.ErrPasswordRefused, fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, tasmota.ErrTimeout)} {
		e, f, a := type8Flow(t)
		f.dlErr = cause
		done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
		if done.State != store.RestoreFailed || !strings.HasPrefix(done.Detail, failFilesNone) || len(f.writes) != 0 {
			t.Errorf("%v: job %+v, writes %v", cause, done, f.writes)
		}
		if got := e.cl.uploads(); len(got) != 0 || slices.Contains(e.cmdLog(), "UPLOAD") {
			t.Errorf("%v: uploads %v, settings sent: %v", cause, got, e.cmdLog())
		}
	}
}

// Why: the firmware makes no folders and takes no empty file. Both are known before anything is sent, so such a file is
// skipped with its reason like a missing folder over HTTP, and the other files and the settings are still restored.
func TestWhatFileUploadCannotCarryIsSkippedWithTheReason(t *testing.T) {
	t.Parallel()
	e, f, _ := type8Flow(t)
	fs := &mqttFiles{c: f, read: map[string][]byte{}, clock: clock.Real{}}
	for p, want := range map[string]error{"/nodir/a.be": tasmota.ErrFolderNotFound, "/tlskey/a.be": tasmota.ErrNotAFolder} {
		if err := fs.UploadFile(t.Context(), e.target(), p, []byte("x")); !errors.Is(err, want) || !errors.Is(err, tasmota.ErrNotSent) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := fs.UploadFile(t.Context(), e.target(), "/a.be", nil); !errors.Is(err, errEmptyOverMQTT) || !errors.Is(err, tasmota.ErrNotSent) {
		t.Errorf("empty file: %v", err)
	}
	if len(f.writes) != 0 {
		t.Errorf("sent %v", f.writes)
	}
}

// Why: a file the backup holds empty cannot go over MQTT. It alone is left as it is, counted as skipped and its
// reason is on the page; the other files and the settings still go back.
func TestAnEmptyFileStaysAsItIsInARestoreOverMQTT(t *testing.T) {
	t.Parallel()
	e := newFlowSpec(t, "16.0.0", esp32Decoder{}, simulator.DeviceSpec{Profile: simulator.ProfileESP32, Files: fsFiles(map[string]string{"/a.be": "a", "/empty.txt": ""})})
	a := e.dumpBackup(t, e.dumpA)
	e.sim.SetConfigDump(e.dumpB)
	e.setDevFile(t, "/a.be", "drifted")
	e.setDevFile(t, "/empty.txt", "drifted")
	m := e.mqttManager(t, &fakeUploader{e: e, apply: true}, transport.MQTT)
	f := &type8FS{topicFS: watchTopicFS(t, e, m, ufsPass), e: e}
	m.o.MQTTFiles = f
	done := e.finish(t, e.startFiles(t, a.ID, 2).ID)
	if done.State != store.RestoreDone || done.Verified || !strings.Contains(done.Detail, "1 file written (1 flash write) over MQTT, 1 skipped") ||
		!strings.Contains(done.Detail, "1 file not written, still as before on the device: ") {
		t.Fatalf("job %+v", done)
	}
	if i := slices.IndexFunc(progressOf(t, e, done.ID).Files, func(f FileProgress) bool { return f.Path == "/empty.txt" && f.Why == whyEmpty }); i < 0 {
		t.Errorf("the page has no reason: %+v", progressOf(t, e, done.ID).Files)
	}
	if e.devFile(t, "/a.be") != "a" || e.devFile(t, "/empty.txt") != "drifted" || !slices.Equal(f.writes, []string{"/a.be"}) {
		t.Errorf("a.be %q, empty.txt %q, sent %v", e.devFile(t, "/a.be"), e.devFile(t, "/empty.txt"), f.writes)
	}
}

// Why: before a file is overwritten its content is read, and "there is no such file" means nothing has to be kept. So
// a listing that failed, a folder of that name and a file too large to keep must each be told apart from a missing
// file, or the old content would be lost without a word.
func TestAFileThatCannotBeReadOverMQTTIsNeverTakenForAMissingOne(t *testing.T) {
	t.Parallel()
	e, f, _ := type8Flow(t)
	fs := &mqttFiles{c: f, read: map[string][]byte{}, clock: clock.Real{}}
	for p, want := range map[string]error{"/none": tasmota.ErrFileNotFound, "/lib": tasmota.ErrNotAFile, "/autoexec.be": tasmota.ErrFileTooLarge} {
		if _, err := fs.DownloadFile(t.Context(), e.target(), p, 3); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", p, err, want)
		}
	}
	f.listErr = tasmota.ErrTimeout
	if _, err := fs.DownloadFile(t.Context(), e.target(), "/none", 3); !errors.Is(err, tasmota.ErrTimeout) || errors.Is(err, tasmota.ErrFileNotFound) {
		t.Errorf("unanswered listing: %v", err)
	}
	if err := fs.UploadFile(t.Context(), e.target(), "/lib/a.be", []byte("x")); !errors.Is(err, tasmota.ErrNotSent) || !errors.Is(err, tasmota.ErrTimeout) || len(f.writes) != 0 {
		t.Errorf("upload after an unanswered listing: %v, sent %v", err, f.writes)
	}
}

// Why: whatever makes HTTP unusable must leave the files out with a reason instead of failing the restore of the
// settings, which go over MQTT: a client without file access, a host that does not answer the identity question, and
// one that answers it but not the file system question.
func TestAnUnusableHTTPOnlyLeavesTheFilesOut(t *testing.T) {
	t.Parallel()
	bare := &Manager{o: Options{Client: struct{ tasmota.Client }{}}}
	if why := bare.noFilesOverHTTP(t.Context(), tasmota.Target{}, filesVia{}); !strings.Contains(why, "no file access") {
		t.Errorf("a client without file access: %q", why)
	}
	for name, set := range map[string]func(e *flowEnv){
		"no answer to the identity question":    func(e *flowEnv) { e.httpDown.Store(true) },
		"no answer to the file system question": func(e *flowEnv) { e.cl.fsInfoErr = tasmota.ErrTimeout },
	} {
		e, a := filesFlow(t)
		m := e.mqttManager(t, &fakeUploader{e: e, apply: true}, transport.MQTT)
		watchTopicFS(t, e, m, ufsSilent)
		set(e)
		if as, err := m.Assess(t.Context(), a.ID); err != nil || as.Files.Why != whyFilesNoHTTP {
			t.Errorf("%s: %+v, %v", name, as.Files, err)
		}
	}
}

// Why (review of #1066): a lost last answer mostly means a lost connection. The device is asked again until it is back, and
// what it says then counts. When it stays away nothing is known about the file: no "FILE LOST", and the old content is
// not written over what may be the complete new file.
func TestADeviceThatDropsOffAfterTheUploadIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"it comes back": true, "it stays away": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, f, a := type8Flow(t)
			e.m.o.RebootTimeout = 500 * time.Millisecond
			at := -1
			f.offline = func() bool { return at >= 0 && (!back || f.lists < at+4) }
			f.upload = func(p string, d []byte, n int) error {
				if n > 1 {
					return nil
				}
				if err := e.cl.fs.UploadFile(context.Background(), e.target(), p, d); err != nil {
					return err
				}
				at = f.lists
				return mqttcmd.ErrOutcomeUnknown
			}
			done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
			if back {
				if done.State != store.RestoreDone || !strings.Contains(done.Detail, "3 files written (3 flash writes)") {
					t.Fatalf("job %+v", done)
				}
				return
			}
			if done.State != store.RestoreFailed || !strings.Contains(done.Detail, "what the device holds now is not known") || strings.Contains(done.Detail, "LOST") {
				t.Fatalf("job %+v", done)
			}
			if len(f.writes) != 1 || len(progressOf(t, e, done.ID).Lost) != 0 {
				t.Errorf("writes %v, lost %v", f.writes, progressOf(t, e, done.ID).Lost)
			}
		})
	}
}

// Why (review of #1066): "FILE LOST" must be true. A put-back the device confirmed but whose check got no answer is
// said as that; one that failed while the file is known to be broken is a loss.
func TestAPutBackOverMQTTSaysOnlyWhatIsKnown(t *testing.T) {
	t.Parallel()
	notStored := fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, mqttcmd.ErrFileNotReplaced)
	for name, lost := range map[string]bool{"the check gets no answer": false, "the put-back is refused": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, f, a := type8Flow(t)
			e.m.o.RebootTimeout = 100 * time.Millisecond
			away := false
			f.offline = func() bool { return away }
			f.upload = func(p string, _ []byte, n int) error {
				if n > 1 {
					if lost {
						return mqttcmd.ErrTransfer
					}
					away = true
					return nil
				}
				if err := e.cl.fs.UploadFile(context.Background(), e.target(), p, []byte("half")); err != nil {
					return err
				}
				return notStored
			}
			done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
			if done.State != store.RestoreFailed || strings.Contains(done.Detail, "FILE LOST") != lost || strings.Contains(done.Detail, "was sent back, but") == lost {
				t.Fatalf("job %+v", done)
			}
		})
	}
}

// Why (review of #1066): over MQTT the new file is written next to the old one, so a nearly full device refuses it before
// anything is touched. Ending the restore there would fail every try the same way and keep the settings back too.
func TestAFileWithoutRoomIsLeftAndTheRestoreGoesOn(t *testing.T) {
	t.Parallel()
	e, f, a := type8Flow(t)
	f.upload = func(p string, _ []byte, _ int) error {
		if p == "/autoexec.be" {
			return fmt.Errorf("%w: %w", mqttcmd.ErrTransfer, mqttcmd.ErrNoRoom)
		}
		return nil
	}
	done := e.finish(t, e.startFiles(t, a.ID, 3).ID)
	if done.State != store.RestoreDone || done.Verified || !strings.Contains(done.Detail, "1 file not written, still as before on the device: ") || e.devFile(t, "/autoexec.be") != "drifted /autoexec.be" {
		t.Fatalf("job %+v", done)
	}
}

// Why (review of #1066): the forward upload of 1 MiB may take half an hour on a slow device. A put-back with the two
// minutes of HTTP would be cut off after the old file is already gone.
func TestTheLimitOfAPutBackGrowsWithTheFile(t *testing.T) {
	t.Parallel()
	if got := transferLimit(int(backup.MaxFileBytes)); got < 20*time.Minute {
		t.Errorf("1 MiB gets %v", got)
	}
	if got := transferLimit(100); got != putBackTimeout {
		t.Errorf("a small file gets %v", got)
	}
}

// Why: a file that is missing after a confirmed upload is an answer, not a reason to ask on.
func TestAMissingFileIsAnAnswer(t *testing.T) {
	t.Parallel()
	e, f, _ := type8Flow(t)
	fs := &mqttFiles{c: f, read: map[string][]byte{}, clock: clock.Real{}, poll: time.Hour, settle: time.Hour}
	if _, err := sizeOnDevice(t.Context(), fs, e.target(), "/none"); !errors.Is(err, tasmota.ErrFileNotFound) {
		t.Errorf("missing file: %v", err)
	}
}

// Why (review of #1066): the restore is cancelled only when TasmoFleet stops, and MQTT is gone with it. Asking on for the
// whole wait would hold the shutdown until the container is killed, without the job's own words.
func TestStoppingTasmoFleetEndsTheWaitForADeviceThatIsAway(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]error{"after the lost answer": mqttcmd.ErrOutcomeUnknown, "before the size check": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, f, a := type8Flow(t)
			e.m.o.RebootTimeout = time.Hour
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			e.m.o.Context = ctx
			away := false
			f.offline = func() bool {
				if away {
					stop()
				}
				return away
			}
			f.upload = func(p string, d []byte, _ int) error {
				away = true
				if status == nil {
					return nil
				}
				return status
			}
			e.startFiles(t, a.ID, 3)
			ended := make(chan struct{})
			go func() { e.m.Wait(); close(ended) }()
			select {
			case <-ended:
			case <-time.After(20 * time.Second):
				t.Fatal("the restore still waits for the device")
			}
		})
	}
}

// Why (review of #1066): the put-back gets the time its size needs, which a limit made for HTTP cut off, and it waits for
// a device that is away for a moment: there is only one.
func TestThePutBackWaitsForTheDeviceAndHasTheTimeItNeeds(t *testing.T) {
	t.Parallel()
	e, f, _ := type8Flow(t)
	old := make([]byte, 30<<10) // fits the simulated file system
	fs := &mqttFiles{c: f, read: map[string][]byte{}, clock: clock.Real{}, poll: time.Millisecond, settle: time.Minute}
	f.offline = func() bool { return f.lists < 4 }
	var left time.Duration
	f.deadline = func(d time.Time) { left = time.Until(d) }
	pr := e.m.track(99, FilesPlan{})
	if got := e.m.putBack(t.Context(), fs, e.target(), pr, "/autoexec.be", old, true); !strings.Contains(got, "was put back as it was") {
		t.Fatal(got)
	}
	if left < transferLimit(len(old)) {
		t.Errorf("the upload had %v left, it needs %v", left, transferLimit(len(old)))
	}
}
