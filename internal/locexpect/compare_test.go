package locexpect

import (
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1342): "Differs" sends a person to a device to change something. It may only show when the device really has
// another value: not for another spelling of the same one, and not for a value nobody has read yet (Unknown).
func TestCompare(t *testing.T) {
	broker := model.LocationExpect{Broker: "mqtt.example", Aliases: []string{"192.168.40.2"}}
	ranges := model.LocationExpect{Ranges: []string{"192.168.40.0/24", "10.8.0.0/24"}}
	topics := model.LocationExpect{GroupTopics: []string{"workshop", "all"}}
	zone := model.LocationExpect{Timezone: "+01:00"}
	place := model.LocationExpect{Latitude: "52.52", Longitude: "13.405"}
	ntp := model.LocationExpect{NTP: []string{"192.168.40.1", "pool.ntp.org"}}
	ota := model.LocationExpect{OTABase: "http://fw.example/ota"}
	for _, tc := range []struct {
		name string
		e    model.LocationExpect
		f    Facts
		kind Kind
		want State
	}{
		{"broker as expected", broker, Facts{MQTTHost: "MQTT.example."}, Broker, OK},
		{"broker by another name", broker, Facts{MQTTHost: "192.168.40.2"}, Broker, OK},
		{"another broker", broker, Facts{MQTTHost: "mqtt.other"}, Broker, Differs},
		{"broker never read", broker, Facts{}, Broker, Unknown},
		// the right host on another port is another broker (or no broker at all)
		{"broker on another port", broker, Facts{MQTTHost: "mqtt.example", MQTTPort: 8883}, Broker, Differs},
		{"broker on the default port", broker, Facts{MQTTHost: "mqtt.example", MQTTPort: 1883}, Broker, OK},
		{"broker with its port", model.LocationExpect{Broker: "mqtt.example:8883"}, Facts{MQTTHost: "mqtt.example", MQTTPort: 8883}, Broker, OK},
		{"broker with its port, default used", model.LocationExpect{Broker: "[fe80::1]:8883"}, Facts{MQTTHost: "fe80::1", MQTTPort: 1883}, Broker, Differs},

		{"IP in the second range", ranges, Facts{IP: "10.8.0.7"}, IPRange, OK},
		{"IP outside", ranges, Facts{IP: "192.168.41.7"}, IPRange, Differs},
		{"IP not known", ranges, Facts{}, IPRange, Unknown},

		{"more group topics than expected", topics, Facts{GroupTopics: []string{"tasmotas", "all", "workshop"}, AllTopicsRead: true}, GroupTopics, OK},
		{"one group topic missing", topics, Facts{GroupTopics: []string{"workshop"}, AllTopicsRead: true}, GroupTopics, Differs},
		// Only GroupTopic1 was read so far: the missing one may be in slots 2 to 4.
		{"one missing, 2 to 4 not read", topics, Facts{GroupTopics: []string{"workshop"}}, GroupTopics, Unknown},
		{"group topics are case sensitive", topics, Facts{GroupTopics: []string{"Workshop", "all"}, AllTopicsRead: true}, GroupTopics, Differs},

		{"time zone", zone, Facts{PlaceRead: true, Timezone: "+01:00"}, Timezone, OK},
		{"another time zone", zone, Facts{PlaceRead: true, Timezone: "99"}, Timezone, Differs},
		{"no backup yet", zone, Facts{}, Timezone, Unknown},

		{"coordinates 500 m away", place, Facts{PlaceRead: true, Latitude: "52.5245", Longitude: "13.405"}, Coordinates, OK},
		{"coordinates 5 km away", place, Facts{PlaceRead: true, Latitude: "52.565", Longitude: "13.405"}, Coordinates, Differs},
		{"coordinates not in the backup", place, Facts{PlaceRead: true}, Coordinates, Unknown},

		{"time servers in another order", ntp, Facts{PlaceRead: true, NTP: []string{"pool.ntp.org", "192.168.40.1", "x"}}, NTP, OK},
		{"a time server missing", ntp, Facts{PlaceRead: true, NTP: []string{"pool.ntp.org"}}, NTP, Differs},
		{"no time server set", ntp, Facts{PlaceRead: true}, NTP, Differs},

		{"OTA URL under the base", ota, Facts{OTAURL: "HTTP://FW.example:80/ota/tasmota.bin.gz"}, OTABase, OK},
		{"OTA URL in a folder that only starts alike", ota, Facts{OTAURL: "http://fw.example/ota-old/tasmota.bin.gz"}, OTABase, Differs},
		{"OTA URL on a host that only starts alike", ota, Facts{OTAURL: "http://fw.example.org/ota/tasmota.bin.gz"}, OTABase, Differs},
		{"OTA URL on another port", ota, Facts{OTAURL: "http://fw.example:8080/ota/tasmota.bin.gz"}, OTABase, Differs},
		{"OTA URL unset on the device", ota, Facts{OTARead: true}, OTABase, Differs},
		{"OTA URL never read", ota, Facts{}, OTABase, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Compare(tc.e, tc.f)
			if len(got) != 1 || got[0].Kind != tc.kind || got[0].State != tc.want {
				t.Fatalf("Compare = %+v, want one check %d in state %d", got, tc.kind, tc.want)
			}
		})
	}
	if got := Compare(model.LocationExpect{}, Facts{MQTTHost: "x"}); len(got) != 0 {
		t.Errorf("a location that expects nothing gives checks: %+v", got)
	}
}
