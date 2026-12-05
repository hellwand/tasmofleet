package main

import (
	"encoding/xml"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Unraid template and the Dockerfile are the only way most people start the builder, and nothing else
// runs them in CI. These tests read them the way the builder reads its environment, so a variable the binary
// does not know, a shipped token or a root user cannot slip in unnoticed: all of them weaken B1 to B9 of
// docs/security/firmware-builder.md without a single Go test failing.

// probePath is where Dockerfile.builder installs cmd/tasmofleet-builder/probe, the image's HEALTHCHECK (#1563).
const probePath = "/usr/local/bin/tasmofleet-builder-probe"

type unraidConfig struct {
	Name     string `xml:"Name,attr"`
	Target   string `xml:"Target,attr"`
	Default  string `xml:"Default,attr"`
	Type     string `xml:"Type,attr"`
	Required string `xml:"Required,attr"`
	Mask     string `xml:"Mask,attr"`
	Value    string `xml:",chardata"`
}

func readTemplate(t *testing.T) []unraidConfig {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/unraid/tasmofleet-builder.xml")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Repository string         `xml:"Repository"`
		Configs    []unraidConfig `xml:"Config"`
	}
	if err := xml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.Repository, "ghcr.io/hellwand/tasmofleet-builder:") {
		t.Fatalf("repository %q is not the builder image", c.Repository)
	}
	return c.Configs
}

// A Variable the binary never reads does nothing, and the person who set it believes it does. The names the
// binary asks for are recorded from loadSettings itself, so the template cannot drift from the code.
func TestUnraidTemplateVariablesAreTheOnesTheBuilderReads(t *testing.T) {
	asked := map[string]bool{}
	_, err := loadSettings(func(k string) string {
		asked[k] = true
		if k == "TASMOFLEET_BUILDER_TOKEN" {
			return token
		}
		return ""
	}, 4)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range readTemplate(t) {
		if c.Type != "Variable" {
			continue
		}
		if !asked[c.Target] {
			t.Errorf("template variable %s is not read by loadSettings (reads %v)", c.Target, asked)
		}
		seen[c.Target] = true
	}
	if !seen["TASMOFLEET_BUILDER_TOKEN"] {
		t.Error("the template has no variable for the token, the builder cannot start without it")
	}
}

// The token is the only thing between a peer on the network and code running in the builder (B1): a template
// that ships a default token gives every installation the same key, and an unmasked one shows it on screen.
func TestUnraidTemplateShipsNoTokenAndMasksIt(t *testing.T) {
	for _, c := range readTemplate(t) {
		if c.Target != "TASMOFLEET_BUILDER_TOKEN" {
			continue
		}
		if c.Default != "" || strings.TrimSpace(c.Value) != "" {
			t.Errorf("the token variable ships a value (default %q, value %q)", c.Default, c.Value)
		}
		if c.Mask != "true" || c.Required != "true" {
			t.Errorf("the token must be masked and required, got Mask=%q Required=%q", c.Mask, c.Required)
		}
		return
	}
	t.Fatal("no token variable in the template")
}

// A wrong target means the builder writes into the container's own layer and loses the cache (or never sees
// the volume the person prepared), and a wrong port makes TasmoFleet's URL point nowhere.
func TestUnraidTemplateMountsAndPortMatchTheBuilder(t *testing.T) {
	paths := map[string]bool{}
	port := ""
	for _, c := range readTemplate(t) {
		switch c.Type {
		case "Path":
			paths[c.Target] = true
		case "Port":
			port = c.Target
		}
	}
	for _, want := range []string{workDir, cacheDir} {
		if !paths[want] {
			t.Errorf("the template has no path for %s", want)
		}
	}
	s, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": token}), 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimPrefix(s.listen, ":"); port != want {
		t.Errorf("template port target %q, builder listens on %q", port, s.listen)
	}
}

