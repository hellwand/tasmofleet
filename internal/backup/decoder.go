package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmotaver"
)

const (
	defaultDecodeTimeout = 20 * time.Second
	maxDecodeOutput      = 8 << 20
	maxStderrInError     = 160
)

var versionRe = regexp.MustCompile(`v?(\d+(?:\.\d+)+)`)

// ExecDecoder runs the decode-config binary as a separate process (it is
// LGPL-3.0 software and never linked). The child gets an empty environment
// except TMPDIR and PATH, a private working directory, a hard timeout, and
// is killed together with everything it spawned (PyInstaller one-file builds
// run the payload in a child process).
type ExecDecoder struct {
	path   string
	tmpDir string
	// Timeout bounds every invocation; zero means 20 s.
	Timeout time.Duration

	mu      sync.Mutex
	version string
}

var (
	_ Decoder        = (*ExecDecoder)(nil)
	_ LenientDecoder = (*ExecDecoder)(nil)
)

// LenientDecoder is a Decoder that can also decode settings newer than it knows. The result may be wrong where the
// layout changed, so it is asked only when OlderOnlyInBuild holds and its copies carry NoteOlderDecoder
// (DecodedByOlder).
type LenientDecoder interface {
	DecodeIgnoringWarnings(ctx context.Context, dmp []byte) ([]byte, error)
}

// errLenientDecode is the one error of a failed lenient run. It quotes nothing: the first line of stderr can be a
// warning about the dump's content.
var errLenientDecode = errors.New("backup: the decoder failed or printed a warning while decoding newer settings")

// NewExecDecoder returns a decoder for the binary at path. tmpDir must exist;
// it receives the temporary .dmp files (mode 0600, removed after each call)
// and is the child's TMPDIR, so PyInstaller extracts inside the data volume.
func NewExecDecoder(path, tmpDir string) *ExecDecoder {
	return &ExecDecoder{path: path, tmpDir: tmpDir}
}

// Version runs "decode-config --version" and parses "decode-config v16.0.0.0 [...]".
// A successful result is cached.
func (d *ExecDecoder) Version(ctx context.Context) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.version != "" {
		return d.version, nil
	}
	out, err := d.run(ctx, "--version")
	if err != nil {
		return "", err
	}
	m := versionRe.FindSubmatch(out)
	if m == nil {
		return "", errors.New("backup: cannot parse decoder version")
	}
	d.version = string(m[1])
	return d.version, nil
}

// Decode writes dmp to a private temporary file and returns the decoded JSON.
func (d *ExecDecoder) Decode(ctx context.Context, dmp []byte) ([]byte, error) {
	return d.decode(ctx, dmp, false)
}

// DecodeIgnoringWarnings is Decode for a dump newer than the decoder: decode-config then needs --ignore-warnings.
//
// Any stderr output fails the run. The flag does more than accept a newer version: no warning ends the run any more
// and the exit code is 0 whatever happened, so a dump with a wrong CRC decodes into plausible JSON (measured
// with v16.0.0). decode-config writes every message to stderr, and the newer version is the one warning it does not
// print under the flag, so a run that only had to ignore the version prints nothing at all. Naming the warnings that
// are fatal instead would miss the next one.
func (d *ExecDecoder) DecodeIgnoringWarnings(ctx context.Context, dmp []byte) ([]byte, error) {
	return d.decode(ctx, dmp, true)
}

func (d *ExecDecoder) decode(ctx context.Context, dmp []byte, lenient bool) ([]byte, error) {
	f, err := os.CreateTemp(d.tmpDir, "decode-*.dmp") // mode 0600
	if err != nil {
		return nil, fmt.Errorf("backup: decoder temp file: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }() // best effort; the file only ever holds the dump
	if _, err := f.Write(dmp); err != nil {
		_ = f.Close() // the write error is the one worth reporting
		return nil, fmt.Errorf("backup: decoder temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("backup: decoder temp file: %w", err)
	}
	args := []string{"--source", f.Name(), "--output-format", "json"}
	if lenient {
		args = append(args, "--ignore-warnings")
	}
	out, quiet, err := d.exec(ctx, args...)
	stopped := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if lenient && !stopped && (err != nil || !quiet) {
		return nil, errLenientDecode
	}
	if err != nil {
		return nil, err
	}
	if !json.Valid(out) {
		return nil, errors.New("backup: decoder produced no valid JSON")
	}
	return stripHostInfo(out)
}

// stripHostInfo removes header.env from decode-config output: it describes
// the machine that ran the decoder (platform, kernel, Python version), not
// the device, and would leak host details into backups and make every diff
// noisy after a host update. All other content is kept unchanged.
func stripHostInfo(out []byte) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(out, &top); err != nil {
		return nil, fmt.Errorf("backup: decoder output is not a JSON object: %w", err)
	}
	raw, ok := top["header"]
	if !ok {
		return out, nil
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw, &header); err != nil {
		return out, nil //nolint:nilerr // a non-object header carries no env to strip
	}
	if _, ok := header["env"]; !ok {
		return out, nil
	}
	delete(header, "env")
	h, err := json.Marshal(header)
	if err != nil {
		return nil, fmt.Errorf("backup: re-encode decoder header: %w", err)
	}
	top["header"] = h
	return json.MarshalIndent(top, "", "  ")
}

func (d *ExecDecoder) run(ctx context.Context, args ...string) ([]byte, error) {
	out, _, err := d.exec(ctx, args...)
	return out, err
}

// exec returns the child's stdout and whether it wrote nothing to stderr.
func (d *ExecDecoder) exec(ctx context.Context, args ...string) (out []byte, quiet bool, err error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = defaultDecodeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var stdout, stderr limitedBuffer
	stdout.max, stderr.max = maxDecodeOutput, 4096
	cmd := exec.CommandContext(ctx, d.path, args...) //nolint:gosec // path is operator configuration, arguments are fixed
	cmd.Env = []string{"TMPDIR=" + d.tmpDir, "PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.Dir = d.tmpDir
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, false, fmt.Errorf("backup: decoder: %w", ctx.Err())
		}
		return nil, false, fmt.Errorf("backup: decoder failed: %w: %s", err, firstLine(stderr.String(), maxStderrInError))
	}
	if stdout.overflow {
		return nil, false, errors.New("backup: decoder output too large")
	}
	return stdout.Bytes(), stderr.Len() == 0 && !stderr.overflow, nil // a write over the limit leaves the buffer empty
}

// limitedBuffer caps what a child may write. It must not embed bytes.Buffer: that
// type's ReadFrom is promoted, and io.Copy (used by os/exec for Stdout/Stderr)
// prefers ReadFrom over Write, so the cap would never run (#1406).
type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		b.overflow = true
		return len(p), nil // keep draining so the child does not block
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }
func (b *limitedBuffer) Len() int       { return b.buf.Len() }

