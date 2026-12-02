package store

import (
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
)

// An unknown mode is refused, and the error names no mode value: the text reaches logs and must not
// carry anything that reads as a password (#1418).
func TestSealMQTTPasswordUnknownModeErrorText(t *testing.T) {
	s, _, _ := newStore(t)
	_, err := s.sealMQTTPassword(model.MQTTPasswordMode("secret-looking"), "plain")
	if err == nil {
		t.Fatal("unknown mode accepted")
	}
	if got, want := err.Error(), "store: unknown MQTT password mode"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if strings.Contains(err.Error(), "secret-looking") {
		t.Errorf("error echoes the mode: %v", err)
	}
}
