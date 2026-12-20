-- 0059_location_expected: what the devices of a location should have (#1342). Additive only.
--
-- One JSON object (model.LocationExpect); {} is a location that expects nothing. The values are compared with what the
-- devices report and never sent to one. They are no secrets: a firmware address with a login in it is refused.
ALTER TABLE locations ADD COLUMN expected TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(expected));
