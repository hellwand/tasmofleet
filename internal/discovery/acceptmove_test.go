package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

// The address change of a known device when HTTP does not prove the new address (#1338): what MQTT says about it can
// refuse the change or inform the person, and only the person applies it.

const (
	moveMAC    = "02:00:5e:d2:2c:14"
	moveEthMAC = "02:00:5e:d2:2c:15"
	moveNew    = "172.31.13.40"
	moveTarget = "172.31.13.40:80"
)

// mqttAnswers is the check over MQTT. It answers like the topic of the device it was asked about, with the given reply.
type mqttAnswers struct {
	calls  int
	answer MQTTAnswer
	err    error
	change func(*model.Device) // what the router reads again differs from what acceptMove read
	block  bool                // until ctx ends
	hook   func()
}

func (v *mqttAnswers) VerifyMACOverMQTT(ctx context.Context, d model.Device) (MQTTAnswer, error) {
	v.calls++
	if v.hook != nil {
		v.hook()
	}
	if v.block {
		<-ctx.Done()
		return MQTTAnswer{}, ctx.Err()
	}
	a := v.answer
	a.Asked = d
	if v.change != nil {
		v.change(&a.Asked)
	}
	return a, v.err
}

// proof is the reply of the device at ip.
func proof(ips ...string) MQTTAnswer {
	a := MQTTAnswer{MACs: []string{moveMAC}}
	for _, ip := range ips {
		a.Addrs = append(a.Addrs, netip.MustParseAddr(ip))
	}
	return a
}

// moveEnv is a stored device (with its Ethernet MAC) that announced moveNew, and no host that answers there.
func moveEnv(t *testing.T, password string, mq *mqttAnswers) (*env, model.DeviceID, Proposal) {
	t.Helper()
	e := newEnv(t, "172.31.0.0/16", func(o *Options) {
		if mq != nil {
			o.MQTTVerifier = mq
		}
	})
	id, err := e.inv.Create(bg, "t", model.Device{Name: "lamp", Address: "172.31.13.31", MAC: moveMAC, MACs: []string{moveMAC, moveEthMAC}, Topic: "lamp", HTTPPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C14", moveNew, "lamp"))
	p := mustProposals(t, e)
	if len(p) != 1 || p[0].Kind != KindAddressChange {
		t.Fatalf("proposals = %+v", p)
	}
	return e, id, p[0]
}

func (e *env) address(t *testing.T, id model.DeviceID) string {
	t.Helper()
	d, err := e.inv.Get(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	return d.Address
}

// moveConfirmed is WithMoveConfirmed; a nil context must fail here, not deadlock database/sql further on.
func moveConfirmed(t *testing.T, ctx context.Context, target string) context.Context {
	t.Helper()
	ctx = WithMoveConfirmed(ctx, target)
	if ctx == nil {
		t.Fatal("the confirmation lost the context")
	}
	return ctx
}

// question is q without the record, which differs in every process; acceptrecord_test.go covers it.
func question(q *UnprovenMoveError) UnprovenMoveError {
	c := *q
	c.Record = ""
	return c
}

// lastAccept is the newest audit row of an accept.
func (e *env) lastAccept(t *testing.T) model.AuditEvent {
	t.Helper()
	e.audit.mu.Lock()
	defer e.audit.mu.Unlock()
	for i := len(e.audit.ev) - 1; i >= 0; i-- {
		if e.audit.ev[i].Action == "discovery.accept" {
			return e.audit.ev[i]
		}
	}
	t.Fatal("the accept is not audited")
	return model.AuditEvent{}
}

// Why (#1338): a device that is reachable only over MQTT now could never be applied at its new address: the check over
// HTTP cannot succeed, and without a web password that was a hard refusal. Whatever HTTP failed with, the person is
// asked, with what HTTP and MQTT found, and nothing moves before they said yes to exactly this target. A proof over
// MQTT changes the question and never replaces the answer: it shows who is on the topic, not who is at the address.
// The audit of every confirmed move says that nothing proved the MAC at the address.
func TestAnAddressHTTPDoesNotProveIsAskedAboutAndNeverAppliedAlone(t *testing.T) {
	dial := fmt.Errorf("dial: %w", notSentErr(t))
	for _, c := range []struct {
		name string
		http error
		want HTTPCheck
	}{
		{"timeout, the reported case", fmt.Errorf("%w: no answer", tasmota.ErrTimeout), HTTPTimeout},
		{"no connection", dial, HTTPNoConnection},
		{"the connection broke after it was made", fmt.Errorf("%w: reset", tasmota.ErrUnreachable), HTTPUnproven},
		{"401", fmt.Errorf("%w: 401", tasmota.ErrAuth), HTTPNeedsPassword},
		{"commands off, which is an ErrUnreachable too", fmt.Errorf("%w: SetOption128", tasmota.ErrHTTPAPIRefused), HTTPCommandsOff},
		{"an answer without a MAC", tasmota.ErrBadResponse, HTTPUnproven},
		{"an unknown error", errors.New("no answer"), HTTPUnproven},
	} {
		for _, password := range []string{"", "secret"} {
			for _, proven := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/password %v/proven over MQTT %v", c.name, password != "", proven), func(t *testing.T) {
					mq := &mqttAnswers{err: errors.New("nothing heard")}
					if proven {
						mq = &mqttAnswers{answer: proof(moveNew)}
					}
					e, id, p := moveEnv(t, password, mq)
					e.ver.errs = map[string]error{moveNew: c.http}
					_, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version)
					var q *UnprovenMoveError
					if !errors.As(err, &q) {
						t.Fatalf("err = %v, want the question to the person", err)
					}
					if want := (UnprovenMoveError{Target: moveTarget, WebAuth: password != "", HTTP: c.want, MQTT: proven}); question(q) != want {
						t.Errorf("question = %+v, want %+v", *q, want)
					}
					if got := e.address(t, id); got != "172.31.13.31" {
						t.Fatalf("the device moved to %s without a confirmation", got)
					}
					ctx := moveConfirmed(t, bg, moveTarget)
					if password != "" {
						ctx = inventory.WithUnverifiedMoveConfirmed(bg, moveTarget)
					}
					if _, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version); err != nil {
						t.Fatalf("confirmed: %v", err)
					}
					if got := e.address(t, id); got != moveNew {
						t.Errorf("confirmed, the device is at %s", got)
					}
					if a := e.lastAccept(t); a.Result != "ok" || !strings.Contains(a.Detail, `"mac_unverified":true`) {
						t.Errorf("audit %s %s: a confirmed move must say mac_unverified", a.Result, a.Detail)
					}
				})
			}
		}
	}
}

