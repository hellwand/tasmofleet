package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderd"
)

// The probe is the image's HEALTHCHECK (#1563). Docker starts it with the container's environment, the builder's
// token included, as user 65532, the user build code runs as. Two things make that safe: the binary is setuid to a
// user of its own, so the kernel keeps its /proc entries away from 65532, and it never touches the token, so not
// even a bug can put it on the wire or into the health log. These tests pin the second part and the answers
// Docker turns into healthy or unhealthy; the image tests (deploy_test.go, _builder-image.yml) pin the first.

const (
	realUID  = 65532
	probeUID = 65533
	token    = "0123456789abcdef0123456789abcdef"
)

type recordingEnv struct {
	mu    sync.Mutex
	vars  map[string]string
	asked []string
}

func (e *recordingEnv) get(k string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked = append(e.asked, k)
	return e.vars[k]
}

func envFor(listen string) *recordingEnv {
	return &recordingEnv{vars: map[string]string{"TASMOFLEET_BUILDER_TOKEN": token, "TASMOFLEET_BUILDER_LISTEN": listen}}
}

// builder is a loopback stand-in for the builder: it answers with status after delay and records every request.
type builder struct {
	ts    *httptest.Server
	mu    sync.Mutex
	reqs  []*http.Request
	delay time.Duration
	code  int
}

func newBuilder(t *testing.T, code int, delay time.Duration) *builder {
	t.Helper()
	b := &builder{code: code, delay: delay}
	b.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.reqs = append(b.reqs, r)
		b.mu.Unlock()
		if b.delay > 0 {
			select {
			case <-time.After(b.delay):
			case <-r.Context().Done():
				return
			}
		}
		if b.code == http.StatusOK {
			_, _ = w.Write([]byte(token)) // an answer the probe must not copy anywhere; a write error ends the test request only
			return
		}
		if b.code == http.StatusFound {
			w.Header().Set("Location", builderd.LivePath) // followed, it would come back here: a second request
		}
		w.WriteHeader(b.code)
	}))
	t.Cleanup(b.ts.Close)
	return b
}

func (b *builder) listen() string { return strings.TrimPrefix(b.ts.URL, "http://") }

func (b *builder) requests() []*http.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*http.Request(nil), b.reqs...)
}

func probe(t *testing.T, env *recordingEnv, uid, euid int, timeout time.Duration) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	code := run(env.get, uid, euid, timeout, &stderr)
	if strings.Contains(stderr.String(), token) {
		t.Errorf("the probe printed the token: %q", stderr.String())
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	for _, k := range env.asked {
		if k != "TASMOFLEET_BUILDER_LISTEN" {
			t.Errorf("the probe read %s; it may read only TASMOFLEET_BUILDER_LISTEN", k)
		}
	}
	return code, stderr.String()
}

// Docker counts exit 0 as healthy and anything else as a failed check, so only the builder's own answer to the
// liveness route (204) may give 0: a 401 is a builder without that route, a 500 or 200 something else on the port,
// a slow answer a builder that hangs, a refused connection no builder at all. The probe asks without a token.
func TestProbeIsHealthyOnlyWhenTheBuilderAnswers204(t *testing.T) {
	cases := []struct {
		name  string
		code  int
		delay time.Duration
		want  int
	}{
		{"builder answers", http.StatusNoContent, 0, 0},
		{"builder without the liveness route", http.StatusUnauthorized, 0, 1},
		{"server error", http.StatusInternalServerError, 0, 1},
		{"something else on the port", http.StatusOK, 0, 1},
		{"redirect is not followed", http.StatusFound, 0, 1},
		{"answer slower than the timeout", http.StatusNoContent, 2 * time.Second, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newBuilder(t, c.code, c.delay)
			got, msg := probe(t, envFor(b.listen()), realUID, probeUID, 200*time.Millisecond)
			if got != c.want {
				t.Fatalf("exit %d, want %d (stderr %q)", got, c.want, msg)
			}
			if c.want != 0 && msg == "" {
				t.Error("a failed check must say why: Docker keeps stderr in State.Health.Log")
			}
			reqs := b.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests, want exactly one", len(reqs))
			}
			r := reqs[0]
			if r.Method != http.MethodGet || r.URL.Path != builderd.LivePath {
				t.Errorf("request %s %s, want GET %s", r.Method, r.URL.Path, builderd.LivePath)
			}
			if a := r.Header.Get("Authorization"); a != "" {
				t.Errorf("the probe sent Authorization %q; it must never carry the token", a)
			}
		})
	}
}

