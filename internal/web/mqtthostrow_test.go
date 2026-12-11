package web

import (
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

func mqttHostRow(c identCard) (ui.KVRow, bool) {
	for _, r := range c.Rows {
		if r.Key == "MQTT host" {
			return r, true
		}
	}
	return ui.KVRow{}, false
}

// Why (#1330): a device that reports to another broker than TasmoFleet's looks fine on its page until a person asks
// why it never shows live; the Identity card names the host and port the device uses and flags it when it is not the
// broker host configured in TasmoFleet. The row never shows without a host (a device that was not read yet), the flag
// never shows without a broker (MQTT off or not set up: then every device would be "different"), and it follows
// SameAsURL, not Same: the aliases heard on our broker (#597) must not hide the difference.
func TestIdentityCardMQTTHostRow(t *testing.T) {
	dev := func(host string, port int) model.Device {
		return model.Device{ID: 1, Name: "kitchen", MQTTHost: host, MQTTPort: port}
	}
	for _, tc := range []struct {
		name      string
		d         model.Device
		mqtt      string
		broker    *fakeBroker
		wantRow   string // "" = no row
		wantBadge bool
	}{
		{"differs", dev("mqtt.other.example", 1883), "connected", &fakeBroker{}, "mqtt.other.example:1883", true},
		{"same host", dev("broker.example", 1883), "connected", &fakeBroker{sameURL: true}, "broker.example:1883", false},
		{"port 0 is shown as 1883", dev("broker.example", 0), "connected", &fakeBroker{sameURL: true}, "broker.example:1883", false},
		{"port 8883 is kept", dev("broker.example", 8883), "connected", &fakeBroker{sameURL: true}, "broker.example:8883", false},
		{"a heard alias does not count", dev("alias.example", 1883), "connected", &fakeBroker{same: true}, "alias.example:1883", true},
		{"an IPv6 host is bracketed", dev("fd00::1", 1883), "connected", &fakeBroker{sameURL: true}, "[fd00::1]:1883", false},
		{"an already bracketed host is not bracketed twice", dev("[fd00::1]", 1883), "connected", &fakeBroker{sameURL: true}, "[fd00::1]:1883", false},
		{"MQTT disabled: no flag", dev("mqtt.other.example", 1883), "disabled", &fakeBroker{}, "mqtt.other.example:1883", false},
		{"no broker: no flag", dev("mqtt.other.example", 1883), "connected", nil, "mqtt.other.example:1883", false},
		{"no MQTT status function: no flag", dev("mqtt.other.example", 1883), "", &fakeBroker{}, "mqtt.other.example:1883", false},
		{"no host: no row", dev("", 0), "connected", &fakeBroker{}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &handler{d: Deps{}}
			if tc.mqtt != "" {
				h.d.MQTT = func() string { return tc.mqtt }
			}
			if tc.broker != nil {
				h.d.MQTTBroker = *tc.broker
			}
			c := h.identity(view{}, tc.d, false, false, snapFacts{})
			row, ok := mqttHostRow(c)
			if tc.wantRow == "" {
				if ok {
					t.Fatalf("row without a host: %+v", row)
				}
				return
			}
			if !ok || row.Value != tc.wantRow || !row.Mono || !row.Soft || !row.Wide {
				t.Fatalf("row %+v (found %v), want %q in the mono, soft, wide style of the other address rows", row, ok, tc.wantRow)
			}
			if got := row.Badge != nil; got != tc.wantBadge {
				t.Fatalf("badge %+v, want one = %v", row.Badge, tc.wantBadge)
			}
			if tc.wantBadge && (row.Badge.Label != "Differs from broker host" || row.Badge.Tone != ui.ToneNeutral) {
				t.Fatalf("badge %+v", row.Badge)
			}
		})
	}
}

// Why (#1330): the live refresh swaps the Identity card only when its fingerprint changes. A broker that is changed
// in Settings (the matcher then says the opposite) must reach an open page, or the flag stays stale until a reload.
func TestIdentSigChangesWithTheMQTTHostFlag(t *testing.T) {
	d := model.Device{ID: 1, Name: "kitchen", MQTTHost: "mqtt.other.example", MQTTPort: 1883}
	sig := func(same bool) string {
		h := &handler{d: Deps{MQTT: func() string { return "connected" }, MQTTBroker: fakeBroker{sameURL: same}}}
		return h.identity(view{}, d, false, false, snapFacts{}).Sig
	}
	if sig(true) == sig(false) {
		t.Fatal("identSig ignores the flag: an open page keeps showing it after the broker host changed")
	}
}

// Why (#1330): the flag reaches the page, beside the value inside the same row, as a neutral badge (not a warning: a
// second broker is a legitimate setup, only "Other broker" on the Connection card is about live state).
func TestIdentityCardRendersTheMQTTHostFlag(t *testing.T) {
	e := setupWith(t, func(d *Deps) {
		d.Inventory.(*fakeInv).devs[1] = model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", MQTT: model.MQTTOurs,
			MQTTHost: "mqtt.other.example", MQTTPort: 1883, Identity: model.Identity{Family: model.ChipESP8266, Version: "16.0.0", Variant: "tasmota"}}
		d.MQTT = func() string { return "connected" }
		d.MQTTBroker = fakeBroker{}
	})
	card := strings.ReplaceAll(identityOf(t, e, "1", "operator"), "<wbr>", "")
	i := strings.Index(card, "<dt>MQTT host</dt>")
	if i < 0 {
		t.Fatalf("no MQTT host row:\n%s", shortDump(card))
	}
	row, _, _ := strings.Cut(card[i:], "</div>")
	if !strings.Contains(row, "mqtt.other.example:1883") || !strings.Contains(row, `class="bdg t-neutral"`) || !strings.Contains(row, "Differs from broker host") {
		t.Fatalf("row without the flag:\n%s", row)
	}
}
