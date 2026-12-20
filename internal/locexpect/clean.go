// Package locexpect holds the rules of a location's expected values (#1342): Clean checks and normalises what an admin
// typed, Compare holds it against what a device reported. It is pure: no I/O, no clock, and nothing here can write to a
// device.
package locexpect

import (
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/model"
)

// The fields of model.LocationExpect as the edit form names its inputs. They are in FieldError and in the audit's list
// of changed values.
const (
	FieldBroker      = "broker"
	FieldAliases     = "aliases"
	FieldRanges      = "ranges"
	FieldGroupTopics = "group_topics"
	FieldTimezone    = "timezone"
	FieldNTP         = "ntp"
	FieldLatitude    = "latitude"
	FieldLongitude   = "longitude"
	FieldOTABase     = "ota_base"
)

// FieldError is a refused value: which field it is about and the rule it broke.
type FieldError struct{ Field, Problem string }

func (e *FieldError) Error() string { return "locexpect: " + e.Field + ": " + e.Problem }

func refuse(field, format string, a ...any) error {
	return &FieldError{Field: field, Problem: fmt.Sprintf(format, a...)}
}

const (
	maxList = 16  // entries of a list
	maxText = 255 // characters of one entry
	maxNTP  = 3   // a device has three time servers (NtpServer1 to 3)
	maxGT   = 4   // and four group topics
)

var (
	hostLabel  = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)
	timezoneRe = regexp.MustCompile(`^([+-]?)(\d{1,2})(?::([0-5]\d))?$`)
)

// Clean trims and normalises e and checks every value. The first refused one comes back as a *FieldError.
func Clean(e model.LocationExpect) (model.LocationExpect, error) {
	out := model.LocationExpect{Broker: strings.TrimSpace(e.Broker)}
	var err error
	if out.Broker != "" && !validBroker(out.Broker) {
		return out, refuse(FieldBroker, "not a host name or an IP address, with an optional :port")
	}
	if out.Aliases, err = cleanList(FieldAliases, e.Aliases, maxList, hostEntry); err != nil {
		return out, err
	}
	if out.Broker == "" && len(out.Aliases) > 0 {
		return out, refuse(FieldBroker, "the other names need the broker host")
	}
	if out.Ranges, err = cleanList(FieldRanges, e.Ranges, maxList, rangeEntry); err != nil {
		return out, err
	}
	if out.GroupTopics, err = cleanList(FieldGroupTopics, e.GroupTopics, maxGT, topicEntry); err != nil {
		return out, err
	}
	if out.NTP, err = cleanList(FieldNTP, e.NTP, maxNTP, hostEntry); err != nil {
		return out, err
	}
	if out.Timezone, err = cleanTimezone(e.Timezone); err != nil {
		return out, err
	}
	if out.Latitude, err = cleanDegrees(FieldLatitude, e.Latitude, 90); err != nil {
		return out, err
	}
	if out.Longitude, err = cleanDegrees(FieldLongitude, e.Longitude, 180); err != nil {
		return out, err
	}
	if out.Latitude == "" && out.Longitude != "" {
		return out, refuse(FieldLatitude, "the longitude is set, the latitude is missing")
	}
	if out.Longitude == "" && out.Latitude != "" {
		return out, refuse(FieldLongitude, "the latitude is set, the longitude is missing")
	}
	out.OTABase, err = cleanOTABase(e.OTABase)
	return out, err
}

// cleanList trims the entries, drops empty and repeated ones and passes each through entry. An empty list is nil.
func cleanList(field string, in []string, limit int, entry func(string) (string, bool)) ([]string, error) {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		v, ok := entry(s)
		if !ok || len(s) > maxText {
			return nil, refuse(field, "%q is not valid here", s)
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) > limit {
		return nil, refuse(field, "more than %d entries", limit)
	}
	return out, nil
}

func hostEntry(s string) (string, bool) { return s, validHost(s) }