// With nothing listening the check fails (no builder process), and it says so.
func TestProbeFailsWhenNothingListens(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got, msg := probe(t, envFor(addr), realUID, probeUID, time.Second); got != 1 || msg == "" {
		t.Fatalf("exit %d (stderr %q), want 1 with a reason", got, msg)
	}
}

// The probe is safe only as a setuid binary: started without the setuid switch (no-new-privileges, a filesystem
// mounted nosuid, a lost mode bit) it would be one more dumpable process of user 65532 holding the token. Then it
// must not do anything, not even ask, and its reason has to reach Docker's health log.
func TestProbeRefusesToRunWithoutTheSetuidSwitch(t *testing.T) {
	b := newBuilder(t, http.StatusNoContent, 0)
	for _, ids := range [][2]int{{realUID, realUID}, {probeUID, probeUID}, {0, 0}} {
		got, msg := probe(t, envFor(b.listen()), ids[0], ids[1], time.Second)
		if got != 1 || !strings.Contains(msg, "no-new-privileges") {
			t.Errorf("uid %d euid %d: exit %d (stderr %q), want 1 naming no-new-privileges", ids[0], ids[1], got, msg)
		}
	}
	if n := len(b.requests()); n != 0 {
		t.Fatalf("the probe sent %d request(s) without the setuid switch", n)
	}
}

// The probe follows the builder's TASMOFLEET_BUILDER_LISTEN, so a changed port does not leave the container
// unhealthy. A wildcard or empty host means "every address", which the probe reaches on loopback; a specific host
// is dialled as it is (a builder bound to one container address does not answer on loopback). An address the
// builder could not listen on fails the check instead of guessing.
func TestProbeTargetFollowsTheListenAddress(t *testing.T) {
	cases := []struct{ listen, want string }{
		{"", "http://127.0.0.1:8095" + builderd.LivePath},
		{":9000", "http://127.0.0.1:9000" + builderd.LivePath},
		{"0.0.0.0:9000", "http://127.0.0.1:9000" + builderd.LivePath},
		{"[::]:9000", "http://127.0.0.1:9000" + builderd.LivePath},
		{"127.0.0.1:9000", "http://127.0.0.1:9000" + builderd.LivePath},
		{"10.1.2.3:9000", "http://10.1.2.3:9000" + builderd.LivePath},
		{"[::1]:9000", "http://[::1]:9000" + builderd.LivePath},
	}
	for _, c := range cases {
		got, err := liveURL(c.listen)
		if err != nil || got != c.want {
			t.Errorf("liveURL(%q) = %q, %v; want %q", c.listen, got, err, c.want)
		}
	}
	for _, bad := range []string{"garbage", "9000", ":", "127.0.0.1:"} {
		if got, err := liveURL(bad); err == nil {
			t.Errorf("liveURL(%q) = %q, want an error", bad, got)
		}
	}
	if got, msg := probe(t, envFor("garbage"), realUID, probeUID, time.Second); got != 1 || msg == "" {
		t.Errorf("listen \"garbage\": exit %d (stderr %q), want 1 with a reason", got, msg)
	}
	// ":port" end to end: the builder's default form reaches a listener on loopback
	b := newBuilder(t, http.StatusNoContent, 0)
	_, port, err := net.SplitHostPort(b.listen())
	if err != nil {
		t.Fatal(err)
	}
	if got, msg := probe(t, envFor(":"+port), realUID, probeUID, time.Second); got != 0 {
		t.Errorf("listen :%s: exit %d (stderr %q), want 0", port, got, msg)
	}
}

// The probe's default port is the builder's (cmd/tasmofleet-builder/main.go), which the image EXPOSEs and the
// deploy test ties to that default. The probe does not import the builder, so this test keeps the two from drifting:
// with another default every container without TASMOFLEET_BUILDER_LISTEN would be unhealthy.
func TestProbeDefaultPortIsTheImagesPort(t *testing.T) {
	raw, err := os.ReadFile("../../../Dockerfile.builder")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^EXPOSE (\d+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("Dockerfile.builder has no EXPOSE")
	}
	if want := "http://127.0.0.1:" + string(m[1]) + builderd.LivePath; mustURL(t, "") != want {
		t.Fatalf("default target %q, want %q", mustURL(t, ""), want)
	}
}

func mustURL(t *testing.T, listen string) string {
	t.Helper()
	u, err := liveURL(listen)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
