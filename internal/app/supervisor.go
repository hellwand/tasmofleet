package app

import (
	"context"
	"log/slog"

	"github.com/hellwand/tasmofleet/internal/hassupervisor"
)

// supervisorURL is hassupervisor.URL; only tests change it (they have no host of that name).
var supervisorURL = hassupervisor.URL

// supervisorGate is auth.Options.IngressGate inside a Home Assistant app (#444): nobody gets in through the sidebar
// until the Supervisor has said that it is a version whose user headers can be believed. Not being able to ask is a
// no as well. The health checks stay open, or the watchdog would restart the app over and over.
func supervisorGate(g *hassupervisor.Gate, log *slog.Logger) func(context.Context) (title, text string) {
	return func(ctx context.Context) (string, string) {
		ok, version, err := g.Check(ctx)
		switch {
		case ok:
			return "", ""
		case err != nil:
			log.Warn("the Home Assistant Supervisor did not say its version; nobody gets in through the sidebar", "err", err)
			return "Home Assistant Supervisor not reachable", "TasmoFleet could not ask the Home Assistant Supervisor for its version, so it lets nobody in through the sidebar. Reload this page in a moment."
		}
		log.Warn("the Home Assistant Supervisor is too old; nobody gets in through the sidebar", "version", version, "minimum", hassupervisor.MinVersion)
		return "Update the Home Assistant Supervisor", "TasmoFleet needs Supervisor " + hassupervisor.MinVersion + " or later to tell administrators from other users. This one is " + version + ". Update it in Home Assistant under Settings, System, Updates, then reload this page."
	}
}
