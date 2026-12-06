package sysconfig

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
)

// Whole sentences of the certificate causes, one per case and place, with %s for the configured broker host. The card
// (the live client's last error) and the connection test (after "Could not connect: ") each have their own wording so
// no sentence is built from pieces or changes case. Nothing here names the certificate's subject, issuer or names (what
// the server sent is not for the page to relay).
const (
	causeNameCard         = "The certificate is not valid for %s. Enter the host name the certificate was made for, or have one made for this name."
	causeNameTest         = "the certificate is not valid for %s. Enter the host name the certificate was made for, or have one made for this name."
	causeUntrustCard      = "The certificate of %s is not from a CA TasmoFleet trusts. If the broker uses your own CA, paste its certificate under CA certificate."
	causeUntrustTest      = "the certificate of %s is not from a CA TasmoFleet trusts. If the broker uses your own CA, paste its certificate under CA certificate."
	causeUntrustCACard    = "The certificate of %s is not from a CA TasmoFleet trusts, and not from your CA certificate. Check that it is the CA that made the broker's certificate."
	causeUntrustCATest    = "the certificate of %s is not from a CA TasmoFleet trusts, and not from your CA certificate. Check that it is the CA that made the broker's certificate."
	causeUntrustSetupCard = "The certificate of %s is not from a CA TasmoFleet trusts. If the broker uses your own CA, add its certificate under System, Settings, MQTT, CA certificate once the setup is done."
	causeUntrustSetupTest = "the certificate of %s is not from a CA TasmoFleet trusts. If the broker uses your own CA, add its certificate under System, Settings, MQTT, CA certificate once the setup is done."
)

// ConnectCause words why a TLS broker cannot be reached when the cause is the certificate: not from a CA TasmoFleet
// trusts (mqttbus.ErrCertUntrusted), or not valid for the broker host (mqttbus.ErrCertName). The Broker card (the live
// client's last error, test false) and the connection test (its result after "Could not connect: ", test true) both
// call it, so the page says the same thing in both and no code reads the wording of an error. It returns "" for every
// other error: those keep their own words. hasCA says a CA certificate is set, so the first cause points at it instead
// of asking for one; inSetup says the setup wizard asks, which has no CA field, so the text names where it is.
func ConnectCause(err error, brokerURL string, hasCA, inSetup, test bool) string {
	host := "the broker"
	if b, perr := config.ParseBrokerURL(brokerURL); perr == nil && b.Host != "" {
		host = strings.ToLower(b.Host)
	}
	pick := func(card, forTest string) string {
		if test {
			return fmt.Sprintf(forTest, host)
		}
		return fmt.Sprintf(card, host)
	}
	switch {
	case errors.Is(err, mqttbus.ErrCertName):
		return pick(causeNameCard, causeNameTest)
	case errors.Is(err, mqttbus.ErrCertUntrusted):
		switch {
		case hasCA:
			return pick(causeUntrustCACard, causeUntrustCATest)
		case inSetup:
			return pick(causeUntrustSetupCard, causeUntrustSetupTest)
		}
		return pick(causeUntrustCard, causeUntrustTest)
	}
	return ""
}
