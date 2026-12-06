package web

import (
	"context"
	"errors"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

const caMarker = "U0VDUkVUTUFSS0VS" // valid base64 inside a pasted key, so a test can see whether it ever comes back

var caTextarea = regexp.MustCompile(`(?s)<textarea name="v\.MQTT_CA"[^>]*>(.*?)</textarea>`)

// caText is what the CA textarea of a page holds, as the browser would read it.
func caText(t *testing.T, page string) string {
	t.Helper()
	m := caTextarea.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the page has no CA textarea")
	}
	return html.UnescapeString(m[1])
}

// caPage saves a TLS broker with a stored password (what the Broker card shows a CA for) and returns the environment.
func caEnv(t *testing.T, mutate func(*Deps), testMQTT func(context.Context, sysconfig.MQTTParams) error, extraEnv ...string) (*env, *sysconfig.Service, *sysMem) {
	t.Helper()
	e, svc, mem, _ := sysEnvTesters(t, true, testMQTT, nil, mutate, extraEnv...)
	if _, err := svc.Apply(t.Context(), sysconfig.Request{Actor: "t", StepUp: sysconfig.StepUp{Done: true, Possible: true},
		Values: map[string]string{"MQTT_URL": "ssl://mqtt.home.example:8883", "MQTT_PASSWORD": "fake-broker-pw856"}}); err != nil {
		t.Fatal(err)
	}
	return e, svc, mem
}

func caForm(extra url.Values) url.Values {
	f := url.Values{"csrf": {"tok"}, "mqtt.host": {"mqtt.home.example"}, "mqtt.port": {"8883"}, "mqtt.tls": {"1"}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

// Why (#856): the bundle an admin pastes is what they must find in the field again, byte for byte, so it can be
// edited: a browser sends CRLF, but spaces, commas and comment lines inside the text are part of it, and only a field
// kind that never splits (Verbatim, not Multiline) keeps them. The list under the field names what the text holds.
func TestCABundleRoundTripsThroughThePost(t *testing.T) {
	a, b := capem.New(t, "Home Lab Root CA", time.Time{}), capem.New(t, "Home Lab MQTT CA", time.Time{})
	want := "# my CAs, home lab\n" + strings.TrimSuffix(a, "\n") + "\n\n# second one\n" + strings.TrimSuffix(b, "\n")
	e, svc, mem := caEnv(t, nil, nil)
	form := caForm(url.Values{"v.MQTT_CA": {"\r\n" + strings.ReplaceAll(want, "\n", "\r\n") + "\r\n\r\n"}, "reuse.MQTT_PASSWORD": {"1"}})
	if r, body := e.do(t, "POST", "/settings/system", "admin", form); r.StatusCode != 303 {
		t.Fatalf("status %d: %s", r.StatusCode, body)
	}
	if got := mem.rows["MQTT_CA"].Value; got != want {
		t.Fatalf("stored %q, want %q", got, want)
	}
	if svc.Snapshot().MQTTCA != want {
		t.Fatal("the live configuration does not hold the bundle")
	}
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	if got := caText(t, page); got != want {
		t.Fatalf("the field shows %q, want the bundle as typed %q", got, want)
	}
	for _, name := range []string{"Home Lab Root CA", "Home Lab MQTT CA"} {
		if !strings.Contains(page, `<span class="ca-name">`+name+`</span>, valid until <time`) {
			t.Errorf("the list under the field lacks %q", name)
		}
	}
	for _, attr := range []string{`maxlength="65536"`, `data-no-draft`, `spellcheck="false"`, `rows="4"`} {
		if !strings.Contains(fieldHTML(t, page, "MQTT_CA"), attr) {
			t.Errorf("the CA field lacks %s", attr)
		}
	}
	if !strings.Contains(fieldHTML(t, page, "MQTT_CA"), `aria-describedby="certs-MQTT_CA help-MQTT_CA"`) {
		t.Error("the field is not described by its certificate list and help")
	}
}

// Why (#856): another setting kind must not have changed: a Multiline list is still split on newline, comma and space.
func TestMultilineSettingsAreStillSplit(t *testing.T) {
	e, svc, _ := caEnv(t, nil, nil)
	form := caForm(url.Values{"v.DEVICE_NETWORKS": {"172.31.13.0/24, 172.31.23.0/24\n172.31.33.0/24"}, "reuse.MQTT_PASSWORD": {"1"}})
	if r, body := e.do(t, "POST", "/settings/system", "admin", form); r.StatusCode != 303 {
		t.Fatalf("status %d: %s", r.StatusCode, body)
	}
	if got := len(svc.Snapshot().DeviceNetworks); got != 3 {
		t.Fatalf("%d networks", got)
	}
}

// Why (#856): a private key pasted by mistake must not be saved, must not come back in the page (not in the field, not
// in the message), and must leave the saved CA as it was. The field shows what is saved and says why nothing was.
func TestRefusedCANeverComesBackInThePage(t *testing.T) {
	good := capem.New(t, "Home Lab Root CA", time.Time{})
	e, svc, mem := caEnv(t, nil, nil)
	if r, body := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {good}, "reuse.MQTT_PASSWORD": {"1"}})); r.StatusCode != 303 {
		t.Fatalf("setup: %d %s", r.StatusCode, body)
	}
	for name, text := range map[string]string{
		"a key":               capem.PrivateKey(caMarker),
		"a certificate + key": good + capem.PrivateKey(caMarker),
		"cut off":             strings.TrimSuffix(good, "-----END CERTIFICATE-----\n") + caMarker,
	} {
		r, page := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {text}}))
		if r.StatusCode != 422 {
			t.Fatalf("%s: status %d", name, r.StatusCode)
		}
		if strings.Contains(page, caMarker) {
			t.Errorf("%s: the page repeats the pasted text", name)
		}
		if !strings.Contains(fieldHTML(t, page, "MQTT_CA"), `not saved: `) {
			t.Errorf("%s: no reason at the field: %s", name, fieldHTML(t, page, "MQTT_CA"))
		}
		if got := caText(t, page); got != strings.TrimSuffix(good, "\n") {
			t.Errorf("%s: the field shows %q, want the saved CA", name, got)
		}
	}
	if mem.rows["MQTT_CA"].Value != strings.TrimSuffix(good, "\n") || svc.Snapshot().MQTTCA != strings.TrimSuffix(good, "\n") {
		t.Fatal("a refused save changed the CA")
	}
}

