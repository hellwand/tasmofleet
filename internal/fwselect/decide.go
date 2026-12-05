package fwselect

import (
	"fmt"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmotaver"
)

// decide implements §7.3. An empty policy means the default, only-newer.
// allow-downgrade does not imply reinstall: an equal version is skipped.
func decide(id model.Identity, c Choice) (Decision, error) {
	policy := c.Policy
	if policy == "" {
		policy = model.PolicyOnlyNewer
	}
	if policy != model.PolicyOnlyNewer && policy != model.PolicyReinstall && policy != model.PolicyAllowDowngrade {
		return "", fmt.Errorf("fwselect: unknown update policy %q", policy)
	}
	if err := migrationStop(id, c.Release); err != nil {
		return "", err
	}
	if id.Variant == variantMinimal || id.Variant == variantSafeboot {
		// The device must leave the transit image whatever the versions say.
		if !isNumericVersion(c.Release) {
			return "", fmt.Errorf("%w: target %q", errBadVersion, c.Release)
		}
		return DecideUpgrade, nil
	}
	cmp, err := compareVersions(id.Version, c.Release)
	if err != nil {
		return "", err
	}
	switch {
	case cmp < 0:
		return DecideUpgrade, nil
	case cmp == 0 && policy == model.PolicyReinstall:
		return DecideReinstall, nil
	case cmp > 0 && policy == model.PolicyAllowDowngrade:
		return DecideDowngrade, nil
	default:
		return DecideSkip, nil
	}
}

// newerThanTarget reports whether the device runs a version newer than c.Release. Decide skips such a device
// unless the policy is allow-downgrade; a preview uses this to say so instead of "already at target" (#1586).
// A version either side that cannot be read is false: no claim about the order is made (Decide refuses it).
func newerThanTarget(id model.Identity, c Choice) bool {
	cmp, err := compareVersions(id.Version, c.Release)
	return err == nil && cmp > 0
}

// migrationStop is the one implementation of the settings-migration stops (#892), whatever the chip family,
// variant or update policy: a release newer than PathStep is refused for a device running a version older
// than PathFloor (ErrMigrationPath), and a release newer than StepRelease for a device older than
// MigrationFloor (ErrSettingsMigration). It fails closed: a version or release the comparison cannot read
// is an error, never "new enough". Guard (rule 9) is the binding check; Decide only refuses early.
func migrationStop(id model.Identity, release string) error {
	for _, stop := range []struct {
		step, floor string
		err         error
	}{{PathStep, PathFloor, ErrMigrationPath}, {StepRelease, MigrationFloor, ErrSettingsMigration}} {
		past, err := compareVersions(release, stop.step)
		if err != nil {
			return fmt.Errorf("settings migration: target: %w", err)
		}
		if past <= 0 {
			return nil // not past this step, so not past the later one either
		}
		old, err := compareVersions(id.Version, stop.floor)
		if err != nil {
			return fmt.Errorf("settings migration: device version: %w", err)
		}
		if old < 0 {
			return fmt.Errorf("runs %s, target %s: %w", id.Version, release, stop.err)
		}
	}
	return nil
}

// compareVersions compares dotted numeric versions with the one Tasmota order (tasmotaver); missing fields count
// as zero. Only the plain numeric form is compared (isNumericVersion): a suffix, a v, an image name, an empty or an
// overflowing field is errBadVersion, never a guess (safety rule 1).
func compareVersions(a, b string) (int, error) {
	va, err := strictVersion(a)
	if err != nil {
		return 0, err
	}
	vb, err := strictVersion(b)
	if err != nil {
		return 0, err
	}
	return tasmotaver.Compare(va, vb), nil
}

func strictVersion(v string) (tasmotaver.Version, error) {
	if !isNumericVersion(v) {
		return tasmotaver.Version{}, fmt.Errorf("%w: %q", errBadVersion, v)
	}
	ver, ok := tasmotaver.Parse(v)
	if !ok {
		return tasmotaver.Version{}, fmt.Errorf("%w: %q: a field does not fit an int", errBadVersion, v)
	}
	return ver, nil
}
