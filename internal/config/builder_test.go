package config

import (
	"strings"
	"testing"
)

// Why (#896, #895): the builder address decides where profile files with Wi-Fi and MQTT passwords are sent. Only an
// http:// or https:// address with a host may be stored, never a login inside the address, and an empty address
// must stay valid: it means off. Plain http:// is refused for any host that is not local (a single-label name, a
// loopback, private or link-local IP): there the passwords and the token would cross other networks in clear, and
// https:// is the remedy. A number spelled as a name (134744072 is 8.8.8.8 to some resolvers) is no local name.
func TestBuilderURLIsHTTPOrHTTPSWithAHostOnly(t *testing.T) {
	cases := []struct {
		url, token string
		key        string // "" = valid
	}{
		{"", "", ""},
		{"http://tasmofleet-builder:8095", "t", ""},
		{"https://builder.example/prefix", "t", ""},
		{"ftp://builder:8095", "", "BUILDER_URL"},
		{"tasmofleet-builder:8095", "", "BUILDER_URL"},
		{"http://", "", "BUILDER_URL"},
		{"http://u:p@builder:8095", "", "BUILDER_URL"},
		{"http://builder:8095/?x=1", "", "BUILDER_URL"},
		{"http://builder:8095/#x", "", "BUILDER_URL"},
		{"http://builder:8095", "a\r\nX-Evil: 1", "BUILDER_TOKEN"},
		// #895: plain http:// carries the token and the profile passwords in clear, so only to a local builder.
		{"http://localhost:8095", "t", ""},
		{"http://127.0.0.1:8095", "t", ""},
		{"http://192.168.1.20:8095", "t", ""},
		{"http://172.18.0.2:8095", "t", ""},
		{"http://[fd12::2]:8095", "t", ""},
		{"http://[fe80::2%25eth0]:8095", "t", ""},
		{"http://169.254.1.2:8095", "t", ""},
		{"https://8.8.8.8:8095", "t", ""},
		{"https://builder.lan:8095", "t", ""},
		{"http://8.8.8.8:8095", "t", "BUILDER_URL"},
		{"http://[::ffff:8.8.8.8]:8095", "t", "BUILDER_URL"},
		{"http://[2001:db8::1]:8095", "t", "BUILDER_URL"},
		{"http://100.64.0.1:8095", "t", "BUILDER_URL"},
		{"http://builder.lan:8095", "t", "BUILDER_URL"},
		{"http://builder.example.com", "t", "BUILDER_URL"},
		{"http://134744072:8095", "t", "BUILDER_URL"},
		{"http://0x08080808:8095", "t", "BUILDER_URL"},
	}
	for _, tc := range cases {
		c := Config{BuilderURL: tc.url, BuilderToken: tc.token}
		var got []string
		c.validateBuilder(func(key, _ string) { got = append(got, key) })
		switch {
		case tc.key == "" && len(got) != 0:
			t.Errorf("%q: unexpected errors %v", tc.url, got)
		case tc.key != "" && (len(got) != 1 || got[0] != tc.key):
			t.Errorf("%q: errors %v, want only %s", tc.url, got, tc.key)
		}
	}
}

// Why (#895): the usual refused address is a builder on the LAN by a host name with a dot (http://builder.lan:8095).
// A refusal that only states the rule leaves the admin guessing; the message names the ways out in plain words: the
// builder's IP address, a Docker service name, or https:// behind a reverse proxy. It never repeats the address.
func TestPlainHTTPRefusalNamesTheWayOut(t *testing.T) {
	c := Config{BuilderURL: "http://builder.lan:8095", BuilderToken: "t"}
	var msgs []string
	c.validateBuilder(func(_, msg string) { msgs = append(msgs, msg) })
	if len(msgs) != 1 {
		t.Fatalf("messages = %q, want one", msgs)
	}
	for _, want := range []string{"IP address", "http://192.168.1.20:8095", "Docker service name", "reverse proxy", "https://"} {
		if !strings.Contains(msgs[0], want) {
			t.Errorf("message %q does not say %q", msgs[0], want)
		}
	}
	if strings.Contains(msgs[0], "builder.lan") {
		t.Errorf("message %q repeats the address", msgs[0])
	}
}