// Why (#856): the promise is that a pasted private key never comes back in a page, whatever else is wrong with the
// form. A broker port that fails first refuses only the URL, the CA text is never judged, and the key must still not
// be drawn into the textarea of the refusing page (both on save and on the plain-form connection test).
func TestRefusedCANeverComesBackWhenAnotherFieldFailsFirst(t *testing.T) {
	good := capem.New(t, "Home Lab Root CA", time.Time{})
	e, _, _ := caEnv(t, nil, nil)
	if r, body := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {good}, "reuse.MQTT_PASSWORD": {"1"}})); r.StatusCode != 303 {
		t.Fatalf("setup: %d %s", r.StatusCode, body)
	}
	form := func() url.Values {
		return caForm(url.Values{"v.MQTT_CA": {good + capem.PrivateKey(caMarker)}, "mqtt.port": {"99999"}})
	}
	for name, path := range map[string]string{"save": "/settings/system", "test": "/settings/system/mqtt-test"} {
		r, page := e.do(t, "POST", path, "admin", form())
		if r.StatusCode != 422 {
			t.Fatalf("%s: status %d", name, r.StatusCode)
		}
		if strings.Contains(page, caMarker) {
			t.Errorf("%s: the page repeats the pasted key", name)
		}
		if got := caText(t, page); got != strings.TrimSuffix(good, "\n") {
			t.Errorf("%s: the field shows %q, want the saved CA", name, got)
		}
	}
}

// Why (#856): while the environment fixes the CA the page shows a locked row with the certificates and no text: 20
// lines of base64 say nothing, and the value is not the admin's to edit. A forged post is refused and nothing stored.
func TestCAFromTheEnvironmentIsALockedRowWithoutText(t *testing.T) {
	a, b := capem.New(t, "Env Root CA", time.Time{}), capem.New(t, "Env MQTT CA", time.Time{})
	e, svc, mem := caEnv(t, nil, nil, "TASMOFLEET_MQTT_CA="+a+b)
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	f := fieldHTML(t, page, "MQTT_CA")
	for _, want := range []string{"Environment", "Env Root CA", "Env MQTT CA", "Set outside the app."} {
		if !strings.Contains(f, want) {
			t.Errorf("the locked row lacks %q:\n%s", want, f)
		}
	}
	if strings.Contains(page, "-----BEGIN CERTIFICATE-----") || strings.Contains(f, "<textarea") || strings.Contains(f, `name="v.MQTT_CA"`) {
		t.Error("a locked CA must show no text and no control")
	}
	_, adv := e.do(t, "GET", "/settings/system?tab=advanced", "admin", nil)
	if strings.Contains(adv, "-----BEGIN CERTIFICATE-----") || !strings.Contains(pageText(adv), "2 certificates") {
		t.Error("the table of container settings must count the certificates, not print them")
	}
	r, _ := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {capem.New(t, "Other", time.Time{})}}))
	if r.StatusCode == 303 || mem.rows["MQTT_CA"].Value != "" || svc.Snapshot().MQTTCA != strings.TrimSuffix(a+b, "\n") {
		t.Fatalf("a forged post changed the locked CA: status %d", r.StatusCode)
	}
}

