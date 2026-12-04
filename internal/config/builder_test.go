package config

import "testing"

// Why (#896): the builder address decides where profile files with Wi-Fi and MQTT passwords are sent. Only an
// http:// or https:// address with a host may be stored (the client accepts both; https is the remedy for a builder
// on another host), never a login inside the address, and an empty address must stay valid: it means off.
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
