package config

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"strings"
)

// MaxCABundle is the longest MQTT_CA text accepted (bytes). A bundle of a few certificates is a few KiB; the limit
// keeps a pasted file of the wrong kind out of the database and the page.
const MaxCABundle = 64 << 10

// The reasons CABundle gives. They are shown next to the MQTT_CA field and in the start-up error, never repeat any
// part of the text, and use the wording the settings page was designed with (lower case, no full stop).
var (
	errCAKey        = errors.New("the text holds a private key. Paste only the CA certificate, never its key")
	errCAIncomplete = errors.New("a certificate is cut off (a BEGIN line without its END line). Copy the whole certificate again")
	errCANone       = errors.New("no certificate found. Paste the text from -----BEGIN CERTIFICATE----- to -----END CERTIFICATE-----")
	errCAOtherBlock = errors.New("only certificates (BEGIN CERTIFICATE) can go here")
	errCAUnreadable = errors.New("a certificate cannot be read. Copy it again from the original file")
	errCATooLong    = errors.New("the text is longer than 64 KiB")
)

// CABundle is the one reader of MQTT_CA: the certificates of a PEM bundle, in order. It refuses text with no
// certificate, text that holds a private key anywhere (even one pem.Decode cannot frame: no END line, a mismatched END
// line, lower case: a pasted key must never be accepted or kept), another kind of block, a block that is cut off, a
// certificate that cannot be parsed, and text over MaxCABundle bytes. Text before, between and after the blocks is
// ignored. The errors never repeat the input. The settings validation and the TLS client (mqttbus.CAPool) both call
// it, so what the page accepts is exactly what the client can use. The caller decides what an empty text means.
func CABundle(text string) ([]*x509.Certificate, error) {
	if len(text) > MaxCABundle {
		return nil, errCATooLong
	}
	// pem.Decode silently skips a block it cannot frame, so the loop below would never see a truncated or mislabelled
	// key; refuse the whole text on the marker alone.
	if strings.Contains(strings.ToUpper(text), "PRIVATE KEY") {
		return nil, errCAKey
	}
	var certs []*x509.Certificate
	rest := []byte(text)
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			return nil, errCAOtherBlock
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return nil, errCAUnreadable
		}
		certs = append(certs, cert)
	}
	// A block pem.Decode could not frame (no END line) is skipped without a trace; a BEGIN line without a decoded
	// block means a cut-off certificate, which would otherwise surface later as an untrusted broker.
	if strings.Count(text, "-----BEGIN") != len(certs) {
		return nil, errCAIncomplete
	}
	if len(certs) == 0 {
		return nil, errCANone
	}
	return certs, nil
}

// NormalizeCA is the form MQTT_CA is stored and compared in: line ends are LF and the ends of the text are trimmed.
// Inside the text nothing changes, so a bundle round-trips as typed.
func NormalizeCA(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

// CAFingerprint is a short stable name for the trust anchors in text: the SHA-256 of the DER of its certificates in
// order, in hex. A comment or blank line inside the bundle does not change it, so it binds a secret to what is
// trusted, not to how it was typed. "" for an empty or invalid text.
func CAFingerprint(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	certs, err := CABundle(text)
	if err != nil {
		return ""
	}
	h := sha256.New()
	for _, c := range certs {
		h.Write(c.Raw)
	}
	return hex.EncodeToString(h.Sum(nil))
}
