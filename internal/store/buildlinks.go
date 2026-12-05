package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
)

// BuildLink is the build profile a device's firmware came from (#897, table device_build_profile of migration 0055):
// the profile, its current name, and the build whose image was installed (0 once that build row is pruned or gone).
type BuildLink struct {
	DeviceID    model.DeviceID
	ProfileID   model.BuildProfileID
	ProfileName string
	BuildID     model.BuildID
	LinkedAt    time.Time
}

// BuildLinkStore keeps which build profile each device runs (#897). TasmoFleet writes it only after an update job
// that really installed firmware succeeded, from the job's outcome; it never asks the device.
type BuildLinkStore interface {
	// SetDeviceBuildFromInstall records what a succeeded install put on dev: customKey is the job's TargetCustom
	// ("" for an upstream release). When the key names the image of a succeeded build whose profile still exists,
	// the device is linked to that profile and build; otherwise (an upstream release, a plain upload, a build whose
	// profile is gone) its link is removed, because the device no longer runs a built image. at is when the job
	// ended: a write older than the stored link changes nothing, so a late write cannot undo a newer one.
	SetDeviceBuildFromInstall(ctx context.Context, dev model.DeviceID, customKey string, at time.Time) error
	// DeviceBuildLink returns the link of one device; ErrNotFound when it has none.
	DeviceBuildLink(ctx context.Context, dev model.DeviceID) (BuildLink, error)
	// DeviceBuildLinks returns the link of every linked device.
	DeviceBuildLinks(ctx context.Context) (map[model.DeviceID]BuildLink, error)
}

var _ BuildLinkStore = (*SQLite)(nil)

func (s *SQLite) SetDeviceBuildFromInstall(ctx context.Context, dev model.DeviceID, customKey string, at time.Time) error {
	at = s.orNow(at)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var build, profile int64
	found := false
	if customKey != "" {
		// firmware_builds.artifact_id names the image itself (never the borrowed minimal copy, which has no build), and
		// one key names one image: the same bytes are never stored twice (C7).
		err := tx.QueryRowContext(ctx, `SELECT b.id, b.profile_id FROM firmware_builds b JOIN firmware_artifacts a ON a.id = b.artifact_id
			WHERE a.custom = ? AND b.state = 'succeeded' AND b.profile_id IS NOT NULL ORDER BY b.id DESC LIMIT 1`, customKey).Scan(&build, &profile)
		switch {
		case err == nil:
			found = true
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
	}
	if found {
		_, err = tx.ExecContext(ctx, `INSERT INTO device_build_profile (device_id, profile_id, build_id, linked_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(device_id) DO UPDATE SET profile_id = excluded.profile_id, build_id = excluded.build_id, linked_at = excluded.linked_at
			WHERE excluded.linked_at >= device_build_profile.linked_at`, dev, profile, build, toMS(at))
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM device_build_profile WHERE device_id = ? AND linked_at <= ?`, dev, toMS(at))
	}
	if err != nil {
		return mapErr(err)
	}
	return tx.Commit()
}

const buildLinkSelect = `SELECT l.device_id, l.profile_id, p.name, COALESCE(l.build_id, 0), l.linked_at
	FROM device_build_profile l JOIN build_profiles p ON p.id = l.profile_id `

func scanBuildLink(sc interface{ Scan(...any) error }) (BuildLink, error) {
	var l BuildLink
	var at int64
	err := sc.Scan(&l.DeviceID, &l.ProfileID, &l.ProfileName, &l.BuildID, &at)
	l.LinkedAt = fromMS(at)
	return l, err
}

func (s *SQLite) DeviceBuildLink(ctx context.Context, dev model.DeviceID) (BuildLink, error) {
	l, err := scanBuildLink(s.db.QueryRowContext(ctx, buildLinkSelect+`WHERE l.device_id = ?`, dev))
	if err != nil {
		return BuildLink{}, notFound(err)
	}
	return l, nil
}

func (s *SQLite) DeviceBuildLinks(ctx context.Context) (map[model.DeviceID]BuildLink, error) {
	rows, err := s.db.QueryContext(ctx, buildLinkSelect)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[model.DeviceID]BuildLink{}
	for rows.Next() {
		l, err := scanBuildLink(rows)
		if err != nil {
			return nil, err
		}
		out[l.DeviceID] = l
	}
	return out, rows.Err()
}
