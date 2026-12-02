package health

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/tasmota"
	"github.com/hellwand/tasmofleet/internal/transport"
)

// credsHost is the host at a polled device's address. When password is set it answers 401 to every request without
// credentials; wrongPassword answers 401 to the stored credentials too, credsTimeout lets them time out. minimal
// answers Status 11 with Unknown, as minimal firmware does, and the bare Upgrade with its version. It records whether
// each request carried credentials.
type credsHost struct {
	password      bool
	wrongPassword bool
	credsTimeout  bool
	minimal       bool

	mu    sync.Mutex
	calls []credsCall
}

type credsCall struct {
	cmnd  string
	creds bool
}

func (h *credsHost) Command(_ context.Context, t tasmota.Target, cmnd string) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, credsCall{cmnd: cmnd, creds: t.HasCredentials()})
	switch {
	case h.password && (!t.HasCredentials() || h.wrongPassword):
		return nil, tasmota.ErrAuth
	case h.credsTimeout && t.HasCredentials():
		return nil, tasmota.ErrTimeout
	case h.minimal && cmnd == "Status 11":
		return nil, tasmota.ErrUnknownCommand
	case h.minimal:
		return json.RawMessage(`{"Upgrade":"Version 8.5.1(minimal) from http://ota.tasmota.com/tasmota/release/tasmota.bin.gz"}`), nil
	}
	return json.RawMessage(sts11), nil
}
func (h *credsHost) DownloadConfig(context.Context, tasmota.Target) ([]byte, error) { return nil, nil }
func (h *credsHost) RootPage(context.Context, tasmota.Target) (tasmota.RootInfo, error) {
	return tasmota.RootInfo{}, nil
}

func (h *credsHost) log() []credsCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]credsCall(nil), h.calls...)
}

// pollOnce polls one HTTP device with stored web credentials once through host.
func pollOnce(t *testing.T, host *credsHost) *Service {
	t.Helper()
	return pollOnceVia(t, func(transport.DeviceGetter) tasmota.Client { return host })
}

// pollOnceVia is pollOnce through the client that client builds from the store (in production the router's HTTPOnly).
func pollOnceVia(t *testing.T, client func(devices transport.DeviceGetter) tasmota.Client) *Service {
	t.Helper()
	d := httpDev(1)
	d.HTTPUser, d.HTTPPassword = "admin", "stored-pw"
	h := &harness{t: t, clk: &fakeClock{now: time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)}, st: newStore(d), hub: events.NewHub(64)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.ctx = ctx
	h.svc = New(Deps{Store: h.st, Client: client(h.st), Clock: h.clk, Hub: h.hub, Rand: func() float64 { return 0.5 }}, Options{})
	h.svc.reload(h.ctx, h.clk.Now())
	h.step()
	return h.svc
}

// Why (#1438, CLAUDE.md safety rule 4): the health poll sent Status 11 with the stored web user and password to
// whatever host holds the device's address, every few minutes, without any check of who that is. A host that took the
// address over and asks for no password received the password in clear. The poll measures only whether HTTP answers,
// and the host's answer without credentials already says that: the credentials must not go to it. Minimal firmware,
// which answers Status 11 with Unknown, gets its bare Upgrade the same way.
func TestTheHealthPollSendsNoPasswordToAHostThatAsksNone(t *testing.T) {
	for _, tc := range []struct {
		name string
		host *credsHost
		want []string
	}{
		{"full firmware", &credsHost{}, []string{"Status 11"}},
		{"minimal firmware", &credsHost{minimal: true}, []string{"Status 11", "Upgrade"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := pollOnce(t, tc.host)
			got := tc.host.log()
			if len(got) != len(tc.want) {
				t.Fatalf("the host received %+v, want %v", got, tc.want)
			}
			for i, c := range got {
				if c.cmnd != tc.want[i] || c.creds {
					t.Errorf("request %d: %+v, want %q without credentials", i, c, tc.want[i])
				}
			}
			if st := svc.Get(1).State; st != model.HealthOnline {
				t.Errorf("state %s: the answer without credentials must count as online", st)
			}
		})
	}
}

// Why (#1438): a device that asks for its password still gets it, after its 401, and is online; a password the device
// refuses is still found (the refusal of the stored credentials, not of the question without them).
func TestTheHealthPollStillReachesADeviceThatAsksForItsPassword(t *testing.T) {
	host := &credsHost{password: true}
	svc := pollOnce(t, host)
	if got := host.log(); len(got) != 2 || got[0] != (credsCall{"Status 11", false}) || got[1] != (credsCall{"Status 11", true}) {
		t.Fatalf("the host received %+v, want Status 11 without and then with the credentials", got)
	}
	if st := svc.Get(1).State; st != model.HealthOnline {
		t.Fatalf("state %s, want online", st)
	}

	wrong := &credsHost{password: true, wrongPassword: true}
	svc = pollOnce(t, wrong)
	if !svc.devs[1].authFailed {
		t.Fatal("a refused stored password was not recorded as such")
	}
	if got := wrong.log(); len(got) != 2 || got[1] != (credsCall{"Status 11", true}) {
		t.Fatalf("the host received %+v", got)
	}
}

// Why (#1438): the poll's question without credentials goes, in production, through the router's HTTPOnly client,
// whose memory records what each answer says about HTTP. Its 401 is the answer the poll asked for on purpose, no
// refused password; recorded as one, it would stay "auth_failed" for 10 minutes when the question with the credentials
// then times out (a timeout records nothing), and the router would treat the device as if its stored password were
// refused.
func TestA401ToThePollsQuestionWithoutCredentialsIsNoRefusedPassword(t *testing.T) {
	mem := transport.NewMemory(10*time.Minute, time.Now)
	host := &credsHost{password: true, credsTimeout: true}
	pollOnceVia(t, func(devices transport.DeviceGetter) tasmota.Client {
		return transport.NewRouter(transport.Options{HTTP: host, Devices: devices, Memory: mem}).HTTPOnly()
	})
	if got := host.log(); len(got) != 2 || got[0] != (credsCall{"Status 11", false}) || got[1] != (credsCall{"Status 11", true}) {
		t.Fatalf("the host received %+v, want Status 11 without and then with the credentials", got)
	}
	if kind, _, ok := mem.HTTPFailure(1); ok {
		t.Fatalf("memory holds %q after a poll whose bare question got a 401 and whose question with the credentials timed out", kind)
	}
}
