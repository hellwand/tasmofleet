package builder

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

// Generated profiles (#1049): a shared part holds the values a fleet shares (the form fields below and two boxes
// of free text), a generated profile names one shared part and holds its own two boxes. A build of a generated
// profile sends files generated from both; the stored parts never reach the builder as they are.

// FileFields is the stored file of a shared part that holds its form fields as JSON, sealed like every profile
// file. It is never sent to the builder and never listed on a page (it holds the passwords).
const FileFields = "fields.json"

// The form fields of a shared part, by their names in fields.json, the form and the audit detail.
const (
	FieldMQTTHost     = "mqtt_host"
	FieldMQTTPort     = "mqtt_port"
	FieldMQTTUser     = "mqtt_user"
	FieldMQTTPassword = "mqtt_password" //nolint:gosec // G101: a field name, no credential
	FieldWiFiSSID     = "sta_ssid1"
	FieldWiFiPassword = "sta_pass1" //nolint:gosec // G101: a field name, no credential
)

// TextFiles are the two boxes of free text a shared part and a generated profile hold, stored under the names of
// the build files they end up in.
var TextFiles = []string{builderapi.FileUserConfigOverride, builderapi.FileCenv}

// Limits of the parts. Each box stays below half a build file, and the fields below the rest, so a generated file
// (header, fields, the shared text and the profile's text) always fits builderapi.MaxFileSize: a change of a
// shared part can never make one of the profiles that use it too large.
const (
	maxTextBytes  = builderapi.MaxFileSize/2 - 8<<10
	maxFieldBytes = 255
)

// overrideGuard is the include guard of Tasmota's user_config_override.h. The generated file writes it once around
// everything; the same guard inside a box would make the compiler skip every line after it without a word.
const overrideGuard = "_USER_CONFIG_OVERRIDE_H_"

// SharedFields are the form fields of a shared part. Empty (or 0) is not set: no line is generated for it.
type SharedFields struct {
	MQTTHost     string `json:"mqtt_host,omitempty"`
	MQTTPort     int    `json:"mqtt_port,omitempty"`
	MQTTUser     string `json:"mqtt_user,omitempty"`
	MQTTPassword string `json:"mqtt_password,omitempty"` //nolint:gosec // G117: sealed at rest, never shown
	WiFiSSID     string `json:"sta_ssid1,omitempty"`
	WiFiPassword string `json:"sta_pass1,omitempty"` //nolint:gosec // G117: sealed at rest, never shown
}

// SharedView is what a page may show of a shared part's fields: the passwords only as stored or not (they are
// write-only, CLAUDE.md safety rule 4).
type SharedView struct {
	MQTTHost, MQTTUser, WiFiSSID     string
	MQTTPort                         int
	MQTTPasswordSet, WiFiPasswordSet bool
}

func (f SharedFields) view() SharedView {
	return SharedView{MQTTHost: f.MQTTHost, MQTTPort: f.MQTTPort, MQTTUser: f.MQTTUser, WiFiSSID: f.WiFiSSID,
		MQTTPasswordSet: f.MQTTPassword != "", WiFiPasswordSet: f.WiFiPassword != ""}
}

// passwords are the values the build log must hide wherever they appear, as typed: the generated file holds them
// C-escaped, so the redactor's own reading of the file finds only that form.
func (f SharedFields) passwords() []string {
	var out []string
	for _, v := range []string{f.MQTTPassword, f.WiFiPassword} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// check validates the fields. The texts name the field, never its value.
func (f SharedFields) check() error {
	for _, v := range []struct{ label, value string }{
		{"MQTT host", f.MQTTHost}, {"MQTT user", f.MQTTUser}, {"MQTT password", f.MQTTPassword},
		{"Wi-Fi name", f.WiFiSSID}, {"Wi-Fi password", f.WiFiPassword},
	} {
		if len(v.value) > maxFieldBytes || strings.IndexFunc(v.value, unicode.IsControl) >= 0 {
			return fmt.Errorf("%w: the %s must be at most %d characters, without line breaks or control characters", ErrInvalid, v.label, maxFieldBytes)
		}
	}
	if f.MQTTPort < 0 || f.MQTTPort > 65535 {
		return fmt.Errorf("%w: the MQTT port must be a number from 1 to 65535", ErrInvalid)
	}
	return nil
}

// readFields reads a shared part's fields.json; a part without one has no fields set.
func readFields(b []byte) (SharedFields, error) {
	var f SharedFields
	if len(b) == 0 {
		return f, nil
	}
	err := json.Unmarshal(b, &f)
	return f, err
}

// checkTexts validates the boxes of a shared part or a generated profile: only the two text files, each within
// maxTextBytes, and no include guard of their own.
func checkTexts(files map[string][]byte) error {
	for name, b := range files {
		switch {
		case !isTextFile(name):
			return fmt.Errorf("%w: %s cannot be part of a shared part or a generated profile; use an uploaded profile for it", ErrInvalid, name)
		case len(b) > maxTextBytes:
			return fmt.Errorf("%w: the %s lines are longer than %d bytes", ErrInvalid, name, maxTextBytes)
		case name == builderapi.FileUserConfigOverride && strings.Contains(string(b), overrideGuard):
			return fmt.Errorf("%w: leave out the include guard %s, TasmoFleet writes it around the generated file", ErrInvalid, overrideGuard)
		}
	}
	return nil
}

func isTextFile(name string) bool { return name == TextFiles[0] || name == TextFiles[1] }

// cString is v as a C string literal.
func cString(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// generate writes the build files of a generated profile: user_config_override.h holds the fields as #undef and
// #define pairs, then the shared part's lines, then the profile's lines, so a later line wins (a #define of the
// profile after an #undef replaces a shared value); platformio_tasmota_cenv.ini is the shared part's lines followed
// by the profile's, and is left out when both are empty. Neither file holds a profile name: renaming a profile
// changes no input of its builds.
func generate(f SharedFields, shared, own map[string][]byte) map[string][]byte {
	var h strings.Builder
	h.WriteString("// Generated by TasmoFleet: the shared part's fields and lines, then the profile's lines. A later line wins.\n")
	h.WriteString("#ifndef " + overrideGuard + "\n#define " + overrideGuard + "\n")
	def := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&h, "\n#undef %s\n#define %s %s\n", name, name, value)
		}
	}
	str := func(name, v string) {
		if v != "" {
			def(name, cString(v))
		}
	}
	str("STA_SSID1", f.WiFiSSID)
	str("STA_PASS1", f.WiFiPassword)
	str("MQTT_HOST", f.MQTTHost)
	if f.MQTTPort != 0 {
		def("MQTT_PORT", strconv.Itoa(f.MQTTPort))
	}
	str("MQTT_USER", f.MQTTUser)
	str("MQTT_PASS", f.MQTTPassword)
	section := func(title string, b []byte) {
		if len(b) > 0 {
			h.WriteString("\n// " + title + "\n")
			h.WriteString(withNewline(b))
		}
	}
	section("Shared part", shared[builderapi.FileUserConfigOverride])
	section("Profile", own[builderapi.FileUserConfigOverride])
	h.WriteString("\n#endif  // " + overrideGuard + "\n")
	out := map[string][]byte{builderapi.FileUserConfigOverride: []byte(h.String())}
	if ini := withNewline(shared[builderapi.FileCenv]) + withNewline(own[builderapi.FileCenv]); ini != "" {
		out[builderapi.FileCenv] = []byte(ini)
	}
	return out
}

// withNewline is b as text ending in a line break; empty stays empty.
func withNewline(b []byte) string {
	s := string(b)
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}
