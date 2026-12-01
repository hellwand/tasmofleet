package backup

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1334, D1): the name of a setting an older decoder read does not tell whether its value is a secret, and a
// number can be one (or bytes of one), so only what an exact copy holds as well is shown of that side. Two misread copies that agree prove
// nothing. The other side keeps its values: it was read exactly.
func TestHideMisreadShowsOnlyWhatAnExactCopyHolds(t *testing.T) {
	const x = "value not shown (older decoder)"
	for _, tc := range []struct {
		name               string
		in                 Change
		oldOlder, newOlder bool
		old, new           string
	}{
		{"exact pair", Change{Path: "hostname", Old: `"a"`, New: `"b"`}, false, false, `"a"`, `"b"`},
		{"only the old side is misread", Change{Path: "hostname", Old: `"a"`, New: `"b"`}, true, false, x, `"b"`},
		{"only the new side is misread", Change{Path: "hostname", Old: `"a"`, New: `"b"`}, false, true, `"a"`, x},
		{"new side equals the exact one", Change{Path: "hostname", Old: `"a"`, New: `"a"`, Same: true}, false, true, `"a"`, `"a"`},
		{"old side equals the exact one", Change{Path: "hostname", Old: `"a"`, New: `"a"`, Same: true}, true, false, `"a"`, `"a"`},
		{"an equal array element is confirmed too", Change{Path: "state_text[2]", Old: `"a"`, New: `"a"`, Same: true}, false, true, `"a"`, `"a"`},
		{"two misread copies that agree", Change{Path: "hostname", Old: `"a"`, New: `"a"`, Same: true}, true, true, x, x},
		{"different numbers", Change{Path: "tele_period", Old: `300`, New: `-1.5`}, true, true, x, x},
		{"a nested number", Change{Path: "mqtt.port", Old: `1883`, New: `1884`}, true, true, x, x},
		{"a number against an exact one", Change{Path: "tele_period", Old: `300`, New: `10`}, false, true, `300`, x},
		{"a number that an exact copy holds", Change{Path: "tele_period", Old: `300`, New: `300`, Same: true}, true, false, `300`, `300`},
		{"two misread numbers that agree", Change{Path: "tele_period", Old: `300`, New: `300`, Same: true}, true, true, x, x},
		{"a boolean", Change{Path: "flag", Old: `true`, New: `false`}, true, true, x, x},
		{"a number in an array", Change{Path: "bytes[0]", Old: `65`, New: `66`}, true, true, x, x},
		{"a number below an array", Change{Path: "timer[0].time", Old: `65`, New: `66`}, true, true, x, x},
		{"hex text", Change{Path: "flag", Old: `"0x41"`, New: `"0x42"`}, true, true, x, x},
		{"digits in a text", Change{Path: "hostname", Old: `"1234"`, New: `"5678"`}, true, true, x, x},
		{"neither text nor number", Change{Path: "flag", Old: `null`, New: `true`}, true, true, x, x},
		{"containers", Change{Path: "rules", Old: `[]`, New: `{}`}, true, true, x, x},
		{"the header is no exception", Change{Path: "header.data.version.id", Old: `"a"`, New: `"b"`}, true, true, x, x},
		{"absent before", Change{Path: "hostname", New: `"b"`}, true, true, "", x},
		{"absent after", Change{Path: "hostname", Old: `"a"`}, true, true, x, ""},
		{"an empty text is a text", Change{Path: "hostname", Old: `""`, New: `"b"`}, true, true, x, x},
		{"a secret row has no values", Change{Path: "mqtt_pwd", Secret: true}, true, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := []Change{tc.in}
			got := HideMisread(in, tc.oldOlder, tc.newOlder)
			want := tc.in // what the row says besides its values stays
			want.Old, want.New = tc.old, tc.new
			if !slices.Equal(got, []Change{want}) {
				t.Errorf("got %+v, want %+v", got, want)
			}
			if in[0] != tc.in {
				t.Errorf("the input changed to %+v", in[0])
			}
		})
	}
}

// misreadPair is two documents that hold the same secret in each way the comparison knows one by: the name, the shape
// of the value, and a body; and one under a harmless name that only the second, misread one has.
const (
	misreadExact = `{"mqtt_pwd":"FAKE-name-Zq8r","friendlyname":"http://u:FAKE-shape-Zq8r@h","rules":["FAKE-body-Zq8r"],"hostname":"plug"}`
	misreadCopy  = `{"mqtt_pwd":"FAKE-name-Zq8r","friendlyname":"http://u:FAKE-shape-Zq8r@h","rules":["FAKE-body-Zq8r"],"hostname":"FAKE-shift-Zq8r"}`
)

