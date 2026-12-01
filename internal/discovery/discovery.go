// Package discovery finds devices that are not in the inventory yet (M2):
// Tasmota MQTT discovery messages (retained tasmota/discovery/<MAC>/config),
// the device topics themselves (LWT, STATE, INFO, an on-demand Status 5;
// spec 11.3a, mqttfirst.go)
// and an opt-in HTTP scan of configured device networks (bounded concurrency,
// only addresses inside DEVICE_NETWORKS, probe "Status 2" then "Status 5").
//
// Everything this package reads comes from the network and is untrusted: any
// host can publish a discovery message or answer a probe with any MAC, name
// or topic. Consequences, documented in docs/security/discovery.md:
//
//   - nothing is added or moved automatically unless inventory.Upsert agrees;
//     what Upsert refuses (ErrNeedsVerification, ErrIdentityMismatch) becomes
//     an "address-change" or "conflict" proposal;
//   - proposals carry no credentials and are created only by this package;
//   - accepting a proposal is an admin action that goes through inventory
//     validation and is audited.
package discovery

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
)

// Errors. Callers match with errors.Is.
var (
	ErrNotFound      = errors.New("discovery: not found")
	ErrNotAcceptable = errors.New("discovery: this proposal cannot be accepted, resolve it in the inventory")
	ErrStale         = errors.New("discovery: the proposal no longer matches the device or the network")
	ErrNotRunning    = errors.New("discovery: service is not running")
	ErrScanRunning   = errors.New("discovery: a scan is already running")
	ErrScanRange     = errors.New("discovery: scan range refused")
	// ErrNeedsPassword: the address answered the unauthenticated MAC check with 401, so the device is behind a web
	// password. Nothing was created; the admin adds it by address with its password (#1110).
	ErrNeedsPassword = errors.New("discovery: the device needs its web password")

	// The refusals of an address change that no confirmation overrides (D8). Their texts carry nothing a device
	// reported: they go into the audit as they are.

	// ErrOtherMAC: the host at the new address answers the check over HTTP with another MAC.
	ErrOtherMAC = fmt.Errorf("%w: another MAC answers at the new address", ErrStale)
	// ErrTopicShared: the check that hears every reply on the device's stored topic heard another device there. One
	// reply with another MAC and a second reply look the same from here, so it does not say which.
	ErrTopicShared = errors.New("discovery: another device answers on the stored MQTT topic")
	// ErrOtherAddress: the device itself reports another address over MQTT (OtherAddressError).
	ErrOtherAddress = errors.New("discovery: the device reports another address over MQTT")
	// ErrMoveUnconfirmed: an address change that HTTP does not prove needs a person's confirmation
	// (UnprovenMoveError). For a device with a web password the sentinel is inventory.ErrMoveUnverified.
	ErrMoveUnconfirmed = errors.New("discovery: the new address is not proven over HTTP and was not confirmed")
)

// OtherAddressError is ErrOtherAddress with the addresses the device reported, parsed (it is untrusted device text).
// Its text does not name them.
type OtherAddressError struct{ Reported []netip.Addr }

func (e *OtherAddressError) Error() string { return ErrOtherAddress.Error() }
func (e *OtherAddressError) Unwrap() error { return ErrOtherAddress }

// HTTPCheck is what the MAC check without credentials learnt at the new address of an address change.
type HTTPCheck int

// The outcomes of the check that do not stop the move. The zero value is the one that says least.
const (
	HTTPUnproven      HTTPCheck = iota // no usable answer: a reset, an answer without a MAC, an unknown error
	HTTPMatched                        // it answered with the MAC
	HTTPTimeout                        // nothing answered in time
	HTTPNoConnection                   // no connection could be made
	HTTPNeedsPassword                  // the host asks for a web password
	HTTPCommandsOff                    // the host answers, but refuses commands over HTTP
)

// UnprovenMoveError asks for a person's confirmation of an address change. HTTP did not prove that the device is at the
// new address, or the device has a web password, for which no answer without it is a proof. A proof over MQTT is part
// of the question, never an answer to it: it says that the device is on its topic and reports the address, not which
// host TasmoFleet will reach there.
//
// The confirmation is bound to Target, and to the kind of device: with a password only
// inventory.WithUnverifiedMoveConfirmed counts, without one only WithMoveConfirmed, never either. An answer to a
// question that showed the proof over MQTT (WithProofShown) counts only while that proof still holds, and an answer to a
// question about a device (WithRecordShown) only while the stored device is the one it was about.
type UnprovenMoveError struct {
	Target  string // address:port (inventory.MoveTarget)
	WebAuth bool   // a stored web password goes there
	HTTP    HTTPCheck
	// MQTT: exactly one device answered on the stored topic, with the MAC of the proposal, and it reports the address.
	MQTT bool
	// Record stands for the stored device the question is about (Manager.recordOf): another value is another device
	// record, or another process. It says nothing about what is stored.
	Record string
}

func (e *UnprovenMoveError) Error() string { return e.Unwrap().Error() }

// Unwrap makes it inventory's own question for a device with a password, and ErrMoveUnconfirmed for one without.
func (e *UnprovenMoveError) Unwrap() error {
	if e.WebAuth {
		return &inventory.UnverifiedMoveError{Target: e.Target}
	}
	return ErrMoveUnconfirmed
}

