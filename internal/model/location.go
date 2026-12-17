package model

import "time"

// LocationID identifies a location (#1341). Ids are never reused: a deleted location's id is not given to a new one
// (the table counts with AUTOINCREMENT, #498).
type LocationID int64

// HomeLocation is the home base: created by migration 0058, the location of every device nobody placed elsewhere
// (existing devices at the upgrade and every new one). It can be renamed but never deleted.
const HomeLocation LocationID = 1

// Location is a place where devices are (#1341): TasmoFleet's own grouping, never sent to a device. The list is
// flat; every device is in exactly one location.
type Location struct {
	ID   LocationID
	Name string
	// Home marks the home base (HomeLocation); exactly one location has it.
	Home bool
	// Devices is how many devices are in the location (filled by ListLocations and GetLocation).
	Devices   int
	CreatedAt time.Time
	UpdatedAt time.Time
}
