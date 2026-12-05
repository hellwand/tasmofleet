package fwselect

import (
	"errors"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// TestDecide: the update policy is one table-tested function (TasmoAdmin
// lesson A5: scattered version checks flashed devices that were already
// current, or skipped ones that were not). Versions compare numerically per
// field, so 16.10.0 is newer than 16.9.0 even though it sorts lower as text.
func TestDecide(t *testing.T) {
	newer, reinst, down := model.PolicyOnlyNewer, model.PolicyReinstall, model.PolicyAllowDowngrade
	tests := []struct {
		current, target string
		variant         string
		policy          model.UpdatePolicy
		want            Decision
		wantErr         bool
	}{
		{"15.0.0", "16.0.0", "tasmota", newer, DecideUpgrade, false},
		{"15.0.0", "16.0.0", "tasmota", reinst, DecideUpgrade, false},
		{"15.0.0", "16.0.0", "tasmota", down, DecideUpgrade, false},
		{"16.0.0", "16.0.0", "tasmota", newer, DecideSkip, false},
		{"16.0.0", "16.0.0", "tasmota", reinst, DecideReinstall, false},
		{"16.0.0", "16.0.0", "tasmota", down, DecideSkip, false},
		{"16.0.0", "15.0.0", "tasmota", newer, DecideSkip, false},
		{"16.0.0", "15.0.0", "tasmota", reinst, DecideSkip, false},
		{"16.0.0", "15.0.0", "tasmota", down, DecideDowngrade, false},
		// An unset policy is the documented default, the most conservative one.
		{"16.0.0", "16.0.0", "tasmota", "", DecideSkip, false},
		{"15.0.0", "16.0.0", "tasmota", "", DecideUpgrade, false},
		{"16.0.0", "15.0.0", "tasmota", "", DecideSkip, false},
		// Numeric, not lexical.
		{"16.9.0", "16.10.0", "tasmota", newer, DecideUpgrade, false},
		{"16.10.0", "16.9.0", "tasmota", newer, DecideSkip, false},
		{"9.5.0", "10.0.0", "tasmota", newer, DecideUpgrade, false},
		// Different field counts: missing fields are zero.
		{"16.0", "16.0.0", "tasmota", reinst, DecideReinstall, false},
		{"16.0.0", "16.0.0.1", "tasmota", newer, DecideUpgrade, false},
		{"16.0.0.1", "16.0.0", "tasmota", newer, DecideSkip, false},
		{"16.0.0.1", "16.0.0", "tasmota", down, DecideDowngrade, false},
		{"16.0.1", "16.0.0.9", "tasmota", down, DecideDowngrade, false},
		{"16.1.0", "16.0.9", "tasmota", newer, DecideSkip, false},
		{"15.9.9", "16.0.0", "tasmota", newer, DecideUpgrade, false},
		// Minimal and safeboot must always leave: even for an older target
		// and the "only-newer" policy.
		{"16.0.0", "16.0.0", "minimal", newer, DecideUpgrade, false},
		{"16.0.0", "15.0.0", "minimal", newer, DecideUpgrade, false},
		{"16.0.0", "16.0.0", "safeboot", newer, DecideUpgrade, false},
		// An unknown version cannot be shown to be past the migration path (8.1.0, #892), so it is not sent
		// past 8.5.1; Guard refuses it anyway (an identity without a version is not Known).
		{"", "16.0.0", "minimal", newer, "", true},
		{"", "8.5.1", "minimal", newer, DecideUpgrade, false},
		// Bad input.
		{"16.0.0", "16.0.0", "tasmota", "sometimes", "", true},
		{"", "16.0.0", "tasmota", newer, "", true},
		{"16.0.0", "", "tasmota", newer, "", true},
		{"16.0.0", "v16", "tasmota", newer, "", true},
		{"16.x", "16.0.0", "tasmota", newer, "", true},
		{"16.0.0", "16.0.0", "minimal", "sometimes", "", true},
		{"16.0.0", "", "minimal", newer, "", true},
	}
	for _, tt := range tests {
		name := tt.current + "->" + tt.target + "/" + tt.variant + "/" + string(tt.policy)
		t.Run(name, func(t *testing.T) {
			id := model.Identity{Version: tt.current, Variant: tt.variant}
			got, err := Decide(id, Choice{Release: tt.target, Policy: tt.policy})
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q", got)
				}
				if got != "" {
					t.Errorf("decision on error = %q, want empty", got)
				}
				return
			}
			wantErr(t, err, nil)
			if got != tt.want {
				t.Errorf("Decide = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestNewerThanTarget: a skip has two causes, and the preview must tell them apart (#1586). A device already on
// the target needs nothing; a device on a NEWER version (a development build 16.0.0.7 against the release
// 16.0.0) is left alone only because the policy does not allow a downgrade, and the person has to be told
// that, or "already at target" reads as a lie about a device that visibly runs something else.
func TestNewerThanTarget(t *testing.T) {
	newer, reinst, down := model.PolicyOnlyNewer, model.PolicyReinstall, model.PolicyAllowDowngrade
	tests := []struct {
		current, target string
		policy          model.UpdatePolicy
		want            bool
	}{
		{"16.0.0.7", "16.0.0", newer, true},
		{"16.0.0.7", "16.0.0", reinst, true}, // reinstall flashes an equal version, never an older one
		{"16.0.0", "16.0.0", newer, false},
		{"16.0.0", "16.0.0", down, false},
		{"15.0.0", "16.0.0", newer, false},
		{"16.10.0", "16.9.0", newer, true}, // numeric, not lexical
		{"16.0.0", "16.0.0.0", newer, false},
		{"", "16.0.0", newer, false}, // an unreadable version is no claim about order
		{"16.0.0", "v16", newer, false},
	}
	for _, tt := range tests {
		t.Run(tt.current+"->"+tt.target+"/"+string(tt.policy), func(t *testing.T) {
			id := model.Identity{Version: tt.current, Variant: "tasmota"}
			if got := NewerThanTarget(id, Choice{Release: tt.target, Policy: tt.policy}); got != tt.want {
				t.Errorf("NewerThanTarget = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCompareVersions pins the comparison itself, including very long and
// very large fields that must not overflow into a wrong order.
func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
		err  bool
	}{
		{"1", "1", 0, false},
		{"1", "2", -1, false},
		{"2", "1", 1, false},
		{"1.0.0.0", "1", 0, false},
		{"1.2", "1.10", -1, false},
		{"0.0.1", "0.0.0", 1, false},
		{"99999999999999999999", "1", 0, true},
		{"1.-1", "1", 0, true},
		{"1.+1", "1", 0, true},
		{"1. 1", "1", 0, true},
		{"", "1", 0, true},
		{"1", "1.", 0, true},
	}
	for _, tt := range tests {
		got, err := compareVersions(tt.a, tt.b)
		if tt.err {
			if err == nil {
				t.Errorf("compareVersions(%q,%q): want error", tt.a, tt.b)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("compareVersions(%q,%q) = %d,%v, want %d", tt.a, tt.b, got, err, tt.want)
		}
	}
}

// TestDecideRefusesVersionsOutsideTheStrictForm: safety rule 1, never guess. The shared grammar (#1054) reads a
// pre-release, a leading v and a Status 2 image name, but fwselect compares only the plain numeric form it was
// given by detection and the release index; anything else is errBadVersion, on the device side and on the
// release side, whatever the policy.
func TestDecideRefusesVersionsOutsideTheStrictForm(t *testing.T) {
	for _, bad := range []string{"16.0.0-rc1", "v16.0.0", "16.0.0(release-tasmota)", "99999999999999999999.0.0"} {
		for _, policy := range []model.UpdatePolicy{model.PolicyOnlyNewer, model.PolicyReinstall, model.PolicyAllowDowngrade} {
			if _, err := Decide(model.Identity{Version: bad, Variant: "tasmota"}, Choice{Release: "16.0.0", Policy: policy}); !errors.Is(err, errBadVersion) {
				t.Errorf("Decide(device %q, %s) = %v, want errBadVersion", bad, policy, err)
			}
			if _, err := Decide(model.Identity{Version: "15.0.0", Variant: "tasmota"}, Choice{Release: bad, Policy: policy}); !errors.Is(err, errBadVersion) {
				t.Errorf("Decide(release %q, %s) = %v, want errBadVersion", bad, policy, err)
			}
		}
		// A device past the migration floor still has its version read when the target is past the step.
		if _, err := Decide(model.Identity{Version: bad, Variant: "tasmota"}, Choice{Release: "16.1.0"}); !errors.Is(err, errBadVersion) {
			t.Errorf("Decide(device %q to 16.1.0) = %v, want errBadVersion", bad, err)
		}
	}
}

// TestDecideSettingsMigration: the preview runs Decide before it fetches the target file, so the
// settings-migration stop (#892) must refuse there already, not only in Guard: otherwise the preview of an
// old device first downloads a 16.1 image that may never be sent. The policy never overrides the stop, and
// a downgrade of a device that is past the floor stays what it was.
func TestDecideSettingsMigration(t *testing.T) {
	newer, reinst, down := model.PolicyOnlyNewer, model.PolicyReinstall, model.PolicyAllowDowngrade
	tests := []struct {
		current, target, variant string
		policy                   model.UpdatePolicy
		want                     Decision
		wantErr                  error
	}{
		{"9.5.0", "16.1.0", "tasmota", newer, "", ErrSettingsMigration},
		{"9.5.0", "16.1.0", "tasmota", reinst, "", ErrSettingsMigration},
		{"9.5.0", "16.1.0", "tasmota", down, "", ErrSettingsMigration},
		{"9.5.0", "16.0.0.1", "tasmota", newer, "", ErrSettingsMigration},
		{"10.0.0", "16.1.0", "tasmota", newer, "", ErrSettingsMigration},
		{"10.0.0.2", "16.1.0", "tasmota", newer, "", ErrSettingsMigration},
		{"9.5.0", "16.1.0", "minimal", newer, "", ErrSettingsMigration},
		{"9.5.0", "16.0.0", "tasmota", newer, DecideUpgrade, nil},
		{"9.5.0", "16.0.0", "minimal", newer, DecideUpgrade, nil},
		{"9.5.0", "15.3.0", "tasmota", newer, DecideUpgrade, nil},
		{"10.0.0.3", "16.1.0", "tasmota", newer, DecideUpgrade, nil},
		{"16.0.0", "16.1.0", "tasmota", newer, DecideUpgrade, nil},
		{"16.1.0", "15.0.0", "tasmota", down, DecideDowngrade, nil},
		// Below 8.1.0 not even 16.0.0 migrates the settings (Tasmota's migration path goes through 8.5.1).
		{"7.2.0", "16.0.0", "tasmota", newer, "", ErrMigrationPath},
		{"7.2.0", "16.1.0", "tasmota", reinst, "", ErrMigrationPath},
		{"7.2.0", "8.5.1", "tasmota", newer, DecideUpgrade, nil},
		{"8.1.0", "16.0.0", "tasmota", newer, DecideUpgrade, nil},
		{"8.1.0", "16.1.0", "tasmota", newer, "", ErrSettingsMigration},
	}
	for _, tt := range tests {
		t.Run(tt.current+"->"+tt.target+"/"+tt.variant+"/"+string(tt.policy), func(t *testing.T) {
			got, err := Decide(model.Identity{Version: tt.current, Variant: tt.variant}, Choice{Release: tt.target, Policy: tt.policy})
			wantErr(t, err, tt.wantErr)
			if got != tt.want {
				t.Errorf("Decide = %q, want %q", got, tt.want)
			}
		})
	}
	// Fail closed: a minimal device whose version is not known is not sent past the step.
	if _, err := Decide(model.Identity{Variant: "minimal"}, Choice{Release: "16.1.0", Policy: newer}); err == nil {
		t.Error("Decide let a minimal device of unknown version go to 16.1.0")
	}
}
