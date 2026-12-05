package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"slices"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/hellwand/tasmofleet/internal/model"
)

// ErrProfileInUse is the refusal to delete a shared part that a generated profile still builds on (#1049). The
// database refuses it (shared_id ON DELETE RESTRICT), so no count can race the delete.
var ErrProfileInUse = errors.New("store: the shared part is in use")

// BuildStore keeps the profiles and builds of the optional firmware builder (migration 0055, #895, #896). File
// contents are sealed with the store's secretbox and leave the store only through BuildProfileFiles, which the
// builder service calls to send a build (StartBuild) and to check a changed profile (UpdateProfile), never to return
// them; every other read carries names, sizes and SHA-256 only.
type BuildStore interface {
	// CreateBuildProfile stores p (name, kind, family, env, tag, shared part, author) with files. A name in use is
	// ErrConflict; a shared part that does not exist is ErrNotFound.
	CreateBuildProfile(ctx context.Context, p model.BuildProfile, files map[string][]byte) (model.BuildProfileID, error)
	// UpdateBuildProfile writes name, family, env, tag, follow switch and shared part of p (never its kind), stores put
	// (replacing files of the same name) and deletes the files named in remove, in one transaction.
	UpdateBuildProfile(ctx context.Context, p model.BuildProfile, put map[string][]byte, remove []string) error
	// SetBuildProfileTag moves the tag of profile id from from to to, only while the profile still has the tag from and
	// follows releases (#898): a change an admin made since the caller read the profile wins. It reports whether the
	// tag moved.
	SetBuildProfileTag(ctx context.Context, id model.BuildProfileID, from, to string) (bool, error)
	// DeleteBuildProfile removes the profile and its files; its builds stay with profile_id NULL. A shared part that
	// a profile still builds on is kept: ErrProfileInUse.
	DeleteBuildProfile(ctx context.Context, id model.BuildProfileID) error
	// SharedPartUsers lists the names of the profiles that build on the shared part id, by name.
	SharedPartUsers(ctx context.Context, id model.BuildProfileID) ([]string, error)
	BuildProfile(ctx context.Context, id model.BuildProfileID) (model.BuildProfile, error)
	// ListBuildProfiles lists every profile by name.
	ListBuildProfiles(ctx context.Context) ([]model.BuildProfile, error)
	// BuildProfileFiles opens the files of a profile; ErrUnreadable when one cannot be opened.
	BuildProfileFiles(ctx context.Context, id model.BuildProfileID) (map[string][]byte, error)

	// CreateFirmwareBuild stores b and keeps only the newest buildsKept final builds per profile (the builds of
	// deleted profiles count as one group); active builds are never pruned.
	CreateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) (model.BuildID, error)
	// UpdateFirmwareBuild writes state, error, log, remote id, artifact, reported source and finish time of b.
	UpdateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) error
	FirmwareBuild(ctx context.Context, id model.BuildID) (model.FirmwareBuild, error)
	// ListFirmwareBuilds lists the builds of a profile, newest first, without their logs.
	ListFirmwareBuilds(ctx context.Context, profile model.BuildProfileID) ([]model.FirmwareBuild, error)
	// ActiveFirmwareBuilds lists the queued and running builds, oldest first, without their logs.
	ActiveFirmwareBuilds(ctx context.Context) ([]model.FirmwareBuild, error)
}

var _ BuildStore = (*SQLite)(nil)

// buildsKept is how many final builds stay per profile.
const buildsKept = 10

func (s *SQLite) putBuildFiles(ctx context.Context, tx *sql.Tx, id model.BuildProfileID, files map[string][]byte) error {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		content := files[name]
		sealed, err := s.box.Seal(string(content))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		if _, err := tx.ExecContext(ctx, `INSERT INTO build_profile_files (profile_id, name, content_sealed, size, sha256) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(profile_id, name) DO UPDATE SET content_sealed = excluded.content_sealed, size = excluded.size, sha256 = excluded.sha256`,
			id, name, sealed, len(content), hex.EncodeToString(sum[:])); err != nil {
			return err
		}
	}
	return nil
}

