package sysconfig

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/testutil/capem"
)

// caMarker is valid base64 text inside a private key block, so a test can see whether it ever comes back.
const caMarker = "U0VDUkVUTUFSS0VS"

var hex64 = regexp.MustCompile(`[0-9a-f]{64}`)

// caSvc is a service whose broker is ssl://broker.lan:8883 with the stored password "fake-broker-pw856", saved
// through Apply (so the row is bound the way a save binds it). It records what the connection test is given.
func caSvc(t *testing.T, st *memStore, env ...string) (*Service, *memAudit, *MQTTParams) {
	t.Helper()
	seen := &MQTTParams{}
	cfg, err := loadCfg(append(baseEnv(), env...))
	if err != nil {
		t.Fatal(err)
	}
	aud := &memAudit{}
	s, err := New(context.Background(), Options{Base: cfg, Store: st, Audit: aud, Now: func() time.Time { return time.Unix(5000, 0) },
		TestMQTT: func(_ context.Context, p MQTTParams) error { *seen = p; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return s, aud, seen
}

func applyOK(t *testing.T, s *Service, req Request) {
	t.Helper()
	req.Actor, req.StepUp = "a", stepped
	if _, err := s.Apply(context.Background(), req); err != nil {
		t.Fatalf("Apply(%v): %v", req.Values, err)
	}
}

func applyRefused(t *testing.T, s *Service, req Request) map[string]string {
	t.Helper()
	req.Actor, req.StepUp = "a", stepped
	_, err := s.Apply(context.Background(), req)
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Apply(%v) = %v, want a refusal", req.Values, err)
	}
	return ve.Fields
}

// withBroker saves the TLS broker and its password.
func withBroker(t *testing.T, s *Service) {
	t.Helper()
	applyOK(t, s, Request{Values: map[string]string{"MQTT_URL": "ssl://broker.lan:8883", "MQTT_PASSWORD": "fake-broker-pw856"}})
}

// Why (#856): the bundle the admin pastes must come back byte for byte, so it can be edited and compared; only the
// line ends (a browser sends CRLF) and the ends of the text change. A refused bundle must not be stored at all.
func TestCABundleRoundTripsThroughSaveStoreAndState(t *testing.T) {
	a, b := capem.New(t, "Home Lab Root CA", time.Time{}), capem.New(t, "Home Lab MQTT CA", time.Time{})
	typed := "\r\n" + strings.ReplaceAll(a+b, "\n", "\r\n") + "\r\n"
	want := strings.TrimSuffix(a+b, "\n")
	st := newMem()
	s, _, _ := caSvc(t, st)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_URL": "ssl://broker.lan:8883", "MQTT_CA": typed}})
	if got := st.rows["MQTT_CA"].Value; got != want {
		t.Fatalf("stored %q, want %q", got, want)
	}
	if st.rows["MQTT_CA"].Secret {
		t.Error("a CA certificate is public: the row is not a secret")
	}
	if got := s.Snapshot().MQTTCA; got != want {
		t.Fatalf("snapshot %q", got)
	}
	for _, f := range s.State() {
		if f.Key == "MQTT_CA" && (f.Value != want || f.Locked || f.Source != SourceStored) {
			t.Fatalf("state = %+v", f)
		}
	}
	// A restart reads the same text back.
	again, _, _ := caSvc(t, st)
	if got := again.Snapshot().MQTTCA; got != want {
		t.Fatalf("after a restart %q", got)
	}
}

// Why (#856): a private key pasted by mistake is refused with a reason that carries nothing of the input and is
// never stored; the saved CA stays as it was.
func TestCABundleRefusalIsNotStoredAndNeverEchoed(t *testing.T) {
	good := capem.New(t, "Good CA", time.Time{})
	st := newMem()
	s, _, _ := caSvc(t, st)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_URL": "ssl://broker.lan:8883", "MQTT_CA": good}})
	for name, text := range map[string]string{
		"key":        capem.PrivateKey(caMarker),
		"cert + key": good + capem.PrivateKey(caMarker),
		"no cert":    caMarker + " pasted",
	} {
		fields := applyRefused(t, s, Request{Values: map[string]string{"MQTT_CA": text}})
		msg := fields["MQTT_CA"]
		if !strings.HasPrefix(msg, "not saved: ") || strings.Contains(msg, caMarker) {
			t.Errorf("%s: message %q", name, msg)
		}
	}
	if got := st.rows["MQTT_CA"].Value; got != strings.TrimSpace(good) {
		t.Errorf("a refused save changed the stored CA: %q", got)
	}
}

// Why (#856): MQTT_CA is a lock field, like LOG_LEVEL: a value in the environment (a multi-line container variable)
// wins over a stored row, locks the page field, is refused as an edit, and is never imported as a legacy value (that
// would store it once and then ignore the environment). The stored row stays and applies again without the variable.
func TestCAFromTheEnvironmentOverridesLocksAndIsNotImported(t *testing.T) {
	envCA, storedCA := capem.New(t, "Env CA", time.Time{}), capem.New(t, "Stored CA", time.Time{})
	st := newMem()
	st.rows["MQTT_CA"] = store.SystemSetting{Key: "MQTT_CA", Value: strings.TrimSpace(storedCA)}
	s, _, _ := caSvc(t, st, "TASMOFLEET_MQTT_CA="+envCA)
	if got := s.Snapshot().MQTTCA; got != strings.TrimSpace(envCA) {
		t.Fatalf("the stored row won over the environment: %q", got)
	}
	locked := false
	for _, f := range s.State() {
		if f.Key == "MQTT_CA" {
			locked = f.Locked && f.Source == SourceEnv
		}
	}
	if !locked {
		t.Error("the field is not locked by the environment")
	}
	if _, err := s.Apply(context.Background(), Request{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_CA": storedCA}}); !errors.Is(err, ErrLocked) {
		t.Errorf("editing a locked CA = %v, want ErrLocked", err)
	}
	if st.rows["MQTT_CA"].Value != strings.TrimSpace(storedCA) {
		t.Error("the environment value was written over the stored row")
	}
	free, _, _ := caSvc(t, st)
	if got := free.Snapshot().MQTTCA; got != strings.TrimSpace(storedCA) {
		t.Errorf("without the variable the stored row must apply, got %q", got)
	}
	// Set only in the environment of a fresh install: nothing is imported into the database.
	fresh := newMem()
	caSvc(t, fresh, "TASMOFLEET_MQTT_CA="+envCA)
	if _, imported := fresh.rows["MQTT_CA"]; imported {
		t.Error("the environment CA was imported as a legacy value")
	}
}

// Why (#856): a CA decides which server can pass as the broker, so a changed CA must not silently inherit the stored
// password. The save is refused with the CA wording; typing the password again, removing it, or keeping it for the new
// CA are the three ways on, and keeping rebinds the stored row to the new CA.
func TestChangingTheCAAsksForThePasswordAgain(t *testing.T) {
	a, b := capem.New(t, "CA A", time.Time{}), capem.New(t, "CA B", time.Time{})
	st := newMem()
	s, _, _ := caSvc(t, st)
	withBroker(t, s)
	plain := st.rows["MQTT_PASSWORD"].Target
	if plain != "ssl://broker.lan:8883" {
		t.Fatalf("a password saved without a CA is bound to the broker alone, got %q", plain)
	}
	fields := applyRefused(t, s, Request{Values: map[string]string{"MQTT_CA": a}})
	if got := fields["MQTT_PASSWORD"]; !strings.HasPrefix(got, "the CA changed: enter the password again, remove it with Reset to default, or keep it for the new CA") {
		t.Fatalf("refusal = %q", got)
	}
	if st.rows["MQTT_CA"].Value != "" || s.Snapshot().MQTTCA != "" {
		t.Fatal("a refused save stored the CA")
	}
	// keep
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": a}, Reuse: []string{"MQTT_PASSWORD"}})
	row := st.rows["MQTT_PASSWORD"]
	if !strings.HasPrefix(row.Target, "ssl://broker.lan:8883|ca=") || len(row.Target) != len("ssl://broker.lan:8883|ca=")+64 {
		t.Fatalf("the kept password must be bound to the broker and the CA, target %q", row.Target)
	}
	if s.Snapshot().MQTTPassword != "fake-broker-pw856" {
		t.Fatal("the kept password is not used")
	}
	// a change of the CA again asks again; a typed password rebinds, with the typed value
	applyRefused(t, s, Request{Values: map[string]string{"MQTT_CA": a + b}})
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": a + b, "MQTT_PASSWORD": "typed-again"}})
	if got := s.Snapshot().MQTTPassword; got != "typed-again" {
		t.Fatalf("password %q", got)
	}
	// removing the CA asks too (the target loses its suffix), and Reset to default of the password is the way on
	applyRefused(t, s, Request{Clear: []string{"MQTT_CA"}})
	applyOK(t, s, Request{Clear: []string{"MQTT_CA", "MQTT_PASSWORD"}})
	if s.Snapshot().MQTTCA != "" || s.Snapshot().MQTTPassword != "" {
		t.Fatalf("snapshot after remove: %+v", s.Snapshot())
	}
}

// Why (#856): the binding is to what is trusted, not to how it was typed. A comment, a blank line or CRLF in the
// bundle must not ask for the password again; the reverse (another certificate) must, which the test above covers.
func TestEditingOnlyTheLayoutOfTheCADoesNotAskForThePassword(t *testing.T) {
	a := capem.New(t, "CA A", time.Time{})
	st := newMem()
	s, _, _ := caSvc(t, st)
	withBroker(t, s)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": a}, Reuse: []string{"MQTT_PASSWORD"}})
	bound := st.rows["MQTT_PASSWORD"].Target
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": "# the home CA\n\n" + a + "\n"}})
	if st.rows["MQTT_PASSWORD"].Target != bound || s.Snapshot().MQTTPassword == "" {
		t.Fatalf("a comment changed the binding: %q", st.rows["MQTT_PASSWORD"].Target)
	}
}

// Why (#856, "must not change"): an install that never sets a CA, and a plain tcp:// broker (where a CA does nothing),
// keep exactly the target the password row has today, so nobody is asked for a password after the upgrade, and a row
// written before this setting existed stays bound.
func TestPasswordTargetIsUnchangedWithoutACAAndForPlainBrokers(t *testing.T) {
	a := capem.New(t, "CA A", time.Time{})
	for name, c := range map[string]config.Config{
		"no CA, TLS":     {MQTTURL: "ssl://broker.lan:8883"},
		"no CA, plain":   {MQTTURL: "tcp://broker.lan:1883"},
		"a CA, plain":    {MQTTURL: "tcp://broker.lan:1883", MQTTCA: a},
		"a CA, no URL":   {MQTTCA: a},
		"no CA, mqtts":   {MQTTURL: "mqtts://Broker.LAN"},
		"blank CA, TLS ": {MQTTURL: "ssl://broker.lan:8883", MQTTCA: "  \n"},
	} {
		if got, want := mqttPasswordTarget(c), brokerTarget(c.MQTTURL); got != want {
			t.Errorf("%s: target %q, want exactly %q", name, got, want)
		}
	}
	if got := mqttPasswordTarget(config.Config{MQTTURL: "ssl://broker.lan:8883", MQTTCA: a}); !strings.HasPrefix(got, "ssl://broker.lan:8883|ca=") {
		t.Errorf("a TLS broker with a CA: %q", got)
	}
	// A row stored before the setting existed (its own spelling, no CA) is still bound with no CA set...
	st := newMem()
	st.rows["MQTT_URL"] = store.SystemSetting{Key: "MQTT_URL", Value: "ssl://broker.lan:8883"}
	st.rows["MQTT_PASSWORD"] = store.SystemSetting{Key: "MQTT_PASSWORD", Value: "old-pw", Secret: true, Target: "mqtts://broker.lan:8883"}
	s, _, _ := caSvc(t, st)
	if s.Snapshot().MQTTPassword != "old-pw" {
		t.Fatal("an old row lost its binding")
	}
	// ...and a CA put into the environment later withholds it until it is entered again (the mismatch path).
	cs, _, _ := caSvc(t, st, "TASMOFLEET_MQTT_CA="+a)
	if cs.Snapshot().MQTTPassword != "" {
		t.Fatal("an old row followed a new CA")
	}
	why := cs.Skipped()["MQTT_PASSWORD"]
	if !strings.Contains(why, "enter it again") || !strings.Contains(why, "with its CA certificate") || hex64.MatchString(why) {
		t.Errorf("the notice must name the CA, not its hash: %q", why)
	}
}

// Why (#856): a stored CA with TLS off does nothing, so it must not change the password target (the brief: tcp://
// brokers are untouched), and switching TLS on later then asks for the password like any change of scheme.
func TestStoredCAWithTLSOffLeavesThePasswordBound(t *testing.T) {
	a := capem.New(t, "CA A", time.Time{})
	st := newMem()
	s, _, _ := caSvc(t, st)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_URL": "tcp://broker.lan:1883", "MQTT_PASSWORD": "pw", "MQTT_CA": a}})
	if got := st.rows["MQTT_PASSWORD"].Target; got != "tcp://broker.lan:1883" {
		t.Fatalf("target %q", got)
	}
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": ""}}) // no password question: the target did not change
}

// Why (#856): the connection test must not hand the stored password to whichever server a typed, unsaved CA would
// make acceptable. It is sent for the saved CA (or none), and withheld under any other CA unless typed in the form.
func TestConnectionTestWithholdsTheStoredPasswordUnderAnUnsavedCA(t *testing.T) {
	a, b := capem.New(t, "CA A", time.Time{}), capem.New(t, "CA B", time.Time{})
	st := newMem()
	s, _, seen := caSvc(t, st)
	withBroker(t, s)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": a}, Reuse: []string{"MQTT_PASSWORD"}})
	test := func(form map[string]string, typed string) MQTTParams {
		t.Helper()
		*seen = MQTTParams{}
		s.lastTest = time.Time{}
		if _, err := s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped, Values: form, Password: typed}); err != nil {
			t.Fatal(err)
		}
		return *seen
	}
	if p := test(nil, ""); p.Password != "fake-broker-pw856" || strings.TrimSpace(p.CA) != strings.TrimSpace(a) {
		t.Fatalf("the saved CA with the stored password: %+v", p)
	}
	if p := test(map[string]string{"MQTT_CA": a + "\n"}, ""); p.Password != "fake-broker-pw856" {
		t.Fatalf("the same CA, typed again, lost the password: %+v", p)
	}
	for name, ca := range map[string]string{"another CA": b, "the CA removed": "", "both": a + b} {
		if p := test(map[string]string{"MQTT_CA": ca}, ""); p.Password != "" {
			t.Errorf("%s: the stored password was sent under an unsaved CA: %+v", name, p)
		}
	}
	if p := test(map[string]string{"MQTT_CA": b}, "typed-in-the-form"); p.Password != "typed-in-the-form" || strings.TrimSpace(p.CA) != strings.TrimSpace(b) {
		t.Errorf("a typed password is the admin's own choice: %+v", p)
	}
	// A key pasted into the test field is refused like a save, naming the field, and nothing is tried.
	*seen = MQTTParams{}
	s.lastTest = time.Time{}
	_, err := s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_CA": capem.PrivateKey(caMarker)}})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Fields["MQTT_CA"] == "" || strings.Contains(ve.Fields["MQTT_CA"], caMarker) || seen.URL != "" {
		t.Errorf("a key in the test field: %v, seen %+v", err, seen)
	}
}