// notSentErr is the error of a connection that could not be made, from the real client: only such an error is NotSent.
func notSentErr(t *testing.T) error {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // nobody listens there now
	cl := tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	_, err = cl.Command(bg, tasmota.TargetFor(model.Device{Address: "127.0.0.1", Port: port}), "Status 5")
	if !tasmota.NotSent(err) {
		t.Fatalf("a refused connection gave %v", err)
	}
	return err
}

// Why: these answers show that the proposal is wrong or that nothing heard can be trusted. A person's confirmation was
// given for "TasmoFleet could not check", so it must not cover them, neither kind of it. The audit carries the fixed
// sentence only: what a device reported is text anyone with access to the topic can choose.
func TestNoConfirmationOverridesARefusal(t *testing.T) {
	for _, c := range []struct {
		name string
		mq   *mqttAnswers
		mac  string // what answers over HTTP; "" times out
		only string // the case exists only for a device with this password; "" for every device
		want error
		text string
	}{
		{"another device on the topic", &mqttAnswers{err: fmt.Errorf("%w: reply 02:66:66:66:66:66", ErrTopicShared)}, "", "", ErrTopicShared, ErrTopicShared.Error()},
		{"the device reports another address", &mqttAnswers{answer: proof("172.31.13.66")}, "", "", ErrOtherAddress, ErrOtherAddress.Error()},
		{"another MAC over HTTP", &mqttAnswers{answer: proof(moveNew)}, "02:00:5e:79:43:7d", "", ErrOtherMAC, ErrOtherMAC.Error()},
		// a genuine device with a password cannot give this answer, so the host that gives it must not decide that the
		// topic is not asked
		{"its own MAC over HTTP without the password, another device on the topic", &mqttAnswers{err: ErrTopicShared}, moveMAC, "secret", ErrTopicShared, ErrTopicShared.Error()},
		{"its own MAC over HTTP without the password, the device reports another address", &mqttAnswers{answer: proof("172.31.13.66")}, moveMAC, "secret", ErrOtherAddress, ErrOtherAddress.Error()},
	} {
		for _, password := range []string{"", "secret"} {
			if c.only != "" && password != c.only {
				continue
			}
			t.Run(fmt.Sprintf("%s/password %v", c.name, password != ""), func(t *testing.T) {
				c.mq.calls = 0
				e, id, p := moveEnv(t, password, c.mq)
				e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
				if c.mac != "" {
					e.ver.errs, e.ver.macs[moveNew] = nil, c.mac
				}
				ctx := moveConfirmed(t, inventory.WithUnverifiedMoveConfirmed(bg, moveTarget), moveTarget)
				if _, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version); !errors.Is(err, c.want) {
					t.Fatalf("err = %v, want %v", err, c.want)
				}
				if got := e.address(t, id); got != "172.31.13.31" {
					t.Fatalf("the device moved to %s", got)
				}
				if a := e.lastAccept(t); a.Result != c.text || strings.Contains(a.Detail, "mac_unverified") || strings.Contains(a.Detail, "172.31.13.66") {
					t.Errorf("audit %q %s, want the sentinel text alone", a.Result, a.Detail)
				}
				want := 1
				if errors.Is(c.want, ErrOtherMAC) {
					want = 0 // HTTP showed another MAC: there is nothing left to ask
				}
				if c.mq.calls != want {
					t.Errorf("the topic was asked %d times, want %d", c.mq.calls, want)
				}
			})
		}
	}
}

