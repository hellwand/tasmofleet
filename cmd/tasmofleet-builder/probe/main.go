// Command tasmofleet-builder-probe is the HEALTHCHECK of the tasmofleet-builder image (#1563). It asks the builder in
// the same container for GET /v1/live, the one route without the token, and exits 0 on 204, 1 otherwise; Docker
// keeps what it prints in State.Health.Log. Healthy means only that the builder process answers on its port.
//
// Docker starts a health check with docker exec: the check gets the container's environment, the builder's token
// included, as user 65532, the user build code runs as. A process of the same user may read another one's
// /proc/<pid>/environ, so a plain check would hand the token to build code. The image installs this binary setuid
// to 65533, a user that owns nothing else: at the exec the kernel sees euid != uid and makes the process not
// dumpable, and /proc/<pid>/environ also needs the reader's uid to match the target's euid and saved uid (65533),
// so user 65532 cannot read it at any point of the probe's life. Without the switch (no-new-privileges, nosuid)
// both barriers are gone, so the probe then refuses at once and says why.
//
// It never reads TASMOFLEET_BUILDER_TOKEN and sends no Authorization header, and it prints no request or response
// body. Only the standard library: the binary runs setuid and stays as small as possible; the route's path is
// builderd.LivePath, which the test pins.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// livePath is builderd.LivePath (pinned by TestProbeIsHealthyOnlyWhenTheBuilderAnswers204).
const livePath = "/v1/live"

// defaultListen is the builder's default TASMOFLEET_BUILDER_LISTEN (cmd/tasmofleet-builder/main.go), the port the
// image EXPOSEs (pinned by TestProbeDefaultPortIsTheImagesPort).
const defaultListen = ":8095"

func main() {
	os.Exit(run(os.Getenv, os.Getuid(), os.Geteuid(), 3*time.Second, os.Stderr))
}

func run(getenv func(string) string, uid, euid int, timeout time.Duration, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "tasmofleet-builder-probe: "+format+"\n", a...) // stderr is Docker's health log; nothing else to tell
		return 1
	}
	if uid == euid {
		return fail("not running setuid (uid %d = euid %d): no-new-privileges or a nosuid mount dropped the switch, so this check process carries the container's environment, token included, readable by the build user until it exits; add --no-healthcheck or run the container without no-new-privileges", uid, euid)
	}
	u, err := liveURL(getenv("TASMOFLEET_BUILDER_LISTEN"))
	if err != nil {
		return fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return fail("%v", err)
	}
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail("GET %s: %v", u, err)
	}
	_ = resp.Body.Close() // the body is never read: the status is the whole answer
	if resp.StatusCode != http.StatusNoContent {
		return fail("GET %s answered %d, want 204", u, resp.StatusCode)
	}
	return 0
}

// liveURL turns the builder's listen address into the URL of its liveness route. An empty or unspecified host
// (":8095", "0.0.0.0:8095", "[::]:8095") listens on every address, loopback included; a specific host is dialled as
// it is.
func liveURL(listen string) (string, error) {
	if listen == "" {
		listen = defaultListen
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("TASMOFLEET_BUILDER_LISTEN %q: %w", listen, err)
	}
	if port == "" {
		return "", fmt.Errorf("TASMOFLEET_BUILDER_LISTEN %q has no port", listen)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + livePath, nil
}
