// Package hassupervisor asks the Home Assistant Supervisor, inside a Home Assistant app only (#444). It is one
// of the few places that make outbound requests: to the fixed host "supervisor" on Home Assistant's own network,
// with the token the Supervisor gave the app, no proxy, no redirects.
package hassupervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/clock"
)

// URL is the Supervisor's API as every app reaches it.
const URL = "http://supervisor"

// MinVersion is the oldest Supervisor that strips the X-Remote-User-Groups a client sent and sets its own. Behind an
// older one a user could claim to be an administrator.
const MinVersion = "2026.10.4"

const (
	askTimeout = 5 * time.Second
	askEvery   = 10 * time.Second // while the answer is no: an updated Supervisor is noticed without a restart
	askAgain   = time.Hour        // after a yes: a Supervisor can be put back to an older version while the app runs
	maxAnswer  = 64 << 10
)

// Client asks the Supervisor's API.
type Client struct {
	base, token string
	http        *http.Client
}

// New returns a client for base (URL outside tests) and the app's SUPERVISOR_TOKEN.
func New(base, token string) *Client {
	return &Client{base: base, token: token, http: &http.Client{
		Timeout:       askTimeout,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Version is the Supervisor's version. GET /info needs no permission in the app's config.yaml.
func (c *Client) Version(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/info", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("supervisor: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // read to the limit below
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("supervisor: GET /info: %s", resp.Status)
	}
	var a struct {
		Data struct {
			Supervisor string `json:"supervisor"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&a); err != nil {
		return "", fmt.Errorf("supervisor: GET /info: %w", err)
	}
	if a.Data.Supervisor == "" {
		return "", errors.New("supervisor: GET /info names no version")
	}
	return a.Data.Supervisor, nil
}

// AtLeast compares two versions of the form year.month.patch; what follows the patch number (".dev0412") does not
// count. A version it cannot read is not at least anything.
func AtLeast(version, minimum string) bool {
	v, ok1 := parse(version)
	m, ok2 := parse(minimum)
	if !ok1 || !ok2 {
		return false
	}
	for i := range v {
		if v[i] != m[i] {
			return v[i] > m[i]
		}
	}
	return true
}

func parse(s string) (v [3]int, ok bool) {
	parts := strings.SplitN(s, ".", 4)
	if len(parts) < 3 {
		return v, false
	}
	for i := range v {
		p := parts[i]
		if i == 2 { // "9dev": the development build of 99.9.9
			p = p[:len(p)-len(strings.TrimLeft(p, "0123456789"))]
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// Gate says whether the Supervisor in front of the ingress listener is new enough. It asks on demand, at most every
// 10 seconds while the answer is no and once an hour after a yes. No answer does not end a yes: a Supervisor that
// restarts must not lock the administrators out.
type Gate struct {
	c     *Client
	clock clock.Clock

	mu      sync.Mutex
	asked   time.Time
	version string
	err     error
	ok      bool
}

// NewGate returns a gate that has not asked yet.
func NewGate(c *Client, clk clock.Clock) *Gate { return &Gate{c: c, clock: clk} }

// Answer is what a Check found. Fresh is true for the one request that asked the Supervisor.
type Answer struct {
	OK      bool
	Version string
	Err     error // why the version is unknown
	Fresh   bool
}

// Check returns the current answer and asks the Supervisor when it is due.
func (g *Gate) Check(ctx context.Context) Answer {
	g.mu.Lock()
	defer g.mu.Unlock()
	wait := askEvery
	if g.ok {
		wait = askAgain
	}
	if !g.asked.IsZero() && g.clock.Now().Sub(g.asked) < wait {
		return Answer{OK: g.ok, Version: g.version, Err: g.err}
	}
	// The answer is shared by every request that waits here, so one that is given up must not end it for all.
	version, err := g.c.Version(context.WithoutCancel(ctx))
	g.asked = g.clock.Now()
	if err == nil || !g.ok {
		g.version, g.err = version, err
		g.ok = err == nil && AtLeast(version, MinVersion)
	}
	return Answer{OK: g.ok, Version: g.version, Err: g.err, Fresh: true}
}
