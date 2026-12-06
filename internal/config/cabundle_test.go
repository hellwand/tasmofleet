package config

import (
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

// caMarker is valid base64, so pem.Decode frames a block that holds it and the parser reaches its type and body.
const caMarker = "U0VDUkVUTUFSS0VS"

// caCases is the table both this package and mqttbus.CAPool (ca_parity_test.go) are held to. ok says the bundle is
// usable; the others name the reason's start, so a swapped reason is a failing test.
func caCases(t *testing.T) []struct {
	Name, Text, Reason string
} {
	t.Helper()
	one := capem.New(t, "Home Lab Root CA", time0)
	two := capem.New(t, "Home Lab MQTT CA", time0)
	key := capem.PrivateKey(caMarker)
	other := "-----BEGIN TRUSTED CERTIFICATE-----\n" + caMarker + "\n-----END TRUSTED CERTIFICATE-----\n"
	broken := "-----BEGIN CERTIFICATE-----\n" + caMarker + "\n-----END CERTIFICATE-----\n"
	return []struct{ Name, Text, Reason string }{
		{"one certificate", one, ""},
		{"two certificates", one + two, ""},
		{"a comment before and between", "my CA\n" + one + "# the second\n" + two, ""},
		{"no certificate", caMarker + " not a pem", "no certificate found"},
		{"key only", key, "the text holds a private key"},
		{"key then certificate", key + one, "the text holds a private key"},
		{"certificate then key", one + key, "the text holds a private key"},
		{"lower case key", one + "-----begin private key-----\n" + caMarker + "\n-----end private key-----\n", "the text holds a private key"},
		{"key without END", one + "-----BEGIN EC PRIVATE KEY-----\n" + caMarker + "\n", "the text holds a private key"},
		{"key with a mismatched END", one + "-----BEGIN PRIVATE KEY-----\n" + caMarker + "\n-----END EC PRIVATE KEY-----\n", "the text holds a private key"},
		{"another block type", other, "only certificates"},
		{"unparseable certificate", broken, "a certificate cannot be read"},
		{"good then broken", one + broken, "a certificate cannot be read"},
		{"certificate without END", strings.TrimSuffix(one, "-----END CERTIFICATE-----\n"), "a certificate is cut off"},
		{"good then truncated", one + strings.TrimSuffix(two, "-----END CERTIFICATE-----\n"), "a certificate is cut off"},
		{"over 64 KiB", one + strings.Repeat("# "+caMarker+"\n", 4000), "the text is longer than 64 KiB"},
	}
}

// Why (#856): a pasted private key must never be accepted, stored or shown, and no refusal may repeat what was
// pasted. One parser decides, and each failure has its own reason so the page can say what to do.
func TestCABundleVerdictsAndReasons(t *testing.T) {
	for _, c := range caCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			certs, err := CABundle(c.Text)
			if c.Reason == "" {
				if err != nil || len(certs) == 0 {
					t.Fatalf("CABundle = %d certs, %v; want a bundle", len(certs), err)
				}
				return
			}
			if err == nil {
				t.Fatalf("CABundle accepted the text, want %q", c.Reason)
			}
			if !strings.HasPrefix(err.Error(), c.Reason) {
				t.Errorf("reason %q does not start with %q", err, c.Reason)
			}
			if strings.Contains(err.Error(), caMarker) {
				t.Errorf("the reason repeats the input: %v", err)
			}
		})
	}
}

// Why (#856): the environment and the page must not disagree, so validation is the same parser. Whitespace is
// "not set" (an Unraid template passes empty fields); anything else that is no bundle fails and names MQTT_CA.
func TestMQTTCAIsValidatedLikeTheClientReadsIt(t *testing.T) {
	for _, c := range caCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			var cfg Config
			err := Set(&cfg, "MQTT_CA", c.Text)
			if err != nil {
				t.Fatalf("Set: %v", err)
			}
			verr := Validate(cfg)
			got := KeyErrors(verr)["MQTT_CA"]
			if (c.Reason == "") != (got == "") {
				t.Fatalf("verdict %q for a case that wants reason %q", got, c.Reason)
			}
			if c.Reason != "" && !strings.HasPrefix(got, c.Reason) {
				t.Errorf("reason %q does not start with %q", got, c.Reason)
			}
		})
	}
	var cfg Config
	for _, blank := range []string{"", " ", "\n\r\n\t"} {
		if err := Set(&cfg, "MQTT_CA", blank); err != nil || KeyErrors(Validate(cfg))["MQTT_CA"] != "" {
			t.Errorf("blank %q must mean not set", blank)
		}
	}
}

// Why (#856): a browser sends CRLF; the stored text and the comparison "did the CA change" must not depend on it,
// and the ends are trimmed. Inside the text nothing is touched, so a bundle round-trips as typed.
func TestMQTTCAIsKeptAsTypedExceptLineEndsAndEnds(t *testing.T) {
	a, b := capem.New(t, "A", time0), capem.New(t, "B", time0)
	typed := "\r\n" + strings.TrimSuffix(a, "\n") + "\n\n# note\n" + b + "  \r\n"
	var cfg Config
	if err := Set(&cfg, "MQTT_CA", typed); err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSuffix(a, "\n") + "\n\n# note\n" + strings.TrimSuffix(b, "\n")
	if cfg.MQTTCA != want {
		t.Fatalf("stored %q, want %q", cfg.MQTTCA, want)
	}
	if got, _ := Format(cfg, "MQTT_CA"); got != want {
		t.Fatalf("Format = %q", got)
	}
}