// Why: for a device without a web password an answer with its MAC over HTTP is the proof, so the move needs neither the
// topic nor a person. With a password the same answer is none: the topic is asked, and the question says what it found.
func TestAnAnswerOverHTTPIsAProofOnlyWithoutAPassword(t *testing.T) {
	mq := &mqttAnswers{answer: proof("172.31.13.66")} // would refuse, if it were asked
	e, id, p := moveEnv(t, "", mq)
	e.ver.macs[moveNew] = moveMAC
	if _, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version); err != nil || mq.calls != 0 || e.address(t, id) != moveNew {
		t.Errorf("without a password: err %v, %d checks over MQTT, at %s", err, mq.calls, e.address(t, id))
	}
	for _, proven := range []bool{true, false} {
		mq := &mqttAnswers{err: errors.New("nothing heard")}
		if proven {
			mq = &mqttAnswers{answer: proof(moveNew)}
		}
		e, id, p := moveEnv(t, "secret", mq)
		e.ver.macs[moveNew] = moveMAC
		_, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version)
		var q *UnprovenMoveError
		if !errors.As(err, &q) || question(q) != (UnprovenMoveError{Target: moveTarget, WebAuth: true, HTTP: HTTPMatched, MQTT: proven}) || e.address(t, id) != "172.31.13.31" {
			t.Errorf("with a password, proven over MQTT %v: err %v (%+v), at %s", proven, err, q, e.address(t, id))
		}
	}
}