// rangeEntry reads a CIDR prefix, or a single address as the range that holds only it.
func rangeEntry(s string) (string, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked().String(), true
	}
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()).String(), true
	}
	return "", false
}

// topicEntry is a plain group topic: one topic level without wildcards or spaces.
func topicEntry(s string) (string, bool) {
	return s, !strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || r == 0x7f || strings.ContainsRune("/+#,", r)
	})
}

// validHost is an IP address or a host name, without scheme, port or path.
// validBroker accepts a host as validHost does, optionally with ":port" (1 to 65535; an IPv6 address takes brackets
// then).
func validBroker(s string) bool {
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		return validHost(s)
	}
	n, err := strconv.Atoi(p)
	if strings.HasPrefix(s, "[") {
		// brackets hold an IPv6 address, nothing else
		if a, err := netip.ParseAddr(h); err != nil || !a.Is6() {
			return false
		}
	}
	return err == nil && n >= 1 && n <= 65535 && p == strconv.Itoa(n) && validHost(h)
}

func validHost(s string) bool {
	if a, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		return a.Zone() == ""
	}
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if !hostLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// cleanTimezone writes the value the way a device reports it: "99" or "+01:00". It takes what Tasmota parses, the rule of
// settings' timezoneV: hours -13 to +14, and no "-00:30", whose sign the device loses (it reports +00:30).
func cleanTimezone(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "99" {
		return s, nil
	}
	m := timezoneRe.FindStringSubmatch(s)
	if m == nil {
		return "", refuse(FieldTimezone, "not 99 and no offset such as +01:00")
	}
	hours, _ := strconv.Atoi(m[2]) // one or two digits (timezoneRe)
	minutes := m[3]
	if minutes == "" {
		minutes = "00"
	}
	switch {
	case hours > 14 || (m[1] == "-" && hours == 14):
		return "", refuse(FieldTimezone, "the hours of an offset are -13 to +14")
	case m[1] == "-" && hours == 0 && minutes != "00":
		return "", refuse(FieldTimezone, "Tasmota cannot take a negative offset under an hour")
	}
	sign := "+"
	if m[1] == "-" && (hours != 0 || minutes != "00") {
		sign = "-"
	}
	return fmt.Sprintf("%s%02d:%s", sign, hours, minutes), nil
}

func cleanDegrees(field, s string, limit float64) (string, error) {
	if s = strings.TrimSpace(s); s == "" {
		return "", nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.Abs(v) > limit {
		return "", refuse(field, "not a number from -%g to %g", limit, limit)
	}
	return strconv.FormatFloat(v, 'f', -1, 64), nil
}

// cleanOTABase takes an http or https address without a login, query or fragment.
func cleanOTABase(s string) (string, error) {
	if s = strings.TrimSpace(s); s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	switch {
	case err != nil || len(s) > maxText || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return "", refuse(FieldOTABase, "not an address that starts with http:// or https://")
	case u.User != nil || strings.Contains(s, "@"):
		return "", refuse(FieldOTABase, "has a login in it")
	case u.RawQuery != "" || u.Fragment != "":
		return "", refuse(FieldOTABase, "has a query or a fragment")
	}
	return u.String(), nil
}

// Changed names the fields that differ between two cleaned values, in the order of the form.
func Changed(a, b model.LocationExpect) []string {
	var out []string
	for _, f := range []struct {
		name string
		a, b any
	}{
		{FieldBroker, a.Broker, b.Broker},
		{FieldAliases, a.Aliases, b.Aliases},
		{FieldRanges, a.Ranges, b.Ranges},
		{FieldGroupTopics, a.GroupTopics, b.GroupTopics},
		{FieldTimezone, a.Timezone, b.Timezone},
		{FieldNTP, a.NTP, b.NTP},
		{FieldLatitude, a.Latitude, b.Latitude},
		{FieldLongitude, a.Longitude, b.Longitude},
		{FieldOTABase, a.OTABase, b.OTABase},
	} {
		if !reflect.DeepEqual(f.a, f.b) {
			out = append(out, f.name)
		}
	}
	return out
}