// Why (#856): the secret binding hashes what is trusted, not how it was typed. A comment or blank line must not ask
// for the password again, a different certificate must, and text that is no bundle has no fingerprint.
func TestCAFingerprintFollowsTheCertificatesOnly(t *testing.T) {
	a, b := capem.New(t, "A", time0), capem.New(t, "B", time0)
	f1 := CAFingerprint(a + b)
	if len(f1) != 64 {
		t.Fatalf("fingerprint %q is no SHA-256", f1)
	}
	if CAFingerprint("# my CAs\n"+a+"\n\n"+b) != f1 {
		t.Error("comments and blank lines changed the fingerprint")
	}
	if CAFingerprint(a) == f1 || CAFingerprint(b+a) == f1 {
		t.Error("another bundle has the same fingerprint")
	}
	for _, none := range []string{"", "  ", "junk", capem.PrivateKey(caMarker)} {
		if CAFingerprint(none) != "" {
			t.Errorf("%q has a fingerprint", none)
		}
	}
}

// Why (#856): MQTT_CA is a lock field, not a legacy one. A multi-line value must reach the config as typed, lock
// the page field, and must not be queued for the one-time import (which would ignore it after the first start).
func TestMQTTCAFromTheEnvironmentLocksAndIsNotLegacy(t *testing.T) {
	a, b := capem.New(t, "A", time0), capem.New(t, "B", time0)
	bundle := a + b
	c, err := Load(base(t.TempDir(), "TASMOFLEET_MQTT_CA="+bundle))
	if err != nil {
		t.Fatal(err)
	}
	if c.MQTTCA != strings.TrimSpace(bundle) {
		t.Errorf("MQTTCA = %q", c.MQTTCA)
	}
	if !c.IsLocked("MQTT_CA") {
		t.Error("the environment value does not lock the field")
	}
	if _, queued := c.Legacy["MQTT_CA"]; queued {
		t.Error("MQTT_CA was queued for the legacy import")
	}
	// An empty variable (Unraid passes unfilled fields as KEY=) locks nothing.
	c, err = Load(base(t.TempDir(), "TASMOFLEET_MQTT_CA="))
	if err != nil || c.IsLocked("MQTT_CA") || c.MQTTCA != "" {
		t.Errorf("an empty variable must be unset: %v, locked %v, %q", err, c.IsLocked("MQTT_CA"), c.MQTTCA)
	}
}

// Why (#856): a bad value in the environment is a start error that names the variable and the reason (fail loud),
// and never echoes the text; a stored bad row is only skipped, so a start never depends on what was typed.
func TestMQTTCABadValueFailsTheStartFromTheEnvironmentAndIsSkippedWhenStored(t *testing.T) {
	_, err := Load(base(t.TempDir(), "TASMOFLEET_MQTT_CA="+capem.PrivateKey(caMarker)))
	if err == nil || !strings.Contains(err.Error(), "TASMOFLEET_MQTT_CA: the text holds a private key") {
		t.Fatalf("Load = %v", err)
	}
	if strings.Contains(err.Error(), caMarker) {
		t.Errorf("the start error repeats the input: %v", err)
	}
	baseCfg, err := Load(base(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	cur, skipped := Overlay(baseCfg, map[string]string{"MQTT_CA": capem.PrivateKey(caMarker)})
	if cur.MQTTCA != "" {
		t.Errorf("an invalid stored CA was applied: %q", cur.MQTTCA)
	}
	if skipped["MQTT_CA"] == nil || strings.Contains(skipped["MQTT_CA"].Error(), caMarker) {
		t.Errorf("skipped = %v", skipped["MQTT_CA"])
	}
}

// Why (#856): the environment wins over a stored row, which stays in the database untouched and applies again once
// the variable is gone (the rule of every lock field).
func TestMQTTCAEnvironmentOverridesAStoredRow(t *testing.T) {
	env, stored := capem.New(t, "Env CA", time0), capem.New(t, "Stored CA", time0)
	baseCfg, err := Load(base(t.TempDir(), "TASMOFLEET_MQTT_CA="+env))
	if err != nil {
		t.Fatal(err)
	}
	cur, skipped := Overlay(baseCfg, map[string]string{"MQTT_CA": stored})
	if cur.MQTTCA != strings.TrimSpace(env) {
		t.Errorf("the stored row won over the environment: %q", cur.MQTTCA)
	}
	if skipped["MQTT_CA"] == nil {
		t.Error("the ignored row is not reported")
	}
	free, err := Load(base(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ = Overlay(free, map[string]string{"MQTT_CA": stored}); cur.MQTTCA != strings.TrimSpace(stored) {
		t.Errorf("without the variable the stored row must apply, got %q", cur.MQTTCA)
	}
}

var time0 = time.Time{}
