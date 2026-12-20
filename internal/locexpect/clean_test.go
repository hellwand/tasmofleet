package locexpect

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Why (#1342): what an admin types is compared with what devices report later. If it were stored as typed, "1" would
// never equal a device's "+01:00" and a range with host bits or a trailing comma would look like a deviation of every
// device in the place.
func TestCleanNormalisesToWhatADeviceReports(t *testing.T) {
	got, err := Clean(model.LocationExpect{
		Broker: " mqtt.example ", Aliases: []string{"192.168.40.2", " ", "192.168.40.2", "fe80::1"}, Ranges: []string{"192.168.40.7/24", "10.8.0.9", ""},
		GroupTopics: []string{" workshop "}, Timezone: "1", Latitude: "52.5200", Longitude: "-0.0", NTP: []string{"pool.ntp.org"}, OTABase: " http://fw.example:8092/ota/ ",
	})
	if err != nil {
		t.Fatal(err)
	}
	got.Longitude = strings.TrimPrefix(got.Longitude, "-")
	want := model.LocationExpect{
		Broker: "mqtt.example", Aliases: []string{"192.168.40.2", "fe80::1"}, Ranges: []string{"192.168.40.0/24", "10.8.0.9/32"},
		GroupTopics: []string{"workshop"}, Timezone: "+01:00", Latitude: "52.52", Longitude: "0", NTP: []string{"pool.ntp.org"}, OTABase: "http://fw.example:8092/ota/",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Clean = %+v\nwant    %+v", got, want)
	}
	// A broker on another port names it; an IPv6 broker takes brackets then. Both are kept as typed, trimmed.
	for _, b := range []string{"mqtt.example:8883", "[fe80::1]:8883", "192.168.40.2:1884"} {
		if got, err := Clean(model.LocationExpect{Broker: " " + b + " "}); err != nil || got.Broker != b {
			t.Errorf("broker %q: %q, %v", b, got.Broker, err)
		}
	}
	// An empty form expects nothing at all: no card, no row.
	if got, err := Clean(model.LocationExpect{Aliases: []string{""}, Ranges: []string{" "}, GroupTopics: []string{""}, NTP: []string{""}}); err != nil || !got.Empty() {
		t.Fatalf("an empty form: %+v, %v; want nothing expected", got, err)
	}
}

// Why (#1342): a value no device can ever have (a port in the host, a wildcard topic, an offset of 20 hours) would flag
// the whole location for ever. It is refused, at its own field, so the form can say so beside that input.
func TestCleanRefusesValuesNoDeviceCanHave(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		e           model.LocationExpect
	}{
		{"a port out of range", FieldBroker, model.LocationExpect{Broker: "mqtt.example:70000"}},
		{"a host name in brackets", FieldBroker, model.LocationExpect{Broker: "[mqtt.example]:1883"}},
		{"offset +15", FieldTimezone, model.LocationExpect{Timezone: "+15"}},
		{"offset -14", FieldTimezone, model.LocationExpect{Timezone: "-14:00"}},
		{"a negative offset under an hour", FieldTimezone, model.LocationExpect{Timezone: "-0:30"}},
		{"host with a scheme", FieldBroker, model.LocationExpect{Broker: "mqtt://mqtt.example"}},
		{"other names without the broker", FieldBroker, model.LocationExpect{Aliases: []string{"mqtt.example"}}},
		{"a bad other name", FieldAliases, model.LocationExpect{Broker: "a", Aliases: []string{"b c"}}},
		{"no range", FieldRanges, model.LocationExpect{Ranges: []string{"192.168.40.0/33"}}},
		{"a host name as a range", FieldRanges, model.LocationExpect{Ranges: []string{"lan"}}},
		{"a wildcard topic", FieldGroupTopics, model.LocationExpect{GroupTopics: []string{"work/#"}}},
		{"five group topics", FieldGroupTopics, model.LocationExpect{GroupTopics: []string{"a", "b", "c", "d", "e"}}},
		{"an offset out of range", FieldTimezone, model.LocationExpect{Timezone: "+20:00"}},
		{"a zone name", FieldTimezone, model.LocationExpect{Timezone: "Europe/Berlin"}},
		{"four time servers", FieldNTP, model.LocationExpect{NTP: []string{"a", "b", "c", "d"}}},
		{"latitude out of range", FieldLatitude, model.LocationExpect{Latitude: "91", Longitude: "1"}},
		{"latitude NaN", FieldLatitude, model.LocationExpect{Latitude: "NaN", Longitude: "1"}},
		{"longitude missing", FieldLongitude, model.LocationExpect{Latitude: "52"}},
		{"latitude missing", FieldLatitude, model.LocationExpect{Longitude: "13"}},
		{"firmware address without a scheme", FieldOTABase, model.LocationExpect{OTABase: "fw.example/ota"}},
		// The expected values are shown to everybody who sees a device, so a login must not get into them.
		{"firmware address with a login", FieldOTABase, model.LocationExpect{OTABase: "http://me:secret@fw.example/"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Clean(tc.e)
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Fatalf("Clean(%+v) = %v, want a refusal of %s", tc.e, err, tc.field)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("the refusal repeats the login: %v", err)
			}
		})
	}
}

// Why (#1342): the audit names what an admin changed; a save that changes nothing must name nothing, or every look at
// the form would fill the log.
func TestChangedNamesTheFields(t *testing.T) {
	a := model.LocationExpect{Broker: "a", Ranges: []string{"10.0.0.0/8"}, Timezone: "99"}
	b := model.LocationExpect{Broker: "a", Ranges: []string{"10.0.0.0/8", "172.16.0.0/12"}, OTABase: "http://x/"}
	if got := Changed(a, b); !reflect.DeepEqual(got, []string{FieldRanges, FieldTimezone, FieldOTABase}) {
		t.Errorf("Changed = %v", got)
	}
	if got := Changed(a, a); got != nil {
		t.Errorf("Changed of equal values = %v, want none", got)
	}
	// Every field of the struct has to be in the list, or a change of a new one is saved without a trace.
	if n := reflect.TypeFor[model.LocationExpect]().NumField(); n != 9 {
		t.Errorf("LocationExpect has %d fields: add the new one to Clean, Changed and Compare", n)
	}
}