func (e *UnprovenMoveError) confirmed(ctx context.Context) bool {
	if !e.MQTT && ctx.Value(proofShownKey{}) != nil {
		return false
	}
	if shown, ok := ctx.Value(recordShownKey{}).(string); ok && !hmac.Equal([]byte(shown), []byte(e.Record)) {
		return false
	}
	if e.WebAuth {
		return inventory.UnverifiedMoveConfirmed(ctx, e.Target)
	}
	t, ok := ctx.Value(moveConfirmedKey{}).(string)
	return ok && t == e.Target
}

type moveConfirmedKey struct{}

// WithMoveConfirmed marks ctx as coming from a request in which the admin confirmed, for exactly this target, the
// unproven address change of a device without a web password.
func WithMoveConfirmed(ctx context.Context, target string) context.Context {
	return context.WithValue(ctx, moveConfirmedKey{}, target)
}

type proofShownKey struct{}

// WithProofShown restricts the confirmation in ctx, of either kind: the question the admin answered said that the device
// proved its MAC over MQTT, so the answer does not cover a move for which that proof is gone. It confirms nothing.
func WithProofShown(ctx context.Context) context.Context {
	return context.WithValue(ctx, proofShownKey{}, true)
}

type recordShownKey struct{}

// WithRecordShown restricts the confirmation in ctx, of either kind: the question the admin answered was about the
// stored device record stands for (UnprovenMoveError.Record), so the answer does not cover a device that was edited or
// moved since. It confirms nothing.
func WithRecordShown(ctx context.Context, record string) context.Context {
	return context.WithValue(ctx, recordShownKey{}, record)
}

// MQTTVerifier asks a stored device for its MAC and addresses on its stored topic.
type MQTTVerifier interface {
	// VerifyMACOverMQTT sends one Status 5 and hears every reply on the topic. ErrTopicShared: another device answers
	// there. Any other error: nothing was learnt.
	VerifyMACOverMQTT(ctx context.Context, d model.Device) (MQTTAnswer, error)
}

// MQTTAnswer is the one reply on the topic, from one of the stored device's MACs.
type MQTTAnswer struct {
	Asked model.Device // the stored device whose topic was asked, read again right before
	MACs  []string
	// Addrs are the reported addresses of every interface that parse; an unset one (0.0.0.0) may be among them.
	Addrs []netip.Addr
}

// Proposal kinds and sources (Proposal.Kind, Proposal.Via).
const (
	KindNew           = "new"            // unknown MAC
	KindAddressChange = "address-change" // known device claims a new address; needs admin confirmation
	KindConflict      = "conflict"       // address or topic belongs to a device with a different MAC
	ViaMQTT           = "mqtt"
	ViaScan           = "scan"
)

// Proposal is a device seen but not (or not as seen) in the inventory.
// Device holds what the network claimed; it never carries credentials.
type Proposal struct {
	ID     int64
	Device model.Device
	Via    string // ViaMQTT or ViaScan
	Kind   string // KindNew, KindAddressChange or KindConflict
	Reason string
	SeenAt time.Time
	// FirstSeen is the first sighting of this MAC (the Add devices page shows it). Additive.
	FirstSeen time.Time
	// ExistingID is the inventory device an address-change or conflict refers
	// to; zero for KindNew. Additive to the M2 contract.
	ExistingID model.DeviceID
	// Version identifies the content shown; AcceptVersion applies only that
	// content. Additive to the M2 contract.
	Version string
	// LWT is the last MQTT LWT of the proposal's topic ("Online", "Offline"
	// or "" when none was seen). Additive (spec 11.3a).
	LWT string
	// OfflineSince is when a live (non-retained) LWT turned Offline; zero while online or when
	// only a retained Offline was seen, as after a restart (the moment is unknown then).
	OfflineSince time.Time
}

// ScanID names one scan run.
type ScanID string

// Service is what the web layer uses.
type Service interface {
	Proposals(ctx context.Context) ([]Proposal, error)
	// StartScan validates the ranges before any packet is sent: each CIDR
	// must lie inside DEVICE_NETWORKS and all together hold at most 1024
	// addresses. Only one scan runs at a time.
	StartScan(ctx context.Context, actor string, cidrs []netip.Prefix) (ScanID, error)
	CancelScan(ctx context.Context, actor string, id ScanID) error
	// Accept adds the device ("new") or confirms the new address
	// ("address-change") through the inventory service. A conflict cannot be
	// accepted (ErrNotAcceptable).
	Accept(ctx context.Context, actor string, id int64) (model.DeviceID, error)
	// Dismiss hides the proposal if it still has the shown version, else ErrStale.
	Dismiss(ctx context.Context, actor string, id int64, version string) error
}

// ScanState is the life cycle of a scan.
type ScanState string

// Scan states.
const (
	ScanRunning   ScanState = "running"
	ScanDone      ScanState = "done"
	ScanCancelled ScanState = "cancelled"
)

// Hit is one Tasmota device a scan found.
type Hit struct {
	Address string
	Port    int
	MAC     string
	Name    string
	Version string
	// Outcome says what happened with it: "new proposal", "known device",
	// "address-change proposal", "conflict proposal", "needs password",
	// "ignored" (not usable) or "error".
	Outcome string
}

// ScanStatus is a snapshot of a scan. Hits is capped by the scan size.
type ScanStatus struct {
	ID         ScanID
	Actor      string
	CIDRs      []netip.Prefix
	State      ScanState
	Total      int // probes planned
	Done       int // probes finished
	Hits       []Hit
	StartedAt  time.Time
	FinishedAt time.Time
}
