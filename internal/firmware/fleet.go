package firmware

import (
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmotaver"
)

// Position is where a device's running version stands against a release.
type Position string

// Positions.
const (
	PosBelow   Position = "below"   // the device runs an older version: an update is possible
	PosAt      Position = "at"      // same version
	PosAbove   Position = "above"   // the device runs a newer version
	PosUnknown Position = "unknown" // version not detected yet, or one the order cannot read
)

// ComparePosition places the running version of id against release. A version tasmotaver cannot read (a field too
// large for an int) has no place in the order: it is unknown, never the oldest (#1054).
func ComparePosition(release string, id model.Identity) Position {
	if _, ok := tasmotaver.Parse(id.Version); !ok {
		return PosUnknown
	}
	switch c := CompareVersions(id.Version, release); {
	case c < 0:
		return PosBelow
	case c > 0:
		return PosAbove
	default:
		return PosAt
	}
}

// Latest returns the newest release version of rels (the "recommended" one;
// the index holds stable releases only), or "".
func Latest(rels []Release) string {
	best := ""
	for _, r := range rels {
		if best == "" || CompareVersions(r.Version, best) > 0 {
			best = r.Version
		}
	}
	return best
}

// UpdateAvailable is the one definition of "this device has a newer stable
// release available" shared by the firmware page and the device list: the
// device runs a known version older than latest. A device on minimal or
// safeboot firmware still counts (it must leave that image anyway).
func UpdateAvailable(latest string, id model.Identity) bool {
	return latest != "" && ComparePosition(latest, id) == PosBelow
}

// DeviceNeed is what one device needs from a release.
type DeviceNeed struct {
	DeviceID model.DeviceID
	Name     string
	Position Position
	// Files are the upstream file names the device would use for this
	// release: its own build and, for an ESP8266, tasmota-minimal. Empty when
	// Skip is set.
	Files []string
	Skip  string // why the device needs nothing: excluded, or no build can be chosen
	// NeedsChoice is set when Skip is a choice the update preview asks the person for: the language build of a device
	// that never reported it (#686), or one of the two builds of an ESP32-S2 (#1076). Such a device is no dead end like
	// unknown hardware: the update goes ahead once the person has chosen (#1146).
	NeedsChoice bool
}

// ReleaseNeeds is the fleet's view of one release.
type ReleaseNeeds struct {
	Release string
	Devices []DeviceNeed
	// Files is the sorted union of all devices' files that the release
	// offers; Missing lists wanted files the release index does not offer.
	Files   []string
	Missing []string
}

// FleetNeeds computes, per device, the files an update to rel would use:
// fwselect.Select on the device's identity (keeping its variant and
// language) plus the tasmota-minimal image for every ESP8266. A device on
// minimal or safeboot firmware gets the standard build. Devices excluded
// from OTA and devices whose hardware or version is not known need nothing.
// Nothing here is a safety decision: the OTA engine runs the full guard
// before every flash.
func FleetNeeds(rel Release, devs []model.Device) ReleaseNeeds {
	out := ReleaseNeeds{Release: rel.Version}
	offered := map[string]bool{}
	for _, f := range rel.Files {
		offered[f] = true
	}
	union := map[string]bool{}
	missing := map[string]bool{}
	for _, d := range devs {
		n := DeviceNeed{DeviceID: d.ID, Name: d.Name, Position: ComparePosition(rel.Version, d.Identity)}
		switch files, err := deviceFiles(rel.Version, d); {
		case d.OTAExcluded:
			n.Skip = "excluded from OTA"
		case err != nil:
			n.Skip = skipReason(err)
			slog.Debug("firmware: device needs no file", "device", d.ID, "release", rel.Version, "err", err)
			n.NeedsChoice = errors.Is(err, errLanguageChoice) || errors.Is(err, fwselect.ErrBuildChoiceNeeded)
		default:
			n.Files = files
			for _, f := range files {
				if offered[f] {
					union[f] = true
				} else {
					missing[f] = true
				}
			}
		}
		out.Devices = append(out.Devices, n)
	}
	sort.SliceStable(out.Devices, func(i, j int) bool { return lessFold(out.Devices[i].Name, out.Devices[j].Name) })
	out.Files, out.Missing = keys(union), keys(missing)
	return out
}

