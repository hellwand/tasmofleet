package mqttbus

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
)

// LookupFunc resolves a host name to addresses. The production one is
// NetLookup; tests pass a table.
type LookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)

// NetLookup resolves through the system resolver.
func NetLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

const (
	lookupTimeout = 2 * time.Second
	lookupTTL     = 5 * time.Minute
	defaultPort   = 1883
)

// BrokerMatcher answers "is this device configured for the broker tasmofleet
// uses?". The question is only about configuration; whether the device really
// publishes there is learned from its messages. A nil matcher means no
// broker is configured and matches nothing.
type BrokerMatcher struct {
	host   string
	port   int
	lookup LookupFunc
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]lookupEntry
}

type lookupEntry struct {
	addrs []netip.Addr
	at    time.Time
}

// NewBrokerMatcher reads the broker URL through config.ParseBrokerURL, the one
// reader of a broker URL (tcp://, mqtt://, ssl://, tls://, mqtts://). An empty
// or unusable URL yields nil: no broker, nothing matches.
func NewBrokerMatcher(brokerURL string, lookup LookupFunc) *BrokerMatcher {
	b, err := config.ParseBrokerURL(brokerURL)
	if err != nil {
		return nil
	}
	if lookup == nil {
		lookup = NetLookup
	}
	return &BrokerMatcher{host: normHost(b.Host), port: b.Port, lookup: lookup, now: time.Now, cache: map[string]lookupEntry{}}
}

// normHost lower-cases a host and drops a trailing dot. An IP literal (with or without the brackets of an IPv6
// literal, an IPv4-mapped address unmapped) is reduced to its canonical text, so the compressed and the expanded
// spelling of one address compare equal; names stay as they are.
func normHost(h string) string {
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	if t := strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"); t != h {
		if a, err := netip.ParseAddr(t); err == nil {
			return a.Unmap().String()
		}
	}
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Unmap().String()
	}
	return h
}

// HostKey is the comparable form of a broker host and port (port 0 = Tasmota default 1883): the
// host lower-cased without a trailing dot, so two spellings of one name get one key.
func HostKey(host string, port int) string {
	if port == 0 {
		port = defaultPort
	}
	return net.JoinHostPort(normHost(host), strconv.Itoa(port))
}

// SameConfigured reports whether two broker settings as devices hold them (host and port, port 0 = Tasmota default
// 1883) name one broker by the same rule as Same: the same host (case-insensitive, without a trailing dot) and the
// same port or the default pair 1883/8883 (samePort, #1634). It does not resolve names; an empty host matches nothing.
func SameConfigured(h1 string, p1 int, h2 string, p2 int) bool {
	if p1 == 0 {
		p1 = defaultPort
	}
	if p2 == 0 {
		p2 = defaultPort
	}
	h1, h2 = normHost(h1), normHost(h2)
	return h1 != "" && h1 == h2 && samePort(p1, p2)
}

// Configured reports whether a broker is configured.
func (m *BrokerMatcher) Configured() bool { return m != nil }

// Same reports whether a device configured for host:port (port 0 = Tasmota
// default 1883) talks to our broker: the same port (samePort) and either the
// same host name (case-insensitive) or at least one common resolved address.
func (m *BrokerMatcher) Same(host string, port int) bool {
	if m == nil {
		return false
	}
	host = normHost(host)
	if host == "" {
		return false
	}
	if port == 0 {
		port = defaultPort
	}
	if !samePort(port, m.port) {
		return false
	}
	if host == m.host {
		return true
	}
	theirs := m.resolve(host)
	if len(theirs) == 0 {
		return false
	}
	for _, a := range m.resolve(m.host) {
		for _, b := range theirs {
			if a == b {
				return true
			}
		}
	}
	return false
}

// samePort reports whether two broker ports name the same broker. Besides an
// equal port, the default pair 1883 (plain) and 8883 (TLS) counts as one: a
// broker usually serves both listeners, and since #856 TasmoFleet can use the
// TLS one while the devices stay on 1883 (#1634). The rule reads only the port
// pair, not the URL's TLS flag, so it holds in both directions. Any other pair
// needs the exact port or broker-alias evidence (#597).
func samePort(a, b int) bool {
	if a == b {
		return true
	}
	return a == config.MQTTPort && b == config.MQTTTLSPort || a == config.MQTTTLSPort && b == config.MQTTPort
}

func (m *BrokerMatcher) resolve(host string) []netip.Addr {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}
	}
	m.mu.Lock()
	c, ok := m.cache[host]
	m.mu.Unlock()
	if ok && m.now().Sub(c.at) < lookupTTL {
		return c.addrs
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	addrs, err := m.lookup(ctx, host)
	if err != nil {
		addrs = nil // unresolved: not provably the same broker
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}
	m.mu.Lock()
	m.cache[host] = lookupEntry{addrs: addrs, at: m.now()}
	m.mu.Unlock()
	return addrs
}
