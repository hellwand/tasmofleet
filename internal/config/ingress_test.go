package config

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// Why (#443): outside Home Assistant nothing changes. The ingress listener is a second door into the
// UI whose callers are authenticated by headers alone, so it must exist only where it is asked for,
// and its one trusted peer is the Supervisor's proxy unless the operator says otherwise.
func TestIngressIsOffByDefaultAndTrustsTheSupervisorProxy(t *testing.T) {
	c, err := Load(base(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if c.IngressListen != "" {
		t.Errorf("INGRESS_LISTEN defaults to %q; outside the HA profile the ingress listener must be off", c.IngressListen)
	}
	if want := netip.MustParseAddr("172.30.32.2"); c.IngressPeer != want {
		t.Errorf("INGRESS_PEER = %v, want the Supervisor's ingress proxy %v", c.IngressPeer, want)
	}
}

// Why (#443): inside a Home Assistant app the sidebar opens TasmoFleet through ingress, so the profile
// opens the ingress listener on the port the app's config.yaml names (ingress_port 8099). The direct
// listener keeps its own default.
func TestHAProfileOpensTheIngressListener(t *testing.T) {
	dir := t.TempDir()
	writeOptions(t, dir, `{}`)
	c, err := Load(haEnv(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if c.IngressListen != ":8099" || c.Listen != ":8080" {
		t.Errorf("HA profile: ingress %q direct %q, want :8099 and :8080", c.IngressListen, c.Listen)
	}
	c, err = Load(haEnv(t, dir, "TASMOFLEET_INGRESS_LISTEN=127.0.0.1:9"))
	if err != nil {
		t.Fatal(err)
	}
	if c.IngressListen != "127.0.0.1:9" {
		t.Errorf("the environment must win over the profile default: %q", c.IngressListen)
	}
}

// Why (#443): the peer is the whole trust decision of the ingress listener. A value that is not one IP
// address must stop the start with a sentence naming the variable, never be read as "no peer" (which
// would refuse everybody without saying why) or as a network.
func TestIngressPeerMustBeOneAddress(t *testing.T) {
	for _, v := range []string{"172.30.32.0/23", "supervisor", "172.30.32.256"} {
		_, err := Load(base(t.TempDir(), "TASMOFLEET_INGRESS_LISTEN=:8099", "TASMOFLEET_INGRESS_PEER="+v))
		var ke *KeyError
		if !errors.As(err, &ke) || ke.Key != "INGRESS_PEER" || !strings.Contains(err.Error(), "IP address") {
			t.Errorf("INGRESS_PEER=%s: %v, want a KeyError for INGRESS_PEER that asks for an IP address", v, err)
		}
	}
	c, err := Load(base(t.TempDir(), "TASMOFLEET_INGRESS_PEER=::ffff:10.0.0.5"))
	if err != nil {
		t.Fatal(err)
	}
	if c.IngressPeer != netip.MustParseAddr("10.0.0.5") {
		t.Errorf("an IPv4-mapped address must compare like the peer address the listener sees: %v", c.IngressPeer)
	}
}