// errLanguageChoice is why a device with no known language build has no file yet.
var errLanguageChoice = errors.New("language choice needed")

// ErrCustomFirmware is why a device that runs a custom or unrecognised build has no file (fwselect.ErrVariantChoiceNeeded,
// #1572): TasmoFleet does not replace such a build unasked. Its text is the clause the Firmware page shows after the
// device name and the update preview builds its advice on, so the two say the same.
var ErrCustomFirmware = errors.New("runs a custom or unrecognised firmware, which is only replaced on request")

// errIdentityUnread is why a device whose chip, firmware version or variant TasmoFleet never read has no file
// (fwselect.ErrUnknownHardware for an identity that is not Known). It is a device that never answered or whose
// credentials failed, not hardware TasmoFleet looked at and could not match, so the admin looks at reachability and
// credentials first.
var errIdentityUnread = errors.New("has not been read yet, so TasmoFleet does not know its chip and firmware")

// skipClauses are the reasons deviceFiles can give, worded for the Firmware page, which shows one after the device
// name. Order matters: a more specific error comes before the one it wraps (ErrBuildChoiceNeeded wraps
// ErrUnknownHardware, ErrVariantChoiceNeeded wraps ErrVariantChange). The clauses stay free of the words
// the web package's knownReason replaces ("unknown hardware", "safeboot", "timeout" ...) and of hyphens, so the page
// shows them as written, only with a capital first letter.
var skipClauses = []struct {
	err    error
	clause string
}{
	{errIdentityUnread, errIdentityUnread.Error()},
	{errLanguageChoice, errLanguageChoice.Error()},
	{ErrCustomFirmware, ErrCustomFirmware.Error()},
	{fwselect.ErrBuildChoiceNeeded, "needs its build chosen, because two builds report the same image name"},
	{fwselect.ErrUnknownHardware, "has hardware that TasmoFleet cannot match to a Tasmota build"},
	{fwselect.ErrVariantChange, "would need a different build than the one it runs, which is only done on request"},
	{fwselect.ErrNoSuchVariant, "runs a variant that Tasmota does not build for this chip"},
}

// skipFallback covers an error no clause above knows, so internal text never reaches the page.
const skipFallback = "has no firmware build that TasmoFleet can choose"

// skipReason is the plain clause for an error of deviceFiles. The raw error is for the log, not for the page.
func skipReason(err error) string {
	for _, c := range skipClauses {
		if errors.Is(err, c.err) {
			return c.clause
		}
	}
	return skipFallback
}

func deviceFiles(release string, d model.Device) ([]string, error) {
	id := d.Identity
	c := fwselect.Choice{Release: release, Policy: model.PolicyOnlyNewer}
	if id.Variant == "minimal" || id.Variant == "safeboot" {
		c.Variant, c.AllowVariantChange = "tasmota", true
	}
	sel, err := fwselect.Select(id, c)
	if errors.Is(err, fwselect.ErrLanguageUnknown) {
		return nil, errLanguageChoice
	}
	if errors.Is(err, fwselect.ErrVariantChoiceNeeded) {
		return nil, ErrCustomFirmware
	}
	if errors.Is(err, fwselect.ErrUnknownHardware) && !id.Known() {
		return nil, errIdentityUnread
	}
	if err != nil {
		return nil, fmt.Errorf("no build can be chosen: %w", err)
	}
	files := []string{sel.Filename}
	if sel.Minimal != "" {
		files = append(files, sel.Minimal)
	}
	return files, nil
}

// UsedBy returns the devices of needs that would use file.
func (n ReleaseNeeds) UsedBy(file string) []DeviceNeed {
	var out []DeviceNeed
	for _, d := range n.Devices {
		for _, f := range d.Files {
			if f == file {
				out = append(out, d)
				break
			}
		}
	}
	return out
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func lessFold(a, b string) bool {
	la, lb := strings.ToLower(a), strings.ToLower(b)
	if la != lb {
		return la < lb
	}
	return a < b
}
