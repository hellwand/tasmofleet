package builderd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upstreamHeader is tasmota/include/tasmota_version.h as Tasmota's development branch writes it (licence comment
// left out), with the version put in.
func upstreamHeader(hex string) string {
	return "#ifndef _TASMOTA_VERSION_H_\n#define _TASMOTA_VERSION_H_\n\n#define TASMOTA_SHA_SHORT                      // Filled by Github sed\n\n" +
		"const uint32_t TASMOTA_VERSION = 0x" + hex + ";   // a comment\n\n#endif  // _TASMOTA_VERSION_H_\n"
}

func writeHeader(t *testing.T, root, content string) {
	t.Helper()
	p := filepath.Join(root, versionHeader)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Why (#898): TasmoFleet files a development image under the version the device reports once it runs it, so the
// builder decodes TASMOTA_VERSION exactly as the firmware prints it (tasmota.ino:693-695): major.minor.patch, and
// the fourth byte only when it is not 0. A wrong decode would file 16.0.0.1 as 16.0.0 (or 16.0.0.0), and the
// device would then look out of step with its own image.
func TestTreeVersionDecodesLikeTheFirmware(t *testing.T) {
	for _, tc := range []struct{ hex, want string }{
		{"10000000", "16.0.0"},
		{"10000001", "16.0.0.1"},
		{"10000007", "16.0.0.7"},
		{"0F020001", "15.2.0.1"},
		{"0e060000", "14.6.0"},
		{"0C0400FF", "12.4.0.255"},
	} {
		root := t.TempDir()
		writeHeader(t, root, upstreamHeader(tc.hex))
		got, err := treeVersion(root)
		if err != nil || got != tc.want {
			t.Errorf("0x%s: treeVersion = %q, %v; want %s", tc.hex, got, err, tc.want)
		}
	}
}

// Why (#898): a development tree is upstream's moving head; when its header changes shape the build must fail with
// a fixed text rather than guess a version, and the error must not echo header content (the tree's side of the
// build, CLAUDE.md safety rule 4 covers build output the same way). The header is read only as a regular file
// inside the tree and only up to a size a version header never reaches.
func TestTreeVersionRefusesWhatItCannotRead(t *testing.T) {
	const marker = "leak-marker"
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{"missing file", func(*testing.T, string) {}},
		{"no version line", func(t *testing.T, root string) { writeHeader(t, root, "// "+marker+"\n") }},
		{"seven hex digits", func(t *testing.T, root string) { writeHeader(t, root, upstreamHeader("1000001")+marker) }},
		{"nine hex digits", func(t *testing.T, root string) { writeHeader(t, root, upstreamHeader("100000011")+marker) }},
		{"two version lines", func(t *testing.T, root string) {
			writeHeader(t, root, upstreamHeader("10000001")+upstreamHeader("10000002")+marker)
		}},
		{"commented out", func(t *testing.T, root string) {
			writeHeader(t, root, "// const uint32_t TASMOTA_VERSION = 0x10000001; "+marker+"\n")
		}},
		{"too large", func(t *testing.T, root string) {
			writeHeader(t, root, upstreamHeader("10000001")+strings.Repeat("/"+marker+"\n", maxVersionHeader/len(marker)))
		}},
		{"directory", func(t *testing.T, root string) {
			if err := os.MkdirAll(filepath.Join(root, versionHeader), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, root string) {
			target := filepath.Join(t.TempDir(), "outside.h")
			if err := os.WriteFile(target, []byte(upstreamHeader("10000001")), 0o600); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(root, versionHeader)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory symlink out of the tree", func(t *testing.T, root string) {
			outside := t.TempDir()
			writeHeader(t, outside, upstreamHeader("10000001"))
			if err := os.Symlink(filepath.Join(outside, "tasmota"), filepath.Join(root, "tasmota")); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			got, err := treeVersion(root)
			if err == nil || got != "" {
				t.Fatalf("treeVersion = %q, %v; want an error", got, err)
			}
			if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "0x") {
				t.Fatalf("error carries header content: %v", err)
			}
		})
	}
}