// Why (#856): the CA means something only for a TLS broker, so its group follows the TLS switch like the scan fields
// follow theirs: hidden while TLS is off, unless a refused text is in it (a message must never sit in a hidden field).
func TestCAFieldFollowsTheTLSSwitch(t *testing.T) {
	e, _, _ := caEnv(t, nil, nil)
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	group := func(page string) string {
		i := strings.Index(page, `data-depends="mqtt.tls"`)
		if i < 0 {
			t.Fatal("the CA field is not in a TLS group")
		}
		j := strings.LastIndex(page[:i], "<div")
		return page[j:i]
	}
	if g := group(page); strings.Contains(g, "is-off") {
		t.Errorf("TLS is on: the CA field must show: %s", g)
	}
	// A plain broker: off. The page is drawn from what is saved, sysform.js follows the switch afterwards.
	if r, body := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"mqtt.tls": nil, "mqtt.port": {"1883"}, "reuse.MQTT_PASSWORD": {"1"}})); r.StatusCode != 303 {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	_, page = e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	if g := group(page); !strings.Contains(g, "is-off") || !strings.Contains(g, "dep-hide") {
		t.Errorf("TLS is off: the CA field must be hidden and inert: %s", g)
	}
}

// Why (#856): the cause the Broker card shows is the one the connection test would name, and nothing is shown while
// the client is connected or has not failed. Only the two certificate causes get a block (the status bar already says
// the broker is disconnected); an unreachable broker draws nothing here.
func TestBrokerCardNamesWhyItIsNotConnected(t *testing.T) {
	a := capem.New(t, "Home Lab Root CA", time.Time{})
	var cause error
	e, _, _ := caEnv(t, func(d *Deps) { d.MQTTConnectError = func() error { return cause } }, nil)
	card := func() string {
		_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
		i := strings.Index(page, `id="card-broker"`)
		if i < 0 {
			t.Fatal("no Broker card")
		}
		return pageText(page[i : i+strings.Index(page[i:], "</section>")])
	}
	if got := card(); strings.Contains(got, "Not connected") {
		t.Error("the card names a cause while there is none")
	}
	cause = mqttbus.ErrCertUntrusted
	if got := card(); !strings.Contains(got, "Not connected") || !strings.Contains(got, "The certificate of mqtt.home.example is not from a CA TasmoFleet trusts. If the broker uses your own CA, paste its certificate under CA certificate.") {
		t.Errorf("untrusted, no CA: %s", got)
	}
	cause = errors.New("no MQTT broker reachable at mqtt.home.example:8883")
	if got := card(); strings.Contains(got, "Not connected") || strings.Contains(got, "No MQTT broker reachable") {
		t.Errorf("another cause must draw no block: %s", got)
	}
	// With a saved CA the same untrusted certificate reads differently: the CA is not the one that made it.
	if r, body := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {a}, "reuse.MQTT_PASSWORD": {"1"}})); r.StatusCode != 303 {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	cause = mqttbus.ErrCertUntrusted
	if got := card(); !strings.Contains(got, "not from a CA TasmoFleet trusts, and not from your CA certificate.") {
		t.Errorf("untrusted with a CA: %s", got)
	}
	cause = &wrapped{mqttbus.ErrCertName}
	if got := card(); !strings.Contains(got, "The certificate is not valid for mqtt.home.example. Enter the host name the certificate was made for") {
		t.Errorf("wrong name: %s", got)
	}
}

// wrapped is an error that reaches ErrCertName only through errors.Is (as the bus's certNameError does).
type wrapped struct{ err error }

