package web

import (
	"crypto/x509"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The words of the MQTT CA setting (#856), one place for the Broker card, its test and the keep option.
const (
	caKeepBroker = "Broker changed: keep the stored password for the new broker"
	caKeepCA     = "CA changed: keep the stored password for the new CA"
	caKeepReason = "Only if you trust this CA: any server with a certificate from it for {host} would get the password."
	caHelp       = "For a broker with your own CA: paste its certificate, never its key."
	caInfo       = "Only needed when the broker’s certificate comes from your own CA. Paste that CA’s certificate (BEGIN CERTIFICATE), never its key. Public CAs are always trusted."
	caListLabel  = "Certificates in this field"
	caNameMax    = 64
)

// caCert is one certificate of the CA field as the page lists it: its name and when it expires.
type caCert struct {
	Name     string
	Lead     string // "valid until" or "expired on"
	NotAfter time.Time
}

// caCertsOf lists the certificates of a CA text in bundle order, for the line under the field and the locked row. It is
// the text the field shows, so an unsaved but valid bundle is listed too. Text that is no bundle lists nothing: the
// field's error says why. The names are the admin's own input, never text a broker sent.
func caCertsOf(text string, now time.Time) []caCert {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	certs, err := config.CABundle(text)
	if err != nil {
		return nil
	}
	out := make([]caCert, 0, len(certs))
	for _, c := range certs {
		lead := "valid until"
		if !c.NotAfter.After(now) {
			lead = "expired on"
		}
		out = append(out, caCert{Name: caName(c), Lead: lead, NotAfter: c.NotAfter})
	}
	return out
}

// caName is the certificate's common name, or its whole subject when it has none, cut to caNameMax characters.
func caName(c *x509.Certificate) string {
	name := c.Subject.CommonName
	if name == "" {
		name = c.Subject.String()
	}
	if name == "" {
		name = "(no name)"
	}
	if utf8.RuneCountInString(name) > caNameMax {
		name = string([]rune(name)[:caNameMax-1]) + "…"
	}
	return name
}

// sysCAWords is the CA text in a table of container settings, where 20 lines of base64 say nothing: how many
// certificates it holds.
func sysCAWords(text string) string {
	certs, err := config.CABundle(text)
	if err != nil {
		return "set"
	}
	if len(certs) == 1 {
		return "1 certificate"
	}
	return strconv.Itoa(len(certs)) + " certificates"
}

// brokerCause words why the live MQTT client is not connected, for the Broker card, when the cause is a certificate
// one (sysconfig.ConnectCause): the card names those two and says nothing for any other failure (the status bar
// already shows a disconnected broker). Empty while the client is connected, before a first failed attempt and while
// MQTT is off, and when the page has no source for it.
func (h *handler) brokerCause(brokerURL, ca string) string {
	if h.d.MQTTConnectError == nil {
		return ""
	}
	err := h.d.MQTTConnectError()
	if err == nil {
		return ""
	}
	return sysconfig.ConnectCause(err, brokerURL, strings.TrimSpace(ca) != "", false, false)
}

// sysCertsID is the id of the list of certificates under a CA field.
func sysCertsID(key string) string { return "certs-" + key }

// sysCADescribe points the CA text at its message: the error alone when it was refused (the list describes what is
// shown, and nothing is shown back), else the list of its certificates and the help.
func sysCADescribe(row sysRow, hasCerts bool) templ.Attributes {
	if row.Err != "" {
		return templ.Attributes{"aria-invalid": "true", "aria-describedby": ui.SettingErrID(row.Key), "autofocus": row.Focus}
	}
	ids := ui.SettingHelpID(row.Key)
	if hasCerts {
		ids = sysCertsID(row.Key) + " " + ids
	}
	return templ.Attributes{"aria-describedby": ids}
}

// verbatimShowable reports whether a posted Verbatim text (the CA bundle, the only one) may be drawn back into its
// textarea: blank, or text config.CABundle accepts. Anything else (a private key, a cut-off certificate) is never
// shown back, whichever field refused the form.
func verbatimShowable(text string) bool {
	if strings.TrimSpace(text) == "" {
		return true
	}
	_, err := config.CABundle(text)
	return err == nil
}
