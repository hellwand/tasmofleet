package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/builderd"
)

// BuilderToken is the token of devenv's fake firmware builder (DEVENV_BUILDER_TOKEN).
const BuilderToken = "devenv-builder-token-0123456789abcdef"

// fakeImageSize is the size of an image the fake builder writes: above the custom path's minimum of 1 KiB, far
// below its caps.
const fakeImageSize = 2048

// startFakeBuilder runs the real builder API (internal/builderd) with a fake git and a fake PlatformIO, so the
// builder pages and specs work without a toolchain or the internet (#896). A build takes about a second and writes
// the header fixture of its env (testdata/fixtures/firmware-headers) padded with zeros, with the build id in the
// padding so that two builds never give the same bytes (the custom path refuses identical files).
func startFakeBuilder(fixtures, bind string) (addr string, stop func(), err error) {
	dir, err := os.MkdirTemp("", "tasmofleet-devenv-builder-")
	if err != nil {
		return "", nil, err
	}
	b, err := builderd.New(builderd.Config{Token: BuilderToken, WorkDir: filepath.Join(dir, "work"), CacheDir: filepath.Join(dir, "cache"),
		Jobs: 1, Timeout: time.Minute, Version: "devenv", PlatformIO: "fake", Source: fakeTree{}, Runner: fakePIO{fixtures: fixtures}})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort(bind, "0"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	srv := &http.Server{Handler: b.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return l.Addr().String(), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = b.Close(ctx)
		_ = srv.Close()
		_ = os.RemoveAll(dir)
	}, nil
}

// startBuilder starts the fake builder where builderd runs and returns the lines devenv prints for it. builderd
// refuses to start outside Linux (it cannot hide its token from build processes there), so on any other goos devenv
// starts no builder and prints no builder lines: devenv and the other e2e specs still run there, and the builder
// spec skips. The lines are not TASMOFLEET_ variables: a spec that needs the builder sets it, every other run keeps
// it off as in a default install.
func startBuilder(goos, fixtures, bind string) (vars string, stop func(), err error) {
	if goos != "linux" {
		return "", func() {}, nil
	}
	addr, stop, err := startFakeBuilder(fixtures, bind)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("DEVENV_BUILDER_URL=http://%s\nDEVENV_BUILDER_TOKEN=%s\n", addr, BuilderToken), stop, nil
}

// fakeTree is a Tasmota tree with only the sample files the builder places the profile files next to and the
// version header, which a development build reads: every development build is 16.0.0.1 at fakeCommit.
type fakeTree struct{}

// fakeCommit is the commit every fake tree reports.
const fakeCommit = "0000000000000000000000000000000000c0ffee"

func (fakeTree) Fetch(_ context.Context, tag, dir string, log io.Writer) error {
	for p, content := range map[string]string{
		"tasmota/user_config_override_sample.h": "", "platformio_tasmota_cenv_sample.ini": "",
		"tasmota/include/local_ca_descriptor_sample.h": "", "tasmota/include/local_ca_data_sample.h": "",
		"tasmota/include/tasmota_version.h": "const uint32_t TASMOTA_VERSION = 0x10000001;   // 16.0.0.1\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0o600); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(log, "devenv: fake clone of Tasmota %s\n", tag)
	return err
}

func (fakeTree) Commit(context.Context, string) (string, error) { return fakeCommit, nil }

// fakePIO stands in for "pio run -e <env>".
type fakePIO struct{ fixtures string }

func (f fakePIO) Run(ctx context.Context, dir string, argv, _ []string, out io.Writer) error {
	// The env names the image file and a fixture: checked here like in builderd, where it is used.
	env := argv[slices.Index(argv, "-e")+1]
	if !builderapi.EnvPattern.MatchString(env) {
		return fmt.Errorf("devenv: fake pio refuses env %q", env)
	}
	if _, err := fmt.Fprintf(out, "devenv: fake build of env %s\nCompiling .pio/build/%s/src/tasmota.ino.cpp.o\n", env, env); err != nil {
		return err
	}
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return ctx.Err()
	}
	hdr, err := f.header(env)
	if err != nil {
		return err
	}
	img := make([]byte, fakeImageSize)
	copy(img, hdr)
	copy(img[fakeImageSize/2:], "devenv build "+filepath.Base(filepath.Dir(dir))) // dir is <work>/<build id>/src
	if err := os.MkdirAll(filepath.Join(dir, "build_output", "firmware"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "build_output", "firmware", env+".bin"), img, 0o600)
}

// header is the fixture of the env (tasmota32c3 -> tasmota32c3.bin.hdr), else the classic ESP32 one for a
// tasmota32 env and the ESP8266 one for any other.
func (f fakePIO) header(env string) ([]byte, error) {
	base := filepath.Join(f.fixtures, "firmware-headers")
	for _, name := range []string{env + ".bin.hdr", env + ".bin.gz.hdr"} {
		if b, err := os.ReadFile(filepath.Join(base, filepath.Base(name))); err == nil { //nolint:gosec // G304: a fixture name inside the fixtures dir
			return b, nil
		}
	}
	name := "tasmota.bin.gz.hdr"
	if strings.HasPrefix(env, "tasmota32") {
		name = "tasmota32.bin.hdr"
	}
	return os.ReadFile(filepath.Join(base, name)) //nolint:gosec // G304: a fixed fixture name
}