func (s *SQLite) CreateBuildProfile(ctx context.Context, p model.BuildProfile, files map[string][]byte) (model.BuildProfileID, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	now := toMS(s.now())
	res, err := tx.ExecContext(ctx, `INSERT INTO build_profiles (name, kind, chip_family, env, tasmota_tag, follow_releases, shared_id, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, p.Name, string(p.Kind), string(p.Family), p.Env, p.TasmotaTag, p.FollowReleases, nullID(p.SharedID), p.CreatedBy, now, now)
	if err != nil {
		return 0, mapErr(err)
	}
	n, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	id := model.BuildProfileID(n)
	if err := s.putBuildFiles(ctx, tx, id, files); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *SQLite) UpdateBuildProfile(ctx context.Context, p model.BuildProfile, put map[string][]byte, remove []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if err := affected(tx.ExecContext(ctx, `UPDATE build_profiles SET name = ?, chip_family = ?, env = ?, tasmota_tag = ?, follow_releases = ?, shared_id = ?, updated_at = ? WHERE id = ?`,
		p.Name, string(p.Family), p.Env, p.TasmotaTag, p.FollowReleases, nullID(p.SharedID), toMS(s.now()), p.ID)); err != nil {
		return err
	}
	for _, name := range remove {
		if _, err := tx.ExecContext(ctx, `DELETE FROM build_profile_files WHERE profile_id = ? AND name = ?`, p.ID, name); err != nil {
			return err
		}
	}
	if err := s.putBuildFiles(ctx, tx, p.ID, put); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLite) SetBuildProfileTag(ctx context.Context, id model.BuildProfileID, from, to string) (bool, error) {
	n, err := rowsDeleted(s.db.ExecContext(ctx, `UPDATE build_profiles SET tasmota_tag = ?, updated_at = ? WHERE id = ? AND tasmota_tag = ? AND follow_releases = 1`,
		to, toMS(s.now()), id, from))
	return n == 1, err
}

// DeleteBuildProfile turns the one constraint a delete can hit, shared_id ON DELETE RESTRICT, into ErrProfileInUse
// before mapErr sees it. SQLite reports a RESTRICT refusal as SQLITE_CONSTRAINT_TRIGGER (its foreign-key actions run
// as internal triggers), not as SQLITE_CONSTRAINT_FOREIGNKEY, so mapErr would pass it on as an unknown error, and
// the FOREIGNKEY code it maps to ErrNotFound would read as "already deleted". Both codes are taken here.
func (s *SQLite) DeleteBuildProfile(ctx context.Context, id model.BuildProfileID) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM build_profiles WHERE id = ?`, id)
	if se := (*sqlite.Error)(nil); errors.As(err, &se) &&
		(se.Code() == sqlite3.SQLITE_CONSTRAINT_TRIGGER || se.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY) {
		return ErrProfileInUse
	}
	return affected(res, err)
}

func (s *SQLite) SharedPartUsers(ctx context.Context, id model.BuildProfileID) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM build_profiles WHERE shared_id = ? ORDER BY name`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

const buildProfileCols = `id, name, kind, chip_family, env, tasmota_tag, follow_releases, COALESCE(shared_id, 0), created_by, created_at, updated_at`

func scanBuildProfile(sc interface{ Scan(...any) error }) (model.BuildProfile, error) {
	var p model.BuildProfile
	var kind, fam string
	var created, updated int64
	if err := sc.Scan(&p.ID, &p.Name, &kind, &fam, &p.Env, &p.TasmotaTag, &p.FollowReleases, &p.SharedID, &p.CreatedBy, &created, &updated); err != nil {
		return p, err
	}
	p.Kind, p.Family, p.CreatedAt, p.UpdatedAt = model.BuildProfileKind(kind), model.ChipFamily(fam), fromMS(created), fromMS(updated)
	return p, nil
}

func (s *SQLite) BuildProfile(ctx context.Context, id model.BuildProfileID) (model.BuildProfile, error) {
	p, err := scanBuildProfile(s.db.QueryRowContext(ctx, `SELECT `+buildProfileCols+` FROM build_profiles WHERE id = ?`, id))
	if err != nil {
		return model.BuildProfile{}, notFound(err)
	}
	files, err := s.buildFileMeta(ctx, `WHERE profile_id = ?`, id)
	p.Files = files[id]
	return p, err
}

func (s *SQLite) ListBuildProfiles(ctx context.Context) ([]model.BuildProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+buildProfileCols+` FROM build_profiles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []model.BuildProfile
	for rows.Next() {
		p, err := scanBuildProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	files, err := s.buildFileMeta(ctx, "")
	for i := range out {
		out[i].Files = files[out[i].ID]
	}
	return out, err
}

