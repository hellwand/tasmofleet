package builderapi

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func b64(n int) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", n))) }

// The builder compiles whatever it is handed, so every field is checked before a build starts: the tag and
// the env reach a command line, a file name decides where content is written in the Tasmota tree, and the
// sizes keep one request from filling the builder's disk.
func TestValidateRefusesWhatCouldEscapeTheBuild(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*BuildRequest)
	}{
		{"tag without patch", func(r *BuildRequest) { r.Tasmota = "v16.0" }},
		{"pre-release tag", func(r *BuildRequest) { r.Tasmota = "v16.0.0-rc1" }},
		{"option-like tag", func(r *BuildRequest) { r.Tasmota = "--upload-pack=touch" }},
		// Besides release tags only the exact word "development" names a source (the head of Tasmota's development
		// branch, #898): any other branch, a near miss or a partial tag would reach git's --branch as something
		// the builder never meant to build.
		{"other branch name", func(r *BuildRequest) { r.Tasmota = "develop" }},
		{"capitalised development", func(r *BuildRequest) { r.Tasmota = "Development" }},
		{"development with newline", func(r *BuildRequest) { r.Tasmota = "development\n" }},
		{"development with space", func(r *BuildRequest) { r.Tasmota = "development " }},
		{"major only", func(r *BuildRequest) { r.Tasmota = "v16" }},
		{"dash", func(r *BuildRequest) { r.Tasmota = "-x" }},
		{"empty tag", func(r *BuildRequest) { r.Tasmota = "" }},
		{"tag with newline", func(r *BuildRequest) { r.Tasmota = "v1.2.3\n" }},
		{"empty env", func(r *BuildRequest) { r.Env = "" }},
		{"env with slash", func(r *BuildRequest) { r.Env = "../tasmota" }},
		{"env with space", func(r *BuildRequest) { r.Env = "tasmota 32" }},
		{"env too long", func(r *BuildRequest) { r.Env = strings.Repeat("a", 65) }},
		// The env is pio's -e value and the image's file name (<env>.bin): a leading '-' would be read as an
		// option of pio, and "." or ".." would name the build directory itself or its parent.
		{"option-like env", func(r *BuildRequest) { r.Env = "-h" }},
		{"long-option env", func(r *BuildRequest) { r.Env = "--verbose" }},
		{"env dot", func(r *BuildRequest) { r.Env = "." }},
		{"env dot dot", func(r *BuildRequest) { r.Env = ".." }},
		{"hidden env", func(r *BuildRequest) { r.Env = ".pio" }},
		{"path-like file name", func(r *BuildRequest) {
			r.Files = map[string]string{"tasmota/user_config_override.h": b64(1)}
		}},
		{"traversal file name", func(r *BuildRequest) { r.Files = map[string]string{"../user_config_override.h": b64(1)} }},
		{"unknown file name", func(r *BuildRequest) { r.Files = map[string]string{"platformio_override.ini": b64(1)} }},
		{"bad base64", func(r *BuildRequest) { r.Files = map[string]string{FileCenv: "not base64!"} }},
		{"file over 256 KiB", func(r *BuildRequest) { r.Files = map[string]string{FileCenv: b64(MaxFileSize + 1)} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := BuildRequest{Tasmota: "v15.0.1", Env: "tasmota32", Files: map[string]string{FileUserConfigOverride: b64(10)}}
			tc.mod(&r)
			files, err := r.Validate()
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() error = %v, want ErrInvalid", err)
			}
			if files != nil {
				t.Fatalf("Validate() returned files with an error: %v", files)
			}
		})
	}
}

// A valid request must pass with its files decoded: tags with four parts (v8.5.1.1 style), the env names
// Tasmota really uses, all four files at their full size (4 x 256 KiB is exactly the 1 MiB total), and no
// files at all (a stock build of the env), and the word "development" for the head of Tasmota's development branch.
func TestValidateAcceptsRealRequests(t *testing.T) {
	full := map[string]string{
		FileUserConfigOverride: b64(MaxFileSize), FileCenv: b64(MaxFileSize),
		FileLocalCAData: b64(MaxFileSize), FileLocalCADescriptor: b64(MaxFileSize),
	}
	cases := []BuildRequest{
		{Tasmota: "v15.0.1", Env: "tasmota32", Files: map[string]string{FileUserConfigOverride: b64(3)}},
		{Tasmota: "v8.5.1.1", Env: "tasmota-sensors"},
		{Tasmota: "v14.3.0", Env: "tasmota32c3_mine.v2", Files: full},
		{Tasmota: "v16.0.0", Env: strings.Repeat("a", 64)},
		{Tasmota: Development, Env: "tasmota", Files: map[string]string{FileCenv: b64(5)}}, // the development channel (#898)
	}
	for _, r := range cases {
		files, err := r.Validate()
		if err != nil {
			t.Fatalf("Validate(%s %s) = %v", r.Tasmota, r.Env, err)
		}
		if len(files) != len(r.Files) {
			t.Fatalf("Validate(%s %s) decoded %d files, want %d", r.Tasmota, r.Env, len(files), len(r.Files))
		}
		for name, enc := range r.Files {
			if base64.StdEncoding.EncodeToString(files[name]) != enc {
				t.Fatalf("file %s was not decoded to its content", name)
			}
		}
	}
}

// The error text goes back to TasmoFleet and into its log; a refused file must not echo its content there,
// because user_config_override.h carries Wi-Fi and MQTT passwords (CLAUDE.md safety rule 4).
func TestValidateErrorNeverCarriesFileContent(t *testing.T) {
	const secret = "#define STA_PASS1 \"hunter2-secret\"" // the request is invalid only by the file name
	r := BuildRequest{Tasmota: "v15.0.1", Env: "tasmota32", Files: map[string]string{
		"user_config.h": base64.StdEncoding.EncodeToString([]byte(secret)),
	}}
	_, err := r.Validate()
	if err == nil {
		t.Fatal("an unknown file name was accepted")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), r.Files["user_config.h"]) {
		t.Fatalf("error carries the file content: %v", err)
	}
}
