package mqttbus

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"strings"

	"github.com/hellwand/tasmofleet/internal/config"
)

// ErrCertUntrusted is what the connection test and the live client report when the broker's certificate does not
// chain to a CA this process trusts (the system pool plus Options.CACerts). Match it with errors.Is.
var ErrCertUntrusted = errors.New("the broker's certificate does not chain to a trusted CA")

// ErrCertName is reported when the certificate chains to a trusted CA but is not valid for the broker host. The
// error that carries it names the host; match with errors.Is(err, ErrCertName).
var ErrCertName = errors.New("the broker's certificate is not valid for the broker host")

// certNameError is ErrCertName with the host the certificate was checked against.
type certNameError struct{ host string }

func (e *certNameError) Error() string { return "the broker's certificate is not valid for " + e.host }

func (e *certNameError) Is(target error) bool { return target == ErrCertName }

// CAPool returns the system pool plus every certificate of the PEM bundle. What a bundle may hold is decided by
// config.CABundle, the same reader the MQTT_CA setting is validated with, so the page cannot accept text the client
// refuses: no certificate, a private key anywhere, another kind of block, a cut-off or unreadable certificate, or text
// over 64 KiB. The errors never repeat the input. On a host without a system pool (a minimal container image) the
// bundle alone forms the pool: the user's own CA is all a private broker needs.
func CAPool(pemText string) (*x509.CertPool, error) {
	certs, err := config.CABundle(pemText)
	if err != nil {
		return nil, err
	}
	pool, serr := x509.SystemCertPool()
	if serr != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	for _, c := range certs {
		pool.AddCert(c)
	}
	return pool, nil
}

// brokerTLS is the one TLS rule of the live client and the connection test: the certificate is verified against
// pool (nil: the system pool) and against host, set explicitly because paho derives the server name from the URL
// only on its direct dial path, not behind all_proxy. Verification is never switched off.
func brokerTLS(host string, pool *x509.CertPool) *tls.Config {
	return &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12}
}

// caPoolFor is CAPool for an optional bundle: empty means the system pool only (nil).
func caPoolFor(pemText string) (*x509.CertPool, error) {
	if strings.TrimSpace(pemText) == "" {
		return nil, nil
	}
	return CAPool(pemText)
}

// ConnectErrorer is a Bus that knows why its last connection attempt failed.
type ConnectErrorer interface {
	// LastConnectError is the classified reason of the latest failed connection attempt (ErrCertUntrusted, ErrCertName,
	// the credential refusal or "no MQTT broker reachable"); nil after a successful connect and before the first attempt
	// failed. It never carries the user name or password.
	LastConnectError() error
}