// Why (#1334, D1 to D4): "an exact copy holds the same value" makes a value no less of a secret. The normal masks come
// first: an identical secret is printed on neither side, and an identical body is the admins' only.
func TestAnIdenticalSecretIsNotShownBecauseTheExactCopyHoldsIt(t *testing.T) {
	changes, err := Compare([]byte(misreadExact), []byte(misreadCopy))
	if err != nil {
		t.Fatal(err)
	}
	admin := HideMisread(changes, false, true)
	for _, leak := range []string{"FAKE-name", "FAKE-shape", "FAKE-shift"} {
		if strings.Contains(fmt.Sprint(admin), leak) {
			t.Errorf("an admin sees %s: %+v", leak, admin)
		}
	}
	if !strings.Contains(fmt.Sprint(admin), "FAKE-body") {
		t.Error("the confirmed body is hidden from admins too, so the operator's check below shows nothing")
	}
	if op := fmt.Sprint(HideBodies(admin)); strings.Contains(op, "Zq8r") {
		t.Errorf("an operator sees a secret: %s", op)
	}
}

// Why (#1334): the masks run one after another, and none of them may bring back what another took away. They only
// remove, so every order ends without a value.
func TestNoOrderOfTheMasksRestoresAMisreadValue(t *testing.T) {
	changes, err := Compare([]byte(misreadExact), []byte(misreadCopy))
	if err != nil {
		t.Fatal(err)
	}
	misread := func(in []Change) []Change { return HideMisread(in, true, true) }
	for name, masks := range map[string][]func([]Change) []Change{
		"compare page": {misread, HideBodies},
		"preview":      {FilterVolatile, misread},
		"bodies first": {HideBodies, misread},
		"filter last":  {misread, HideBodies, FilterVolatile},
	} {
		out := changes
		for _, mask := range masks {
			out = mask(out)
		}
		if strings.Contains(fmt.Sprint(out), "Zq8r") {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

// Why (#1334): a fixed text that followed the value (its length, its type, whether it equals the other side) would tell
// something about a secret. What stays on such a row is what the comparison says anyway: changed or not, and absent.
func TestTheMaskedTextTellsNothingAboutTheValue(t *testing.T) {
	for _, v := range []string{`"a"`, `"a much longer FAKE value"`, `""`, `0`, `-17.25`, `true`, `null`, `[]`} {
		for _, other := range []string{v, `"other"`} {
			got := HideMisread([]Change{{Path: "hostname", Old: v, New: other, Same: v == other}}, true, true)[0]
			if want := (Change{Path: "hostname", Old: misreadText, New: misreadText, Same: v == other}); got != want {
				t.Errorf("%s against %s: %+v, want %+v", v, other, got, want)
			}
		}
	}
}

// Why (#1334): the path is always shown. It is made of the decoder's own names and indexes, so a text that looks like a
// document, or like a path, must stay one value.
func TestATextOfACopyNeverBecomesAPath(t *testing.T) {
	doc := []byte(`{"state_text":["{\"Zq8r\":1}","[\"Zq8r\"]","Zq8r.Zq8r[0]"],"rules":["Backlog Zq8r 1; Rule1 ON Zq8r#x DO Zq8r ENDON"]}`)
	changes, err := Compare([]byte(`{"gone":1}`), doc)
	if err != nil || len(changes) != 5 {
		t.Fatalf("%d rows, %v", len(changes), err)
	}
	for _, c := range changes {
		if strings.Contains(c.Path, "Zq8r") {
			t.Errorf("the path %q holds a value", c.Path)
		}
	}
}

// Why (#1334): the mark is about what a decoder read. A dump or another file of the run is the device's own bytes, so
// the same note on its row must not make it a misread copy.
func TestOnlyADecodedRowIsMarkedAsMisread(t *testing.T) {
	for kind, want := range map[model.BackupKind]bool{model.BackupDecoded: true, model.BackupConfigDump: false, model.BackupSnapshot: false, model.BackupFiles: false} {
		if got := DecodedByOlder(model.Backup{Kind: kind, Note: NoteOlderDecoder}); got != want {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
}