// Why (#856): while the environment fixes the CA, a CA typed into the test form is not the CA of the broker and must
// not be tried (the field is locked on the page; a forged post must not get around it).
func TestConnectionTestIgnoresATypedCAWhileTheEnvironmentFixesIt(t *testing.T) {
	envCA, typed := capem.New(t, "Env CA", time.Time{}), capem.New(t, "Typed CA", time.Time{})
	st := newMem()
	s, _, seen := caSvc(t, st, "TASMOFLEET_MQTT_CA="+envCA)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_URL": "ssl://broker.lan:8883"}})
	if _, err := s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_CA": typed}}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(seen.CA) != strings.TrimSpace(envCA) {
		t.Fatalf("the test used %q", seen.CA)
	}
}

// Why (#856): fail closed. A stored CA that no longer validates is skipped, the client then runs without it, so the
// password row that was bound with that CA must not be used (its binding names a CA nobody trusts now), and the
// connection test must not send it either.
func TestInvalidStoredCAFailsClosedForTheBoundPassword(t *testing.T) {
	a := capem.New(t, "CA A", time.Time{})
	st := newMem()
	s, _, _ := caSvc(t, st)
	withBroker(t, s)
	applyOK(t, s, Request{Values: map[string]string{"MQTT_CA": a}, Reuse: []string{"MQTT_PASSWORD"}})
	st.rows["MQTT_CA"] = store.SystemSetting{Key: "MQTT_CA", Value: capem.PrivateKey(caMarker)} // an edited database row
	again, _, seen := caSvc(t, st)
	if got := again.Snapshot(); got.MQTTCA != "" || got.MQTTPassword != "" {
		t.Fatalf("the CA row was invalid but the client would run with %+v", got)
	}
	skipped := again.Skipped()
	if skipped["MQTT_CA"] == "" || strings.Contains(skipped["MQTT_CA"], caMarker) {
		t.Errorf("the skipped CA is not reported or repeats its input: %q", skipped["MQTT_CA"])
	}
	if _, err := again.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped}); err != nil {
		t.Fatal(err)
	}
	if seen.Password != "" {
		t.Errorf("the connection test sent the password bound to another CA: %+v", seen)
	}
}