// Why (security review): a person who was told "it proved its MAC over MQTT and reports this address" did not agree to
// a move without any proof. When the proof is gone in the confirmed request, they are asked again. The other way round
// nothing is lost: who applies without proof also agrees to the move with one.
func TestAnAnswerToAProvenQuestionDoesNotCoverAMoveWithoutTheProof(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		confirm := func(ctx context.Context) context.Context {
			if password != "" {
				return inventory.WithUnverifiedMoveConfirmed(ctx, moveTarget)
			}
			return moveConfirmed(t, ctx, moveTarget)
		}
		t.Run(fmt.Sprintf("password %v", password != ""), func(t *testing.T) {
			mq := &mqttAnswers{answer: proof(moveNew)}
			e, id, p := moveEnv(t, password, mq)
			accept := func(ctx context.Context) (*UnprovenMoveError, error) {
				_, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version)
				var q *UnprovenMoveError
				errors.As(err, &q)
				return q, err
			}
			e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
			if q, err := accept(bg); q == nil || !q.MQTT {
				t.Fatalf("err = %v, want the question with the proof", err)
			}
			if q, err := accept(WithProofShown(bg)); q == nil {
				t.Fatalf("err = %v: that a proof was shown is no confirmation", err)
			}
			mq.err, e.ver.errs = errors.New("nothing heard"), map[string]error{moveNew: tasmota.ErrAuth}
			q, err := accept(confirm(WithProofShown(bg)))
			if want := (UnprovenMoveError{Target: moveTarget, WebAuth: password != "", HTTP: HTTPNeedsPassword}); q == nil || question(q) != want {
				t.Fatalf("err = %v (%+v), want the question without the proof", err, q)
			}
			if got := e.address(t, id); got != "172.31.13.31" {
				t.Fatalf("the device moved to %s without the proof that was shown", got)
			}
			mq.err = nil // the proof holds again: what HTTP found meanwhile is not bound
			if _, err := accept(confirm(WithProofShown(bg))); err != nil || e.address(t, id) != moveNew {
				t.Errorf("with the proof: err %v, at %s", err, e.address(t, id))
			}
		})
		t.Run(fmt.Sprintf("an answer to the question without proof, password %v", password != ""), func(t *testing.T) {
			e, id, p := moveEnv(t, password, &mqttAnswers{answer: proof(moveNew)})
			e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
			if _, err := e.mgr.AcceptVersion(confirm(bg), "admin", p.ID, p.Version); err != nil || e.address(t, id) != moveNew {
				t.Errorf("err %v, at %s", err, e.address(t, id))
			}
		})
	}
}

// Why (security review): the zone of an IPv6 address is text of any length that the device chooses. It must not reach
// the admin's page inside an address, and it is no part of which address the device has.
func TestAZoneIsNoPartOfAReportedAddress(t *testing.T) {
	accept := func(t *testing.T, reported string) error {
		t.Helper()
		e := newEnv(t, "fd00::/8", func(o *Options) { o.MQTTVerifier = &mqttAnswers{answer: proof(reported)} })
		if _, err := e.inv.Create(bg, "t", model.Device{Name: "lamp", Address: "fd00::31", MAC: moveMAC, Topic: "lamp"}); err != nil {
			t.Fatal(err)
		}
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C14", "fd00::40", "lamp"))
		p := mustProposals(t, e)
		if len(p) != 1 || p[0].Kind != KindAddressChange {
			t.Fatalf("proposals = %+v", p)
		}
		e.ver.errs = map[string]error{"fd00::40": tasmota.ErrTimeout}
		_, err := e.mgr.AcceptVersion(bg, "admin", p[0].ID, p[0].Version)
		return err
	}
	var other *OtherAddressError
	if err := accept(t, "fd00::1%is safe. Call +49 30 1234567"); !errors.As(err, &other) || len(other.Reported) != 1 || other.Reported[0].String() != "fd00::1" {
		t.Errorf("err = %v (%+v), want the refusal with the bare address", err, other)
	}
	var q *UnprovenMoveError
	if err := accept(t, "fd00::40%eth0"); !errors.As(err, &q) || !q.MQTT {
		t.Errorf("err = %v, want the question with the proof: it is the proposal's address", err)
	}
}

// Why: the question travels as an error into the log, and the accept and the write into the audit. Neither may carry the
// stored password (safety rule 4), nor the fleet's default password that an Apply brings along in its context.
func TestTheQuestionAndTheAuditOfAMoveCarryNoPassword(t *testing.T) {
	const pw = "secret-1398"
	for _, stored := range []string{"", pw} {
		for _, proven := range []bool{true, false} {
			mq := &mqttAnswers{err: errors.New("nothing heard")}
			if proven {
				mq = &mqttAnswers{answer: proof(moveNew)}
			}
			e, id, p := moveEnv(t, stored, mq)
			e.ver.errs = map[string]error{moveNew: tasmota.ErrAuth}
			ctx := WithDevicePassword(bg, pw)
			_, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version)
			var q *UnprovenMoveError
			if !errors.As(err, &q) || q.WebAuth != (stored != "") {
				t.Fatalf("err = %v, want the question", err)
			}
			if s := fmt.Sprintf("%v %+v %+v", err, q, *q); strings.Contains(s, pw) {
				t.Errorf("the question carries the password: %s", s)
			}
			ctx = moveConfirmed(t, inventory.WithUnverifiedMoveConfirmed(ctx, moveTarget), moveTarget)
			if _, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version); err != nil || e.address(t, id) != moveNew {
				t.Fatalf("confirmed: err %v, at %s", err, e.address(t, id))
			}
			for _, action := range []string{"discovery.accept", "device.update"} {
				if !e.audit.has(action) {
					t.Errorf("no audit row %s: nothing was checked", action)
				}
			}
			for _, ev := range e.audit.ev {
				if s := fmt.Sprintf("%+v", ev); strings.Contains(s, pw) {
					t.Errorf("the audit carries the password: %s", s)
				}
			}
		}
	}
}

