package mqttbus

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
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

var errPrivateKey = errors.New("the CA bundle holds a private key; paste only the CA certificate (BEGIN CERTIFICATE)")

// CAPool returns the system pool plus every certificate of the PEM bundle. It fails when the text holds no
// certificate, when it holds a private key anywhere in the text (a pasted key must never be accepted or kept, even one
// that pem.Decode cannot frame: no END line, a mismatched END line, lower case), when it holds another kind of block,
// when a PEM block is incomplete, or when a certificate cannot be parsed. The errors never repeat the input. On a host without a system pool
// (a minimal container image) the bundle alone forms the pool: the user's own CA is all a private broker needs.
func CAPool(pemText string) (*x509.CertPool, error) {
	// pem.Decode silently skips a block it cannot frame, so the loop below would never see a truncated or mislabelled
	// key; refuse the whole text on the marker alone.
	if strings.Contains(strings.ToUpper(pemText), "PRIVATE KEY") {
		return nil, errPrivateKey
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	added := 0
	rest := []byte(pemText)
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if strings.Contains(blk.Type, "PRIVATE KEY") {
			return nil, errPrivateKey
		}
		if blk.Type != "CERTIFICATE" {
			return nil, errors.New("the CA bundle may only hold certificates (BEGIN CERTIFICATE blocks)")
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, errors.New("a certificate in the CA bundle cannot be read")
		}
		pool.AddCert(cert)
		added++
	}
	// A block pem.Decode could not frame (no END line) is skipped without a trace; a BEGIN line without a decoded
	// block means a cut-off certificate, which would otherwise surface later as ErrCertUntrusted.
	if strings.Count(pemText, "-----BEGIN") != added {
		return nil, errors.New("the CA bundle holds an incomplete PEM block")
	}
	if added == 0 {
		return nil, errors.New("the CA bundle holds no certificate (BEGIN CERTIFICATE)")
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
