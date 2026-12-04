// Package tasmotaver is the one grammar and order of Tasmota firmware versions (#1054). It is pure: callers keep
// their own policy for input that does not parse (fwselect refuses it, the file backup counts it as unsupported,
// the firmware cache orders it as 0) and for how many fields they accept.
package tasmotaver

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// coreMarker is what Status 2 of a single-core ESP32 build appends after the image name
// ("16.0.0(release-solo1)single-core", Tasmota's GetCodeCores).
const coreMarker = "single-core"

// Version is a parsed firmware version. The zero Version has no fields and orders as 0. A Version is immutable:
// nothing writes to its fields after Parse, and Fields hands out a copy, so values may share them.
type Version struct {
	fields []int
	suffix string
}

// Parse reads one or more dot-separated decimal fields (each must fit an int), with an optional leading v, an
// optional -suffix ("16.0.0-rc1") and an optional (image name) as Status 2 appends it, which is dropped; only the
// core marker may follow the image name. Spaces are not trimmed. Anything else does not parse.
func Parse(s string) (Version, bool) {
	head, tail, tagged := strings.Cut(s, "(")
	if tagged {
		tag, after, closed := strings.Cut(tail, ")")
		if !closed || tag == "" || strings.Contains(tag, "(") || (after != "" && after != coreMarker) {
			return Version{}, false
		}
	}
	head = strings.TrimPrefix(head, "v")
	nums, suffix, hasSuffix := strings.Cut(head, "-")
	if hasSuffix && suffix == "" {
		return Version{}, false
	}
	parts := strings.Split(nums, ".")
	fields := make([]int, len(parts))
	for i, p := range parts {
		if strings.TrimLeft(p, "0123456789") != "" {
			return Version{}, false // a sign, a space or a letter
		}
		n, err := strconv.Atoi(p) // only digits are left: an error is an empty field or an overflow
		if err != nil {
			return Version{}, false
		}
		fields[i] = n
	}
	return Version{fields: fields, suffix: suffix}, true
}

// Compare returns -1, 0 or 1. Fields compare as numbers, missing fields count as 0. On equal numbers a suffix
// sorts before its release ("16.0.0-rc1" < "16.0.0"), and two suffixes compare as text ("rc10" < "rc2").
func Compare(a, b Version) int {
	for i := range max(len(a.fields), len(b.fields)) {
		if c := cmp.Compare(field(a.fields, i), field(b.fields, i)); c != 0 {
			return c
		}
	}
	if a.suffix == "" || b.suffix == "" {
		// The side without a suffix is the release and the greater one; both without are equal.
		return strings.Compare(b.suffix, a.suffix)
	}
	return strings.Compare(a.suffix, b.suffix)
}

func field(f []int, i int) int {
	if i < len(f) {
		return f[i]
	}
	return 0
}

// Fields returns a copy of the numeric fields.
func (v Version) Fields() []int { return slices.Clone(v.fields) }

// Suffix returns the text after the dash ("rc1"), "" for a release.
func (v Version) Suffix() string { return v.suffix }

// Truncate returns v with at most its first n fields; the suffix stays.
func (v Version) Truncate(n int) Version {
	return Version{fields: v.fields[:min(n, len(v.fields))], suffix: v.suffix}
}
