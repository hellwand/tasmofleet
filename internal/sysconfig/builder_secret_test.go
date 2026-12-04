package sysconfig

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/store"
)

// Why (#896): BUILDER_URL decides where the profile files (with Wi-Fi and MQTT passwords) and the builder token
// go. Changing it must need a step-up, and the stored token must stay bound to the exact address it was entered
// for: otherwise an admin session could point the address at a host of its own and collect the token with the
// next build. Both apply live (no restart), so the event of a save carries them.
func TestBuilderTokenIsBoundToItsAddressAndTheAddressNeedsAStepUp(t *testing.T) {
	svc, _ := newSvc(t, newMem())
	var ev *Event
	svc.Subscribe(func(e Event) { ev = &e })
	apply := func(v map[string]string, clear ...string) (*Event, error) {
		ev = nil
		_, err := svc.Apply(context.Background(), Request{Actor: "admin", Values: v, Clear: clear, StepUp: stepped})
		return ev, err
	}
	var su *StepUpRequiredError
	if _, err := svc.Apply(context.Background(), Request{Actor: "admin", Values: map[string]string{"BUILDER_URL": "http://builder:8095"}, StepUp: StepUp{Possible: true}}); !errors.As(err, &su) {
		t.Fatalf("setting the builder address without a step-up: %v, want StepUpRequiredError", err)
	}
	if _, err := apply(map[string]string{"BUILDER_URL": "http://builder:8095", "BUILDER_TOKEN": "tok-1"}); err != nil {
		t.Fatal(err)
	}
	if ev == nil || ev.New.BuilderURL != "http://builder:8095" || ev.New.BuilderToken != "tok-1" {
		t.Fatalf("event = %+v; the running builder client follows it", ev)
	}
	if f, _ := Lookup("BUILDER_TOKEN"); !f.Secret || f.Apply != Live {
		t.Errorf("BUILDER_TOKEN field = %+v, want a live secret", f)
	}
	var ve *ValidationError
	for _, u := range []string{"https://evil.example:8095", "https://builder:8095", "http://builder:8096", "http://builder:8095/x"} {
		if _, err := apply(map[string]string{"BUILDER_URL": u}); !errors.As(err, &ve) || ve.Fields["BUILDER_TOKEN"] == "" {
			t.Errorf("%s without the token: %v, want the token asked for again", u, err)
		}
	}
	if got := svc.Snapshot(); got.BuilderURL != "http://builder:8095" || got.BuilderToken != "tok-1" {
		t.Fatalf("a refused save changed something: url %q token set %v", got.BuilderURL, got.BuilderToken != "")
	}
	if _, err := apply(map[string]string{"BUILDER_URL": "https://builder.example"}, "BUILDER_TOKEN"); err != nil {
		t.Fatalf("a new address with the token removed: %v", err)
	}
	if got := svc.Snapshot(); got.BuilderToken != "" {
		t.Fatal("the token followed the address to another host")
	}
	c, dropped, err := svc.Preview(map[string]string{"BUILDER_URL": "http://other"})
	if err != nil || c.BuilderToken != "" || len(dropped) != 0 {
		t.Fatalf("preview: %v %v", err, dropped)
	}
}

// Why (#896): a token that cannot be opened (another secret.key) must turn the builder off, not send the profile
// files to the builder without a token; a token stored for another address must not be used, and the log must not
// print the address (a path or a host can be private), only that it changed.
func TestUnreadableOrForeignBuilderTokenTurnsTheBuilderOff(t *testing.T) {
	st := newMem()
	st.rows["BUILDER_URL"] = store.SystemSetting{Key: "BUILDER_URL", Value: "http://builder:8095"}
	st.rows["BUILDER_TOKEN"] = store.SystemSetting{Key: "BUILDER_TOKEN", Secret: true, Unreadable: true}
	s, _ := newSvc(t, st)
	if got := s.Snapshot(); got.BuilderURL != "" || got.BuilderToken != "" {
		t.Fatalf("an unreadable token left the builder on: url %q", got.BuilderURL)
	}

	st = newMem()
	st.rows["BUILDER_URL"] = store.SystemSetting{Key: "BUILDER_URL", Value: "https://builder-secret-path.lan:8095"}
	st.rows["BUILDER_TOKEN"] = store.SystemSetting{Key: "BUILDER_TOKEN", Value: "tok", Secret: true, Target: "https://old.lan:8095"}
	var buf bytes.Buffer
	cfg, err := loadCfg(baseEnv())
	if err != nil {
		t.Fatal(err)
	}
	s, err = New(context.Background(), Options{Base: cfg, Store: st, Audit: &memAudit{}, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot(); got.BuilderToken != "" {
		t.Fatal("a token entered for another address was used")
	}
	if strings.Contains(buf.String(), "builder-secret-path") || strings.Contains(buf.String(), "old.lan") || !strings.Contains(buf.String(), "BUILDER_TOKEN") {
		t.Fatalf("log: %s", buf.String())
	}
}
