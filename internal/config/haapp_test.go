package config

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Why: the options the app form offers (deploy/homeassistant/tasmofleet/config.yaml) and the
// options this build accepts must be the same set. The Supervisor validates the form against
// the schema; the binary rejects unknown keys. A drift means a form field that stops the app
// from starting (or an option that does nothing).
func TestAppConfigOptionsMatchTheCode(t *testing.T) {
	b, err := os.ReadFile("../../deploy/homeassistant/tasmofleet/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Collect the keys of the top-level "schema:" block (two-space indented lines).
	var got []string
	in := false
	for line := range strings.SplitSeq(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "schema:"):
			in = true
		case in && strings.HasPrefix(line, "  "):
			key, _, _ := strings.Cut(strings.TrimSpace(line), ":")
			got = append(got, strings.TrimSuffix(key, "?"))
		case in && line != "" && !strings.HasPrefix(line, "#"):
			in = false
		}
	}
	want := haOptionKeys()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("config.yaml schema keys %v, code accepts %v", got, want)
	}
}

// Why: the app page shows icon.png and logo.png. They are copies of the branding files; a copy
// that drifts would show an old logo in the store.
func TestAppIconsAreTheBrandingFiles(t *testing.T) {
	for app, brand := range map[string]string{"icon.png": "addon-icon.png", "logo.png": "addon-logo.png"} {
		a, err := os.ReadFile("../../deploy/homeassistant/tasmofleet/" + app)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile("../../assets/branding/" + brand)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s differs from assets/branding/%s", app, brand)
		}
	}
}

// Why (#443): Home Assistant learns everything about the way in from config.yaml. The sidebar entry
// and the admin-only gate (panel_admin) exist only if the file says so, and the Supervisor must send
// ingress to the port of the profile's ingress listener, or the sidebar opens a dead end. The direct
// UI port is optional and off by default (PO decision on #209: ingress is the main way in), so it must
// not be published, and no webui link may point to it. The firmware server (80 in the container) is
// the one port devices fetch updates from and stays mapped. The watchdog asks the ingress listener's
// /healthz, which only the Supervisor may reach (a tcp check would not prove the handler).
func TestAppPortsMatchTheProfile(t *testing.T) {
	b, err := os.ReadFile("../../deploy/homeassistant/tasmofleet/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	_, ingressPort, ok := strings.Cut(haDefaults["INGRESS_LISTEN"], ":")
	if !ok || ingressPort == "" {
		t.Fatalf("profile ingress listener %q has no port", haDefaults["INGRESS_LISTEN"])
	}
	for _, want := range []string{
		"\ningress: true\n",
		"\ningress_port: " + ingressPort + "\n",
		"\npanel_admin: true\n",
		"\nports:\n  8080/tcp: null\n  80/tcp: 8081\n",
		`watchdog: "http://[HOST]:[PORT:` + ingressPort + `]/healthz"`,
		"\nimage: ghcr.io/hellwand/tasmofleet-ha\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("config.yaml lacks %q", strings.TrimSpace(want))
		}
	}
	for _, key := range []string{"webui:", "ingress_stream:"} {
		if strings.Contains(s, "\n"+key) {
			t.Errorf("config.yaml has %q: the direct port is off by default, and no upload exceeds the Supervisor's buffer", key)
		}
	}
	if haDefaults["LISTEN"] != ":8080" || haDefaults["FIRMWARE_LISTEN"] != ":80" {
		t.Errorf("profile listeners %q / %q do not match the app's container ports 8080 / 80", haDefaults["LISTEN"], haDefaults["FIRMWARE_LISTEN"])
	}
}
