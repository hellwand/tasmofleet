-- 0056_build_channels: release and development channels of the firmware builder (#898). Additive only.
--
-- The channel needs no column: build_profiles.tasmota_tag holds a release tag or the word 'development' (the
-- allow-list lives in Go, internal/builderapi.ValidRef).
-- build_profiles.follow_releases: 1 rebuilds the profile for each new Tasmota release and moves its tag once that
-- build succeeded. Off for every existing profile. That it is allowed for release profiles only (not development, not
-- a shared part) spans columns and is checked in Go (internal/builder): a CHECK added by ALTER TABLE should not
-- reference other columns.
-- firmware_builds.source_commit and source_version: the Tasmota commit and the firmware version the builder reported
-- for a succeeded build (a development build has no tag that says it). Empty for every existing build.
ALTER TABLE build_profiles ADD COLUMN follow_releases INTEGER NOT NULL DEFAULT 0 CHECK (follow_releases IN (0, 1));
ALTER TABLE firmware_builds ADD COLUMN source_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE firmware_builds ADD COLUMN source_version TEXT NOT NULL DEFAULT '';
