package tasmotaver

import (
	"slices"
	"testing"
)

func mustParse(t *testing.T, s string) Version {
	t.Helper()
	v, ok := Parse(s)
	if !ok {
		t.Fatalf("Parse(%q) refused a version Tasmota or its release index uses", s)
	}
	return v
}

// TestCompare: every caller that orders firmware (the update decision, the firmware cache, the decoder check, the
// command catalogues, the file backup) asks this one order. Each row says why the order is what it is; a change
// here changes what TasmoFleet offers, sends or refuses.
func TestCompare(t *testing.T) {
	tests := []struct {
		a, b string
		want int
		why  string
	}{
		{"1", "2", -1, "fields compare as numbers"},
		{"1.2", "1.10", -1, "per field as a number, not as text: 10 > 2"},
		{"16.0.0", "15.10.0", 1, "an earlier field decides before a later one"},
		{"1.0.0.0", "1", 0, "missing fields count as 0"},
		{"16.0", "16.0.0", 0, "a release index may drop the trailing zero"},
		{"16.1", "16.0.9", 1, "16.1 is the newer release although its later field is missing"},
		{"15.1.0.2", "15.1.0", 1, "a development build (fourth field) is newer than its release"},
		{"15.1.0.10", "15.1.0.9", 1, "the fourth field is a number too"},
		{"16.0.0", "16.0.0", 0, "the same release"},
		{"16.0.0-rc1", "16.0.0", -1, "a pre-release comes before its release"},
		{"16.0.0", "16.0.0-rc1", 1, "the release comes after its pre-release, whichever side it is on"},
		{"16.0.0-rc1", "15.9.9", 1, "the numbers decide before the suffix"},
		{"16.0.0-rc1", "16.0.0-rc2", -1, "two pre-releases of one release compare by their suffix"},
		{"16.0.0-rc1", "16.0.0-rc1", 0, "the same pre-release"},
		{"16.0.0-rc10", "16.0.0-rc2", -1, "suffixes compare as text, the order upstream tags carry; no rc numbering logic"},
		{"v16.0.0", "16.0.0", 0, "the leading v of a release tag is no part of the version"},
		{"16.0.0(release-tasmota)", "16.0.0", 0, "Status 2 appends the image name; it is no part of the version"},
		{"16.0.0(release-solo1)single-core", "16.0.0", 0, "Status 2 of a single-core ESP32 build appends the core marker after the image name"},
		{"16.0.0.3(85cff52-tasmota)", "16.0.0.3", 0, "a development build carries a commit in its image name"},
		{"16.0.0-rc1(release-tasmota)", "16.0.0", -1, "a suffix stays a suffix in front of an image name"},
	}
	for _, tt := range tests {
		a, b := mustParse(t, tt.a), mustParse(t, tt.b)
		if got := Compare(a, b); got != tt.want {
			t.Errorf("Compare(%q, %q) = %d, want %d: %s", tt.a, tt.b, got, tt.want, tt.why)
		}
	}
}

// TestParseRefuses: a version that does not read must never be guessed into one; each caller decides what an
// unreadable version means for it (fwselect refuses, the file backup says "not supported"). A parser that refuses
// everything would pass the table, so the plain release must read first.
func TestParseRefuses(t *testing.T) {
	mustParse(t, "16.0.0")
	for _, tt := range []struct{ in, why string }{
		{"", "no field at all"},
		{"v", "a v without a version"},
		{"16..0", "an empty field"},
		{"16.0.", "a trailing dot leaves an empty field"},
		{".16", "a leading dot leaves an empty field"},
		{"99999999999999999999.0", "a field that does not fit an int cannot be compared"},
		{"1.+1", "a sign is no digit"},
		{"1.-1", "a negative field is no field"},
		{" 16.0.0", "spaces are the caller's to trim"},
		{"16.x", "a letter is no digit"},
		{"16.0.0rc1", "a suffix needs its dash"},
		{"V16.0.0", "only a lower-case v"},
		{"vv16.0.0", "only one v"},
		{"16.0.0-", "an empty suffix"},
		{"16.0.0(release", "an image name that is not closed"},
		{"16.0.0()", "an empty image name"},
		{"16.0.0(a(b)", "an image name inside an image name"},
		{"16.0.0(release-tasmota)x", "after the image name only Status 2's core marker may follow"},
		{"16.0.0(release-tasmota)single-core2", "the core marker is exact"},
	} {
		if v, ok := Parse(tt.in); ok {
			t.Errorf("Parse(%q) = %v, want refused: %s", tt.in, v.Fields(), tt.why)
		}
	}
}

// TestParts: the callers read the parts with their own policy: tasmotacmd needs the fields and refuses a
// suffix, the file backup counts at most four fields.
func TestParts(t *testing.T) {
	for _, tt := range []struct {
		in     string
		fields []int
		suffix string
	}{
		{"7", []int{7}, ""},
		{"v16.0.0.3", []int{16, 0, 0, 3}, ""},
		{"016.0.0", []int{16, 0, 0}, ""},
		{"16.0.0(release-tasmota)", []int{16, 0, 0}, ""},
		{"16.0.0-rc1(release-tasmota)", []int{16, 0, 0}, "rc1"},
		{"16.0.0-rc-1", []int{16, 0, 0}, "rc-1"},
	} {
		v := mustParse(t, tt.in)
		if !slices.Equal(v.Fields(), tt.fields) || v.Suffix() != tt.suffix {
			t.Errorf("Parse(%q) = %v %q, want %v %q", tt.in, v.Fields(), v.Suffix(), tt.fields, tt.suffix)
		}
	}
	// Fields hands out a copy: a caller that changes it must not change the version.
	v := mustParse(t, "16.0.0")
	v.Fields()[0] = 1
	if got := v.Fields(); got[0] != 16 {
		t.Errorf("Fields after a change of the copy = %v, want 16.0.0", got)
	}
	// The zero Version is what a caller gets for unreadable input: no fields, ordered as 0.
	if (Version{}).Fields() != nil || Compare(Version{}, mustParse(t, "0.0.0")) != 0 {
		t.Error("the zero Version is not the empty version 0")
	}
}

// TestTruncate: the file backup reads at most four fields, so a fifth one must not decide; the suffix stays.
func TestTruncate(t *testing.T) {
	for _, tt := range []struct {
		in     string
		n      int
		fields []int
		suffix string
	}{
		{"14.6.0.1.9", 4, []int{14, 6, 0, 1}, ""},
		{"16.0.0.1-rc1", 3, []int{16, 0, 0}, "rc1"},
		{"16.0", 4, []int{16, 0}, ""},
	} {
		v := mustParse(t, tt.in).Truncate(tt.n)
		if !slices.Equal(v.Fields(), tt.fields) || v.Suffix() != tt.suffix {
			t.Errorf("Parse(%q).Truncate(%d) = %v %q, want %v %q", tt.in, tt.n, v.Fields(), v.Suffix(), tt.fields, tt.suffix)
		}
	}
}