// Why (#856): the audit log and the result of a save name the CA by a short hash; a bundle of up to 64 KiB in every
// audit row would bury it, and a pasted text has no business in a log. The test records the hash too.
func TestAuditAndResultNameTheCAByHashNotText(t *testing.T) {
	a := capem.New(t, "CA A", time.Time{})
	st := newMem()
	s, aud, _ := caSvc(t, st)
	res, err := s.Apply(context.Background(), Request{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_URL": "ssl://broker.lan:8883", "MQTT_CA": a}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Changes {
		if c.Key == "MQTT_CA" && (strings.Contains(c.New, "BEGIN") || !strings.HasPrefix(c.New, "sha256:") || c.Old != "") {
			t.Errorf("result change %+v", c)
		}
	}
	if d := aud.last().Detail; strings.Contains(d, "BEGIN CERTIFICATE") || !strings.Contains(d, "sha256:") {
		t.Errorf("audit detail %s", d)
	}
	s.lastTest = time.Time{}
	if _, err := s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped}); err != nil {
		t.Fatal(err)
	}
	if d := aud.last().Detail; strings.Contains(d, "BEGIN CERTIFICATE") || !strings.Contains(d, `"ca":"sha256:`) {
		t.Errorf("test audit detail %s", d)
	}
}