// Why: the confirmation names one address, and one kind of risk. A device with a web password sends it there, so only
// the confirmation that says so counts for it; for one without, only the other. Neither counts for another target.
func TestAMoveTakesOnlyItsOwnConfirmation(t *testing.T) {
	plain := func(ctx context.Context, target string) context.Context { return moveConfirmed(t, ctx, target) }
	for _, password := range []string{"", "secret"} {
		right, other := plain, inventory.WithUnverifiedMoveConfirmed
		if password != "" {
			right, other = other, right
		}
		for name, ctx := range map[string]context.Context{
			"the other kind for this target":                             other(bg, moveTarget),
			"both kinds for another address":                             right(other(bg, "172.31.13.99:80"), "172.31.13.99:80"),
			"both kinds for another port":                                right(other(bg, "172.31.13.40:81"), "172.31.13.40:81"),
			"its own for another address, the other kind for the target": right(other(bg, moveTarget), "172.31.13.99:80"),
			"an empty target":                                            right(other(bg, ""), ""),
		} {
			t.Run(fmt.Sprintf("%s/password %v", name, password != ""), func(t *testing.T) {
				e, id, p := moveEnv(t, password, &mqttAnswers{answer: proof(moveNew)})
				e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
				_, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version)
				if q := (*UnprovenMoveError)(nil); !errors.As(err, &q) {
					t.Fatalf("err = %v, want the question", err)
				}
				if got := e.address(t, id); got != "172.31.13.31" {
					t.Fatalf("the device moved to %s", got)
				}
			})
		}
	}
}

// Why: "proved its MAC over MQTT and reports this address" may be said only of a reply that shows it. Two unset
// addresses must never meet as equal, and the address is compared as an address, not as text. Discovery may announce
// the Wi-Fi MAC with the Ethernet address, so any reported address together with the MAC is enough.
func TestWhatCountsAsAProofOverMQTT(t *testing.T) {
	for _, c := range []struct {
		name    string
		answer  MQTTAnswer
		proven  bool
		refused bool
	}{
		{"its address", proof(moveNew), true, false},
		{"its address, IPv4 in IPv6 form", proof("::ffff:172.31.13.40"), true, false},
		{"on the second interface", proof("172.31.13.66", moveNew), true, false},
		{"Wi-Fi idle, on Ethernet", proof("0.0.0.0", moveNew), true, false},
		{"no address at all", proof(), false, false},
		{"only unset ones", proof("0.0.0.0", "::"), false, false},
		{"only IPv6, which says nothing about an IPv4 address", proof("2001:db8::1"), false, false},
		{"the zero Addr", MQTTAnswer{MACs: []string{moveMAC}, Addrs: []netip.Addr{{}}}, false, false},
		{"another address", proof("172.31.13.66"), false, true},
		{"its other MAC alone, not the one that was announced", MQTTAnswer{MACs: []string{moveEthMAC}, Addrs: proof(moveNew).Addrs}, false, false},
		{"both its MACs", MQTTAnswer{MACs: []string{moveEthMAC, moveMAC}, Addrs: proof(moveNew).Addrs}, true, false},
		{"no MAC", MQTTAnswer{Addrs: proof(moveNew).Addrs}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _, p := moveEnv(t, "", &mqttAnswers{answer: c.answer})
			e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
			_, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version)
			var q *UnprovenMoveError
			if c.refused {
				if !errors.Is(err, ErrOtherAddress) {
					t.Fatalf("err = %v, want ErrOtherAddress", err)
				}
				return
			}
			if !errors.As(err, &q) || q.MQTT != c.proven {
				t.Fatalf("err = %v (%+v), want the question with proven = %v", err, q, c.proven)
			}
		})
	}
}

