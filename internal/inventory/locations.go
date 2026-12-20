package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Location errors (#1341). ErrUnknownLocation wraps ErrInvalid: a device edit that names a location that does not
// exist is a field error of the edit. ErrLocationNameTaken wraps ErrInvalid too: another location has the name (ignoring
// case), which the Locations page words on its own. The other two say why a delete was refused.
var (
	ErrUnknownLocation   = fmt.Errorf("%w: unknown location", ErrInvalid)
	ErrLocationNameTaken = fmt.Errorf("%w: location name taken", ErrInvalid)
	ErrHomeLocation      = errors.New("inventory: the home base cannot be deleted")
	ErrLocationInUse     = errors.New("inventory: devices are still in the location")
)

// maxLocationNameLen is the longest location name, in runes.
const maxLocationNameLen = 64

// cleanLocationName trims name and checks it: 1-64 runes, no control or invisible characters (zero-width, bidi,
// the line and paragraph separators), the same set CleanName drops, so two names that look alike are compared alike.
func cleanLocationName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxLocationNameLen || strings.IndexFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) >= 0 {
		return "", fmt.Errorf("%w: location name must be 1-%d printable characters", ErrInvalid, maxLocationNameLen)
	}
	return name, nil
}

// locationErr turns the store's location refusals into the inventory's errors; id is the location the write named.
func locationErr(err error, id model.LocationID) error {
	switch {
	case errors.Is(err, store.ErrUnknownLocation):
		return fmt.Errorf("%w: location %d", ErrUnknownLocation, id)
	case errors.Is(err, store.ErrHomeLocation):
		return ErrHomeLocation
	case errors.Is(err, store.ErrLocationInUse):
		return ErrLocationInUse
	}
	return err
}

// keepLocation gives d the stored location when it carries none: zero means the writer does not know the field.
func keepLocation(d *model.Device, stored model.Device) {
	if d.LocationID == 0 {
		d.LocationID = stored.LocationID
	}
}

// ListLocations returns every location, the home base first, then by name, each with its device count.
func (m *Manager) ListLocations(ctx context.Context) ([]model.Location, error) {
	if m.loc == nil {
		return nil, ErrNotImplemented
	}
	return m.loc.ListLocations(ctx)
}

// GetLocation returns one location; store.ErrNotFound if there is none with this id.
func (m *Manager) GetLocation(ctx context.Context, id model.LocationID) (model.Location, error) {
	if m.loc == nil {
		return model.Location{}, ErrNotImplemented
	}
	return m.loc.GetLocation(ctx, id)
}

// nameTaken reports whether another location than self is called name, ignoring case the way a person reads it
// (Unicode, not only ASCII as SQLite's NOCASE). It runs under m.mu, which every location write holds.
func (m *Manager) nameTaken(ctx context.Context, name string, self model.LocationID) error {
	all, err := m.loc.ListLocations(ctx)
	if err != nil {
		return err
	}
	for _, l := range all {
		if l.ID != self && strings.EqualFold(l.Name, name) {
			return fmt.Errorf("%w: a location named %q exists", ErrLocationNameTaken, l.Name)
		}
	}
	return nil
}

// CreateLocation adds a location and audits location.create.
func (m *Manager) CreateLocation(ctx context.Context, actor, name string) (model.LocationID, error) {
	if m.loc == nil {
		return 0, ErrNotImplemented
	}
	clean, err := cleanLocationName(name)
	var id model.LocationID
	if err == nil {
		m.mu.Lock()
		if err = m.nameTaken(ctx, clean, 0); err == nil {
			id, err = m.loc.CreateLocation(ctx, clean)
		}
		m.mu.Unlock()
	}
	m.recordLocation(ctx, actor, "location.create", id, map[string]any{"name": clean}, err)
	return id, err
}

// UpdateLocation saves the name and the expected values (#1342) of a location and audits location.update: "changed"
// names what changed, "from" and "to" are the old and the new name of a rename. The expected values themselves are not
// in the audit. A save that changes nothing writes and audits nothing (#988). detail "name" (the target cell) is the name
// the location has after the call: the new one on success, the old one on a refusal, none when it is not known. A
// refused expected value is a *locexpect.FieldError (and ErrInvalid).
func (m *Manager) UpdateLocation(ctx context.Context, actor string, id model.LocationID, name string, expect model.LocationExpect) error {
	if m.loc == nil {
		return ErrNotImplemented
	}
	clean, err := cleanLocationName(name)
	detail := map[string]any{}
	if err == nil {
		if expect, err = locexpect.Clean(expect); err != nil {
			err = fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if err == nil {
		m.mu.Lock()
		var old model.Location
		old, err = m.loc.GetLocation(ctx, id)
		if err == nil {
			changed := locexpect.Changed(old.Expect, expect)
			if old.Name != clean {
				changed = append([]string{"name"}, changed...)
				detail["from"], detail["to"] = old.Name, clean
			}
			if len(changed) == 0 {
				m.mu.Unlock()
				return nil
			}
			detail["changed"], detail["name"] = changed, old.Name
			err = m.nameTaken(ctx, clean, id)
		}
		if err == nil {
			err = m.loc.UpdateLocation(ctx, id, clean, expect)
		}
		m.mu.Unlock()
	}
	if err == nil {
		detail["name"] = clean
	}
	m.recordLocation(ctx, actor, "location.update", id, detail, err)
	return err
}

// DeleteLocation removes a location and audits location.delete with its name. The home base (ErrHomeLocation) and a
// location that holds devices (ErrLocationInUse) are refused by the database, atomically with the delete.
func (m *Manager) DeleteLocation(ctx context.Context, actor string, id model.LocationID) error {
	if m.loc == nil {
		return ErrNotImplemented
	}
	detail := map[string]any{}
	m.mu.Lock()
	old, err := m.loc.GetLocation(ctx, id)
	if err == nil {
		detail["name"] = old.Name
		err = locationErr(m.loc.DeleteLocation(ctx, id), id)
	}
	m.mu.Unlock()
	m.recordLocation(ctx, actor, "location.delete", id, detail, err)
	return err
}

// recordLocation audits a location change under the target location:<id> (no target before an id exists).
func (m *Manager) recordLocation(ctx context.Context, actor, action string, id model.LocationID, detail map[string]any, err error) {
	target := ""
	if id != 0 {
		target = fmt.Sprintf("location:%d", id)
	}
	m.recordTarget(ctx, actor, action, target, detail, err)
}

// moveNames returns the names of both locations to the audit detail of a device edit that moved the device. It reads
// them before the write, under m.mu, so "from" is the name the location had when the device left it. Without a
// location store (or for a location that is gone) the name is left out; the changed list still says "location".
func (m *Manager) moveNames(ctx context.Context, old, nu model.Device) map[string]any {
	if old.LocationID == nu.LocationID || m.loc == nil {
		return nil
	}
	names := map[string]any{}
	if l, err := m.loc.GetLocation(ctx, old.LocationID); err == nil {
		names["location_from"] = l.Name
	}
	if l, err := m.loc.GetLocation(ctx, nu.LocationID); err == nil {
		names["location_to"] = l.Name
	}
	return names
}
