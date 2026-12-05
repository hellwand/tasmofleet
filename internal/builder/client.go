package builder

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

// Timeouts of the calls to the builder. A build runs in the background and is polled, so no call is long except
// the image download.
const (
	requestTimeout = 30 * time.Second
	imageTimeout   = 5 * time.Minute
	removeTimeout  = 10 * time.Second
	healthTimeout  = 10 * time.Second // the health check runs in the index refresher and before a build is sent
)

// Caps on what TasmoFleet reads from the builder.
const (
	maxJSON     = 64 << 10 // a status or created answer
	maxErrBody  = 4 << 10  // an error answer: only its short error field is used
	maxLogChunk = 1 << 20  // one poll of the log; the rest comes with the next poll
	maxErrText  = 200      // runes of a builder text kept, counted after redaction (redactor.errText)
)

// remoteError is an answer of the builder other than the expected one: its status code and the short error field
// of builderapi.ErrorBody (at most maxErrBody), without control characters. A raw body is never kept: a
// misdirected address or a proxy can echo the request, which holds the profile files. The field is not cut here:
// the service redacts it before it cuts it (redactor.errText), so a password across the cut leaves no half.
type remoteError struct {
	status int
	msg    string
}

func (e *remoteError) Error() string {
	if e.msg == "" {
		return fmt.Sprintf("the builder answered %d", e.status)
	}
	return fmt.Sprintf("the builder answered %d: %s", e.status, e.msg)
}

// isNotFound reports whether the builder does not know the build (it restarted, which forgets every build).
func isNotFound(err error) bool {
	var re *remoteError
	return errors.As(err, &re) && re.status == http.StatusNotFound
}

// client talks to one builder address with one token. It is replaced, never changed, when the settings change.
type client struct {
	base  string // without a trailing slash
	token string
	hc    *http.Client
}

// newClient accepts an http:// or https:// address with a host and no user info, and http:// only to a local host
// (builderapi.PlainHTTPHost); config validates the same. The client uses no proxy from the environment (the token
// and the profile files go to this address only) and follows no redirect. Over http:// it also dials only a local
// address (plainDial), because a single-label name can resolve to any address.
func newClient(rawURL, token string, roots *x509.CertPool) (*client, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("builder: the address must be http:// or https:// with a host")
	}
	if u.Scheme == "http" && !builderapi.PlainHTTPHost(u.Hostname()) {
		return nil, errors.New("builder: " + builderapi.PlainHTTPRule)
	}
	tr := &http.Transport{
		Proxy:                 nil,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: requestTimeout,
		MaxIdleConns:          2,
		IdleConnTimeout:       time.Minute,
	}
	if u.Scheme == "http" {
		tr.DialContext = (&net.Dialer{Timeout: requestTimeout, Control: plainDial}).DialContext
	}
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &client{base: strings.TrimRight(u.String(), "/"), token: token, hc: hc}, nil
}

// plainDial refuses a plain-HTTP connection to an address outside builderapi.PlainHTTPAddr. It runs after the name
// is resolved and before the connection is made, so nothing is sent to such an address.
func plainDial(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !builderapi.PlainHTTPAddr(ap.Addr()) {
		return errors.New("builder: the address resolved to a host that is not local; " + builderapi.PlainHTTPRule)
	}
	return nil
}

// do sends one request and returns the response when its status is want; any other status is a *remoteError
// and the body is closed.
func (c *client) do(ctx context.Context, method, path string, body io.Reader, want int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }() // the answer is read below; a failed close loses nothing
	var eb builderapi.ErrorBody
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxErrBody)).Decode(&eb) // not JSON: the status alone says enough
	return nil, &remoteError{status: resp.StatusCode, msg: cleanText(eb.Error)}
}

// cleanText drops control characters from a text of the builder.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func (c *client) getJSON(ctx context.Context, method, path string, body io.Reader, want int, v any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.do(ctx, method, path, body, want)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read below
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(v); err != nil {
		return fmt.Errorf("the builder sent an answer that is not %T", v)
	}
	return nil
}

// create starts a build and returns the builder's id of it.
func (c *client) create(ctx context.Context, req builderapi.BuildRequest) (string, error) {
	b, _ := json.Marshal(req) //nolint:errchkjson // strings and a map of strings always marshal
	var out builderapi.BuildCreated
	if err := c.getJSON(ctx, http.MethodPost, "/v1/builds", strings.NewReader(string(b)), http.StatusAccepted, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("the builder did not name the build")
	}
	return out.ID, nil
}

// health asks the builder what it can build and whether a build runs (#898). The same address, token and rules as
// every other call; it sends no profile file.
func (c *client) health(ctx context.Context) (builderapi.Health, error) {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	var out builderapi.Health
	err := c.getJSON(ctx, http.MethodGet, "/v1/health", nil, http.StatusOK, &out)
	return out, err
}

func (c *client) status(ctx context.Context, id string) (builderapi.Build, error) {
	var out builderapi.Build
	err := c.getJSON(ctx, http.MethodGet, "/v1/builds/"+url.PathEscape(id), nil, http.StatusOK, &out)
	return out, err
}

// logFrom reads the build log from byte offset from, at most maxLogChunk bytes.
func (c *client) logFrom(ctx context.Context, id string, from int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, "/v1/builds/"+url.PathEscape(id)+"/log?from="+strconv.FormatInt(from, 10), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }() // read below
	return io.ReadAll(io.LimitReader(resp.Body, maxLogChunk))
}

// image opens the image of a finished build. Closing the reader ends the request.
func (c *client) image(ctx context.Context, id string) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, imageTimeout)
	resp, err := c.do(ctx, http.MethodGet, "/v1/builds/"+url.PathEscape(id)+"/image", nil, http.StatusOK) //nolint:bodyclose // the caller closes the returned reader, which closes the body
	if err != nil {
		cancel()
		return nil, err
	}
	return cancelOnClose{ReadCloser: resp.Body, cancel: cancel}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// remove cancels the build on the builder if it still runs and deletes its log and image there (they hold the
// unredacted output and the passwords compiled into the image). ctx is not cancelled with the build: removing is
// the clean-up of a build that has ended or is being stopped.
func (c *client) remove(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodDelete, "/v1/builds/"+url.PathEscape(id), nil, http.StatusNoContent)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
