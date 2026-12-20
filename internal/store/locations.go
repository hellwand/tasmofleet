package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/hellwand/tasmofleet/internal/model"
)

// The refusals of the location triggers (migration 0058, #1341). The store maps them from the trigger messages;
// nobody else reads the SQLite text.
var (
	// ErrUnknownLocation: a device row would point at a location that does not exist.
	ErrUnknownLocation = errors.New("store: unknown location")
	// ErrHomeLocation: the home base cannot be deleted.
	ErrHomeLocation = errors.New("store: the home base cannot be deleted")
	// ErrLocationInUse: a location that still holds devices cannot be deleted.
	ErrLocationInUse = errors.New("store: devices are in the location")
)

// locationTriggerErrors maps the RAISE message of each trg_* trigger of migration 0058 to its typed error.
var locationTriggerErrors = map[string]error{
	"tasmofleet: location: home base": ErrHomeLocation,
	"tasmofleet: location: in use":    ErrLocationInUse,
	"tasmofleet: location: unknown":   ErrUnknownLocation,
}

// triggerErr returns the typed error of a location trigger refusal, or nil for any other error (an unknown trigger
// message passes through unmapped).
func triggerErr(err error) error {
	var se *sqlite.Error
	if !errors.As(err, &se) || se.Code() != sqlite3.SQLITE_CONSTRAINT_TRIGGER {
		return nil
	}
	for msg, typed := range locationTriggerErrors {
		if strings.Contains(se.Error(), msg) {
			return typed
		}
	}
	return nil
}

// LocationStore persists the locations devices are in (#1341). A device's location is Device.LocationID, written
// by DeviceStore; this store owns the list itself.
type LocationStore interface {
	// ListLocations returns every location, the home base first, then by name ignoring case, each with its
	// device count.
	ListLocations(ctx context.Context) ([]model.Location, error)
	// GetLocation returns one location with its device count; ErrNotFound if there is none with this id.
	GetLocation(ctx context.Context, id model.LocationID) (model.Location, error)
	// CreateLocation stores a new location (never the home base) and returns its id, which no deleted location
	// ever had. A name another location has (ignoring case) is ErrConflict. The caller validates the name.
	CreateLocation(ctx context.Context, name string) (model.LocationID, error)
	// UpdateLocation writes the name and the expected values (#1342); ErrNotFound for an unknown id, ErrConflict for a
	// name in use. The caller validates both.
	UpdateLocation(ctx context.Context, id model.LocationID, name string, expect model.LocationExpect) error
	// DeleteLocation removes a location: ErrHomeLocation for the home base, ErrLocationInUse while a device is in
	// it, ErrNotFound for an unknown id.
	DeleteLocation(ctx context.Context, id model.LocationID) error
}

const locationSelect = `SELECT l.id, l.name, l.home, l.created_at, l.updated_at, l.expected,
	(SELECT COUNT(*) FROM devices d WHERE d.location_id = l.id) FROM locations l`

func scanLocation(r scanner) (model.Location, error) {
	var l model.Location
	var home int
	var created, updated int64
	var expected string
	if err := r.Scan(&l.ID, &l.Name, &home, &created, &updated, &expected, &l.Devices); err != nil {
		return model.Location{}, err
	}
	if err := json.Unmarshal([]byte(expected), &l.Expect); err != nil {
		return model.Location{}, fmt.Errorf("store: location %d: expected values: %w", l.ID, err)
	}
	l.Home, l.CreatedAt, l.UpdatedAt = home == 1, fromMS(created), fromMS(updated)
	return l, nil
}

func (s *SQLite) ListLocations(ctx context.Context) ([]model.Location, error) {
	rows, err := s.db.QueryContext(ctx, locationSelect)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []model.Location
	for rows.Next() {
		l, err := scanLocation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Sorted here, not in SQL: COLLATE NOCASE folds ASCII only, so "ägypten" would sort after "Österreich".
	slices.SortFunc(out, func(a, b model.Location) int {
		if a.Home != b.Home {
			if a.Home {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (s *SQLite) GetLocation(ctx context.Context, id model.LocationID) (model.Location, error) {
	l, err := scanLocation(s.db.QueryRowContext(ctx, locationSelect+` WHERE l.id = ?`, id))
	return l, notFound(err)
}

func (s *SQLite) CreateLocation(ctx context.Context, name string) (model.LocationID, error) {
	now := toMS(s.now())
	res, err := s.db.ExecContext(ctx, `INSERT INTO locations (name, home, created_at, updated_at) VALUES (?, 0, ?, ?)`, name, now, now)
	if err != nil {
		return 0, mapErr(err)
	}
	id, err := res.LastInsertId()
	return model.LocationID(id), err
}

func (s *SQLite) UpdateLocation(ctx context.Context, id model.LocationID, name string, expect model.LocationExpect) error {
	raw, err := json.Marshal(expect)
	if err != nil {
		return err
	}
	return affected(s.db.ExecContext(ctx, `UPDATE locations SET name = ?, expected = ?, updated_at = ? WHERE id = ?`, name, string(raw), toMS(s.now()), id))
}

func (s *SQLite) DeleteLocation(ctx context.Context, id model.LocationID) error {
	return affected(s.db.ExecContext(ctx, `DELETE FROM locations WHERE id = ?`, id))
}