// buildFileMeta reads name, size and SHA-256 of the files matching where, per profile and sorted by name.
func (s *SQLite) buildFileMeta(ctx context.Context, where string, args ...any) (map[model.BuildProfileID][]model.BuildFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT profile_id, name, size, sha256 FROM build_profile_files `+where+` ORDER BY profile_id, name`, args...) //nolint:gosec // G202: where is a constant fragment; every value is bound
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[model.BuildProfileID][]model.BuildFile{}
	for rows.Next() {
		var id model.BuildProfileID
		var f model.BuildFile
		if err := rows.Scan(&id, &f.Name, &f.Size, &f.SHA256); err != nil {
			return nil, err
		}
		out[id] = append(out[id], f)
	}
	return out, rows.Err()
}

func (s *SQLite) BuildProfileFiles(ctx context.Context, id model.BuildProfileID) (map[string][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, content_sealed FROM build_profile_files WHERE profile_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	out := map[string][]byte{}
	for rows.Next() {
		var name, sealed string
		if err := rows.Scan(&name, &sealed); err != nil {
			return nil, err
		}
		content, err := s.box.Open(sealed)
		if err != nil {
			return nil, ErrUnreadable
		}
		out[name] = []byte(content)
	}
	return out, rows.Err()
}

func nullID[T ~int64](id T) any {
	if id == 0 {
		return nil
	}
	return int64(id)
}

func (s *SQLite) CreateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) (model.BuildID, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	res, err := tx.ExecContext(ctx, `INSERT INTO firmware_builds (profile_id, profile_name, inputs_sha256, tasmota_tag, env, state, error, log, remote_id, artifact_id,
			source_commit, source_version, started_by, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, nullID(b.ProfileID), b.ProfileName, b.InputsSHA256, b.TasmotaTag, b.Env, string(b.State),
		b.Error, b.Log, b.RemoteID, nullID(b.ArtifactID), b.SourceCommit, b.SourceVersion, b.StartedBy, toMS(s.orNow(b.StartedAt)), nullMS(b.FinishedAt))
	if err != nil {
		return 0, mapErr(err)
	}
	n, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM firmware_builds WHERE state NOT IN ('queued', 'running') AND id IN (
		SELECT id FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY profile_id ORDER BY id DESC) AS n
			FROM firmware_builds WHERE state NOT IN ('queued', 'running')) WHERE n > ?)`, buildsKept); err != nil {
		return 0, err
	}
	return model.BuildID(n), tx.Commit()
}

func (s *SQLite) UpdateFirmwareBuild(ctx context.Context, b model.FirmwareBuild) error {
	return affected(s.db.ExecContext(ctx, `UPDATE firmware_builds SET state = ?, error = ?, log = ?, remote_id = ?, artifact_id = ?, source_commit = ?, source_version = ?,
		finished_at = ? WHERE id = ?`, string(b.State), b.Error, b.Log, b.RemoteID, nullID(b.ArtifactID), b.SourceCommit, b.SourceVersion, nullMS(b.FinishedAt), b.ID))
}

const firmwareBuildCols = `id, COALESCE(profile_id, 0), profile_name, inputs_sha256, tasmota_tag, env, state, error, remote_id, COALESCE(artifact_id, 0), source_commit, source_version, started_by, started_at, COALESCE(finished_at, 0)`

func scanFirmwareBuild(sc interface{ Scan(...any) error }, extra ...any) (model.FirmwareBuild, error) {
	var b model.FirmwareBuild
	var state string
	var started, finished int64
	dest := append([]any{&b.ID, &b.ProfileID, &b.ProfileName, &b.InputsSHA256, &b.TasmotaTag, &b.Env, &state, &b.Error, &b.RemoteID, &b.ArtifactID,
		&b.SourceCommit, &b.SourceVersion, &b.StartedBy, &started, &finished}, extra...)
	if err := sc.Scan(dest...); err != nil {
		return b, err
	}
	b.State, b.StartedAt, b.FinishedAt = model.BuildState(state), fromMS(started), fromMS(finished)
	return b, nil
}

func (s *SQLite) FirmwareBuild(ctx context.Context, id model.BuildID) (model.FirmwareBuild, error) {
	var log string
	b, err := scanFirmwareBuild(s.db.QueryRowContext(ctx, `SELECT `+firmwareBuildCols+`, log FROM firmware_builds WHERE id = ?`, id), &log)
	if err != nil {
		return model.FirmwareBuild{}, notFound(err)
	}
	b.Log = log
	return b, nil
}

func (s *SQLite) ListFirmwareBuilds(ctx context.Context, profile model.BuildProfileID) ([]model.FirmwareBuild, error) {
	return s.listFirmwareBuilds(ctx, `WHERE profile_id = ? ORDER BY id DESC`, profile)
}

func (s *SQLite) ActiveFirmwareBuilds(ctx context.Context) ([]model.FirmwareBuild, error) {
	return s.listFirmwareBuilds(ctx, `WHERE state IN ('queued', 'running') ORDER BY id`)
}

func (s *SQLite) listFirmwareBuilds(ctx context.Context, where string, args ...any) ([]model.FirmwareBuild, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+firmwareBuildCols+` FROM firmware_builds `+where, args...) //nolint:gosec // G202: where is a constant fragment; every value is bound
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var out []model.FirmwareBuild
	for rows.Next() {
		b, err := scanFirmwareBuild(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
