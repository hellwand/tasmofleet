package sysconfig

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
)

// ConnectCause words why a TLS broker cannot be reached when the cause is the certificate: not from a CA TasmoFleet
// trusts (mqttbus.ErrCertUntrusted), or not valid for the broker host (mqttbus.ErrCertName). The Broker card (the live
// client's last error) and the connection test (its result) both call it, so the page says the same thing in both and
// no code reads the wording of an error. It returns "" for every other error: those keep their own words. The text
// names only the configured broker host and what to do, never the certificate's subject, issuer or names (what the
// server sent is not for the page to relay). hasCA says a CA certificate is set, so the first cause points at it instead
// of asking for one; inSetup says the setup wizard asks, which has no CA field, so the text names where it is.
func ConnectCause(err error, brokerURL string, hasCA, inSetup bool) string {
	host := "the broker"
	if b, perr := config.ParseBrokerURL(brokerURL); perr == nil && b.Host != "" {
		host = strings.ToLower(b.Host)
	}
	switch {
	case errors.Is(err, mqttbus.ErrCertName):
		if host == "the broker" {
			return "The certificate is not valid for the broker host. Enter the host name the certificate was made for, or have one made for this name."
		}
		return "The certificate is not valid for " + host + ". Enter the host name the certificate was made for, or have one made for this name."
	case errors.Is(err, mqttbus.ErrCertUntrusted):
		head := "The certificate of " + host + " is not from a CA TasmoFleet trusts"
		switch {
		case hasCA:
			return head + ", and not from your CA certificate. Check that it is the CA that made the broker's certificate."
		case inSetup:
			return head + ". If the broker uses your own CA, add its certificate under System, Settings, MQTT, CA certificate once the setup is done."
		}
		return head + ". If the broker uses your own CA, paste its certificate under CA certificate."
	}
	return ""
}

// lowerFirst makes the first letter lower case: a cause reads after "Could not connect: " in the test result.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}
