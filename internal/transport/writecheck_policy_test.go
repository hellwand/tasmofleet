package transport_test

import (
	"testing"

	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// Why (#1395): the firmware variants that cannot report a MAC are policy.LimitedFirmware's; transport keeps its own
// copy because policy imports transport. If one side learns a variant the other does not, a device either loses its
// recovery commands over HTTP or gets writes without proof, and the policy page says another thing than the router
// does. The two must agree on every variant Identity names.
func TestTheMACCheckKnowsTheLimitedFirmwareThePolicyKnows(t *testing.T) {
	for _, v := range []string{"minimal", "safeboot", "tasmota", "tasmota32", "lite", "sensors", "4M", ""} {
		if transport.LimitedFirmwareForTest(v) != policy.LimitedFirmware(v) {
			t.Errorf("%q: transport says %v, policy says %v", v, transport.LimitedFirmwareForTest(v), policy.LimitedFirmware(v))
		}
	}
}