func (w *wrapped) Error() string { return "wrapped: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

// Why (#856): the status bar and every other page keep their words: the cause belongs to the Broker card and the
// connection test only. A page without the card's source (no dependency) draws no block and does not fail.
func TestNoCauseWithoutASource(t *testing.T) {
	e, _, _ := caEnv(t, nil, nil)
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	if strings.Contains(page, "Not connected") {
		t.Error("a cause without a source")
	}
}

// Why (#856): the connection test names the certificate cause in the sentence the card uses, after its own lead, and
// uses the CA typed in the field, saved or not, while the stored password goes only with the saved CA.
func TestConnectionTestNamesTheCauseAndUsesTheTypedCA(t *testing.T) {
	typed := capem.New(t, "Typed CA", time.Time{})
	var seen sysconfig.MQTTParams
	cause := mqttbus.ErrCertUntrusted
	e, _, _ := caEnv(t, nil, func(_ context.Context, p sysconfig.MQTTParams) error { seen = p; return cause })
	r, body := e.do(t, "POST", "/settings/system/mqtt-test", "admin", caForm(url.Values{"v.MQTT_CA": {typed}}), "HX-Request", "true")
	if r.StatusCode != 200 {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	text := pageText(body)
	if !strings.Contains(text, "Could not connect: the certificate of mqtt.home.example is not from a CA TasmoFleet trusts, and not from your CA certificate.") {
		t.Errorf("the test result: %s", text)
	}
	if strings.TrimSpace(seen.CA) != strings.TrimSpace(typed) {
		t.Errorf("the test did not use the typed CA: %q", seen.CA)
	}
	if seen.Password != "" {
		t.Error("the stored password was sent under a CA that is not saved")
	}
	// A key pasted into the field is refused by the test as well, and never comes back.
	r, body = e.do(t, "POST", "/settings/system/mqtt-test", "admin", caForm(url.Values{"v.MQTT_CA": {capem.PrivateKey(caMarker)}}), "HX-Request", "true")
	if strings.Contains(body, caMarker) {
		t.Errorf("the test result repeats the key (status %d)", r.StatusCode)
	}
}

// Why (#856): a cause that is not about the certificate keeps the words it always had in the test result.
func TestConnectionTestKeepsTheWordsOfOtherCauses(t *testing.T) {
	e, _, _ := caEnv(t, nil, func(context.Context, sysconfig.MQTTParams) error {
		return errors.New("no MQTT broker reachable at mqtt.home.example:8883")
	})
	_, body := e.do(t, "POST", "/settings/system/mqtt-test", "admin", caForm(nil), "HX-Request", "true")
	if !strings.Contains(pageText(body), "Could not connect: no MQTT broker reachable at mqtt.home.example:8883.") {
		t.Errorf("another cause: %s", pageText(body))
	}
}

// Why (#856): changing the CA while a password is stored asks what to do with it, in the CA's words, and the option
// to keep it names the CA and why trust matters. Saving with the option rebinds the password to the new CA.
func TestChangingTheCAAsksAboutTheStoredPassword(t *testing.T) {
	a := capem.New(t, "Home Lab Root CA", time.Time{})
	e, svc, _ := caEnv(t, nil, nil)
	_, page := e.do(t, "GET", "/settings/system?tab=mqtt", "admin", nil)
	for _, want := range []string{`data-keep-broker`, `data-keep-ca`, `data-keep-why`, "Broker changed: keep the stored password for the new broker", "CA changed: keep the stored password for the new CA", ">Only if you trust this CA: any server with a certificate from it for mqtt.home.example would get the password.<", `data-template="Only if you trust this CA: any server with a certificate from it for {host} would get the password."`} {
		if !strings.Contains(page, want) {
			t.Errorf("the keep option lacks %q", want)
		}
	}
	ca, keep, user := strings.Index(page, `name="v.MQTT_CA"`), strings.Index(page, `data-broker-keep`), strings.Index(page, `name="v.MQTT_USER"`)
	if ca <= 0 || ca >= keep || keep >= user {
		t.Errorf("the keep option belongs under the CA field, before the user (CA %d, keep %d, user %d)", ca, keep, user)
	}
	r, body := e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {a}}))
	if r.StatusCode != 422 {
		t.Fatalf("without the choice: %d", r.StatusCode)
	}
	pw := fieldHTML(t, body, "MQTT_PASSWORD")
	if !strings.Contains(pw, "the CA changed: enter the password again, remove it with Reset to default, or keep it for the new CA") {
		t.Errorf("the password field says: %s", pw)
	}
	if !strings.Contains(body, `data-keep-ca>CA changed`) || strings.Contains(body, `data-keep-ca hidden`) {
		t.Error("after a refused CA change the option must name the CA and be on screen")
	}
	if strings.Contains(body, `data-keep-why hidden`) {
		t.Error("the reason must show for a CA change")
	}
	r, body = e.do(t, "POST", "/settings/system", "admin", caForm(url.Values{"v.MQTT_CA": {a}, "reuse.MQTT_PASSWORD": {"1"}}))
	if r.StatusCode != 303 {
		t.Fatalf("with the choice: %d %s", r.StatusCode, body)
	}
	if got := svc.Snapshot(); got.MQTTPassword != "fake-broker-pw856" || strings.TrimSpace(got.MQTTCA) != strings.TrimSpace(a) {
		t.Fatalf("snapshot after keeping: CA %v, password kept %v", got.MQTTCA != "", got.MQTTPassword == "fake-broker-pw856")
	}
}

// Why (#856): the setup wizard has no CA field, so its test names where one is added instead of pointing at a
// field the page does not have.
func TestSetupConnectionTestPointsToTheSettingsForACA(t *testing.T) {
	text := sysconfig.ConnectCause(mqttbus.ErrCertUntrusted, "ssl://mqtt.home.example:8883", false, true, false)
	if !strings.Contains(text, "System, Settings, MQTT, CA certificate") {
		t.Fatalf("%q", text)
	}
}
