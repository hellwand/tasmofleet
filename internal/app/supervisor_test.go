package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/config"
)

// Why (#444): behind a Supervisor older than 2026.10.4 a user can send "X-Remote-User-Groups: system-admin" and be an
// administrator of the whole fleet. The real Run in the Home Assistant profile must refuse exactly that request, also
// while the Supervisor does not answer, keep the watchdog's health check at 200, and let the same person in once the
// Supervisor is new enough.
func TestAnOldSupervisorLetsNobodyIn(t *testing.T) {
	var version atomic.Value
	version.Store("")
	sup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := version.Load().(string)
		if v == "" || r.Header.Get("Authorization") != "Bearer app-token" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"result":"ok","data":{"supervisor":"`+v+`"}}`) // test response
	}))
	defer sup.Close()
	old := supervisorURL
	supervisorURL = sup.URL
	defer func() { supervisorURL = old }()

	for _, tc := range []struct{ version, want string }{
		{"", "Home Assistant Supervisor did not answer"},
		{"2026.9.1", "This one is 2026.9.1"},
		{"2026.12.0", ""},
	} {
		version.Store(tc.version)
		direct, ingress := freeAddr(t), freeAddr(t)
		cfg, err := config.Load([]string{
			"TASMOFLEET_DATA_DIR=" + t.TempDir(), "TASMOFLEET_CONFIG_FILE=/dev/null", "TASMOFLEET_AUTH_MODE=local",
			"TASMOFLEET_LISTEN=" + direct, "TASMOFLEET_ALLOW_INSECURE_HTTP=true",
			"TASMOFLEET_INGRESS_LISTEN=" + ingress, "TASMOFLEET_INGRESS_PEER=127.0.0.2",
		})
		if err != nil {
			t.Fatal(err)
		}
		cfg.HAProfile, cfg.SupervisorToken = true, "app-token" // what Load sets with SUPERVISOR_TOKEN and /data/options.json
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg) }()
		supervisor := fromAddr("127.0.0.2")
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ingress+"/healthz", nil)
			if resp, err := supervisor.Do(req); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q: /healthz is not 200", tc.version)
			}
		}
		// Behind a new Supervisor the first administrator of a new installation is sent to the setup.
		r := call(t, supervisor, http.MethodGet, "http://"+ingress+"/", nil, haHeaders)
		if tc.want == "" && r.code != http.StatusSeeOther || tc.want != "" && (r.code != http.StatusServiceUnavailable || !strings.Contains(r.body, tc.want)) {
			t.Errorf("Supervisor %q: %d %s", tc.version, r.code, r.body)
		}
		stop()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}
