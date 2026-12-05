package builderd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
)

// versionHeader is where a Tasmota tree keeps its version (TASMOTA_VERSION).
const versionHeader = "tasmota/include/tasmota_version.h"

// maxVersionHeader bounds the header read; upstream's is about 1 KiB.
const maxVersionHeader = 64 << 10

// versionLine is the assignment, as upstream writes it: `const uint32_t TASMOTA_VERSION = 0x10000001;`. It is
// anchored on the line start and the assignment, so neither the include guard nor a comment can match.
var versionLine = regexp.MustCompile(`(?m)^[ \t]*const[ \t]+uint32_t[ \t]+TASMOTA_VERSION[ \t]*=[ \t]*0x([0-9A-Fa-f]{8})[ \t]*;`)

// treeVersion reads the version a firmware built from the tree at root reports. Only development builds read it:
// a release build's version is its tag. The errors are fixed texts that carry no header content.
func treeVersion(root string) (string, error) {
	r, err := os.OpenRoot(root) // the header and the directories on its way must stay inside the tree
	if err != nil {
		return "", errors.New("the tree cannot be opened")
	}
	defer func() { _ = r.Close() }() // read-only: a failed close loses nothing
	st, err := r.Lstat(versionHeader)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxVersionHeader {
		return "", errors.New("the version header is missing, not a regular file or too large")
	}
	f, err := r.Open(versionHeader)
	if err != nil {
		return "", errors.New("the version header cannot be opened")
	}
	defer func() { _ = f.Close() }() // read-only: a failed close loses nothing
	data, err := io.ReadAll(io.LimitReader(f, maxVersionHeader+1))
	if err != nil || len(data) > maxVersionHeader {
		return "", errors.New("the version header cannot be read")
	}
	m := versionLine.FindAllSubmatch(data, 2)
	if len(m) != 1 {
		return "", errors.New("the version header has no single TASMOTA_VERSION")
	}
	v, err := strconv.ParseUint(string(m[0][1]), 16, 32)
	if err != nil {
		return "", errors.New("the version header has no single TASMOTA_VERSION")
	}
	return decodeVersion(uint32(v)), nil
}

// decodeVersion prints TASMOTA_VERSION as the firmware does (tasmota/tasmota.ino:693-695 on the development branch):
// major.minor.patch from the three high bytes, and the low byte as a fourth field only when it is not 0.
func decodeVersion(v uint32) string {
	s := fmt.Sprintf("%d.%d.%d", v>>24&0xff, v>>16&0xff, v>>8&0xff)
	if v&0xff != 0 {
		s += fmt.Sprintf(".%d", v&0xff)
	}
	return s
}
