package main

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

const token = "0123456789abcdef0123456789abcdef"

// A short token can be guessed by a peer on the network, and the token is all that guards running code in the
// builder; so the builder refuses to start with one, and the refusal does not print it.
func TestShortTokenIsRefusedWithoutBeingPrinted(t *testing.T) {
	for _, tok := range []string{"", "short-secret-token", token[:31]} {
		_, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": tok}), 8)
		if err == nil {
			t.Fatalf("token of %d characters accepted", len(tok))
		}
		if tok != "" && strings.Contains(err.Error(), tok) {
			t.Fatalf("the error prints the token: %v", err)
		}
	}
}

// The defaults leave half the CPUs to the host and give a cold toolchain download time to finish.
func TestDefaults(t *testing.T) {
	s, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": token}), 8)
	if err != nil {
		t.Fatal(err)
	}
	if s.token != token || s.listen != ":8095" || s.jobs != 4 || s.timeout != 45*time.Minute {
		t.Fatalf("settings = %+v", s)
	}
	if s, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": token}), 1); err != nil || s.jobs != 1 {
		t.Fatalf("one CPU: jobs = %d %v, want 1", s.jobs, err)
	}
}

func TestSettingsFromTheEnvironment(t *testing.T) {
	s, err := loadSettings(env(map[string]string{
		"TASMOFLEET_BUILDER_TOKEN": token, "TASMOFLEET_BUILDER_LISTEN": "127.0.0.1:9000",
		"TASMOFLEET_BUILDER_JOBS": "6", "TASMOFLEET_BUILDER_TIMEOUT": "90m",
	}), 8)
	if err != nil {
		t.Fatal(err)
	}
	if s.listen != "127.0.0.1:9000" || s.jobs != 6 || s.timeout != 90*time.Minute {
		t.Fatalf("settings = %+v", s)
	}
}

// A typo must stop the builder at startup rather than run builds with a silent default.
func TestBadJobsAndTimeoutAreRefused(t *testing.T) {
	for k, v := range map[string][]string{
		"TASMOFLEET_BUILDER_JOBS":    {"0", "-2", "four", "1.5"},
		"TASMOFLEET_BUILDER_TIMEOUT": {"0s", "-5m", "45", "soon"},
	} {
		for _, bad := range v {
			if _, err := loadSettings(env(map[string]string{"TASMOFLEET_BUILDER_TOKEN": token, k: bad}), 8); err == nil {
				t.Errorf("%s=%s accepted", k, bad)
			}
		}
	}
}
