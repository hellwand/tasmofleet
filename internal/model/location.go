package model

import (
	"reflect"
	"time"
)

// LocationID identifies a location (#1341). Ids are never reused: a deleted location's id is not given to a new one
// (the table counts with AUTOINCREMENT, #498).
type LocationID int64

// HomeLocation is the home base: created by migration 0058, the location of every device nobody placed elsewhere
// (existing devices at the upgrade and every new one). It can be renamed but never deleted.
const HomeLocation LocationID = 1

// LocationExpect is what the devices of a location should have (#1342). Every value is optional; an empty one is not
// checked. TasmoFleet compares it with what a device reports (package locexpect) and never writes it to one. The store
// keeps it as one JSON object, so the JSON names stay as they are.
type LocationExpect struct {
	// Broker is the MQTT host the devices use, Aliases are other names of the same broker that count as right too.
	Broker  string   `json:"broker,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	// Ranges are CIDR prefixes; a device's address has to be in one of them.
	Ranges []string `json:"ranges,omitempty"`
	// GroupTopics are the group topics a device has to listen on; it may have more.
	GroupTopics []string `json:"group_topics,omitempty"`
	// Timezone is written as a device reports it: "99" or "+01:00".
	Timezone string `json:"timezone,omitempty"`
	// Latitude and Longitude are decimal degrees, both set or both empty.
	Latitude  string `json:"latitude,omitempty"`
	Longitude string `json:"longitude,omitempty"`
	// NTP are the time servers a device has to use, in any order; it may have more.
	NTP []string `json:"ntp,omitempty"`
	// OTABase is the beginning of the OTA URL: scheme, host and the folder.
	OTABase string `json:"ota_base,omitempty"`
}

// Empty reports whether the location expects nothing.
func (e LocationExpect) Empty() bool { return reflect.ValueOf(e).IsZero() }

// Location is a place where devices are (#1341): TasmoFleet's own grouping, never sent to a device. The list is
// flat; every device is in exactly one location.
type Location struct {
	ID   LocationID
	Name string
	// Home marks the home base (HomeLocation); exactly one location has it.
	Home bool
	// Devices is how many devices are in the location (filled by ListLocations and GetLocation).
	Devices int
	// Expect is what the devices of the location should have (#1342); the zero value expects nothing.
	Expect    LocationExpect
	CreatedAt time.Time
	UpdatedAt time.Time
}
