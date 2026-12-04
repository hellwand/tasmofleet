package store

import "testing"

// Why (#895, #896): 0.54.1 is a patch and cannot migrate, yet it adds generated and shared profiles (#1049), a
// fields.json row for a generated profile and the device link (#897) on top of this schema. Every row those
// packages will write must fit now, and the constraints that keep the data sane (a shared part never points at
// another, a shared part in use cannot vanish, a deleted device or profile takes its link along) must hold.
func TestMigration0055HoldsEveryKindOfRowStage2Needs(t *testing.T) {
	s, _, _ := newStore(t)
	exec := func(q string, args ...any) error {
		_, err := s.db.ExecContext(ctx, q, args...)
		return err
	}
	must := func(q string, args ...any) {
		t.Helper()
		if err := exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	must(`INSERT INTO build_profiles (id, name, kind, created_at, updated_at) VALUES (1, 'base', 'shared', 1, 1)`)
	must(`INSERT INTO build_profiles (id, name, kind, chip_family, env, tasmota_tag, shared_id, created_at, updated_at)
		VALUES (2, 'kitchen', 'generated', 'esp32', 'tasmota32', 'v15.0.1', 1, 1, 1)`)
	must(`INSERT INTO build_profiles (id, name, kind, chip_family, env, tasmota_tag, created_at, updated_at)
		VALUES (3, 'plugs', 'files', 'esp8266', 'tasmota', 'v15.0.1', 1, 1)`)
	must(`INSERT INTO build_profile_files (profile_id, name, content_sealed, size, sha256) VALUES (2, 'fields.json', 'x', 1, 'ab')`)
	must(`INSERT INTO build_profile_files (profile_id, name, content_sealed, size, sha256) VALUES (3, 'user_config_override.h', 'x', 1, 'ab')`)
	must(`INSERT INTO firmware_builds (id, profile_id, profile_name, inputs_sha256, tasmota_tag, env, state, started_at) VALUES (7, 2, 'kitchen', 'ab', 'v15.0.1', 'tasmota32', 'succeeded', 1)`)
	dev := mustDevice(t, s, "lamp", "10.0.0.5")
	must(`INSERT INTO device_build_profile (device_id, profile_id, build_id, linked_at) VALUES (?, 2, 7, 1)`, dev)

	refused := []struct{ why, q string }{
		{"a shared part pointing at another", `INSERT INTO build_profiles (name, kind, shared_id, created_at, updated_at) VALUES ('s2', 'shared', 1, 1, 1)`},
		{"an unknown kind", `INSERT INTO build_profiles (name, kind, created_at, updated_at) VALUES ('odd', 'zip', 1, 1)`},
		{"a second profile of the same name", `INSERT INTO build_profiles (name, kind, created_at, updated_at) VALUES ('plugs', 'files', 1, 1)`},
		{"an unknown build state", `INSERT INTO firmware_builds (profile_name, inputs_sha256, tasmota_tag, env, state, started_at) VALUES ('p', '', 'v1.0.0', 'e', 'done', 1)`},
		{"deleting a shared part a profile uses", `DELETE FROM build_profiles WHERE id = 1`},
	}
	for _, r := range refused {
		if err := exec(r.q); err == nil {
			t.Errorf("the schema accepted %s", r.why)
		}
	}

	must(`DELETE FROM build_profiles WHERE id = 2`)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM build_profile_files WHERE profile_id = 2`).Scan(&n); err != nil || n != 0 {
		t.Errorf("files of a deleted profile: %d, %v; they hold passwords and must go with it", n, err)
	}
	var pid *int64
	var name string
	if err := s.db.QueryRowContext(ctx, `SELECT profile_id, profile_name FROM firmware_builds WHERE id = 7`).Scan(&pid, &name); err != nil || pid != nil || name != "kitchen" {
		t.Errorf("build of a deleted profile: profile_id %v name %q, %v; it must stay as history under its name", pid, name, err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM device_build_profile`).Scan(&n); err != nil || n != 0 {
		t.Errorf("device link of a deleted profile: %d rows, %v", n, err)
	}
	must(`DELETE FROM build_profiles WHERE id = 1`) // no longer used: the RESTRICT lets go
	if err := exec(`INSERT INTO device_build_profile (device_id, profile_id, linked_at) VALUES (?, 3, 1)`, dev); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM device_build_profile`).Scan(&n); err != nil || n != 0 {
		t.Errorf("device link of a deleted device: %d rows, %v", n, err)
	}
}
