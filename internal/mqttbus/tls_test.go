package mqttbus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pahopackets "github.com/eclipse/paho.mqtt.golang/packets"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
)

// testPKI is a throw-away CA and the server certificates it signs, all in memory.
type testPKI struct {
	caPEM   string
	caCert  *x509.Certificate
	caKey   *ecdsa.PrivateKey
	serial  int64
	rightIP tls.Certificate // valid for 127.0.0.1
	otherNm tls.Certificate // valid for other.test only
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "tasmofleet test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p := &testPKI{caCert: ca, caKey: key, serial: 1, caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
	p.rightIP = p.leaf(t, func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")} })
	p.otherNm = p.leaf(t, func(c *x509.Certificate) { c.DNSNames = []string{"other.test"} })
	return p
}

func (p *testPKI) leaf(t *testing.T, name func(*x509.Certificate)) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p.serial++
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(p.serial),
		Subject:      pkix.Name{CommonName: "broker"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	name(tmpl)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tlsBroker is an embedded broker that speaks TLS on a loopback port and serves whatever cert() returns.
type tlsBroker struct {
	srv  *mqtt.Server
	addr string
}

func newTLSBroker(t *testing.T, cert func() *tls.Certificate) *tlsBroker {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	srv := mqtt.New(&mqtt.Options{InlineClient: true})
	if err := srv.AddHook(new(auth.AllowHook), nil); err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert(), nil },
	}
	if err := srv.AddListener(listeners.NewTCP(listeners.Config{ID: "tls", Address: addr, TLSConfig: cfg})); err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}
	b := &tlsBroker{srv: srv, addr: addr}
	t.Cleanup(func() { _ = srv.Close() }) // runs after the bus cleanup registered later
	return b
}

func (b *tlsBroker) url() string { return "ssl://" + b.addr }

func fixedCert(c tls.Certificate) func() *tls.Certificate {
	return func() *tls.Certificate { return &c }
}

// startBus connects a bus to the broker and makes sure it is disconnected before the broker is closed.
func startBus(t *testing.T, o Options) Bus {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	bs, err := Connect(ctx, o)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		// Connect disconnects asynchronously; closing the broker earlier can hang it (see testBroker.stop).
		waitForWithin(t, "bus to disconnect", 10*time.Second, func() bool { return !bs.(*bus).client.IsConnectionOpen() })
	})
	return bs
}

// Why: a homelab broker with a private CA must be reachable once the operator adds that CA, by the connection test
// and by the live client alike. Trust is widened by the bundle only; the host name is still checked.
func TestCACertsTrustAPrivateBrokerOnProbeAndLiveClient(t *testing.T) {
	p := newTestPKI(t)
	b := newTLSBroker(t, fixedCert(p.rightIP))
	o := Options{BrokerURL: b.url(), CACerts: p.caPEM, AllowAddr: anyAddr}
	if err := Probe(t.Context(), o); err != nil {
		t.Fatalf("probe with the CA: %v", err)
	}
	bs := startBus(t, o)
	waitFor(t, "connection with the CA", bs.Connected)
	if err := bs.(ConnectErrorer).LastConnectError(); err != nil {
		t.Fatalf("LastConnectError after a good connect = %v", err)
	}
}

// Why: without the bundle the broker's certificate is not trusted. The operator must be told that cause (not "no
// broker reachable"), on the test and on the status of the live client, and nothing may connect.
func TestPrivateCAIsRefusedWithoutBundleAndTheCauseIsNamed(t *testing.T) {
	p := newTestPKI(t)
	b := newTLSBroker(t, fixedCert(p.rightIP))
	o := Options{BrokerURL: b.url(), Username: "u", Password: "fake-ca-pw", AllowAddr: anyAddr}
	err := Probe(t.Context(), o)
	if !errors.Is(err, ErrCertUntrusted) {
		t.Fatalf("probe without the CA = %v, want ErrCertUntrusted", err)
	}
	bs := startBus(t, o)
	ce := bs.(ConnectErrorer)
	waitFor(t, "the connect error", func() bool { return ce.LastConnectError() != nil })
	got := ce.LastConnectError()
	if !errors.Is(got, ErrCertUntrusted) {
		t.Fatalf("LastConnectError = %v, want ErrCertUntrusted", got)
	}
	if strings.Contains(got.Error(), "fake-ca-pw") || strings.Contains(got.Error(), "u@") {
		t.Fatalf("credentials in the error: %v", got)
	}
	if bs.Connected() {
		t.Fatal("a broker with an untrusted certificate must not be connected")
	}
}

