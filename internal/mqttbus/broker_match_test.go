package mqttbus

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func table(m map[string]string) LookupFunc {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		ip, ok := m[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
}

// Why: a device configured with the broker's IP (or another alias of it) does
// report to our broker. Calling it "another broker" misleads the operator.
func TestBrokerMatcher(t *testing.T) {
	dns := table(map[string]string{
		"mqtt.example.internal": "172.31.12.5",
		"broker-alias.lan":      "172.31.12.5",
		"other.lan":             "172.31.12.9",
	})
	cases := []struct {
		name   string
		url    string
		host   string
		port   int
		want   bool
		wantOK bool // matcher exists
	}{
		{"same name", "tcp://mqtt.example.internal:1883", "mqtt.example.internal", 1883, true, true},
		{"name case-insensitive", "tcp://MQTT.Example.Internal:1883", "mqtt.EXAMPLE.internal", 1883, true, true},
		{"trailing dot", "tcp://mqtt.example.internal:1883", "mqtt.example.internal.", 1883, true, true},
		{"device port 0 means 1883", "tcp://mqtt.example.internal", "mqtt.example.internal", 0, true, true},
		{"hostname vs IP of the same broker", "tcp://mqtt.example.internal:1883", "172.31.12.5", 1883, true, true},
		{"IP vs hostname of the same broker", "tcp://172.31.12.5:1883", "mqtt.example.internal", 1883, true, true},
		{"two aliases of one IP", "tcp://mqtt.example.internal:1883", "broker-alias.lan", 1883, true, true},
		{"different port", "tcp://mqtt.example.internal:1883", "mqtt.example.internal", 1884, false, true},
		{"different host", "tcp://mqtt.example.internal:1883", "other.lan", 1883, false, true},
		{"different IP", "tcp://mqtt.example.internal:1883", "172.31.12.9", 1883, false, true},
		{"unresolvable device host", "tcp://mqtt.example.internal:1883", "nowhere.invalid", 1883, false, true},
		{"empty device host", "tcp://mqtt.example.internal:1883", "", 1883, false, true},
		{"ssl default port is 8883", "ssl://mqtt.example.internal", "mqtt.example.internal", 8883, true, true},
		// One broker usually serves plain MQTT on 1883 and TLS on 8883. Since #856 TasmoFleet can use
		// the TLS listener while the devices stay on 1883 (Tasmota builds rarely carry TLS), so the
		// default pair names one broker in both directions (#1634); any other port pair still needs
		// the exact port or broker-alias evidence (#597).
		{"TLS URL vs device on plain default port: one broker's two listeners", "ssl://mqtt.example.internal", "mqtt.example.internal", 0, true, true},
		{"TLS URL on 8883 vs device on 1883", "mqtts://mqtt.example.internal:8883", "mqtt.example.internal", 1883, true, true},
		{"plain URL on 1883 vs device on 8883", "mqtt://mqtt.example.internal:1883", "mqtt.example.internal", 8883, true, true},
		{"TLS URL by name vs device by IP on 1883", "mqtts://mqtt.example.internal:8883", "172.31.12.5", 1883, true, true},
		{"TLS URL vs device on another port of the same host", "mqtts://mqtt.example.internal:8883", "mqtt.example.internal", 1884, false, true},
		{"TLS URL vs another host on 1883", "mqtts://mqtt.example.internal:8883", "other.lan", 1883, false, true},
		{"plain URL vs device on a non-default TLS port", "tcp://mqtt.example.internal:1883", "mqtt.example.internal", 8884, false, true},
		{"credentials in URL are ignored", "tcp://u:p@mqtt.example.internal:1883", "mqtt.example.internal", 1883, true, true},
		{"no broker configured", "", "mqtt.example.internal", 1883, false, false},
		{"garbage URL", "::::", "mqtt.example.internal", 1883, false, false},
		// One reader of the broker URL (#1055): what config accepts is a broker here, what it refuses is not.
		{"mqtt scheme is plain", "mqtt://mqtt.example.internal", "mqtt.example.internal", 1883, true, true},
		{"tls scheme default port is 8883", "tls://mqtt.example.internal", "mqtt.example.internal", 8883, true, true},
		{"credentials with TLS", "mqtts://u:p@mqtt.example.internal", "mqtt.example.internal", 8883, true, true},
		{"websocket is no broker for the client", "ws://mqtt.example.internal:80", "mqtt.example.internal", 80, false, false},
		{"tcps is not a scheme config accepts", "tcps://mqtt.example.internal", "mqtt.example.internal", 8883, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewBrokerMatcher(tc.url, dns)
			if m.Configured() != tc.wantOK {
				t.Fatalf("Configured = %v", m.Configured())
			}
			if got := m.Same(tc.host, tc.port); got != tc.want {
				t.Fatalf("Same(%q,%d) = %v, want %v", tc.host, tc.port, got, tc.want)
			}
		})
	}
}

func TestBrokerMatcherCachesLookups(t *testing.T) {
	n := 0
	m := NewBrokerMatcher("tcp://mqtt.example.internal:1883", func(_ context.Context, h string) ([]netip.Addr, error) {
		n++
		return []netip.Addr{netip.MustParseAddr("172.31.12.5")}, nil
	})
	for i := 0; i < 5; i++ {
		m.Same("alias.lan", 1883)
	}
	if n != 2 { // alias.lan and the broker host, once each
		t.Fatalf("%d lookups, want 2 (a page render must not hit DNS each time)", n)
	}
}

// A device keeps whatever spelling of an IPv6 address was typed into its MQTT settings; the compressed and the
// expanded form name one broker, so a device must not drop to "other broker" over a spelling (#1634 review).
func TestSameConfiguredIPv6Spellings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		h1, h2 string
		p1, p2 int
		want   bool
	}{
		{"compressed vs expanded", "2001:db8::1", "2001:0db8:0:0:0:0:0:1", 1883, 1883, true},
		{"upper case vs lower case", "2001:DB8::1", "2001:db8::1", 1883, 1883, true},
		{"with brackets vs without", "[2001:db8::1]", "2001:0db8:0:0:0:0:0:1", 1883, 1883, true},
		{"expanded with brackets vs compressed", "[2001:0db8:0:0:0:0:0:1]", "2001:db8::1", 1883, 1883, true},
		{"default pair 1883/8883", "2001:db8::1", "2001:0db8:0:0:0:0:0:1", 0, 8883, true},
		{"IPv4-mapped vs IPv4", "::ffff:172.31.12.5", "172.31.12.5", 1883, 1883, true},
		{"other address", "2001:db8::1", "2001:db8::2", 1883, 1883, false},
		{"other port", "2001:db8::1", "2001:0db8:0:0:0:0:0:1", 1883, 1884, false},
		{"empty host matches nothing", "", "", 1883, 1883, false},
	} {
		if got := SameConfigured(tc.h1, tc.p1, tc.h2, tc.p2); got != tc.want {
			t.Errorf("%s: SameConfigured(%q:%d, %q:%d) = %v, want %v", tc.name, tc.h1, tc.p1, tc.h2, tc.p2, got, tc.want)
		}
	}
	if HostKey("[2001:db8::1]", 0) != HostKey("2001:0db8:0:0:0:0:0:1", 1883) {
		t.Errorf("HostKey must give one key for two spellings of one address: %q vs %q",
			HostKey("[2001:db8::1]", 0), HostKey("2001:0db8:0:0:0:0:0:1", 1883))
	}
}