// B1 to B9 assume a builder that is not root, keeps /cache and /work as volumes and listens on the port the
// documents name. The base image is pinned by digest so a rebuild cannot silently change PlatformIO's Python.
func TestDockerfileKeepsWhatTheSecurityRulesAssume(t *testing.T) {
	raw, err := os.ReadFile("../../Dockerfile.builder")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	text := strings.Join(lines, "\n")
	if !regexp.MustCompile(`(?m)^FROM docker\.io/library/python:\S+@sha256:[0-9a-f]{64}$`).MatchString(text) {
		t.Error("the runtime stage is not python pinned by sha256 digest")
	}
	user := regexp.MustCompile(`(?m)^USER (\S+)$`).FindAllStringSubmatch(text, -1)
	if len(user) == 0 || user[len(user)-1][1] == "0" || strings.HasPrefix(user[len(user)-1][1], "root") || strings.HasPrefix(user[len(user)-1][1], "0:") {
		t.Errorf("the image must end as a non-root USER, got %v", user)
	}
	vol := regexp.MustCompile(`(?m)^VOLUME (.+)$`).FindStringSubmatch(text)
	if vol == nil || !strings.Contains(vol[1], `"`+cacheDir+`"`) || !strings.Contains(vol[1], `"`+workDir+`"`) {
		t.Errorf("VOLUME must list %s and %s, got %v", cacheDir, workDir, vol)
	}
	s, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": token}), 2)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^EXPOSE ` + strings.TrimPrefix(s.listen, ":") + `$`).MatchString(text) {
		t.Errorf("EXPOSE does not match the default listen address %s", s.listen)
	}
	// The HEALTHCHECK (#1563): docker runs it with docker exec, so the check process carries the container's
	// environment (the token) as user 65532, the user build code runs as, and a process of that user may read
	// another one's /proc/<pid>/environ. Only the probe may run, in exec form (the shell form starts an ordinary sh
	// holding the token), and only setuid to 65533, a user of its own: then the kernel keeps its /proc entries away
	// from 65532. The image itself still ends as 65532, so the builder and build code never get 65533.
	hc := regexp.MustCompile(`(?m)^HEALTHCHECK (.+)$`).FindAllStringSubmatch(text, -1)
	if len(hc) != 1 || hc[0][1] != `--interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["`+probePath+`"]` {
		t.Errorf("want exactly one exec-form HEALTHCHECK of %s (interval 30s, timeout 5s, start period 20s, retries 3), got %v", probePath, hc)
	}
	// any special bit (setuid, setgid, sticky; octal or symbolic) anywhere but on the probe is a finding
	setuid := regexp.MustCompile(`(?m)^.*(?:--chmod=|chmod )(?:[0-7]*[1-7][0-7]{3}\b|\S*\+\S*[st]).*$`).FindAllString(text, -1)
	if len(setuid) != 1 || !strings.Contains(setuid[0], "--chown=65533:65533") || !strings.Contains(setuid[0], "--chmod=4755") ||
		!strings.HasSuffix(setuid[0], " "+probePath) {
		t.Errorf("exactly one setuid file, the probe, owned by 65533 with mode 4755; got %q", setuid)
	}
	// 65533 owns the probe and nothing else: no home, no other chown
	for _, l := range lines {
		if !strings.Contains(l, "65533") || (len(setuid) == 1 && l == setuid[0]) || strings.Contains(l, "groupadd") ||
			(strings.Contains(l, "useradd") && strings.Contains(l, "--no-create-home")) {
			continue
		}
		t.Errorf("65533 may only be created (no home) and own the probe, found %q", l)
	}
	if !regexp.MustCompile(`(?m)^USER 65532:65532$`).MatchString(user[len(user)-1][0]) {
		t.Errorf("the image must end as USER 65532:65532 (the probe gets 65533 only through its setuid bit), got %q", user[len(user)-1][0])
	}
	// the build context of Dockerfile.builder is its own ignore file: the main .dockerignore would drop nothing
	// of what the builder needs, but it would also copy the whole tree into the context
	if _, err := os.Stat("../../Dockerfile.builder.dockerignore"); err != nil {
		t.Errorf("Dockerfile.builder.dockerignore is missing: %v", err)
	}
}
