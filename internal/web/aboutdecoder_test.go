package web

import (
	"strings"
	"testing"
)

// Why (#1777): the About page is where a person sees whether the decoder they put into the data folder is the one in
// use. A file that is ignored, or overtaken by a newer built-in one, must not look healthy.
func TestTheAboutPageSaysWhichDecoderRuns(t *testing.T) {
	for _, tc := range []struct {
		version, problem string
		own              bool
		want, state      string
	}{
		{"16.1.0.0", "", false, "decode-config 16.1.0.0 · built in", "Healthy"},
		{"16.2.0.0", "", true, "decode-config 16.2.0.0 · your own file in the data folder", "Healthy"},
		{"16.2.0.0", "the built-in version 16.3.0.0 is newer", true, "your own file in the data folder · the built-in version 16.3.0.0 is newer", "Check"},
		{"16.1.0.0", "it is not executable", false, "built in · your own file in the data folder is not used: it is not executable", "Check"},
		{"", "it is not executable", false, "no comparison · your own file in the data folder is not used: it is not executable", "Missing"},
	} {
		if c := decoderComp(tc.version, tc.own, tc.problem); !strings.HasSuffix(c.Detail, tc.want) || c.State != tc.state {
			t.Errorf("%+v, want %q, %s", c, tc.want, tc.state)
		}
	}
}
