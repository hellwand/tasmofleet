package restore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// The files of a restore over MQTT (#1066): a firmware built with USE_UFILESYS_MQTT takes them with FileUpload Type 8
// on its topic, as a backup reads them there (#924). Every other firmware gets them over HTTP.

// fileAccess is what the files step does with the device's file system: tasmota.FileSystem over HTTP, mqttFiles over
// MQTT. The errors mean the same on both (tasmota.ErrNotSent: the file on the device is untouched).
type fileAccess interface {
	ListFiles(ctx context.Context, t tasmota.Target, dir string) ([]tasmota.FileEntry, error)
	DownloadFile(ctx context.Context, t tasmota.Target, path string, max int64) ([]byte, error)
	UploadFile(ctx context.Context, t tasmota.Target, path string, data []byte) error
}

// MQTTFiles are the Router's file calls over MQTT (transport.Router). They never move to HTTP.
type MQTTFiles interface {
	MQTTListFiles(ctx context.Context, d model.Device, dir string) ([]tasmota.FileEntry, error)
	MQTTDownloadFile(ctx context.Context, d model.Device, path string, max int64) ([]byte, error)
	MQTTUploadFile(ctx context.Context, d model.Device, path string, data []byte) error
}

// errEmptyOverMQTT: the device ignores a FileUpload start with Size 0.
var errEmptyOverMQTT = errors.New("restore: an empty file cannot be sent over MQTT")

// errContentUnknown: nobody could say what became of a file, mostly because the device dropped off. Claiming a loss, or
// writing the old file over what may be the complete new one, would be a guess.
var errContentUnknown = errors.New("it could not be read back, so what the device holds now is not known")

// mqttFiles is the file system of dev on its topic. dev is the device as the restore read it: the router refuses a
// call once the device's MQTT settings differ from it.
type mqttFiles struct {
	c   MQTTFiles
	dev model.Device
	// read is the file DownloadFile last returned, by path; no entry: the device had no such file. UploadFile needs it
	// to say after an unclear end whether the old file is still there.
	read map[string][]byte
	// After an upload a device that does not answer is asked again every poll for up to settle: a lost answer mostly
	// means a lost connection, and it is back within seconds.
	clock        clock.Clock
	poll, settle time.Duration
	// stop ends the asking: the restore was cancelled, which means TasmoFleet stops, and MQTT stops with it.
	stop <-chan struct{}
}

// askAgain runs ask, at least once, until it gets an answer about the file; errContentUnknown when settle has passed or
// the restore was stopped without one.
func (f *mqttFiles) askAgain(ask func() error) error {
	for until := f.clock.Now().Add(f.settle); ; {
		err := ask()
		if err == nil || errors.Is(err, tasmota.ErrFileNotFound) || errors.Is(err, tasmota.ErrNotAFile) || errors.Is(err, tasmota.ErrFileTooLarge) {
			return err
		}
		if !f.clock.Now().Before(until) {
			return errContentUnknown
		}
		select {
		case <-f.stop:
			return errContentUnknown
		case <-f.clock.After(f.poll):
		}
	}
}

// transferLimit bounds the transfer of a file of n bytes that must not be cut short, on either transport: over MQTT a
// slow device takes up to a second for a chunk (mqttcmd.UploadFile), so 1 MiB takes minutes.
func transferLimit(n int) time.Duration {
	return putBackTimeout + time.Duration(n/600)*time.Second
}

// takesFiles asks whether the firmware moves files over MQTT, before anything is written: it reads one of the files with
// a limit of one byte, so at most a header comes back. Not the upload itself, because a stock firmware checks the size
// against its OTA space before the type and may answer "no room" there instead of Error 3. false without an error: the
// firmware has no file transfer (Error 3), or the router published nothing (transport.ErrFilesNotOverMQTT); the
// files may go over HTTP. Any other failure is an error: a transfer that was started never moves to HTTP.
func (f *mqttFiles) takesFiles(ctx context.Context, p string) (bool, error) {
	_, err := f.c.MQTTDownloadFile(ctx, f.dev, p, 1)
	switch {
	case err == nil, errors.Is(err, tasmota.ErrFileTooLarge), errors.Is(err, mqttcmd.ErrFileUnavailable):
		return true, nil // it opened the file, or looked for it
	case errors.Is(err, mqttcmd.ErrNoFileTransfer), errors.Is(err, transport.ErrFilesNotOverMQTT):
		return false, nil
	}
	return false, err
}

