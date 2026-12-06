package mqttbus

import (
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

// Why (#856): the MQTT_CA setting is validated in package config, the client builds its pool in CAPool, and config
// cannot import this package. If the two ever disagreed, the page would save a bundle the client refuses (the broker
// stays unreachable with no word why) or refuse one the client could use. One table goes through both and the
// verdict must be the same, including the 64 KiB limit and every kind of unusable text.
func TestCAPoolAndTheSettingValidationGiveTheSameVerdict(t *testing.T) {
	a, b := capem.New(t, "A", time0), capem.New(t, "B", time0)
	const marker = "U0VDUkVUTUFSS0VS"
	key := capem.PrivateKey(marker)
	cases := map[string]string{
		"one":                  a,
		"two":                  a + b,
		"comments":             "note\n" + a + "# x\n" + b,
		"no certificate":       "just text",
		"key":                  key,
		"certificate and key":  a + key,
		"lower case key":       a + "-----begin private key-----\n" + marker + "\n",
		"key without END":      "-----BEGIN EC PRIVATE KEY-----\n" + marker + "\n" + a,
		"other block":          "-----BEGIN TRUSTED CERTIFICATE-----\n" + marker + "\n-----END TRUSTED CERTIFICATE-----\n",
		"unparseable":          "-----BEGIN CERTIFICATE-----\n" + marker + "\n-----END CERTIFICATE-----\n",
		"truncated":            a + strings.TrimSuffix(b, "-----END CERTIFICATE-----\n"),
		"just under 64 KiB":    a + strings.Repeat("#", config.MaxCABundle-len(a)-1),
		"just over 64 KiB":     a + strings.Repeat("#", config.MaxCABundle-len(a)+1),
		"far over 64 KiB":      a + strings.Repeat("# filler\n", 20000),
		"private key and size": key + strings.Repeat("#", config.MaxCABundle),
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			_, poolErr := CAPool(text)
			var cfg config.Config
			if err := config.Set(&cfg, "MQTT_CA", text); err != nil {
				t.Fatal(err)
			}
			settingErr := config.KeyErrors(config.Validate(cfg))["MQTT_CA"]
			if (poolErr == nil) != (settingErr == "") {
				t.Fatalf("CAPool says %v, the setting says %q", poolErr, settingErr)
			}
			if poolErr != nil && poolErr.Error() != settingErr {
				t.Errorf("the reasons differ: CAPool %q, setting %q", poolErr, settingErr)
			}
		})
	}
}

var time0 time.Time
