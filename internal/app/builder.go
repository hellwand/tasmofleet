package app

import (
	"context"

	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/firmware"
)

// setupBuilder creates the firmware builder service (#896). It is off until BUILDER_URL and a token bound to it
// are set on the settings page; applyLiveSettings follows later changes. Builds a previous run left active are
// ended here; run stops the running build on its way out, before the store closes. No goroutine runs while no
// build does.
// Without the firmware cache (no FIRMWARE_BASE_URL) builds are refused: there is nowhere to keep the image. The cache's
// release index tells the profiles that follow releases (#898) which release is the newest.
func (a *runtime) setupBuilder(ctx context.Context) {
	var images builder.Images
	if c, ok := a.cache.(builder.Images); ok {
		images = c
	}
	var index firmware.CachedLister
	if c, ok := a.cache.(firmware.CachedLister); ok {
		index = c
	}
	a.builder = builder.New(builder.Options{Store: a.svc.Store, Images: images, Index: index, Audit: a.svc.Audit, Log: a.log.With("component", "builder")})
	c := a.svc.Sys.Snapshot()
	a.builder.Configure(c.BuilderURL, c.BuilderToken)
	if err := a.builder.Recover(ctx); err != nil {
		a.log.Warn("firmware builder: ending the builds of the previous run", "err", err)
	}
}