func (f *mqttFiles) ListFiles(ctx context.Context, _ tasmota.Target, dir string) ([]tasmota.FileEntry, error) {
	return f.c.MQTTListFiles(ctx, f.dev, dir)
}

// DownloadFile looks the file up in its folder first: the firmware's Error 2 does not say whether a file is missing or
// the device had no memory to read it, and a file that is there must never be taken for a missing one.
func (f *mqttFiles) DownloadFile(ctx context.Context, _ tasmota.Target, p string, max int64) ([]byte, error) {
	e, ok, err := f.entry(ctx, p)
	clear(f.read)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, tasmota.ErrFileNotFound
	case e.Dir:
		return nil, tasmota.ErrNotAFile
	case e.Size > max:
		return nil, tasmota.ErrFileTooLarge
	}
	b, err := f.c.MQTTDownloadFile(ctx, f.dev, p, max)
	if err == nil {
		f.read[p] = b
	}
	return b, err
}

// UploadFile writes one file. The firmware puts it in place only after the MD5 matched, so an upload that failed before
// that left the old file as it was: tasmota.ErrNotSent. When the end is unclear (the last answer was lost, or the
// device could not store the file) the file is read back; the upload is never repeated here.
func (f *mqttFiles) UploadFile(ctx context.Context, t tasmota.Target, p string, data []byte) error {
	untouched := func(err error) error { return fmt.Errorf("%w: %w", tasmota.ErrNotSent, err) }
	if len(data) == 0 {
		return untouched(errEmptyOverMQTT)
	}
	if dir := path.Dir(p); dir != "/" { // the firmware makes no folders: it would say "Failed" after the whole transfer
		switch e, ok, err := f.entry(ctx, dir); {
		case err != nil:
			return untouched(err)
		case !ok:
			return untouched(tasmota.ErrFolderNotFound)
		case !e.Dir:
			return untouched(tasmota.ErrNotAFolder)
		}
	}
	old, hadOld := f.read[p]
	err := f.c.MQTTUploadFile(ctx, f.dev, p, data)
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, mqttcmd.ErrOutcomeUnknown) && !errors.Is(err, mqttcmd.ErrFileNotReplaced):
		return untouched(err)
	}
	unclear := errors.New("the device did not confirm that it stored the file")
	if errors.Is(err, mqttcmd.ErrFileNotReplaced) {
		unclear = errors.New("the device could not store the file")
	}
	// Also after a cancelled restore: the caller must know whether the old file has to be put back.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), f.settle+transferLimit(max(len(data), len(old))))
	defer cancel()
	var now []byte
	rerr := f.askAgain(func() (err error) {
		now, err = f.DownloadFile(rctx, t, p, backup.MaxFileBytes)
		return err
	})
	switch {
	case errors.Is(rerr, errContentUnknown):
		return rerr
	case rerr == nil && bytes.Equal(now, data):
		return nil
	case rerr == nil && hadOld && bytes.Equal(now, old), errors.Is(rerr, tasmota.ErrFileNotFound) && !hadOld:
		return untouched(unclear)
	}
	return unclear
}

// entry looks up p in the listing of its folder.
func (f *mqttFiles) entry(ctx context.Context, p string) (e tasmota.FileEntry, ok bool, err error) {
	dir, name := path.Split(p)
	if dir != "/" {
		dir = strings.TrimSuffix(dir, "/")
	}
	list, err := f.ListFiles(ctx, tasmota.Target{}, dir)
	if err != nil && !errors.Is(err, tasmota.ErrNamesSkipped) {
		return tasmota.FileEntry{}, false, err
	}
	for _, e := range list {
		if e.Name == name {
			return e, true, nil
		}
	}
	return tasmota.FileEntry{}, false, nil
}
