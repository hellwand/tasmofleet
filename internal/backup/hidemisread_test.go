package backup

import (
	"slices"
	"testing"
)

// Why (#1334, D1): the name of a setting an older decoder read does not tell whether its value is a secret, so only
// what cannot be one, or what an exact copy holds as well, is shown of that side. Two misread copies that agree prove
// nothing. The other side keeps its values: it was read exactly.
func TestHideMisreadShowsOnlyWhatCannotBeASecret(t *testing.T) {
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
		{"different numbers", Change{Path: "tele_period", Old: `300`, New: `-1.5`}, true, true, `300`, `-1.5`},
		{"a nested number", Change{Path: "mqtt.port", Old: `1883`, New: `1884`}, true, true, `1883`, `1884`},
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
