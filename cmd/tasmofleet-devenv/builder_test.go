package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Why (#896): the builder page and its e2e spec run against devenv's fake builder. Its images must pass the real
// custom firmware path (header family, at least 1 KiB) with the family of the env, and two builds of one profile
// must give different bytes, because the custom path refuses the same file twice.
func TestFakeBuilderImagesPassTheCustomPath(t *testing.T) {
	addr, stop, err := startFakeBuilder("../../testdata/fixtures", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "t.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	fw, err := firmware.New(firmware.Options{Dir: filepath.Join(dir, "fw"), BaseURL: "http://127.0.0.1:1", Inspect: func(h []byte) (model.ChipFamily, error) {
		info, err := fwselect.InspectImage(h)
		return info.Family, err
	}}, st)
	if err != nil {
		t.Fatal(err)
	}
	svc := builder.New(builder.Options{Store: st, Images: fw.(builder.Images), Poll: 20 * time.Millisecond})
	defer svc.Close()
	svc.Configure("http://"+addr, BuilderToken)
	ctx := context.Background()
	for _, tc := range []struct {
		env string
		fam model.ChipFamily
	}{{"tasmota32c3", model.ChipESP32C3}, {"tasmota", model.ChipESP8266}} {
		p, err := svc.CreateProfile(ctx, "adam", builder.ProfileInput{Name: tc.env, Family: tc.fam, Env: tc.env, TasmotaTag: "v15.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			deadline := time.Now().Add(20 * time.Second)
			b, err := svc.StartBuild(ctx, "adam", p.ID)
			for errors.Is(err, builder.ErrBusy) && time.Now().Before(deadline) { // the previous poller is ending
				time.Sleep(10 * time.Millisecond)
				b, err = svc.StartBuild(ctx, "adam", p.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			for b.State.Active() && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
				b, _ = svc.Build(ctx, b.ID)
			}
			if b.State != model.BuildSucceeded {
				t.Fatalf("%s: build = %+v", tc.env, b)
			}
		}
	}
}
