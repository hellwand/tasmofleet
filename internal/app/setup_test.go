package app

import (
	"context"
	"testing"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// Why (#1378): web.SetupService.Done means "the setup was finished or skipped", and the web layer decides from it
// whether finishing the setup starts a new installation in Simple mode (#1051). The service also counted device
// networks as done, so a fresh container that sets TASMOFLEET_DEVICE_NETWORKS looked like an upgrade and ended its
// setup in Full. The marker alone is "done"; whether networks are configured is its own question
// (NetworksConfigured), which the dashboard asks so that an environment-configured install is still not pushed
// into the setup. Finishing the setup is what ends it, and a restart keeps it.
func TestSetupIsDoneOnlyWhenFinishedNotWhenNetworksCameFromTheEnvironment(t *testing.T) {
	cfg, err := config.Load([]string{"TASMOFLEET_DATA_DIR=/nonexistent-tasmofleet-test", "TASMOFLEET_CONFIG_FILE=/dev/null", "TASMOFLEET_AUTH_MODE=header",
		"TASMOFLEET_TRUSTED_PROXIES=172.31.12.20/32", "TASMOFLEET_OPERATOR_GROUPS=ops", "TASMOFLEET_DEVICE_NETWORKS=192.168.7.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]store.SystemSetting{}
	open := func() *setupService {
		sys, err := sysconfig.New(context.Background(), sysconfig.Options{Base: cfg, Store: &memSettings{rows: rows}, Audit: nopAudit{}})
		if err != nil {
			t.Fatal(err)
		}
		return newSetupService(sys)
	}
	s := open()
	if !s.NetworksConfigured() {
		t.Fatal("the environment's networks must be configured (the test would prove nothing otherwise)")
	}
	if s.Done() {
		t.Error("networks imported from the environment must not count as a finished setup: the install is new and starts in Simple")
	}
	if err := s.Finish(context.Background(), "admin"); err != nil {
		t.Fatal(err)
	}
	if !s.Done() || !open().Done() {
		t.Error("a finished setup is done, and stays done after a restart")
	}
}