// Why (#856): a row bound with a CA must compare equal only under the same CA, and an old row without one only while
// there is none; the suffix is split off before the broker part is read, so an old spelling still counts.
func TestBoundTargetSplitsTheCASuffixOff(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"mqtts://Broker.LAN:8883", "ssl://broker.lan:8883"},
		{"mqtts://Broker.LAN:8883|ca=abc", "ssl://broker.lan:8883|ca=abc"},
		{"ssl://broker.lan:8883|ca=abc", "ssl://broker.lan:8883|ca=abc"},
		{"not a url|ca=abc", "not a url|ca=abc"},
	} {
		if got := boundTarget("MQTT_PASSWORD", tc.in); got != tc.want {
			t.Errorf("boundTarget(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if boundTarget("MQTT_PASSWORD", "ssl://broker.lan:8883|ca=abc") == boundTarget("MQTT_PASSWORD", "ssl://broker.lan:8883|ca=abd") ||
		boundTarget("MQTT_PASSWORD", "ssl://broker.lan:8883|ca=abc") == boundTarget("MQTT_PASSWORD", "ssl://broker.lan:8883") {
		t.Error("rows bound to different CAs compare equal")
	}
}

// Why (#856): the Broker card and the connection test say the same thing about a certificate, from one function, so
// the page never reads the wording of an error. The text names the configured host and the way on, nothing else.
func TestConnectCauseWordsTheCertificateCauses(t *testing.T) {
	url := "ssl://Mqtt.Home.Example:8883"
	cases := []struct {
		name   string
		err    error
		hasCA  bool
		inSet  bool
		starts string
		has    []string
	}{
		{"untrusted, no CA", mqttbus.ErrCertUntrusted, false, false, "The certificate of mqtt.home.example is not from a CA TasmoFleet trusts.", []string{"paste its certificate under CA certificate"}},
		{"untrusted, a CA", mqttbus.ErrCertUntrusted, true, false, "The certificate of mqtt.home.example is not from a CA TasmoFleet trusts, and not from your CA certificate.", []string{"Check that it is the CA that made"}},
		{"untrusted in the setup", mqttbus.ErrCertUntrusted, false, true, "The certificate of mqtt.home.example is not from a CA TasmoFleet trusts.", []string{"System, Settings, MQTT, CA certificate"}},
		{"wrong name", mqttbus.ErrCertName, false, false, "The certificate is not valid for mqtt.home.example.", []string{"Enter the host name the certificate was made for"}},
		{"wrong name, wrapped", errors.Join(errors.New("x"), mqttbus.ErrCertName), true, false, "The certificate is not valid for mqtt.home.example.", nil},
	}
	for _, c := range cases {
		got := ConnectCause(c.err, url, c.hasCA, c.inSet, false)
		if !strings.HasPrefix(got, c.starts) {
			t.Errorf("%s: %q", c.name, got)
		}
		// The test result has its own whole sentence for the same case (it follows "Could not connect: "), not the
		// card's sentence with a changed first letter.
		if lead, want := ConnectCause(c.err, url, c.hasCA, c.inSet, true), strings.ToLower(c.starts[:1])+c.starts[1:]; !strings.HasPrefix(lead, want) {
			t.Errorf("%s: the test wording %q, want it to start %q", c.name, lead, want)
		}
		for _, h := range c.has {
			if !strings.Contains(got, h) {
				t.Errorf("%s: %q lacks %q", c.name, got, h)
			}
		}
	}
	for _, other := range []error{nil, errors.New("no MQTT broker reachable at x"), errors.New("the broker answered but refused the credentials")} {
		if got := ConnectCause(other, url, false, false, false); got != "" {
			t.Errorf("%v: %q, want the error's own words", other, got)
		}
	}
}

// Why (#856): the test result names the certificate cause (not "unreachable"), in the lower case the page's
// "Could not connect: " lead needs, and the audit row says it failed.
func TestConnectionTestNamesTheCertificateCause(t *testing.T) {
	st := newMem()
	cfg, _ := loadCfg(baseEnv())
	aud := &memAudit{}
	cause := mqttbus.ErrCertUntrusted
	s, err := New(context.Background(), Options{Base: cfg, Store: st, Audit: aud, Now: func() time.Time { return time.Unix(5000, 0) },
		TestMQTT: func(context.Context, MQTTParams) error { return cause }})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_URL": "ssl://mqtt.home.example:8883"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "failed: the certificate of mqtt.home.example is not from a CA TasmoFleet trusts."; !strings.HasPrefix(msg, want) {
		t.Fatalf("msg %q", msg)
	}
	s.lastTest = time.Time{}
	cause = errors.New("no MQTT broker reachable at mqtt.home.example:8883")
	if msg, _ = s.TestMQTT(context.Background(), TestRequest{Actor: "a", StepUp: stepped, Values: map[string]string{"MQTT_URL": "ssl://mqtt.home.example:8883"}}); msg != "failed: no MQTT broker reachable at mqtt.home.example:8883" {
		t.Fatalf("another cause keeps its words: %q", msg)
	}
}
