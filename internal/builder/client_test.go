package builder

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Why (#895): over http:// the token and the profile files (Wi-Fi and MQTT passwords) cross the network in clear.
// TasmoFleet sends them over plain HTTP only to a local builder (loopback, a private or link-local address, a
// single-label name such as a Docker service); any other host needs https://. Config refuses such an address at
// save; the client refuses it too, so an address that got past config is never used and nothing is sent.
func TestPlainHTTPOnlyToALocalBuilder(t *testing.T) {
	for _, u := range []string{"http://8.8.8.8:8095", "http://[::ffff:8.8.8.8]:8095", "http://builder.example.com:8095", "http://134744072:8095", "http://100.64.0.1:8095"} {
		if _, err := newClient(u, testToken, nil); err == nil || !strings.Contains(err.Error(), "https://") {
			t.Errorf("%s: %v, want refused with the rule named", u, err)
		}
	}
	for _, u := range []string{"http://tasmofleet-builder:8095", "http://localhost:8095", "http://172.18.0.2:8095", "http://[fd00::2]:8095", "https://builder.example.com"} {
		if _, err := newClient(u, testToken, nil); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}

	svc := newService(t, Options{Store: newStore(t)})
	t.Cleanup(svc.Close)
	svc.Configure("http://8.8.8.8:8095", testToken)
	if _, err := svc.StartBuild(ctx, "adam", 1); svc.Enabled() || !errors.Is(err, ErrOff) {
		t.Fatalf("a public http:// address turned the builder on: enabled %v, start %v", svc.Enabled(), err)
	}
}

// Why (#895): a single-label name is resolved by the system, which can add a search domain and answer with a public
// address; the check at save cannot see that. Over http:// the client checks the address it really dials and
// refuses one outside the local ranges before anything is sent.
func TestPlainHTTPDialsOnlyLocalAddresses(t *testing.T) {
	c, err := newClient("http://tasmofleet-builder:8095", testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	dial := c.hc.Transport.(*http.Transport).DialContext
	if dial == nil {
		t.Fatal("plain http:// dials any address the name resolves to")
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// 192.0.2.1 is TEST-NET-1 (documentation only): public by the rule, and refused before a connect.
	if conn, err := dial(dctx, "tcp", "192.0.2.1:80"); err == nil {
		_ = conn.Close() // the test fails below; the close error does not matter
		t.Fatal("a public address was dialled over plain http://")
	} else if !strings.Contains(err.Error(), "https://") {
		t.Fatalf("refused with %v, want the rule named", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }() // a test listener
	conn, err := dial(dctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("loopback refused: %v", err)
	}
	_ = conn.Close() // a test connection
}
