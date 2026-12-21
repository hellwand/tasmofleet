package app

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/config"
)

// Why (#1777): a person puts a newer decode-config into the data folder so that backups of a new Tasmota version can be
// read before TasmoFleet ships it. It must really be the one in use; a file that cannot run must never cost the
// decoded backups the built-in one can make; and the About page must be able to say which one runs and what is wrong.
func TestADecoderInTheDataFolderReplacesTheBuiltInOne(t *testing.T) {
	script := func(version string) string { return "#!/bin/sh\necho 'decode-config v" + version + " [test]'\n" }
	for _, tc := range []struct {
		name             string
		own              string // content; "" = no file, "dir" = a folder
		mode             os.FileMode
		builtIn          string // version; "" = none
		off              bool
		version, problem string
		used             bool // the own file is the one in use
	}{
		{name: "no file", builtIn: "16.1.0.0", version: "16.1.0.0"},
		{name: "a newer file", own: script("16.2.0.0"), mode: 0o755, builtIn: "16.1.0.0", version: "16.2.0.0", used: true},
		{name: "a file and no built-in one", own: script("16.2.0.0"), mode: 0o755, version: "16.2.0.0", used: true},
		{name: "a file a later release overtook", own: script("16.2.0.0"), mode: 0o755, builtIn: "16.10.0.0", version: "16.2.0.0", used: true, problem: "16.10.0.0 is newer"},
		{name: "not executable", own: script("16.2.0.0"), mode: 0o644, builtIn: "16.1.0.0", version: "16.1.0.0", problem: "not executable"},
		{name: "not a program for this machine", own: "\x7fELFnot really", mode: 0o755, builtIn: "16.1.0.0", version: "16.1.0.0", problem: "does not run here"},
		{name: "a program that is no decoder", own: "#!/bin/sh\necho hello\n", mode: 0o755, builtIn: "16.1.0.0", version: "16.1.0.0", problem: "does not run here"},
		{name: "a bad file and no built-in one", own: script("16.2.0.0"), mode: 0o644, problem: "not executable"},
		{name: "a folder", own: "dir", builtIn: "16.1.0.0", version: "16.1.0.0", problem: "not a file"},
		{name: "decoding is turned off", own: script("16.2.0.0"), mode: 0o755, off: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, bin := t.TempDir(), filepath.Join(t.TempDir(), "decode-config")
			write := func(p, body string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(p, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			switch own := filepath.Join(data, "decode-config"); tc.own {
			case "":
			case "dir":
				if err := os.Mkdir(own, 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				write(own, tc.own, tc.mode)
			}
			if tc.builtIn != "" {
				write(bin, script(tc.builtIn), 0o755)
			}
			if tc.off {
				bin = ""
			}
			var logs bytes.Buffer
			a := &runtime{cfg: config.Config{DataDir: data, DecoderPath: bin}, log: slog.New(slog.NewTextHandler(&logs, nil))}
			if err := a.setupDecoder(t.Context()); err != nil {
				t.Fatal(err)
			}
			if a.decoder != tc.version || a.decoderOwn != tc.used || (a.dec != nil) != (tc.version != "") {
				t.Fatalf("version %q, own %v, decoder %v", a.decoder, a.decoderOwn, a.dec)
			}
			if (a.decoderProblem == "") != (tc.problem == "") || !strings.Contains(a.decoderProblem, tc.problem) {
				t.Errorf("problem %q, want %q", a.decoderProblem, tc.problem)
			}
			if tc.problem != "" && !strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("no warning in the log: %s", logs.String())
			}
		})
	}
}

// Why (#1777): what setupDecoder found is only worth something on the About page; without the wiring the page would call
// a person's own file "built in" and hide why it is not used.
func TestTheDecoderFindingsReachTheUI(t *testing.T) {
	a := &runtime{svc: &Services{}, decoder: "16.2.0.0", decoderOwn: true, decoderProblem: "why"}
	if d := a.webDeps(nil); d.DecoderVersion != "16.2.0.0" || !d.DecoderOwn || d.DecoderProblem != "why" {
		t.Errorf("version %q, own %v, problem %q", d.DecoderVersion, d.DecoderOwn, d.DecoderProblem)
	}
}
