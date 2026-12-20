package locexpect

import (
	"math"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Facts is what TasmoFleet knows of one device. An empty value is "not known" unless its Read flag says that the
// device was asked and has none.
type Facts struct {
	MQTTHost string
	MQTTPort int // 0: not reported, read as Tasmota's default port
	IP       string
	// GroupTopics are the ones known so far; AllTopicsRead says that all four were read.
	GroupTopics   []string
	AllTopicsRead bool
	OTAURL        string
	OTARead       bool
	// The following come from a decoded backup; PlaceRead is false without a usable one.
	PlaceRead           bool
	Timezone            string
	Latitude, Longitude string
	NTP                 []string
}

// Kind is one check. A location has at most one of each.
type Kind int

// The checks, in the order Compare returns them.
const (
	Broker Kind = iota
	IPRange
	GroupTopics
	Timezone
	Coordinates
	NTP
	OTABase
)

// State is the outcome of a check. Unknown is not a deviation: the device has not said yet.
type State int

// The outcomes of a check.
const (
	OK State = iota
	Differs
	Unknown
)

// Check is one expected value held against the device. Have is empty when the device has none (or nothing is known).
type Check struct {
	Kind       Kind
	State      State
	Have, Want string
	// FromBackup says that Have was read from the newest decoded backup, not from the device's own reports.
	FromBackup bool
}

// Compare holds every value e sets against the device; a value that is not set gives no check.
func Compare(e model.LocationExpect, f Facts) []Check {
	var out []Check
	add := func(k Kind, known, ok bool, have, want string) {
		c := Check{Kind: k, State: Differs, Have: have, Want: want, FromBackup: k == Timezone || k == Coordinates || k == NTP}
		switch {
		case !known:
			c.State, c.Have = Unknown, ""
		case ok:
			c.State = OK
		}
		out = append(out, c)
	}
	if e.Broker != "" {
		host, port := BrokerHostPort(e.Broker)
		ok := slices.ContainsFunc(append([]string{host}, e.Aliases...), func(h string) bool { return sameHost(h, f.MQTTHost) })
		have := f.MQTTPort
		if have == 0 {
			have = DefaultMQTTPort
		}
		add(Broker, f.MQTTHost != "", ok && have == port, f.MQTTHost, e.Broker)
	}
	if len(e.Ranges) > 0 {
		ip, err := netip.ParseAddr(f.IP)
		add(IPRange, err == nil, inRanges(ip, e.Ranges), f.IP, strings.Join(e.Ranges, " or "))
	}
	if len(e.GroupTopics) > 0 {
		ok := containsAll(f.GroupTopics, e.GroupTopics, func(a, b string) bool { return a == b })
		add(GroupTopics, ok || f.AllTopicsRead, ok, strings.Join(f.GroupTopics, ", "), strings.Join(e.GroupTopics, ", "))
	}
	if e.Timezone != "" {
		add(Timezone, f.PlaceRead && f.Timezone != "", e.Timezone == f.Timezone, f.Timezone, e.Timezone)
	}
	if e.Latitude != "" && e.Longitude != "" {
		ok, known := near(e.Latitude, e.Longitude, f.Latitude, f.Longitude)
		add(Coordinates, f.PlaceRead && known, ok, f.Latitude+", "+f.Longitude, e.Latitude+", "+e.Longitude)
	}
	if len(e.NTP) > 0 {
		add(NTP, f.PlaceRead, containsAll(f.NTP, e.NTP, sameHost), strings.Join(f.NTP, ", "), strings.Join(e.NTP, ", "))
	}
	if e.OTABase != "" {
		add(OTABase, f.OTAURL != "" || f.OTARead, underBase(f.OTAURL, e.OTABase), f.OTAURL, e.OTABase)
	}
	return out
}

// DefaultMQTTPort is the port a broker without one means: Tasmota's default.
const DefaultMQTTPort = 1883

// BrokerHostPort splits the expected broker into its host and port (DefaultMQTTPort when it names none). The value is
// one Clean accepted: a host name, an IPv4 address or a bracketed IPv6 address with ":port", or a bare host or address.
func BrokerHostPort(s string) (string, int) {
	if h, p, err := net.SplitHostPort(s); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			return h, n
		}
	}
	return strings.Trim(s, "[]"), DefaultMQTTPort
}

// containsAll reports whether every one of want is in have: a device may have more.
func containsAll(have, want []string, same func(a, b string) bool) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h string) bool { return same(h, w) }) {
			return false
		}
	}
	return true
}

// sameHost compares two hosts as names or addresses: case, a trailing dot and IPv6 brackets do not count. Names are
// not resolved, so a broker's IP address next to its name is an alias the admin enters.
func sameHost(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSuffix(strings.ToLower(strings.Trim(strings.TrimSpace(s), "[]")), ".")
		if ip, err := netip.ParseAddr(s); err == nil {
			return ip.Unmap().String()
		}
		return s
	}
	return norm(a) == norm(b)
}

func inRanges(ip netip.Addr, ranges []string) bool {
	return slices.ContainsFunc(ranges, func(r string) bool {
		p, err := netip.ParsePrefix(r)
		return err == nil && p.Contains(ip.Unmap())
	})
}

// nearKM is how far apart two places may be and still count as the same one: an admin types two or three decimals, and
// sunrise does not change over a kilometre.
const nearKM = 1.0

// near compares two places; known is false when the device's coordinates are no numbers.
func near(latA, lonA, latB, lonB string) (ok, known bool) {
	var v [4]float64
	for i, s := range []string{latA, lonA, latB, lonB} {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return false, false
		}
		v[i] = n * math.Pi / 180
	}
	const earthKM = 6371
	dLat, dLon := v[2]-v[0], v[3]-v[1]
	h := math.Pow(math.Sin(dLat/2), 2) + math.Cos(v[0])*math.Cos(v[2])*math.Pow(math.Sin(dLon/2), 2)
	return 2*earthKM*math.Asin(math.Min(1, math.Sqrt(h))) <= nearKM, true
}

// underBase reports whether the OTA URL lies under base: the same scheme, host and port, and a path in base's folder.
// "http://host/fw" does not take "http://host/fw-old/x.bin" for its own.
func underBase(ota, base string) bool {
	o, err := url.Parse(ota)
	if err != nil {
		return false
	}
	b, err := url.Parse(base)
	if err != nil || !strings.EqualFold(o.Scheme, b.Scheme) || !sameHost(o.Hostname(), b.Hostname()) || portOf(o) != portOf(b) {
		return false
	}
	dir := strings.TrimSuffix(b.Path, "/")
	return o.Path == dir || strings.HasPrefix(o.Path, dir+"/")
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}
