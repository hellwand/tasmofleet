-- 0055_firmware_builder: the TasmoFleet side of the optional firmware builder (#895, #896). Additive only.
--
-- build_profiles: a named profile. kind 'files' holds the build files as uploaded (0.54.0); 'generated' (a
-- per-device part on top of a shared part, shared_id) and 'shared' (that shared part, which has no tag, env or
-- family of its own and never points at another shared part) serve #1049 in 0.54.1, a patch that cannot migrate.
-- A shared part that a profile still uses cannot be deleted (RESTRICT).
-- build_profile_files: one file of a profile, sealed with the store's secretbox (it can hold Wi-Fi and MQTT
-- passwords, CLAUDE.md safety rule 4). The name has no CHECK: the allow-list lives in Go (internal/builderapi),
-- so 0.54.1 can keep the fields of a generated profile as a fields.json row. size and sha256 describe the content.
-- firmware_builds: one build. profile_name, tasmota_tag and env are a snapshot, so a build stays readable after its
-- profile is gone (profile_id NULL). inputs_sha256 names the inputs (GPL source note). log is the redacted tail of
-- the build output, at most 256 KiB. remote_id is the builder's id of the build, so TasmoFleet can cancel a build it
-- lost track of (restart). artifact_id is the stored image; deleting the image leaves the build as history.
-- device_build_profile: the profile a device was last built with (#897, 0.54.1). Device ids are never reused.
CREATE TABLE build_profiles (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE,
    kind        TEXT    NOT NULL CHECK (kind IN ('files', 'generated', 'shared')),
    chip_family TEXT    NOT NULL DEFAULT '',
    env         TEXT    NOT NULL DEFAULT '',
    tasmota_tag TEXT    NOT NULL DEFAULT '',
    shared_id   INTEGER REFERENCES build_profiles(id) ON DELETE RESTRICT,
    created_by  TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    CHECK (kind <> 'shared' OR shared_id IS NULL)
);

CREATE TABLE build_profile_files (
    profile_id     INTEGER NOT NULL REFERENCES build_profiles(id) ON DELETE CASCADE,
    name           TEXT    NOT NULL,
    content_sealed TEXT    NOT NULL,
    size           INTEGER NOT NULL,
    sha256         TEXT    NOT NULL,
    PRIMARY KEY (profile_id, name)
);

CREATE TABLE firmware_builds (
    id            INTEGER PRIMARY KEY,
    profile_id    INTEGER REFERENCES build_profiles(id) ON DELETE SET NULL,
    profile_name  TEXT    NOT NULL,
    inputs_sha256 TEXT    NOT NULL,
    tasmota_tag   TEXT    NOT NULL,
    env           TEXT    NOT NULL,
    state         TEXT    NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    error         TEXT    NOT NULL DEFAULT '',
    log           TEXT    NOT NULL DEFAULT '',
    remote_id     TEXT    NOT NULL DEFAULT '',
    artifact_id   INTEGER REFERENCES firmware_artifacts(id) ON DELETE SET NULL,
    started_by    TEXT    NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL,
    finished_at   INTEGER
);
CREATE INDEX firmware_builds_profile ON firmware_builds(profile_id, id);

CREATE TABLE device_build_profile (
    device_id  INTEGER PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    profile_id INTEGER NOT NULL REFERENCES build_profiles(id) ON DELETE CASCADE,
    build_id   INTEGER REFERENCES firmware_builds(id) ON DELETE SET NULL,
    linked_at  INTEGER NOT NULL
);
