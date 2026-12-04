package builderapi

import (
	"net/netip"
	"testing"
)

// Why (#895): TasmoFleet sends the token and the profile files (Wi-Fi and MQTT passwords) over plain http:// only
// to a builder that cannot be on another network: a single-label name (a Docker service such as builder) or a
// loopback, private or link-local address. Config, the client and its dialer ask this one rule, so they cannot drift.
func TestPlainHTTPOnlyForLocalHosts(t *testing.T) {
	for host, want := range map[string]bool{
		"tasmofleet-builder": true, "builder": true, "localhost": true, "my_builder": true,
		"127.0.0.1": true, "::1": true, "10.1.2.3": true, "172.18.0.2": true, "192.168.1.20": true,
		"fd12::2": true, "fe80::2%eth0": true, "169.254.1.2": true, "::ffff:192.168.1.20": true,
		"": false, "8.8.8.8": false, "::ffff:8.8.8.8": false, "2001:db8::1": false, "100.64.0.1": false,
		"0.0.0.0": false, "builder.lan": false, "builder.": false, "builder.example.com": false,
		"134744072": false, "0x08080808": false, "010": false, "-builder": false, "bad host": false,
	} {
		if got := PlainHTTPHost(host); got != want {
			t.Errorf("PlainHTTPHost(%q) = %v, want %v", host, got, want)
		}
	}
	if PlainHTTPAddr(netip.Addr{}) || !PlainHTTPAddr(netip.MustParseAddr("::ffff:10.0.0.1")) {
		t.Error("PlainHTTPAddr: the zero address is allowed or a mapped private one refused")
	}
}
