package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
)

// fromAddr is an HTTP client whose connections leave from the loopback address src: 127.0.0.2 plays the
// Supervisor's ingress proxy, 127.0.0.1 anybody else on the host.
func fromAddr(src string) *http.Client {
	d := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}, Timeout: 5 * time.Second}
	return &http.Client{
		Transport:     &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}
}

type got struct {
	code int
	body string
	loc  string
}

func call(t *testing.T, c *http.Client, method, rawURL string, form url.Values, hdr map[string]string) got {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(t.Context(), method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return got{code: resp.StatusCode, body: string(b), loc: resp.Header.Get("Location")}
}

// loops counts the goroutines inside a background loop of startBackground (metrics, retention).
func loops() int {
	buf := make([]byte, 4<<20)
	return strings.Count(string(buf[:goruntime.Stack(buf, true)]), "(*runtime).loop(")
}

// haHeaders are what the Supervisor adds for a Home Assistant administrator.
var haHeaders = map[string]string{
	"X-Remote-User-Id": "8f3c2a", "X-Remote-User-Name": "anna", "X-Remote-User-Display-Name": "Anna Admin",
	"X-Remote-User-Groups": "system-users,system-admin",
}

var csrfField = regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`)

// Why (#443): the Home Assistant sidebar reaches TasmoFleet through a second listener that believes the
// X-Remote-User-* headers. That is only safe if (1) the ingress listener talks to the Supervisor's proxy
// and nobody else, (2) the direct listener never reads those headers, even from the proxy's address, and
// (3) both run off one UI: the background loops start once, and a stop ends both listeners. This runs
// the real Run with both listeners on loopback.
func TestIngressListenerNextToTheDirectOne(t *testing.T) {
	direct, ingress := freeAddr(t), freeAddr(t)
	cfg, err := config.Load([]string{
		"TASMOFLEET_DATA_DIR=" + t.TempDir(), "TASMOFLEET_CONFIG_FILE=/dev/null", "TASMOFLEET_AUTH_MODE=local",
		"TASMOFLEET_DEVICE_NETWORKS=127.0.0.0/8", "TASMOFLEET_LISTEN=" + direct, "TASMOFLEET_ALLOW_INSECURE_HTTP=true",
		"TASMOFLEET_INGRESS_LISTEN=" + ingress, "TASMOFLEET_INGRESS_PEER=127.0.0.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	before := loops()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg) }()

	supervisor, other := fromAddr("127.0.0.2"), fromAddr("127.0.0.1")
	for deadline := time.Now().Add(15 * time.Second); ; {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ingress+"/healthz", nil)
		if resp, err := supervisor.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the ingress listener did not come up")
		}
		time.Sleep(50 * time.Millisecond)
	}

	in, dir := "http://"+ingress, "http://"+direct
	// The Home Assistant admin is a TasmoFleet admin on ingress, under the ingress path.
	// The container sets the device networks and holds no device: that is a new installation (#1693), so the first
	// admin is sent to the setup, and the page opens after it is finished through its own form.
	haAdmin := map[string]string{
		"X-Remote-User-Id": haHeaders["X-Remote-User-Id"], "X-Remote-User-Display-Name": "Anna Admin",
		"X-Remote-User-Groups": haHeaders["X-Remote-User-Groups"], "X-Ingress-Path": "/api/hassio_ingress/tok",
	}
	if r := call(t, supervisor, http.MethodGet, in+"/", nil, haAdmin); r.code != http.StatusSeeOther || !strings.HasSuffix(r.loc, "/setup") {
		t.Fatalf("ingress, HA admin of a new installation: %d %q, want the setup", r.code, r.loc)
	}
	setup := call(t, supervisor, http.MethodGet, in+"/setup", nil, haAdmin)
	sm := csrfField.FindStringSubmatch(setup.body)
	if setup.code != http.StatusOK || sm == nil {
		t.Fatalf("ingress /setup: %d, no CSRF token in the page", setup.code)
	}
	if r := call(t, supervisor, http.MethodPost, in+"/setup/finish", url.Values{"csrf": {sm[1]}}, haAdmin); r.code != http.StatusSeeOther {
		t.Fatalf("ingress, finishing the setup: %d %s", r.code, r.body)
	}
	r := call(t, supervisor, http.MethodGet, in+"/", nil, haAdmin)
	if r.code != http.StatusOK || !strings.Contains(r.body, "Anna Admin") || !strings.Contains(r.body, `href="/api/hassio_ingress/tok/`) {
		t.Fatalf("ingress, HA admin: %d (ingress path links: %v)", r.code, strings.Contains(r.body, "/api/hassio_ingress/tok/"))
	}
	// Anybody else on the ingress port: 403, the health check included.
	if r := call(t, other, http.MethodGet, in+"/", nil, haHeaders); r.code != http.StatusForbidden {
		t.Errorf("ingress, forged headers from another peer: %d, want 403", r.code)
	}
	if r := call(t, other, http.MethodGet, in+"/healthz", nil, nil); r.code != http.StatusForbidden {
		t.Errorf("ingress healthz from another peer: %d, want 403", r.code)
	}
	if r := call(t, supervisor, http.MethodGet, in+"/readyz", nil, nil); r.code != http.StatusOK {
		t.Errorf("ingress readyz from the Supervisor without a user: %d, want 200", r.code)
	}
	// The 403 page of a Home Assistant user who is not an admin loads its stylesheet through the Supervisor too.
	if r := call(t, supervisor, http.MethodGet, in+"/favicon.ico", nil, map[string]string{"X-Remote-User-Id": "u2", "X-Remote-User-Groups": "system-users"}); r.code != http.StatusOK {
		t.Errorf("ingress favicon for a refused user: %d, want 200", r.code)
	}
	// No sign-in, sign-out or metrics on ingress.
	for _, p := range []string{"/login", "/metrics", "/setup/account"} {
		if r := call(t, supervisor, http.MethodGet, in+p, nil, haHeaders); r.code == http.StatusOK || r.loc != "" {
			t.Errorf("ingress %s: %d %q, want no such route", p, r.code, r.loc)
		}
	}
	// The direct listener ignores the same headers, even from the Supervisor's address.
	for name, c := range map[string]*http.Client{"supervisor address": supervisor, "other address": other} {
		r := call(t, c, http.MethodGet, dir+"/", nil, haHeaders)
		if r.code == http.StatusOK || !strings.Contains(r.loc, "/login") {
			t.Errorf("direct, forged HA headers from the %s: %d %q, want the sign-in page", name, r.code, r.loc)
		}
	}
	// An unsafe request on ingress needs the token of the Home Assistant user; without it 403, not /login.
	// (the token comes from a page with a form: the account page of a Home Assistant user has none since #443)
	acct := call(t, supervisor, http.MethodGet, in+"/settings/system", nil, haHeaders)
	m := csrfField.FindStringSubmatch(acct.body)
	if acct.code != http.StatusOK || m == nil {
		t.Fatalf("ingress /settings/system: %d, no CSRF token in the page", acct.code)
	}
	if r := call(t, supervisor, http.MethodPost, in+"/account/name", url.Values{"display_name": {"Anna"}}, haHeaders); r.code != http.StatusForbidden || r.loc != "" {
		t.Errorf("ingress POST without token: %d %q, want 403", r.code, r.loc)
	}
	// With the token the request passes the CSRF check and reaches the account route, which refuses a Home
	// Assistant user itself (#1605): the name comes from Home Assistant. Its text, not the CSRF refusal, proves
	// the token was accepted.
	if r := call(t, supervisor, http.MethodPost, in+"/account/name", url.Values{"display_name": {"Anna"}, "csrf": {m[1]}}, haHeaders); r.code != http.StatusForbidden ||
		!strings.Contains(r.body, "your name, your role and your sign-in come from Home Assistant") {
		t.Errorf("ingress POST with the token: %d %s, want 403 from the account route", r.code, r.body)
	}
	if n := loops() - before; n != 2 {
		t.Errorf("%d background loops running, want 2 (metrics, retention): startBackground must run once for both listeners", n)
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after a stop = %v, want nil", err)
		}
	case <-time.After(shutdownGrace / 2):
		t.Fatal("Run did not return within half the shutdown grace")
	}
	for _, a := range []string{direct, ingress} {
		if c, err := net.DialTimeout("tcp", a, time.Second); err == nil {
			_ = c.Close()
			t.Errorf("%s still accepts connections after Run returned", a)
		}
	}
}
