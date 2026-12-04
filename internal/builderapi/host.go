package builderapi

import (
	"net/netip"
	"regexp"
	"strconv"
)

// PlainHTTPRule is the plain-HTTP rule in words, for the error texts of config and the client. It names the ways
// out, because the refused address is usually a host name with a dot (builder.lan) of a builder on the LAN.
const PlainHTTPRule = "plain http:// sends the token and the profile's passwords unencrypted, so it is only for a " +
	"local builder: use the builder's local IP address (such as http://192.168.1.20:8095) or its Docker service name " +
	"(such as http://tasmofleet-builder:8095), or put the builder behind a reverse proxy and use its https:// address"

// labelPattern is one DNS label as a Docker service or container name can be: letters, digits, '-' and '_', not
// starting or ending with '-'.
var labelPattern = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)

// PlainHTTPAddr reports whether TasmoFleet may send the token and the profile files to a over plain http://: a
// loopback, private (RFC 1918, fc00::/7) or link-local address. An IPv4-mapped IPv6 address is judged as the IPv4
// address it carries. 100.64.0.0/10 (shared address space) is not private: it can span other networks.
func PlainHTTPAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast()
}

// PlainHTTPHost reports whether a builder address with this host (as url.Hostname gives it) may use plain
// http://: an IP literal that PlainHTTPAddr allows, or a single-label name (a Docker service name such as
// tasmofleet-builder) that does not read as a number (134744072 or 0x08080808 is an IPv4 address to some
// resolvers). A name with a dot can be anywhere and needs https://. A single-label name is checked again when it
// is dialled, against the address it resolved to.
func PlainHTTPHost(host string) bool {
	if a, err := netip.ParseAddr(host); err == nil {
		return PlainHTTPAddr(a)
	}
	if _, err := strconv.ParseUint(host, 0, 64); err == nil {
		return false
	}
	return labelPattern.MatchString(host)
}
