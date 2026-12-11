-- 0057_device_environment: what a device is for (#1335). Additive only.
--
-- devices.environment: production, development or lab, set by an admin on the Edit page. Every existing device is
-- production, and so is every new one unless an admin says otherwise. The allow-list is model.Environments; the CHECK
-- keeps any other value out of the table.
ALTER TABLE devices ADD COLUMN environment TEXT NOT NULL DEFAULT 'production' CHECK (environment IN ('production', 'development', 'lab'));
