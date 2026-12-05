package model

import "time"

// BuildProfileID identifies a build profile of the optional firmware builder (#895).
type BuildProfileID int64

// BuildID identifies one firmware build.
type BuildID int64

// BuildProfileKind is how a profile holds its build files.
type BuildProfileKind string

// Profile kinds (#895, #1049).
const (
	BuildKindFiles     BuildProfileKind = "files"     // the build files as uploaded
	BuildKindGenerated BuildProfileKind = "generated" // generated from a shared part and a per-device part
	BuildKindShared    BuildProfileKind = "shared"    // a shared part: no tag, env or family of its own
)

// BuildProfile is a profile without file contents: the files are listed by name, size and SHA-256 only, because
// they can hold Wi-Fi and MQTT passwords (CLAUDE.md safety rule 4).
type BuildProfile struct {
	ID         BuildProfileID
	Name       string
	Kind       BuildProfileKind
	Family     ChipFamily
	Env        string         // PlatformIO env, e.g. tasmota32
	TasmotaTag string         // the channel: a release tag such as v15.0.1, or "development" (#898)
	SharedID   BuildProfileID // kind generated: the shared part it builds on; 0 for the other kinds
	// FollowReleases: rebuild the profile for each new Tasmota release and move TasmotaTag to it once that build
	// succeeded (#898). Release profiles only; never for a development profile or a shared part.
	FollowReleases bool
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Files          []BuildFile // sorted by name
}

// BuildFile describes one stored file of a profile, never its content.
type BuildFile struct {
	Name   string
	Size   int64
	SHA256 string
}

// BuildState is the state of a firmware build.
type BuildState string

// Build states. Queued and running are active, the other three final.
const (
	BuildQueued    BuildState = "queued"
	BuildRunning   BuildState = "running"
	BuildSucceeded BuildState = "succeeded"
	BuildFailed    BuildState = "failed"
	BuildCancelled BuildState = "cancelled"
)

// Active reports whether a build in this state has not ended yet.
func (s BuildState) Active() bool { return s == BuildQueued || s == BuildRunning }

// FirmwareBuild is one build of a profile. ProfileName, TasmotaTag and Env are a snapshot taken at the start;
// ProfileID is 0 once the profile is deleted. Log is the redacted tail of the build output. RemoteID is the
// builder's id of the build. ArtifactID is the stored image, 0 when there is none. SourceCommit and SourceVersion
// are the Tasmota commit and the firmware version the builder reported for a succeeded build (#898); empty for any
// other build and for builds from before 0.55.0 (an old builder reports no commit).
type FirmwareBuild struct {
	ID            BuildID
	ProfileID     BuildProfileID
	ProfileName   string
	InputsSHA256  string
	TasmotaTag    string
	Env           string
	State         BuildState
	Error         string
	Log           string
	RemoteID      string
	ArtifactID    ArtifactID
	SourceCommit  string
	SourceVersion string
	StartedBy     string
	StartedAt     time.Time
	FinishedAt    time.Time
}