var _ io.Writer = (*limitedBuffer)(nil)

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// CompareVersions compares dotted numeric versions ("16.0.0", "16.0.0.0",
// "15.1.0.2") with the one Tasmota order (tasmotaver); missing components count
// as 0 and a non-numeric tail such as "(release-tasmota)" is ignored. It returns
// -1, 0 or 1, and ok false when a or b holds no version the order can read (no
// dotted number, or a field too large for an int): such a version has no place in
// the order, so the caller decides, never as if it were the oldest (#1054).
func CompareVersions(a, b string) (c int, ok bool) {
	va, okA := parseVersion(a)
	vb, okB := parseVersion(b)
	return tasmotaver.Compare(va, vb), okA && okB
}

// parseVersion is this package's input policy: the first dotted number in v (versionRe), whatever surrounds it.
func parseVersion(v string) (tasmotaver.Version, bool) {
	return tasmotaver.Parse(versionRe.FindString(strings.TrimSpace(v)))
}

func versionParts(v string) []int {
	ver, _ := parseVersion(v) // unreadable has no parts: sameRelease then judges nothing
	return ver.Fields()
}

// CheckDecoder returns ErrDecoderOutdated when the decoder is older than the
// device firmware: decode-config would then misread new settings fields. A
// device version without any number passes (decoding is attempted, failures are
// flagged); a number that cannot be read, on either side, refuses (#1054).
func CheckDecoder(decoderVersion, deviceVersion string) error {
	if !versionRe.MatchString(deviceVersion) {
		return nil
	}
	if c, ok := CompareVersions(decoderVersion, deviceVersion); !ok || c < 0 {
		return fmt.Errorf("%w: decoder %s, device %s", ErrDecoderOutdated, decoderVersion, deviceVersion)
	}
	return nil
}

// sameRelease reports whether a and b are the same release: x.y.z or x.y.z.build with equal x.y.z. Anything shorter
// or longer is not a version this can judge, and is not the same.
func sameRelease(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	if len(pa) < 3 || len(pa) > 4 || len(pb) < 3 || len(pb) > 4 {
		return false
	}
	return slices.Equal(pa[:3], pb[:3])
}

// OlderOnlyInBuild is the one tolerance of CheckDecoder (#1334): the decoder is older than the firmware, but only in
// the fourth (build) part, for example 16.0.0.0 against the development build 16.0.0.7. Such a dump is decoded by a
// LenientDecoder; every other gap stays refused.
func OlderOnlyInBuild(decoderVersion, deviceVersion string) bool {
	c, ok := CompareVersions(decoderVersion, deviceVersion)
	return ok && c < 0 && sameRelease(decoderVersion, deviceVersion)
}

// dataVersion is the firmware version that wrote the settings, from the header decode-config puts into its output
// ("" when it is absent: decode-config leaves it out for version 0).
func dataVersion(decoded []byte) string {
	var d struct {
		Header struct {
			Data struct {
				Version struct {
					Name string `json:"name"`
				} `json:"version"`
			} `json:"data"`
		} `json:"header"`
	}
	if json.Unmarshal(decoded, &d) != nil {
		return ""
	}
	return d.Header.Data.Version.Name
}

// DecodedByOlder reports whether b is a decoded copy made by a decoder older than the firmware (NoteOlderDecoder).
// Its values may be wrong. A person may look at them; nothing that decides, writes or stores a value may read them
// as if they were exact.
func DecodedByOlder(b model.Backup) bool {
	return b.Kind == model.BackupDecoded && b.Note == NoteOlderDecoder
}
