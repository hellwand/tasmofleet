package mqttcmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// Why (#1066): a restore puts files back on the device's topic where the firmware can. What the device holds
// afterwards must be exactly the data, read back by the same protocol; a file that was there is replaced, and the
// device keeps answering (a file causes no restart).
func TestUploadFileReplacesTheFileOnTheDevice(t *testing.T) {
	t.Parallel()
	e := newSimEnv(t, simulator.DeviceSpec{MQTTPassword: upPassword, UfsMQTT: true})
	e.waitConnected(t)
	want := bytes.Repeat([]byte("print('restored')\n"), 300) // several chunks
	for _, p := range []string{"/autoexec.be", "/lib/new.be"} {
		if err := e.ch.UploadFile(t.Context(), e.dvc, upPassword, p, want); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if got, err := e.ch.DownloadFile(t.Context(), e.dvc, upPassword, p, 1<<20); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: the device holds %d bytes, %v", p, len(got), err)
		}
	}
	for _, c := range fileUpCmds(e) {
		if strings.Contains(c, upPassword) {
			t.Fatalf("the simulator's log holds the password: %q", c)
		}
	}
}

// Why (#1066): the caller decides by these errors whether HTTP may carry the files, whether the password is marked, and
// whether the old file must be read back or put back. A wrong class would send a file twice or lose one.
func TestUploadFileErrorsSayWhatHappenedToTheFile(t *testing.T) {
	t.Parallel()
	stock := newSimEnv(t, simulator.DeviceSpec{MQTTPassword: upPassword})
	stock.waitConnected(t)
	if err := stock.ch.UploadFile(t.Context(), stock.dvc, upPassword, "/a.be", []byte("x")); !errors.Is(err, ErrNoFileTransfer) {
		t.Errorf("stock firmware: %v", err)
	}
	e := newSimEnv(t, simulator.DeviceSpec{MQTTPassword: upPassword, UfsMQTT: true, FSSizeKB: 160})
	e.waitConnected(t)
	if err := e.ch.UploadFile(t.Context(), e.dvc, "wrong", "/a.be", []byte("x")); !errors.Is(err, ErrPasswordRefused) {
		t.Errorf("wrong password: %v", err)
	}
	if err := e.ch.UploadFile(t.Context(), e.dvc, upPassword, "/a.be", make([]byte, 170<<10)); !errors.Is(err, ErrNoRoom) {
		t.Errorf("a file larger than the file system: %v", err)
	}
	if err := e.ch.UploadFile(t.Context(), e.dvc, upPassword, "/nodir/a.be", []byte("x")); !errors.Is(err, ErrFileNotReplaced) {
		t.Errorf("a missing folder: %v", err)
	}
	if err := e.ch.UploadFile(t.Context(), e.dvc, upPassword, "/a.be", []byte("x")); err != nil {
		t.Errorf("the device must take the next file after every failure: %v", err)
	}
	for final, want := range map[string]error{
		`{"FileUpload":"MD5 mismatch"}`: ErrTransfer,        // the temporary file is dropped, the old one stays
		`{"FileUpload":"Failed"}`:       ErrFileNotReplaced, // the rename failed: the old one may be gone
		`{"FileUpload":"Aborted"}`:      ErrOutcomeUnknown,
		`{"Id":1,"MaxSize":861}`:        ErrOutcomeUnknown,
		"":                              ErrOutcomeUnknown, // the last answer was lost
	} {
		u := &upDevice{t: t, maxes: []int{861}, final: final}
		b := &fakeBus{}
		u.attach(b)
		err := New(b, fast()).UploadFile(t.Context(), plug(), upPassword, "/a.be", []byte("data"))
		if !errors.Is(err, want) || (strings.Contains(final, "mismatch") && (errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrFileNotReplaced))) {
			t.Errorf("final answer %q: %v, want %v", final, err, want)
		}
	}
}

// Why: the device ignores a start with Size 0, and a path it cannot take would end in another file. Nothing, the
// password included, may be published for either.
func TestUploadFileRefusesWhatTheDeviceCannotTake(t *testing.T) {
	t.Parallel()
	b := &fakeBus{}
	c := New(b, fast())
	if err := c.UploadFile(t.Context(), plug(), upPassword, "/a.be", nil); !errors.Is(err, ErrRefused) {
		t.Errorf("empty file: %v", err)
	}
	if err := c.UploadFile(t.Context(), plug(), upPassword, `/a".be`, []byte("x")); !errors.Is(err, ErrRefused) || !errors.Is(err, tasmota.ErrBadPath) {
		t.Errorf("bad path: %v", err)
	}
	d := plug()
	d.Topic = "a/#"
	if err := c.UploadFile(t.Context(), d, upPassword, "/a.be", []byte("x")); !errors.Is(err, ErrRefused) {
		t.Errorf("a topic that would reach other devices: %v", err)
	}
	if n := len(b.sent()); n != 0 {
		t.Errorf("%d messages published", n)
	}
}

// Why: Error 6 is the device's own trouble (its temporary file cannot be opened). It is the end of this transfer with the
// old file untouched, and the text must not speak of an update, which is what Error 6 means for a firmware image.
func TestUploadFileErrorSixIsATransferErrorAboutTheFile(t *testing.T) {
	t.Parallel()
	b := &fakeBus{}
	b.onPub = func(b *fakeBus, p pub) {
		if strings.Contains(p.payload, "Password") {
			b.emit(mqttbus.KindFile, p.topic, "FILEUPLOAD", `{"FileUpload":"Error 6"}`, false)
		}
	}
	err := New(b, fast()).UploadFile(t.Context(), plug(), upPassword, "/a.be", []byte("x"))
	if !errors.Is(err, ErrTransfer) || errors.Is(err, ErrOutcomeUnknown) || !strings.Contains(err.Error(), "temporary file") {
		t.Fatal(err)
	}
}

// Why: a link that dies in the middle leaves the old file (the firmware renames only after the MD5), a "Done" that is
// lost says nothing. The caller reads the file back only for the second.
func TestUploadFileCutInTheMiddleAndALostDone(t *testing.T) {
	t.Parallel()
	for kind, unknown := range map[string]bool{simulator.FaultMQTTUploadCut: false, simulator.FaultMQTTUploadLostDone: true} {
		e := newSimEnv(t, simulator.DeviceSpec{MQTTPassword: upPassword, UfsMQTT: true, Faults: []simulator.Fault{{Kind: kind, Chunks: 1}}})
		e.waitConnected(t)
		e.ch = New(e.bus, Options{Gap: 5 * time.Millisecond, ReplyWait: 300 * time.Millisecond})
		want := bytes.Repeat([]byte("x"), 3000)
		if err := e.ch.UploadFile(t.Context(), e.dvc, upPassword, "/autoexec.be", want); !errors.Is(err, ErrTransfer) && !unknown || errors.Is(err, ErrOutcomeUnknown) != unknown || err == nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if got, err := e.ch.DownloadFile(t.Context(), e.dvc, upPassword, "/autoexec.be", 1<<20); err != nil || bytes.Equal(got, want) != unknown {
			t.Errorf("%s: the device holds %d bytes, %v", kind, len(got), err)
		}
	}
}