// Why: the router reads the device again before it asks the topic. A reply to another topic or for another device or MAC
// set proves nothing about the one that moves, also when the change is taken back before the write, which the
// compare-and-set cannot see.
func TestAProofForAnotherSnapshotOfTheDeviceIsStale(t *testing.T) {
	for name, change := range map[string]func(*model.Device){
		"another topic":      func(d *model.Device) { d.Topic = "lamp2" },
		"another full topic": func(d *model.Device) { d.FullTopic = "home/%topic%/%prefix%/" },
		"another MAC":        func(d *model.Device) { d.MAC = moveEthMAC },
		"another MAC list":   func(d *model.Device) { d.MACs = []string{moveMAC} },
		"another device":     func(d *model.Device) { d.ID++ },
	} {
		t.Run(name, func(t *testing.T) {
			e, id, p := moveEnv(t, "", &mqttAnswers{answer: proof(moveNew), change: change})
			e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
			if _, err := e.mgr.AcceptVersion(moveConfirmed(t, bg, moveTarget), "admin", p.ID, p.Version); !errors.Is(err, ErrStale) {
				t.Fatalf("err = %v, want ErrStale", err)
			}
			if got := e.address(t, id); got != "172.31.13.31" {
				t.Fatalf("the device moved to %s", got)
			}
		})
	}
}

// Why: the end of the request looks like a timeout of the device, and "nobody answered" is what a confirmation covers: a
// request that ended must not be able to move anything, nor end in a question nobody asked. The check's own limit is
// not the request's end: it means that nothing was learnt.
func TestAnEndedRequestNeitherAsksNorMoves(t *testing.T) {
	ended := func(t *testing.T, hookHTTP, confirmed bool) {
		t.Helper()
		ctx := bg
		if confirmed {
			ctx = moveConfirmed(t, bg, moveTarget)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		mq := &mqttAnswers{answer: proof(moveNew)}
		e, id, p := moveEnv(t, "", mq)
		e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
		if hookHTTP {
			e.mgr.o.Verifier = hookVerifier{inner: e.ver, hook: cancel}
		} else {
			mq.hook = cancel
		}
		if _, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want the end of the request", err)
		}
		if got := e.address(t, id); got != "172.31.13.31" {
			t.Fatalf("an ended request moved the device to %s", got)
		}
		if a := e.lastAccept(t); a.Result == "ok" {
			t.Errorf("audit: %+v", a)
		}
		if hookHTTP && mq.calls != 0 {
			t.Error("the topic was asked after the request had ended")
		}
	}
	for _, confirmed := range []bool{false, true} {
		t.Run(fmt.Sprintf("during the check over HTTP, confirmed %v", confirmed), func(t *testing.T) { ended(t, true, confirmed) })
		t.Run(fmt.Sprintf("during the check over MQTT, confirmed %v", confirmed), func(t *testing.T) { ended(t, false, confirmed) })
	}
	t.Run("only the check's own limit", func(t *testing.T) {
		e, _, p := moveEnv(t, "", &mqttAnswers{block: true})
		e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
		e.mgr.mqttProof = 20 * time.Millisecond
		_, err := e.mgr.AcceptVersion(bg, "admin", p.ID, p.Version)
		var q *UnprovenMoveError
		if !errors.As(err, &q) || q.MQTT {
			t.Fatalf("err = %v, want the question without a proof", err)
		}
	})
}

// changingVerifier gives its answers one after the other.
type changingVerifier struct {
	answers []string // a MAC, or "" for a timeout
}

func (v *changingVerifier) VerifyMAC(context.Context, string, int) (string, error) {
	a := v.answers[0]
	if len(v.answers) > 1 {
		v.answers = v.answers[1:]
	}
	if a == "" {
		return "", tasmota.ErrTimeout
	}
	return a, nil
}

