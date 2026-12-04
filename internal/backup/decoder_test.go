package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// writeScript creates an executable stand-in for decode-config. The scripts
// are local shell programs; nothing here touches the network.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "decode-config")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // test helper must create an executable
		t.Fatal(err)
	}
	return p
}

const fakeDecodeConfig = `
case "$1" in
--version) echo "decode-config v16.0.0.0 [abc123]"; exit 0;;
--source) src="$2";;
*) echo "bad args: $*" >&2; exit 2;;
esac
[ "$3" = "--output-format" ] && [ "$4" = "json" ] || { echo "bad format" >&2; exit 2; }
perm=$(stat -c %a "$src")
size=$(wc -c < "$src")
echo "{\"perm\":\"$perm\",\"size\":$size,\"home\":\"${HOME-unset}\",\"leak\":\"${TASMOFLEET_TEST_SECRET-unset}\",\"tmpdir\":\"$TMPDIR\"}"
`

func TestExecDecoderVersion(t *testing.T) {
	d := NewExecDecoder(writeScript(t, fakeDecodeConfig), t.TempDir())
	v, err := d.Version(context.Background())
	if err != nil || v != "16.0.0.0" {
		t.Fatalf("version %q, %v", v, err)
	}
}

// The dump holds Wi-Fi and MQTT passwords: the temp copy must be private,
// vanish afterwards, and the child must not inherit the server's environment
// (OIDC secrets, metrics token, ...).
func TestExecDecoderDecodeIsolation(t *testing.T) {
	t.Setenv("TASMOFLEET_TEST_SECRET", "must-not-leak")
	tmp := t.TempDir()
	d := NewExecDecoder(writeScript(t, fakeDecodeConfig), tmp)
	out, err := d.Decode(context.Background(), []byte("0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("output: %s", out)
	}
	if got["perm"] != "600" || got["size"] != float64(10) {
		t.Errorf("temp file: %v", got)
	}
	if got["leak"] != "unset" || got["home"] != "unset" {
		t.Errorf("environment leaked into the decoder: %v", got)
	}
	if got["tmpdir"] != tmp {
		t.Errorf("TMPDIR = %v, want %s", got["tmpdir"], tmp)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Errorf("temp dump left behind: %v", entries)
	}
}

func TestExecDecoderFailures(t *testing.T) {
	ctx := context.Background()
	cases := map[string]string{
		"exit code":  `echo "unsupported version 99" >&2; exit 1`,
		"not json":   `echo "this is not json"`,
		"no version": `echo hello`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			d := NewExecDecoder(writeScript(t, body), t.TempDir())
			if _, err := d.Decode(ctx, []byte("x")); err == nil {
				t.Error("Decode: want error")
			}
		})
	}
	d := NewExecDecoder(writeScript(t, `echo hello`), t.TempDir())
	if _, err := d.Version(ctx); err == nil {
		t.Error("unparsable version must be an error")
	}
	if _, err := NewExecDecoder("/nonexistent/decode-config", t.TempDir()).Decode(ctx, []byte("x")); err == nil {
		t.Error("missing binary must be an error")
	}
}

func TestExecDecoderStderrInErrorIsShort(t *testing.T) {
	d := NewExecDecoder(writeScript(t, `printf 'line one\nSECOND-LINE-SHOULD-NOT-APPEAR\n' >&2; exit 1`), t.TempDir())
	_, err := d.Decode(context.Background(), []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "line one") || strings.Contains(err.Error(), "SECOND-LINE") {
		t.Errorf("err: %v", err)
	}
}

// A hung decoder must not hang the backup run, and its children must die too
// (PyInstaller one-file builds re-exec themselves).
func TestExecDecoderTimeoutKillsProcessGroup(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child-survived")
	d := NewExecDecoder(writeScript(t, `(sleep 1; touch `+marker+`) & sleep 30`), t.TempDir())
	d.Timeout = 150 * time.Millisecond
	start := time.Now()
	if _, err := d.Decode(context.Background(), []byte("x")); err == nil {
		t.Fatal("want timeout error")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("child process survived the timeout")
	}
}

