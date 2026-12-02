package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/hellwand/tasmofleet/internal/cmdpolicy"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/netaddr"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// The MAC check of a write over HTTP (#1395). A write over MQTT goes to the device's topic, which the topic checks
// guard (#852); a write over HTTP goes to whatever host holds the stored address now: a DHCP lease handed on, any host
// on the network. Before such a write leaves, the host at the address must show with its Status 5 that it is the
// stored device. Without that proof the write is refused and nothing of it is sent.

// WithOTAEngine marks the calls made with ctx as the firmware update engine's own writes (OtaUrl and Upgrade 1, set by
// the app's wrapper of the engine's device access). They carry no MAC check over HTTP: the engine checks the device's
// family and variant itself and fwselect.Guard runs right before them (CLAUDE.md safety rule 1), and during the ESP8266
// two-step update the device runs minimal firmware, which cannot report its MAC. Unproven, they go without the stored
// web credentials first, with them only after a 401 from the host at the address (sendBareFirst). Nothing a person
// types may carry the mark.
func WithOTAEngine(ctx context.Context) context.Context {
	return context.WithValue(ctx, keyOTAEngine, true)
}

func otaEngine(ctx context.Context) bool { v, _ := ctx.Value(keyOTAEngine).(bool); return v }

// WithoutCredentials marks a call sent on purpose without the device's stored web user and password, before they are
// sent (#1409, #1438): the host at the address gets them only after it asked for a password. A 401 to such a call
// says nothing about the stored password, so the router's memory does not record it as a refused password. It only
// counts for a target that carries no credentials; any other outcome is recorded as for every call.
func WithoutCredentials(ctx context.Context) context.Context {
	return context.WithValue(ctx, keyNoCreds, true)
}

func credentialFree(ctx context.Context, t tasmota.Target) bool {
	v, _ := ctx.Value(keyNoCreds).(bool)
	return v && !t.HasCredentials()
}

// Firmware variants that answer Status 5 with Unknown: the ESP8266 minimal firmware and the ESP32 safeboot image.
// The same pair as policy.LimitedFirmware (policy imports this package, so it cannot be asked from here; a test of
// this package keeps the two equal).
const (
	variantMinimal  = "minimal"
	variantSafeboot = "safeboot"
)

func limitedFirmware(variant string) bool {
	return variant == variantMinimal || variant == variantSafeboot
}

// recoveryCommands is the whole command table of the minimal and safeboot firmware (docs/research/
// tasmota-minimal-and-ota.md): what such a device can be sent at all.
var recoveryCommands = []string{"restart", "otaurl", "upgrade", "upload", "seriallog"}

// recoveryOnly reports a command that is exactly one command of the recovery table, read by the shared command parser
// (cmdpolicy, the reading classifyCommand uses; P7): a line cmdpolicy rejects (a newline, a tab, a look-alike or encoded
// separator, a malformed name) is not one, and neither is a Backlog, whatever it holds, nor a name that only starts
// with Backlog ("backlog2restart 1").
func recoveryOnly(cmnd string) bool {
	v, err := cmdpolicy.Classify(cmnd)
	if err != nil {
		return false
	}
	n, ok := cmdpolicy.ResolveName(v.Name)
	return ok && slices.Contains(recoveryCommands, n.Base)
}

// WriteRefusedError is a write over HTTP that was not sent because the host at the device's address could not be
// shown to be the device (#1395). Nothing of the write left. It is not tasmota.NotSent: MQTT was not chosen for this
// write (or the call is pinned to HTTP), so it is not sent over MQTT instead either. Its text names the device and its
// stored address, never a credential and never what the host at the address reported.
type WriteRefusedError struct{ why string }

func (e *WriteRefusedError) Error() string { return "not sent: " + e.why }

// UserReason is the sentence for the browser, starting with a capital.
func (e *WriteRefusedError) UserReason() string { return "Not sent: " + e.why }

func refuseWrite(d model.Device, why string) error {
	name := d.Name
	if name == "" {
		name = "the stored device"
	}
	return &WriteRefusedError{why: fmt.Sprintf("the device at %s could not be shown to be %s (%s)",
		netaddr.Display(d.Address, d.Port, "http"), name, why)}
}