// Why: for a device with a password the write checks the address once more. A host that appeared there since the first
// check and shows another MAC is the same finding as before it, and the admin must be told so, not "internal error".
func TestAnotherMACAtTheSecondCheckIsTheSameRefusal(t *testing.T) {
	e, id, p := moveEnv(t, "secret", &mqttAnswers{answer: proof(moveNew)})
	v := &changingVerifier{answers: []string{"", "02:00:5e:79:43:7d"}}
	e.mgr.o.Verifier = v
	inv, err := inventory.New(inventory.Options{Store: e.st, Audit: e.audit, Networks: []netip.Prefix{netip.MustParsePrefix("172.31.0.0/16")}, Verifier: v})
	if err != nil {
		t.Fatal(err)
	}
	e.mgr.o.Inventory = inv
	if _, err := e.mgr.AcceptVersion(inventory.WithUnverifiedMoveConfirmed(bg, moveTarget), "admin", p.ID, p.Version); !errors.Is(err, ErrOtherMAC) || !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrOtherMAC", err)
	}
	if got := e.address(t, id); got != "172.31.13.31" {
		t.Fatalf("the device moved to %s", got)
	}
}

// Why: no verifier means no discovery move (D8). "Nothing could be checked, confirm it" must not grow out of a process
// that cannot check at all, for a device with a password neither.
func TestNoVerifierIsNotAQuestion(t *testing.T) {
	for _, password := range []string{"", "secret"} {
		mq := &mqttAnswers{answer: proof(moveNew)}
		e, id, p := moveEnv(t, password, mq)
		e.mgr.o.Verifier = nil
		ctx := moveConfirmed(t, inventory.WithUnverifiedMoveConfirmed(bg, moveTarget), moveTarget)
		if _, err := e.mgr.AcceptVersion(ctx, "admin", p.ID, p.Version); !errors.Is(err, ErrNotAcceptable) || mq.calls != 0 {
			t.Errorf("password %v: err = %v after %d checks over MQTT, want ErrNotAcceptable", password != "", err, mq.calls)
		}
		if got := e.address(t, id); got != "172.31.13.31" {
			t.Errorf("the device moved to %s", got)
		}
	}
}

// Why: the device networks can change while the address is checked. An address outside them is refused by the client,
// which must not read like a device that does not answer.
func TestAnAddressThatLeftTheNetworksIsNotAQuestion(t *testing.T) {
	e, _, p := moveEnv(t, "", &mqttAnswers{answer: proof(moveNew)})
	e.ver.errs = map[string]error{moveNew: fmt.Errorf("%w: 172.31.13.40", tasmota.ErrForbiddenAddr)}
	if _, err := e.mgr.AcceptVersion(moveConfirmed(t, bg, moveTarget), "admin", p.ID, p.Version); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
}

// Why: the confirmed write is still the compare-and-set on the record that was checked: a password stored while the
// topic was asked changes what the confirmation would have to say, so nothing is applied.
func TestAPasswordStoredDuringTheCheckIsStale(t *testing.T) {
	mq := &mqttAnswers{answer: proof(moveNew)}
	e, id, p := moveEnv(t, "", mq)
	e.ver.errs = map[string]error{moveNew: tasmota.ErrTimeout}
	mq.hook = func() {
		d, _ := e.inv.Get(bg, id)
		d.HTTPPassword = "new-secret"
		if err := e.inv.Update(bg, "t", d); err != nil {
			t.Error(err)
		}
	}
	if _, err := e.mgr.AcceptVersion(moveConfirmed(t, bg, moveTarget), "admin", p.ID, p.Version); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
	if got := e.address(t, id); got != "172.31.13.31" {
		t.Fatalf("the password of the device follows it to %s", got)
	}
}