// Why (#1406): os/exec drains Stdout/Stderr with io.Copy, which calls ReadFrom when
// the writer embeds bytes.Buffer. That path skipped Write, so the size cap never
// ran. A pipe source (unlike bytes.Reader) has no WriteTo, so this is the real path.
func TestLimitedBufferCapsExecCopy(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			var b limitedBuffer
			b.max = 100
			body := `head -c 1000 /dev/zero`
			if stream == "stderr" {
				body += ` >&2`
			}
			cmd := exec.Command("sh", "-c", body)
			if stream == "stdout" {
				cmd.Stdout = &b
			} else {
				cmd.Stderr = &b
			}
			if err := cmd.Run(); err != nil {
				t.Fatal(err)
			}
			if !b.overflow || b.Len() != 0 {
				t.Fatalf("overflow=%v len=%d, want overflow with an empty buffer", b.overflow, b.Len())
			}
		})
	}
}

// Why (#1406): more than 8 MiB of valid JSON must fail Decode with the size error,
// not pass or fail a later JSON check. The stand-in writes one oversized object
// through the real ExecDecoder.exec path.
func TestExecDecoderOutputLimit(t *testing.T) {
	d := NewExecDecoder(writeScript(t, `printf '{"a":"'; head -c 9000000 </dev/zero | tr '\0' a; printf '"}'`), t.TempDir())
	_, err := d.Decode(context.Background(), []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "decoder output too large") {
		t.Errorf("err %v, want decoder output too large", err)
	}
}

// Why (#1406): a single stderr write already over the 4 KiB cap must set overflow so
// quiet is false even though Write discards the bytes (Len stays 0). Lenient decode
// is the path that reads quiet.
func TestExecDecoderStderrLimit(t *testing.T) {
	d := argsDecodeConfig(t, filepath.Join(t.TempDir(), "args"),
		`echo '{"header":{"data":{"version":{"name":"16.0.0.7"}}},"a":1}'; dd if=/dev/zero bs=8192 count=1 status=none >&2`)
	_, err := d.DecodeIgnoringWarnings(t.Context(), []byte("x"))
	if !errors.Is(err, errLenientDecode) {
		t.Errorf("err %v, want errLenientDecode (stderr overflow must make quiet false)", err)
	}
}

// limitedBuffer must not implement io.ReaderFrom, or io.Copy would skip Write again.
func TestLimitedBufferHasNoReadFrom(t *testing.T) {
	var b limitedBuffer
	if _, ok := any(&b).(io.ReaderFrom); ok {
		t.Fatal("limitedBuffer must not implement io.ReaderFrom")
	}
}

// argsDecodeConfig is a decode-config stand-in that writes its arguments to the file at logPath and then runs body.
func argsDecodeConfig(t *testing.T, logPath, body string) *ExecDecoder {
	t.Helper()
	return NewExecDecoder(writeScript(t, `case "$1" in --version) echo "decode-config v16.0.0.0"; exit 0;; esac
echo "$*" | sed 's#/[^ ]*decode-[^ ]*#SRC#' >> "`+logPath+`"
`+body), t.TempDir())
}

const newerSettings = `echo '{"header":{"data":{"version":{"name":"16.0.0.7"}}},"a":1}'`

// Why (#1334): --ignore-warnings drops decode-config's version check and its CRC check, so it must reach the program
// only for the one tolerated gap. The exact path keeps its arguments, and it still tolerates a warning on stderr:
// decode-config prints them for dumps that decode well.
func TestIgnoreWarningsIsPassedOnlyToTheLenientRun(t *testing.T) {
	log := filepath.Join(t.TempDir(), "args")
	d := argsDecodeConfig(t, log, newerSettings+`; case "$*" in *--ignore-warnings*) ;; *) echo "WARNING 12: harmless" >&2;; esac`)
	if _, err := d.Decode(t.Context(), []byte("x")); err != nil {
		t.Errorf("the exact run got stricter: %v", err)
	}
	if _, err := d.DecodeIgnoringWarnings(t.Context(), []byte("x")); err != nil {
		t.Error(err)
	}
	got, err := os.ReadFile(log)
	if want := "--source SRC --output-format json\n--source SRC --output-format json --ignore-warnings\n"; err != nil || string(got) != want {
		t.Errorf("arguments %q (%v), want %q", got, err, want)
	}
}

