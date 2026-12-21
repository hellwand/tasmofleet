// Package fleetstatus holds the one definition of "ok, warning, critical, unknown" (#1343): Device judges one device,
// Group rolls the devices of a location up, Top the locations. It is pure: no I/O and no clock.
package fleetstatus

import (
	"slices"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// Grace is how long a device may be offline before it is critical. A restart, a flash by hand or a short drop of the
// WLAN ends well inside it.
const Grace = 5 * time.Minute

// HeldGrace is Grace while an operation of TasmoFleet holds the device: an update keeps it silent for several minutes
// (the reboot window of a job is 8). It has an end, so a command sent to a device that is long gone excuses nothing.
const HeldGrace = 15 * time.Minute

// Level is a status. In a roll-up Unknown is worse than OK, because nobody can say that all is well, and better than
// Warning, because nothing is known to be wrong.
type Level int

// The levels. Unknown is the zero value: a Group without a production device has nothing to judge.
const (
	Unknown Level = iota
	OK
	Warning
	Critical
)

// String is the word in the UI and the label on /metrics.
func (l Level) String() string {
	switch l {
	case OK:
		return "ok"
	case Warning:
		return "warning"
	case Critical:
		return "critical"
	case Unknown:
	}
	return "unknown"
}

// Reason is why a device is not ok.
type Reason int

// The reasons, in the order Device returns them.
const (
	Offline Reason = iota
	AuthFailed
	Stale
	LocationDiffers
	PolicyDiffers
	BackupFailed
	Reasons // how many there are
)

// Facts is what is known of one device. A fact that is not known is false: it is no warning.
type Facts struct {
	Production bool // development and lab devices are counted, they never degrade a status (#1335)
	State      model.HealthState
	Since      time.Time // when State began; zero: not known
	// Heard: the device was in contact in this run until about Since. Without it Since is only when TasmoFleet noticed
	// (after its own restart, or once polls failed for a device that had long gone stale), and there is no grace.
	Heard bool
	Held  bool // an operation of TasmoFleet holds the device: it is silent on purpose

	LocationDiffers bool // differs from an expected value of its location (locexpect)
	PolicyDiffers   bool // at least one policy deviation
	Outdated        bool // a newer stable release exists: worth knowing, no reason to be anything but ok (#1768)
	BackupFailed    bool // the newest backup attempt failed
}

// Status is the judgement of one device.
type Status struct {
	Production bool // Facts.Production: only such a device counts in the level of a Group
	Level      Level
	Reasons    []Reason
	Offline    bool // offline by the rule of Critical, whatever the environment
	// Outdated is counted beside the status. One Tasmota release makes nearly every device outdated at once, and a warning
	// for each would hide the devices that need a person (#1768).
	Outdated bool
}

// Has says whether r is one of the reasons.
func (s Status) Has(r Reason) bool { return slices.Contains(s.Reasons, r) }

// Raises says whether the device is counted as a warning or worse at its location.
func (s Status) Raises() bool { return s.Production && s.Level >= Warning }

// Device judges one device.
func Device(now time.Time, f Facts) Status {
	s := Status{Production: f.Production, Outdated: f.Outdated}
	add := func(on bool, l Level, r Reason) {
		if on {
			s.Level = max(s.Level, l)
			s.Reasons = append(s.Reasons, r)
		}
	}
	if f.State != model.HealthUnknown && f.State != "" {
		s.Level = OK
	}
	grace := Grace
	if f.Held {
		grace = HeldGrace
	}
	s.Offline = f.State == model.HealthOffline && (!f.Heard || now.Sub(f.Since) >= grace)
	add(s.Offline, Critical, Offline)
	add(f.State == model.HealthAuthFailed, Warning, AuthFailed)
	add(f.State == model.HealthStale && !f.Held, Warning, Stale)
	add(f.LocationDiffers, Warning, LocationDiffers)
	add(f.PolicyDiffers, Warning, PolicyDiffers)
	add(f.BackupFailed, Warning, BackupFailed)
	return s
}

// Group is the status of a location: the worst of its production devices, and how many there are of each. The zero
// value is a location without devices.
type Group struct {
	Level                          Level
	Production                     int // = OK + Warning + Critical + Unknown
	OK, Warning, Critical, Unknown int
	By                             [Reasons]int // production devices per reason; a device with two reasons counts in both
	Outdated                       int          // production devices with a newer stable release
	Other, OtherOffline            int          // development and lab devices, and how many of them are offline
}

// Add counts one device.
func (g *Group) Add(s Status) {
	if !s.Production {
		g.Other++
		if s.Offline {
			g.OtherOffline++
		}
		return
	}
	g.Production++
	if s.Outdated {
		g.Outdated++
	}
	for _, r := range s.Reasons {
		g.By[r]++
	}
	switch s.Level {
	case OK:
		g.OK++
	case Warning:
		g.Warning++
	case Critical:
		g.Critical++
	case Unknown:
		g.Unknown++
	}
	switch {
	case g.Critical > 0:
		g.Level = Critical
	case g.Warning > 0:
		g.Level = Warning
	case g.Unknown > 0:
		g.Level = Unknown
	default:
		g.Level = OK
	}
}

// Top is the worst status of the locations that have a production device; Unknown when none has.
func Top(gs []Group) Level {
	var all Group
	for _, g := range gs {
		if g.Production > 0 {
			all.Add(Status{Production: true, Level: g.Level})
		}
	}
	return all.Level
}