// Why (security check H1): discovery moved the device to an address that proved its MAC over HTTP. The proposal about
// the older address is settled by that; left in the list, an open question about it would take the device away again.
func TestAProvenMoveDropsTheDevicesOtherNewAddress(t *testing.T) {
	for _, mq := range []*mqttAnswers{nil, {answer: proof(moveNew)}} {
		e, id, p := moveEnv(t, "", mq)
		other, err := e.inv.Create(bg, "t", model.Device{Name: "fan", Address: "172.31.13.32", MAC: "02:00:5e:d2:2c:77", Topic: "fan"})
		if err != nil {
			t.Fatal(err)
		}
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C77", "172.31.13.41", "fan"))
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C78", "172.31.13.42", "unknown"))
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C79", "172.31.13.43", "lamp")) // another board claims the topic: a warning about this device
		e.ver.macs["172.31.13.50"] = moveEthMAC                                       // its other interface, so the sighting does not replace the row of the first MAC
		e.mgr.handleMessage(bg, discoveryMsg("02005ED22C15", "172.31.13.50", "lamp"))
		if got := e.address(t, id); got != "172.31.13.50" {
			t.Fatalf("the proven move: at %s", got)
		}
		for _, x := range mustProposals(t, e) {
			if x.ID == p.ID {
				t.Error("the proposal of the older address is still listed")
			}
		}
		_, err = e.mgr.AcceptVersion(moveConfirmed(t, bg, moveTarget), "admin", p.ID, p.Version)
		if got := e.address(t, id); got != "172.31.13.50" {
			t.Fatalf("err %v: the answer to the old question moved the device from its proven address to %s", err, got)
		}
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
		left := mustProposals(t, e)
		if len(left) != 3 || !slices.ContainsFunc(left, func(x Proposal) bool { return x.ExistingID == id && x.Kind == KindConflict }) ||
			!slices.ContainsFunc(left, func(x Proposal) bool { return x.ExistingID == other && x.Kind == KindAddressChange }) ||
			!slices.ContainsFunc(left, func(x Proposal) bool { return x.Kind == KindNew }) {
			t.Errorf("a proposal of another device, or the conflict, went with it: %+v", left)
		}
	}
	// an ignored one stays ignored (D11): dropped, it would be back in the list with the next retained announcement
	e, id, p := moveEnv(t, "", nil)
	if err := e.mgr.Dismiss(bg, "admin", p.ID, p.Version); err != nil {
		t.Fatal(err)
	}
	e.ver.macs["172.31.13.50"] = moveEthMAC
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C15", "172.31.13.50", "lamp"))
	ignored, err := e.mgr.Ignored(bg)
	if err != nil || e.address(t, id) != "172.31.13.50" || len(ignored) != 1 || ignored[0].ID != p.ID {
		t.Errorf("err %v, at %s, ignored %+v: want the ignored proposal kept", err, e.address(t, id), ignored)
	}
}

// Why: binding a MAC to a record that had none is no move: the record stays at its hostname. Nothing is settled about
// the address another MAC announced for it, so the admin must still see that.
func TestBindingAMACMovesNothingAndKeepsTheNewAddress(t *testing.T) {
	e, _ := resolverEnv(t, nil)
	id, err := e.inv.Create(bg, "t", model.Device{Name: "lamp", Address: "lamp.lan", Topic: "lamp"})
	if err != nil {
		t.Fatal(err)
	}
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C14", moveNew, "lamp")) // nobody proves it
	before := mustProposals(t, e)
	if len(before) != 1 || before[0].Kind != KindAddressChange || before[0].ExistingID != id {
		t.Fatalf("proposals = %+v", before)
	}
	e.ver.macs["lamp.lan"] = moveEthMAC
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C15", "172.31.13.31", "lamp"))
	d, err := e.inv.Get(bg, id)
	if err != nil || d.MAC != moveEthMAC || d.Address != "lamp.lan" {
		t.Fatalf("err %v, %s at %s: not the case this test is about", err, d.MAC, d.Address)
	}
	if left := mustProposals(t, e); !slices.ContainsFunc(left, func(x Proposal) bool { return x.ID == before[0].ID }) {
		t.Errorf("the proposal is gone: %+v", left)
	}
}

// Why: only a move that happened settles the others. A sighting that changes nothing or needs a person leaves them.
func TestASightingThatMovesNothingKeepsTheNewAddress(t *testing.T) {
	e, id, p := moveEnv(t, "", nil)
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C15", "172.31.13.31", "lamp")) // where it is stored
	clear(e.mgr.last)                                                             // the next sighting is more than minMessageGap later
	e.mgr.handleMessage(bg, discoveryMsg("02005ED22C15", "172.31.13.51", "lamp")) // proves nothing
	left := mustProposals(t, e)
	if len(left) != 2 || !slices.ContainsFunc(left, func(x Proposal) bool { return x.ID == p.ID && x.ExistingID == id }) {
		t.Errorf("want it and the one of the second sighting: %+v", left)
	}
}
