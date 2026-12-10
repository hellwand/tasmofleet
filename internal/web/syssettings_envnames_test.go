package web

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

var htmlTag = regexp.MustCompile(`<[^>]*>`)

// pageText is what a person reads on a page: tags gone, entities decoded.
func pageText(page string) string { return html.UnescapeString(htmlTag.ReplaceAllString(page, " ")) }

// sysEnvStored is sysEnvFull with settings already stored in the database, as after an earlier
// start without the environment variables.
func sysEnvStored(t *testing.T, rows map[string]store.SystemSetting, extraEnv ...string) *env {
	t.Helper()
	cfg, err := config.Load(append([]string{
		"TASMOFLEET_DATA_DIR=/nonexistent-tasmofleet-test", "TASMOFLEET_CONFIG_FILE=/dev/null",
	}, extraEnv...))
	if err != nil {
		t.Fatal(err)
	}
	aud := &fakeAudit{}
	svc, err := sysconfig.New(context.Background(), sysconfig.Options{Base: cfg, Store: &sysMem{rows: rows}, Audit: aud,
		TestMQTT: func(context.Context, sysconfig.MQTTParams) error { return nil },
		TestSSO:  func(context.Context, string) (string, error) { return "discovery OK", nil }})
	if err != nil {
		t.Fatal(err)
	}
	st := &atomic.Bool{}
	st.Store(true)
	return setupWith(t, func(d *Deps) {
		d.SysConfig = svc
		d.Guard = stepGuard{fakeGuard: fakeGuard{}, stepped: st}
		d.Recorder = aud
	})
}

// Why (#719): in the container only TASMOFLEET_-prefixed names are read; a short name there is ignored
// without a message. A hint that tells the person which variable to set must therefore print the
// prefixed name, or they set a variable that does nothing. The page is rendered with every sign-in
// setting fixed by the environment and nothing stored, and no key of the configuration may appear in
// its text without the prefix: not in a locked field's help, not in "Needs ...", not in the
// "Set by the container" card, not in a field's info text. The locked field itself names no variable (#1116: the table on
// Advanced does, and it must use the prefixed name).
func TestSettingsPageNamesVariablesOnlyWithThePrefix(t *testing.T) {
	var env []string
	for _, k := range config.Keys() {
		if k.Lock && !k.Secret && k.Key != "AUTH_MODE" && k.Key != "MQTT_CA" { // MQTT_CA is checked on its own: its value must be a certificate
			env = append(env, "TASMOFLEET_"+k.Key+"=x-"+strings.ToLower(k.Key))
		}
	}
	env = append(env, "TASMOFLEET_MQTT_CA="+capem.New(t, "Home Lab CA", time.Time{}), "TASMOFLEET_OIDC_CLIENT_SECRET=fake-env-secret-719", "TASMOFLEET_METRICS_TOKEN=fake-env-token-719",
		"TASMOFLEET_OIDC_ISSUER=https://idp.example/", "TASMOFLEET_LOG_LEVEL=info", "TASMOFLEET_UI_MODE=full")
	e := sysEnvStored(t, map[string]store.SystemSetting{}, env...)
	_, page := e.do(t, "GET", "/settings/system", "admin", nil)
	text := pageText(page)
	if !strings.Contains(text, "TASMOFLEET_METRICS_TOKEN") || strings.Contains(fieldHTML(t, page, "METRICS_TOKEN"), "TASMOFLEET_") {
		t.Errorf("the table of container settings must name the prefixed variable and the locked field none:\n%s", fieldHTML(t, page, "METRICS_TOKEN"))
	}
	for _, k := range config.Keys() {
		bare := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + k.Key + `([^A-Za-z0-9_]|$)`)
		if loc := bare.FindStringIndex(text); loc != nil {
			from, to := max(loc[0]-60, 0), min(loc[1]+60, len(text))
			t.Errorf("%s appears without the TASMOFLEET_ prefix: ...%s...", k.Key, strings.Join(strings.Fields(text[from:to]), " "))
		}
	}
	if strings.Contains(page, "fake-env-secret-719") || strings.Contains(page, "fake-env-token-719") {
		t.Error("an environment secret reached the page")
	}
}

// Why (#719): the save error and the confirmation banner also send the person to the container
// configuration for a variable (PUBLIC_URL for single sign-on); they must print the prefixed name too.
func TestSettingsMessagesToTheContainerNameThePrefixedVariable(t *testing.T) {
	e, _, _, _ := sysEnv(t, true)
	_, body := e.do(t, "POST", "/settings/system?tab=signin", "admin", url.Values{
		"csrf": {"tok"}, "v.AUTH_MODE": {"oidc"}, "v.OIDC_ISSUER": {"https://idp.example/"}, "v.OIDC_CLIENT_ID": {"id"}, "v.ADMIN_GROUPS": {"adm"},
	})
	text := pageText(body)
	if !strings.Contains(text, "TASMOFLEET_PUBLIC_URL") || regexp.MustCompile(`(^|[^A-Z_])PUBLIC_URL`).MatchString(text) {
		t.Errorf("the save error must name TASMOFLEET_PUBLIC_URL:\n%s", text)
	}
	// A header principal cannot confirm sign-in changes; the banner sends them to the container too.
	_, body = e.do(t, "POST", "/settings/system", "admin", url.Values{"csrf": {"tok"}, "v.OIDC_ISSUER": {"https://idp.example/"}}, "X-Test-Method", "header")
	text = pageText(body)
	if !strings.Contains(text, "(TASMOFLEET_OIDC_ISSUER") || regexp.MustCompile(`[( ]OIDC_ISSUER`).MatchString(text) {
		t.Errorf("the confirmation banner must list the prefixed variables:\n%s", text)
	}
}