// Why: a certificate from a trusted CA for another name is a different mistake (wrong broker or wrong host name) and
// must be told apart; the CA bundle must not switch host name verification off.
func TestCertForAnotherNameIsNamedOnProbeAndLiveClient(t *testing.T) {
	p := newTestPKI(t)
	b := newTLSBroker(t, fixedCert(p.otherNm))
	o := Options{BrokerURL: b.url(), CACerts: p.caPEM, AllowAddr: anyAddr}
	err := Probe(t.Context(), o)
	if !errors.Is(err, ErrCertName) || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("probe = %v, want ErrCertName naming the host", err)
	}
	if errors.Is(err, ErrCertUntrusted) {
		t.Fatal("a name mismatch is not an untrusted CA")
	}
	bs := startBus(t, o)
	ce := bs.(ConnectErrorer)
	waitFor(t, "the connect error", func() bool { return ce.LastConnectError() != nil })
	if got := ce.LastConnectError(); !errors.Is(got, ErrCertName) {
		t.Fatalf("LastConnectError = %v, want ErrCertName", got)
	}
	if bs.Connected() {
		t.Fatal("a certificate for another name must not be connected")
	}
}

// Why: the error state must end. After the operator fixes the broker's certificate the reconnect succeeds and the
// settings page must stop showing the old cause.
func TestConnectErrorEndsWithTheNextSuccessfulConnect(t *testing.T) {
	p := newTestPKI(t)
	var fixed atomic.Bool
	b := newTLSBroker(t, func() *tls.Certificate {
		if fixed.Load() {
			return &p.rightIP
		}
		return &p.otherNm
	})
	bs := startBus(t, Options{BrokerURL: b.url(), CACerts: p.caPEM, AllowAddr: anyAddr})
	ce := bs.(ConnectErrorer)
	waitFor(t, "the connect error", func() bool { return errors.Is(ce.LastConnectError(), ErrCertName) })
	fixed.Store(true)
	waitForWithin(t, "the retry to connect", 15*time.Second, bs.Connected)
	waitFor(t, "the error to clear", func() bool { return ce.LastConnectError() == nil })
}

// Why: a bad bundle must never be applied silently; Connect and Probe refuse it like a bad URL, and the error does not
// repeat what was pasted (a private key must not reach a log or the page).
func TestCAPoolRefusesWhatIsNotACertificate(t *testing.T) {
	p := newTestPKI(t)
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("SECRET-MARKER")}))
	ecKey := string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: []byte("SECRET-MARKER")}))
	rsaKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRET-MARKER")}))
	trusted := string(pem.EncodeToMemory(&pem.Block{Type: "TRUSTED CERTIFICATE", Bytes: p.caCert.Raw}))
	broken := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("SECRET-MARKER")}))
	for name, in := range map[string]string{
		"empty":            "",
		"garbage":          "SECRET-MARKER not a pem",
		"key only":         key,
		"ec key only":      ecKey,
		"rsa key only":     rsaKey,
		"cert and key":     p.caPEM + key,
		"key and cert":     ecKey + p.caPEM,
		"trusted cert":     trusted,
		"broken cert":      broken,
		"good then broken": p.caPEM + broken,
		// pem.Decode skips these without an error: only the marker check refuses them.
		"cert and key without END":       p.caPEM + "-----BEGIN PRIVATE KEY-----\nSECRET-MARKER\n",
		"cert and key mismatched END":    p.caPEM + "-----BEGIN PRIVATE KEY-----\nSECRET-MARKER\n-----END EC PRIVATE KEY-----\n",
		"key without END before cert":    "-----BEGIN EC PRIVATE KEY-----\nSECRET-MARKER\n" + p.caPEM,
		"cert and lower case key":        p.caPEM + "-----begin private key-----\nSECRET-MARKER\n-----end private key-----\n",
		"cert and truncated second cert": p.caPEM + strings.TrimSuffix(p.caPEM, "-----END CERTIFICATE-----\n"),
	} {
		pool, err := CAPool(in)
		if err == nil || pool != nil {
			t.Errorf("%s: CAPool = %v, %v; want an error", name, pool, err)
			continue
		}
		if strings.Contains(err.Error(), "SECRET-MARKER") {
			t.Errorf("%s: the error repeats the input: %v", name, err)
		}
		if name == "empty" {
			continue // an empty bundle is valid for Connect and Probe: the system pool only
		}
		if _, cerr := Connect(t.Context(), Options{BrokerURL: "ssl://127.0.0.1:1", CACerts: in}); cerr == nil {
			t.Errorf("%s: Connect accepted the bundle", name)
		}
		if perr := Probe(t.Context(), Options{BrokerURL: "ssl://127.0.0.1:1", CACerts: in, AllowAddr: anyAddr}); perr == nil {
			t.Errorf("%s: Probe accepted the bundle", name)
		}
	}
}