// Why (#1334): under --ignore-warnings decode-config exits 0 and prints JSON for a dump with a wrong CRC or size; the
// message on stderr is the only sign. Any output there fails the run, one that does not fit the buffer included. The
// error is one fixed sentence: a warning can quote the dump, which holds the Wi-Fi and MQTT passwords, and it goes to
// the log.
func TestALenientRunFailsOnAnyMessageAndQuotesNone(t *testing.T) {
	for name, body := range map[string]string{
		"a warning with a good exit code": newerSettings + `; echo "WARNING 5: s3cret" >&2`,
		"a blank line":                    newerSettings + `; echo "" >&2`,
		"more than the stderr buffer":     newerSettings + `; dd if=/dev/zero bs=8192 count=1 status=none >&2`,
		"an error exit":                   `echo "s3cret" >&2; exit 5`,
		"a silent error exit":             newerSettings + `; exit 5`,
		"no JSON":                         `echo s3cret`,
		"not an object":                   `echo '["s3cret"]'`,
	} {
		t.Run(name, func(t *testing.T) {
			d := argsDecodeConfig(t, filepath.Join(t.TempDir(), "args"), body)
			out, err := d.DecodeIgnoringWarnings(t.Context(), []byte("x"))
			if err == nil || out != nil {
				t.Fatalf("out %q err %v, want an error and no copy", out, err)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Errorf("the error quotes the program: %v", err)
			}
		})
	}
}

// Why: a hung lenient run is reported as the timeout it is; "printed a warning" would send the person to the dump.
func TestALenientRunThatHangsIsATimeout(t *testing.T) {
	d := argsDecodeConfig(t, filepath.Join(t.TempDir(), "args"), `echo "s3cret" >&2; exec sleep 30`)
	d.Timeout = 150 * time.Millisecond
	_, err := d.DecodeIgnoringWarnings(t.Context(), []byte("x"))
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("err %v, want the timeout", err)
	}
}

// Why (#1334): the tolerance is one fixed rule. Tasmota's layout grows between releases, and within a release the
// development builds are the only ones a decoder release cannot know yet: only the fourth part may differ, the
// decoder must be the older one, and a version that is not x.y.z or x.y.z.build decides nothing.
func TestOnlyTheBuildPartIsTolerated(t *testing.T) {
	for _, c := range []struct {
		decoder, firmware string
		lenient, refused  bool // both false: decoded as ever
	}{
		{"16.0.0", "16.0.0.7", true, false},
		{"16.0.0.0", "16.0.0.7", true, false},
		{"16.0.0.6", "16.0.0.7(nosch lvgl)", true, false},
		{"v16.0.0.0", "16.0.0.7", true, false},
		{"16.0.0.0", "16.0.1", false, true},
		{"16.0.0.9", "16.0.1.0", false, true},
		{"16.0.0.0", "16.1.0", false, true},
		{"15.2.0", "16.0.0", false, true},
		{"15.2.0.7", "16.2.0.8", false, true},
		{"16.0", "16.0.0.7", false, true},
		{"16.0.0", "16.0.0.0.1", false, true},
		{"", "16.0.0.7", false, true},
		{"16.0.0.0", "16.0.0", false, false},
		{"16.0.0.7", "16.0.0.7", false, false},
		{"16.0.0.8", "16.0.0.7", false, false},
		{"16.1.0", "16.0.0.7", false, false},
		{"16.0.0.0", "", false, false},
	} {
		if got := OlderOnlyInBuild(c.decoder, c.firmware); got != c.lenient {
			t.Errorf("decoder %q, firmware %q: lenient %v, want %v", c.decoder, c.firmware, got, c.lenient)
		}
		if got := CheckDecoder(c.decoder, c.firmware) != nil; got != (c.lenient || c.refused) {
			t.Errorf("decoder %q, firmware %q: older %v, want %v", c.decoder, c.firmware, got, c.lenient || c.refused)
		}
	}
}