// Why (#720): with only the client secret in the environment the issuer is locked to an empty value,
// the stored issuer is skipped and stored single sign-on is off. The banner of ignored values used to
// say "OIDC_ISSUER: set by the environment", which nobody did; the person searched for a variable that
// does not exist. The banner and the locked field must say that the client secret locked the issuer and
// which variable to add. The secret itself never reaches the page.
func TestSignInTabSaysWhyTheIssuerIsLockedWhenOnlyTheSecretIsInTheEnvironment(t *testing.T) {
	e := sysEnvStored(t, map[string]store.SystemSetting{
		"AUTH_MODE":      {Key: "AUTH_MODE", Value: "oidc"},
		"OIDC_ISSUER":    {Key: "OIDC_ISSUER", Value: "https://idp.example/"},
		"OIDC_CLIENT_ID": {Key: "OIDC_CLIENT_ID", Value: "tasmofleet"},
		"ADMIN_GROUPS":   {Key: "ADMIN_GROUPS", Value: "adm"},
	}, "TASMOFLEET_PUBLIC_URL=https://tf.example", "TASMOFLEET_OIDC_CLIENT_SECRET=fake-env-secret-720")
	r, page := e.do(t, "GET", "/settings/system?tab=signin", "admin", nil)
	if r.StatusCode != 200 {
		t.Fatalf("the page must still open: %d", r.StatusCode)
	}
	text := pageText(page)
	if strings.Contains(text, "OIDC_ISSUER : set by the environment") || strings.Contains(text, "OIDC_ISSUER: set by the environment") {
		t.Errorf("the banner blames the environment for an issuer nobody set:\n%s", text)
	}
	ignored := text[strings.Index(text, "Stored values that are ignored"):]
	for _, want := range []string{"TASMOFLEET_OIDC_ISSUER", "client secret", "locked"} {
		if !strings.Contains(ignored, want) {
			t.Errorf("the banner lacks %q:\n%.600s", want, ignored)
		}
	}
	help := pageText(fieldHTML(t, page, "OIDC_ISSUER"))
	if !strings.Contains(help, "TASMOFLEET_OIDC_ISSUER") || !strings.Contains(help, "client secret") {
		t.Errorf("the locked issuer field must say why it is locked and what to set: %s", help)
	}
	if strings.Contains(page, "fake-env-secret-720") {
		t.Error("the environment secret reached the page")
	}
}

// Why (#1369, moved from the About page's configuration list that no longer exists): the table of
// container settings on Advanced is where the effective environment is listed now, so it must keep the
// guarantee the old list had: a secret shows as stars, a URL shows no credentials, and no tab of the
// settings page prints the value the container was given. Each variable below carries a credential of
// a different kind (a secret, a password, a URL with user info, the notification secrets). The webhook address
// is left out on purpose: its editable field shows it as stored so a token in the query survives a save
// (sysconfig shownValue). A leak on any tab fails here with the tab and the value.
func TestEnvironmentValuesNeverReachTheSettingsPageInClear(t *testing.T) {
	leaks := []string{"s3cr3t-1369", "tok-1369", "admin-pw-1369", "hunter2-1369", "mail-pass-1369", "hdr-secret-1369"}
	e := sysEnvStored(t, map[string]store.SystemSetting{},
		"TASMOFLEET_OIDC_CLIENT_SECRET=s3cr3t-1369", "TASMOFLEET_METRICS_TOKEN=tok-1369", "TASMOFLEET_INITIAL_ADMIN_PASSWORD=admin-pw-1369",
		"TASMOFLEET_MQTT_URL=tcp://tasmofleet:hunter2-1369@mqtt.example:1883",
		"TASMOFLEET_NOTIFY_WEBHOOK_SECRET=hdr-secret-1369",
		"TASMOFLEET_NOTIFY_SMTP_PASSWORD=mail-pass-1369", "TASMOFLEET_OIDC_ISSUER=https://idp.example/")
	for _, tab := range []string{"general", "network", "mqtt", "notifications", "signin", "advanced"} {
		r, page := e.do(t, "GET", "/settings/system?tab="+tab, "admin", nil)
		if r.StatusCode != 200 {
			t.Fatalf("tab %s: status %d", tab, r.StatusCode)
		}
		for _, leak := range leaks {
			if strings.Contains(page, leak) {
				t.Errorf("tab %s prints the environment value %q", tab, leak)
			}
		}
	}
	_, page := e.do(t, "GET", "/settings/system?tab=advanced", "admin", nil)
	row := pageText(page[strings.Index(page, `id="card-container"`):])
	for _, want := range []string{"TASMOFLEET_OIDC_CLIENT_SECRET", "TASMOFLEET_METRICS_TOKEN", "***"} {
		if !strings.Contains(row, want) {
			t.Errorf("the container table lacks %q, so it cannot be what hides the secrets:\n%.500s", want, row)
		}
	}
}