// Why: the bundle adds to the system pool, it does not replace it; a broker with a public certificate must keep
// working for an operator who pasted a private CA for another broker.
func TestCAPoolAddsToTheSystemPool(t *testing.T) {
	p := newTestPKI(t)
	got, err := CAPool("a comment line\n" + p.caPEM + "\n")
	if err != nil {
		t.Fatal(err)
	}
	want, serr := x509.SystemCertPool()
	if serr != nil || want == nil {
		want = x509.NewCertPool()
	}
	want.AddCert(p.caCert)
	if !got.Equal(want) {
		t.Fatal("CAPool is not the system pool plus the bundle")
	}
	if pool, err := caPoolFor("  \n"); pool != nil || err != nil {
		t.Fatalf("an empty bundle must mean the system pool (nil), got %v, %v", pool, err)
	}
}

// Why: the live client used to set no TLS config at all, so paho behind all_proxy (which does not derive the server
// name from the URL) verified nothing useful and failed every handshake. Both clients now get the same explicit rule.
func TestLiveClientSetsTheTLSRule(t *testing.T) {
	p := newTestPKI(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bs, err := Connect(ctx, Options{BrokerURL: "ssl://localhost:1", CACerts: p.caPEM})
	if err != nil {
		t.Fatal(err)
	}
	or := bs.(*bus).client.OptionsReader()
	cfg := or.TLSConfig()
	if cfg == nil {
		t.Fatal("the live client has no TLS config")
	}
	if cfg.ServerName != "localhost" {
		t.Fatalf("ServerName = %q", cfg.ServerName)
	}
	if cfg.MinVersion != tls.VersionTLS12 || cfg.InsecureSkipVerify {
		t.Fatalf("MinVersion %x, InsecureSkipVerify %v", cfg.MinVersion, cfg.InsecureSkipVerify)
	}
	if cfg.RootCAs == nil {
		t.Fatal("the bundle is not in the pool")
	}
}

// Why: the answers shown to the operator must come from the type of the x509 error, which paho keeps wrapped with %w,
// not from Go's wording; credential refusals and everything else keep their coarse answers.
func TestClassifyProbeErrorByType(t *testing.T) {
	wrap := func(inner error) error {
		return fmt.Errorf("%w : %w", pahopackets.ConnErrors[pahopackets.ErrNetworkError], &tls.CertificateVerificationError{Err: inner})
	}
	if err := classifyProbeError("h:1", wrap(x509.UnknownAuthorityError{})); !errors.Is(err, ErrCertUntrusted) {
		t.Errorf("unknown authority = %v", err)
	}
	err := classifyProbeError("h:1", wrap(x509.HostnameError{Host: "h"}))
	if !errors.Is(err, ErrCertName) || err.Error() != "the broker's certificate is not valid for h" {
		t.Errorf("hostname = %v", err)
	}
	if err := classifyProbeError("h:1", errors.New("not Authorized")); err.Error() != "the broker answered but refused the credentials" {
		t.Errorf("credentials = %v", err)
	}
	if err := classifyProbeError("h:1", wrap(x509.CertificateInvalidError{Reason: x509.Expired})); err.Error() != "no MQTT broker reachable at h:1" {
		t.Errorf("other = %v", err)
	}
}

type errBus struct {
	Bus
	err error
}

func (e errBus) LastConnectError() error { return e.err }

// Why: the settings page reads the cause through the switch the app holds, not through the bus it built.
func TestSwitchForwardsLastConnectError(t *testing.T) {
	s := NewSwitch()
	if s.LastConnectError() != nil {
		t.Fatal("a disabled switch has no connect error")
	}
	s.Replace(errBus{err: ErrCertUntrusted}, nil)
	if !errors.Is(s.LastConnectError(), ErrCertUntrusted) {
		t.Fatalf("got %v", s.LastConnectError())
	}
	s.Replace(struct{ Bus }{}, nil) // a connection that cannot tell
	if s.LastConnectError() != nil {
		t.Fatal("a connection without the accessor has no connect error")
	}
	s.Replace(nil, nil)
	if s.LastConnectError() != nil {
		t.Fatal("a disabled switch has no connect error")
	}
}