// Why (#1054): a version that holds a number the order cannot read (a field too large for an int) has no place in
// it. Taken as the oldest version, or cut to its readable fields, it let an outdated decoder pass: decoder 17.0.0.5
// against firmware 17.0.0.<overflow> decoded strictly and unmarked, where the readable 17.0.0.6 is refused or
// marked. A decoder must never misread settings because the version was unreadable, so such a gap is refused and
// never tolerated; only a version without any number (nothing to check against) still passes.
func TestCheckDecoderRefusesAnUnreadableVersion(t *testing.T) {
	const big = "99999999999999999999" // one more digit than an int64 holds
	for _, c := range []struct {
		decoder, firmware string
		refused           bool
	}{
		{"17.0.0.5", "17.0.0." + big, true},
		{"17.0.5", "17.0." + big + ".0", true},
		{"17.0.0", big + ".0.0(tasmota)", true},
		{"17.0." + big + ".0", "17.0.0", true}, // the decoder's own version unreadable
		{"17.0.0", "unknown", false},           // no number at all: nothing to check
	} {
		err := CheckDecoder(c.decoder, c.firmware)
		if got := errors.Is(err, ErrDecoderOutdated); got != c.refused {
			t.Errorf("decoder %q, firmware %q: %v, want refused %v", c.decoder, c.firmware, err, c.refused)
		}
		if OlderOnlyInBuild(c.decoder, c.firmware) {
			t.Errorf("decoder %q, firmware %q: tolerated as a build-part gap", c.decoder, c.firmware)
		}
	}
}

// Why (#1334): a lenient copy is marked on its own row, so that every reader of decoded copies can pass it over, and
// only there: the dump is what a restore uses and is as good as ever. The firmware version of a run can come from the
// inventory, so the settings themselves must say they are of the decoder's release; decode-config leaves the version
// out when it is 0, and then nothing is known. Each case is one full backup with a stand-in for decode-config 16.0.0.0.
func TestABackupNewerOnlyInTheBuildPartIsDecodedAndMarked(t *testing.T) {
	settings := func(v string) string {
		if v == "" {
			return `echo '{"header":{"data":{}},"a":1}'`
		}
		return `echo '{"header":{"data":{"version":{"name":"` + v + `"}}},"a":1}'`
	}
	for _, c := range []struct {
		name, firmware, body string
		runs                 int // how often the program decodes
		dumpNote             string
		decoded, older       bool
	}{
		{"a development build", "16.0.0.7", settings("16.0.0.7"), 1, "", true, true},
		{"settings of an earlier build", "16.0.0.7", settings("16.0.0"), 1, "", true, true},
		{"settings of the next release", "16.0.0.7", settings("16.0.1.2"), 1, NoteDecoderOutdated, false, false},
		{"settings without a version", "16.0.0.7", settings(""), 1, NoteDecoderOutdated, false, false},
		{"an unreadable header", "16.0.0.7", `echo '{"header":"x"}'`, 1, NoteDecoderOutdated, false, false},
		{"a warning", "16.0.0.7", settings("16.0.0.7") + `; echo "WARNING 5: Data CRC32 error" >&2`, 1, NoteDecodeFailed, false, false},
		{"the next release", "16.0.1", settings("16.0.1"), 0, NoteDecoderOutdated, false, false},
		{"the same version", "16.0.0", settings("16.0.0"), 1, "", true, false},
		// #1054: a build part too large to read is no version the decoder is known to cover: raw dump only
		{"an unreadable build part", "16.0.0.99999999999999999999", settings("16.0.0.7"), 0, NoteDecoderOutdated, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "args")
			e := newEnv(t, func(o *Options) { o.Decoder = argsDecodeConfig(t, log, c.body) })
			e.dev.extra = map[string]string{"Status 2": `{"StatusFWR":{"Version":"` + c.firmware + `(tasmota)"}}`}
			got, err := e.m.Backup(t.Context(), "t", 7)
			if err != nil {
				t.Fatal(err)
			}
			if args, _ := os.ReadFile(log); strings.Count(string(args), "\n") != c.runs {
				t.Errorf("decoded %q, want %d runs", args, c.runs)
			}
			if got[0].Kind != model.BackupConfigDump || got[0].Note != c.dumpNote {
				t.Errorf("dump note %q, want %q", got[0].Note, c.dumpNote)
			}
			i := slices.IndexFunc(got, func(b model.Backup) bool { return b.Kind == model.BackupDecoded })
			if (i >= 0) != c.decoded {
				t.Fatalf("decoded copy stored: %v, want %v: %+v", i >= 0, c.decoded, got)
			}
			if i >= 0 && (DecodedByOlder(got[i]) != c.older || got[i].DecoderVersion != "16.0.0.0" || (got[i].Note != "") != c.older) {
				t.Errorf("decoded copy %+v, want the mark: %v", got[i], c.older)
			}
			for _, b := range got {
				if b.Kind != model.BackupDecoded && DecodedByOlder(b) {
					t.Errorf("the mark is on the %s", b.Kind)
				}
			}
		})
	}
}
