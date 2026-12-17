-- 0058_locations: where devices are (#1341). Additive only: devices is altered, never rebuilt.
--
-- devices carries triggers trg_*: a rebuild of devices must create them again.
--
-- locations is a flat list. Ids count with AUTOINCREMENT, so a deleted location's id is never given to a new one
-- (#498: audit entries name a location by its id). Names are unique ignoring case. Exactly one location is the
-- home base (partial unique index on home): row 1, created here, renamable, never deleted.
CREATE TABLE locations (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    home       INTEGER NOT NULL DEFAULT 0 CHECK (home IN (0, 1)),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX locations_name ON locations (name COLLATE NOCASE);
CREATE UNIQUE INDEX locations_one_home ON locations (home) WHERE home = 1;
INSERT INTO locations (id, name, home, created_at, updated_at)
VALUES (1, 'Home base', 1, CAST(strftime('%s', 'now') AS INTEGER) * 1000, CAST(strftime('%s', 'now') AS INTEGER) * 1000);

-- Every device is in exactly one location; every existing device lands in the home base. SQLite cannot add a
-- REFERENCES column with a non-null default, so the triggers below hold the reference instead.
ALTER TABLE devices ADD COLUMN location_id INTEGER NOT NULL DEFAULT 1;
CREATE INDEX devices_location ON devices (location_id);

-- The triggers are the one authority over the reference, so a race between a move and a delete cannot slip through.
-- The used check leaves the home base to its own trigger, so deleting it is always the home base refusal. The store
-- maps each message to its typed error (store.locationTriggerErrors); keep the texts in step with it.
CREATE TRIGGER trg_locations_home_delete BEFORE DELETE ON locations
WHEN OLD.home = 1
BEGIN
    SELECT RAISE(ABORT, 'tasmofleet: location: home base');
END;

CREATE TRIGGER trg_locations_used_delete BEFORE DELETE ON locations
WHEN OLD.home = 0 AND EXISTS (SELECT 1 FROM devices WHERE location_id = OLD.id)
BEGIN
    SELECT RAISE(ABORT, 'tasmofleet: location: in use');
END;

CREATE TRIGGER trg_devices_location_insert BEFORE INSERT ON devices
WHEN NOT EXISTS (SELECT 1 FROM locations WHERE id = NEW.location_id)
BEGIN
    SELECT RAISE(ABORT, 'tasmofleet: location: unknown');
END;

CREATE TRIGGER trg_devices_location_update BEFORE UPDATE OF location_id ON devices
WHEN NOT EXISTS (SELECT 1 FROM locations WHERE id = NEW.location_id)
BEGIN
    SELECT RAISE(ABORT, 'tasmofleet: location: unknown');
END;