// proveHTTPWrite runs right before a write leaves over HTTP to t. It reads the device fresh and asks the host at the
// address for its MAC: without the stored credentials first, with them only after a 401 from that host. The write may
// go when the answer is one of the stored MACs. Two kinds of write go without that proof: the update engine's own
// (WithOTAEngine) and, to a device on minimal or safeboot firmware, which cannot give it, one recovery command. For
// those unproven is true: nothing showed that the host at the address is the device, so the caller sends the write
// without the stored web credentials first (sendBareFirst) and a host that asks for no password never receives them.
// Every other case refuses (*WriteRefusedError) or returns the error of the question (nothing of the write was sent
// either way).
func (r *Router) proveHTTPWrite(ctx context.Context, t tasmota.Target, cmnd string) (unproven bool, err error) {
	if otaEngine(ctx) {
		return true, nil
	}
	d, err := r.o.Devices.GetDevice(ctx, t.DeviceID())
	if err != nil {
		return false, err
	}
	if limitedFirmware(d.Identity.Variant) {
		if recoveryOnly(cmnd) {
			return true, nil
		}
		return false, refuseWrite(d, "it runs "+d.Identity.Variant+" firmware, which cannot report its MAC address; only Restart, OtaUrl, Upgrade, Upload and SerialLog are sent to it, one command at a time")
	}
	if !hasAnyMAC(d) {
		return false, refuseWrite(d, "no MAC address is stored for it; Refresh identity on its page stores it")
	}
	bare, ok := bareTarget(t, d)
	if !ok {
		return false, refuseWrite(d, "its address or web login changed while the command was prepared; try again")
	}
	mac, err := r.askMAC(ctx, bare, t)
	switch {
	case errors.Is(err, tasmota.ErrBadResponse), errors.Is(err, tasmota.ErrUnknownCommand):
		return false, refuseWrite(d, "it did not report a MAC address; if it now runs minimal or safeboot firmware, a firmware update reaches it")
	case err != nil:
		return false, err
	case !deviceHasMAC(d, mac):
		return false, refuseWrite(d, "it reports another MAC address; if the address now belongs to another device, correct it on the Edit page; if the device was replaced, use Replace device")
	}
	return false, nil
}

// askMAC asks the host at bare's address for its MAC (Status 5, normalised): with bare first, and with full only after
// that host answered 401. bare is full without the credentials (bareTarget); both carry the device ID, so the memory
// learns what HTTP showed, except the 401 to the credential-free question (WithoutCredentials).
func (r *Router) askMAC(ctx context.Context, bare, full tasmota.Target) (string, error) {
	ctx = context.WithValue(ctx, keyMACCheck, true) // names the question for the router's tests (fakeHTTP)
	// Nothing stored to withhold: a 401 is a password the inventory lacks, recorded as such.
	if full == bare {
		raw, err := r.http.Command(ctx, full, "Status 5")
		if err != nil {
			return "", err
		}
		return macOf(raw)
	}
	raw, err := r.http.Command(WithoutCredentials(ctx), bare, "Status 5")
	if errors.Is(err, tasmota.ErrAuth) {
		raw, err = r.http.Command(ctx, full, "Status 5")
	}
	if err != nil {
		return "", err
	}
	return macOf(raw)
}

// sendBareFirst sends cmnd to t the way askMAC asks: without the stored credentials first, with them only after a 401
// from the host at the address (#1438; the unproven writes of #1395). A 401 runs nothing on the device, so the send
// with the credentials does not run the command twice. A target whose credentials are not the stored device's
// (bareTarget) is not sent to: it would carry credentials to a host nothing checked.
func (r *Router) sendBareFirst(ctx context.Context, t tasmota.Target, cmnd string) (json.RawMessage, error) {
	bare := t
	if t.HasCredentials() {
		d, err := r.o.Devices.GetDevice(ctx, t.DeviceID())
		if err != nil {
			return nil, err
		}
		var ok bool
		if bare, ok = bareTarget(t, d); !ok {
			return nil, refuseWrite(d, "its address or web login changed while the command was prepared; try again")
		}
	}
	if bare == t {
		return r.http.Command(ctx, t, cmnd)
	}
	raw, err := r.http.Command(WithoutCredentials(ctx), bare, cmnd)
	if errors.Is(err, tasmota.ErrAuth) {
		raw, err = r.http.Command(ctx, t, cmnd)
	}
	return raw, err
}

// bareTarget is t without the web credentials, at the same address and with the same device ID. The address of a
// target cannot be read, so a target that carries credentials is rebuilt from the device d, the fresh inventory
// record; when t is not exactly d's target (an edit of the address or the login since the caller read the device) ok
// is false.
func bareTarget(t tasmota.Target, d model.Device) (tasmota.Target, bool) {
	if !t.HasCredentials() {
		return t, true
	}
	if t != tasmota.TargetFor(d) {
		return tasmota.Target{}, false
	}
	return tasmota.TargetFor(model.Device{ID: d.ID, Address: d.Address, Port: d.Port}), true
}

// hasAnyMAC reports whether the inventory holds a MAC for d.
func hasAnyMAC(d model.Device) bool {
	return NormMAC(d.MAC) != "" || slices.ContainsFunc(d.MACs, func(m string) bool { return NormMAC(m) != "" })
}

// deviceHasMAC reports whether mac (normalised, NormMAC) is one of d's MACs, whatever notation the inventory keeps
// them in. model.Device.HasMAC compares the colon notation as stored and would never match a normalised answer.
// An empty mac never matches, also not a stored MAC that normalises to "".
func deviceHasMAC(d model.Device, mac string) bool {
	return mac != "" && (NormMAC(d.MAC) == mac || slices.ContainsFunc(d.MACs, func(m string) bool { return NormMAC(m) == mac }))
}
