package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
)

// trustProbe is the UI stand-in behind both chains: it records what the layers in front of it decided.
type trustProbe struct {
	reached   bool
	client    string
	principal model.Principal
	signedIn  bool
}

func (p *trustProbe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.reached = true
	p.client = httpx.ClientIP(r.Context()).String()
	p.principal, p.signedIn = auth.FromContext(r.Context())
}

// trustRig builds the two chains of one runtime with INGRESS_PEER 127.0.0.2 and TRUSTED_PROXIES empty,
// in process (no listener, no network). The access log goes into a buffer: it sits inside the proxy
// layer, so its client field shows what that layer decided even when auth refuses the request.
type trustRig struct {
	direct, ingress http.Handler
	probe           *trustProbe
	logs            *bytes.Buffer
}

func newTrustRig(t *testing.T) *trustRig {
	t.Helper()
	cfg, err := config.Load([]string{
		"TASMOFLEET_DATA_DIR=" + t.TempDir(), "TASMOFLEET_CONFIG_FILE=/dev/null", "TASMOFLEET_AUTH_MODE=local",
		"TASMOFLEET_DEVICE_NETWORKS=127.0.0.0/8", "TASMOFLEET_ALLOW_INSECURE_HTTP=true",
		"TASMOFLEET_INGRESS_LISTEN=127.0.0.1:0", "TASMOFLEET_INGRESS_PEER=127.0.0.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("TRUSTED_PROXIES must be empty for this rig, got %v", cfg.TrustedProxies)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc, err := openServices(cfg, log, "test", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	a := &runtime{svc: svc, cfg: cfg, log: log, bgContext: t.Context()}
	if err := a.setupAuth(t.Context()); err != nil {
		t.Fatal(err)
	}
	probe := &trustProbe{}
	d, err := a.handler(probe)
	if err != nil {
		t.Fatal(err)
	}
	in, err := a.ingressHandler(probe)
	if err != nil {
		t.Fatal(err)
	}
	return &trustRig{direct: d, ingress: in, probe: probe, logs: logs}
}

// do sends GET / from the socket address remote with a forged X-Forwarded-For and the Supervisor's
// headers, and returns the status and the client address the access log recorded for exactly this request.
func (r *trustRig) do(t *testing.T, h http.Handler, remote string) (status int, logged string) {
	t.Helper()
	*r.probe = trustProbe{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remote + ":40000"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	for k, v := range haHeaders {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	id := rec.Header().Get("X-Request-ID")
	if id == "" {
		t.Fatal("no X-Request-ID: the access log did not run")
	}
	dec := json.NewDecoder(bytes.NewReader(r.logs.Bytes()))
	for dec.More() {
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if raw["id"] == id {
			client, _ := raw["client"].(string)
			return rec.Code, client
		}
	}
	t.Fatalf("no access-log line for request %s:\n%s", id, r.logs.String())
	return 0, ""
}

// Why (#1608, #443): the Supervisor's address is trusted on the ingress port only. If the direct listener
// (the one that is reachable from the network) also trusted INGRESS_PEER, whoever can reach it from that
// address, or spoof it, would be signed in as a Home Assistant admin by two headers, or could choose its
// own client address through X-Forwarded-For (rate limit, audit). So with TRUSTED_PROXIES empty a request
// from the peer address is an ordinary anonymous request whose client address stays the socket peer.
func TestDirectListenerNeverTrustsIngressPeer(t *testing.T) {
	rig := newTrustRig(t)
	_, logged := rig.do(t, rig.direct, "127.0.0.2")
	if rig.probe.signedIn {
		t.Errorf("the direct listener signed in %q from the ingress peer's headers", rig.probe.principal.Name)
	}
	if rig.probe.client != "127.0.0.2" || logged != "127.0.0.2" {
		t.Errorf("direct listener, request from the ingress peer with X-Forwarded-For: client seen by the handler %q, in the access log %q; want the peer 127.0.0.2 (forwarded headers are not trusted here)", rig.probe.client, logged)
	}
}

// Why (#1608, #443): the ingress listener must believe forwarded headers from INGRESS_PEER and from no
// other address. The auth peer pin already refuses a stranger with 403, so that alone hides a proxy layer
// that trusts everybody; but then the stranger's X-Forwarded-For would pick the client address that the
// access log, the audit and the rate limiter use. The access log sits inside the proxy layer, so its
// client field is what proves the layer itself. The peer case also fails if the layer trusts nobody (the
// Supervisor's X-Ingress-Path and real client would be lost) or if the log moved outside the layer.
func TestIngressChainTrustsForwardedHeadersOnlyFromPeer(t *testing.T) {
	rig := newTrustRig(t)

	status, logged := rig.do(t, rig.ingress, "127.0.0.1")
	if status != http.StatusForbidden || rig.probe.reached {
		t.Errorf("ingress, another address with forged headers: %d (handler reached: %v), want 403 and not reached", status, rig.probe.reached)
	}
	if logged != "127.0.0.1" {
		t.Errorf("ingress, another address: access log client %q, want its own address 127.0.0.1 (X-Forwarded-For must be ignored)", logged)
	}

	status, logged = rig.do(t, rig.ingress, "127.0.0.2")
	if status != http.StatusOK || !rig.probe.reached {
		t.Fatalf("ingress, the peer with HA admin headers: %d (handler reached: %v), want it served", status, rig.probe.reached)
	}
	if rig.probe.principal.Role != model.RoleAdmin || !rig.probe.signedIn {
		t.Errorf("ingress, the peer with HA admin headers: signed in %v as role %v, want admin", rig.probe.signedIn, rig.probe.principal.Role)
	}
	if rig.probe.client != "198.51.100.7" || logged != "198.51.100.7" {
		t.Errorf("ingress, the peer: client seen by the handler %q, in the access log %q; want the forwarded address 198.51.100.7", rig.probe.client, logged)
	}
}
