// Package builderapi is the wire contract of the optional firmware builder (tasmofleet-builder, #896): the
// request and response types of its HTTP API, the validation the builder runs on every build request, and the
// rule for which builder hosts TasmoFleet may reach over plain http:// (host.go, #895).
// TasmoFleet's client (internal/builder) reuses the allow-list and the patterns from here, so the rule lives
// in one place. Standard library only.
package builderapi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
)

// The files a build request may carry. Each one lands next to its "_sample" twin in the Tasmota tree
// (tasmota/user_config_override_sample.h, platformio_tasmota_cenv_sample.ini at the root,
// tasmota/include/local_ca_*_sample.h), so the builder needs no table of Tasmota versions.
const (
	FileUserConfigOverride = "user_config_override.h"
	FileCenv               = "platformio_tasmota_cenv.ini"
	FileLocalCADescriptor  = "local_ca_descriptor.h"
	FileLocalCAData        = "local_ca_data.h"
)

// AllowedFiles is the complete allow-list of file names; any other name (a path, a different file) is refused.
var AllowedFiles = []string{FileUserConfigOverride, FileCenv, FileLocalCADescriptor, FileLocalCAData}

// Limits of a build request.
const (
	MaxFileSize   = 256 << 10 // decoded bytes per file
	MaxFilesTotal = 1 << 20   // decoded bytes of all files together (today implied by 4 files x MaxFileSize)
	MaxBodySize   = 2 << 20   // bytes of the JSON body (base64 grows the files by a third)
)

// TagPattern is a Tasmota release tag. It doubles as the guard for the git command line: a value that
// matches cannot start with a dash.
var TagPattern = regexp.MustCompile(`^v\d+\.\d+\.\d+(\.\d+)?$`)

// Development names the head of Tasmota's development branch as the source of a build (#898). It is the only
// source besides a release tag; it does not start with a dash either.
const Development = "development"

// ValidRef reports whether ref names a source the builder builds: a release tag or exactly Development.
func ValidRef(ref string) bool {
	return ref == Development || TagPattern.MatchString(ref)
}

// EnvPattern is a PlatformIO environment name such as tasmota32 or tasmota-sensors. It doubles as the guard for
// pio's command line and the image's file name: a value that matches cannot start with '-' (an option of pio) or
// '.' (so it is never "." or ".." and never a hidden file), and holds no path separator.
var EnvPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

// State of a build.
type State string

// The states a build passes through. queued and running are active; the other three are final.
const (
	StateQueued    State = "queued"
	StateRunning   State = "running"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateCancelled State = "cancelled"
)

// Health is the answer of GET /v1/health. Features lists what this builder can do beyond release builds:
// Development when it builds the development branch. A builder from before #898 sends none.
type Health struct {
	Version    string   `json:"version"`
	PlatformIO string   `json:"platformio"`
	Busy       bool     `json:"busy"`
	Features   []string `json:"features"`
}

// BuildRequest is the body of POST /v1/builds. Tasmota is a release tag or Development. Files maps an allowed
// file name to its base64 (standard encoding) content.
type BuildRequest struct {
	Tasmota string            `json:"tasmota"`
	Env     string            `json:"env"`
	Files   map[string]string `json:"files"`
}

// BuildCreated is the 202 answer of POST /v1/builds.
type BuildCreated struct {
	ID string `json:"id"`
}

// Image describes the OTA image a successful build produced.
type Image struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Build is the answer of GET /v1/builds/{id}. Error holds a fixed text with tag, env, file names or sizes
// only, never build output (which may echo passwords from the profile). A succeeded build also says which
// source it built: Commit is the full commit hash of the Tasmota tree, Version the version the firmware reports
// (the tag without "v" for a release, the decoded TASMOTA_VERSION for Development, such as 16.0.0.1).
type Build struct {
	State    State      `json:"state"`
	Error    string     `json:"error,omitempty"`
	Started  *time.Time `json:"started,omitempty"`
	Finished *time.Time `json:"finished,omitempty"`
	Image    *Image     `json:"image,omitempty"`
	Commit   string     `json:"commit,omitempty"`
	Version  string     `json:"version,omitempty"`
}

// ErrorBody is the JSON body of every 4xx and 5xx answer.
type ErrorBody struct {
	Error string `json:"error"`
}

// ErrInvalid marks a request the builder refuses with 400.
var ErrInvalid = errors.New("invalid build request")

// Validate checks the request and returns the decoded files. Every error wraps ErrInvalid and names only the
// field, a file name or a size, never file content.
func (r BuildRequest) Validate() (map[string][]byte, error) {
	if !ValidRef(r.Tasmota) {
		// The text names release tags only: TasmoFleet shows it in the profile form, where the development channel
		// is not offered yet (#898).
		return nil, fmt.Errorf("%w: tasmota must be a release tag such as v15.0.1", ErrInvalid)
	}
	if !EnvPattern.MatchString(r.Env) {
		return nil, fmt.Errorf("%w: env must be 1 to 64 letters, digits, '_', '.' or '-', starting with a letter, a digit or '_'", ErrInvalid)
	}
	files := make(map[string][]byte, len(r.Files))
	total := 0
	for name, enc := range r.Files {
		if !slices.Contains(AllowedFiles, name) {
			return nil, fmt.Errorf("%w: file %q is not one of %v", ErrInvalid, name, AllowedFiles)
		}
		data, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return nil, fmt.Errorf("%w: file %s is not valid base64", ErrInvalid, name)
		}
		if len(data) > MaxFileSize {
			return nil, fmt.Errorf("%w: file %s is larger than %d bytes", ErrInvalid, name, MaxFileSize)
		}
		total += len(data)
		if total > MaxFilesTotal {
			return nil, fmt.Errorf("%w: the files are larger than %d bytes together", ErrInvalid, MaxFilesTotal)
		}
		files[name] = data
	}
	return files, nil
}
