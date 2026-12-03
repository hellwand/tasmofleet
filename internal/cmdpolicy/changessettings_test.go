package cmdpolicy

import "testing"

// Why (#1492): a bulk command result says "Settings changed" or "Done", and a Backlog is the form's own way to send
// several commands at once. The word has to follow what the parts do: a Backlog that stores a value changed settings,
// one that only switches a relay and paces itself did not. A bare command only answers (Tasmota stores only when an
// argument came), and Status, Power, Restart and Delay store nothing. The word is wording only: routing and
// authorisation stay with Classify.
func TestChangesSettings(t *testing.T) {
	for cmd, want := range map[string]bool{
		"TelePeriod 60":                           true,
		"SO19 1":                                  true,
		"SetOption19 1":                           true,
		"Template {\"NAME\":\"x\"}":               true,
		"Backlog TelePeriod 60; Power1 on":        true,
		"Backlog Power1 on; TelePeriod 60":        true, // not only the first part
		"Backlog0 TelePeriod 60":                  true,
		"Backlog Backlog TelePeriod 60":           true, // the device strips repeated prefixes
		"Backlog Power1 on;; BacklogTelePeriod 5": true, // blank part skipped, glued prefix stripped
		"Backlog Power1 off; Delay 10; Power1 on": false,
		"Backlog TelePeriod; Status 1":            false, // a bare TelePeriod only asks
		"Backlog":                                 false,
		"TelePeriod":                              false,
		"Power1 on":                               false,
		"Power0 on":                               false,
		"Delay 10":                                false, // paces a Backlog, stores nothing the person set
		"Status 12":                               false,
		"Status 0":                                false,
		"Restart 99":                              false,
		"Restart 1":                               false,
		"Backlog Status 5; Status 11":             false,
		"":                                        false,
		"TelePeriod 60\x00":                       false, // refused by the policy: never sent
	} {
		if got := ChangesSettings(cmd); got != want {
			t.Errorf("ChangesSettings(%q) = %v, want %v", cmd, got, want)
		}
	}
}
