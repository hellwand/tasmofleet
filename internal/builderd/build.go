package builderd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

// build is the one build record the builder keeps. A POST creates it and the next POST replaces it; a
// restart loses it (the id then answers 404).
type build struct {
	id    string
	tag   string
	env   string
	files map[string][]byte // dropped when the build ends: they hold the profile's passwords

	state     builderapi.State
	errText   string
	started   time.Time
	finished  time.Time
	image     *builderapi.Image
	commit    string // the source a succeeded build used (builderapi.Build); set with the image, kept after DELETE
	version   string
	cancelled bool // set by DELETE or Close; the build then ends as cancelled, not failed
	cancel    context.CancelFunc
	done      chan struct{} // closed when the build goroutine has cleaned up and will not touch its files again
}

func (b *build) active() bool {
	return b.state == builderapi.StateQueued || b.state == builderapi.StateRunning
}

// notOTAImage reports whether a PlatformIO env builds a factory or safeboot image. The image a build hands
// out is <env>.bin.gz or <env>.bin, so refusing such an env at POST is the one place that keeps a factory
// image from ever being served as an OTA image (and saves a long build that could only fail).
func notOTAImage(env string) bool {
	e := strings.ToLower(env)
	return strings.Contains(e, "factory") || strings.Contains(e, "safeboot")
}

// ChildEnv is the environment of every child, the startup `pio --version` of cmd/tasmofleet-builder included: the
// builder's own without its TASMOFLEET_BUILDER_ variables (the token stays out of build scripts' environment), with
// the shared PlatformIO directory.
func ChildEnv(base []string, cacheDir string) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "TASMOFLEET_BUILDER_") || strings.HasPrefix(kv, "PLATFORMIO_CORE_DIR=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PLATFORMIO_CORE_DIR="+filepath.Join(cacheDir, "platformio"))
}

// run is the build goroutine. The timeout covers fetch, copy and compile.
func (s *Server) run(ctx context.Context, b *build) {
	defer close(b.done)
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	s.mu.Lock()
	b.state, b.started = builderapi.StateRunning, s.now()
	s.mu.Unlock()

	out, errText := s.execute(ctx, b)

	s.mu.Lock()
	defer s.mu.Unlock()
	b.finished, b.files = s.now(), nil
	switch {
	case b.cancelled:
		b.state, b.errText = builderapi.StateCancelled, "cancelled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		b.state, b.errText = builderapi.StateFailed, "the build timed out after "+s.cfg.Timeout.String()
	case errText != "":
		b.state, b.errText = builderapi.StateFailed, errText
	default:
		b.state, b.image, b.commit, b.version = builderapi.StateSucceeded, out.image, out.commit, out.version
	}
	s.log.Info("build finished", "id", b.id, "state", b.state)
}

// The fixed errors of a tree whose source cannot be told: no output of the tree's side goes into them.
const (
	errTextCommit  = "reading the commit of the Tasmota tree failed"
	errTextVersion = "unsupported Tasmota layout: development has no readable TASMOTA_VERSION in " + versionHeader
)

// outcome is what a succeeded build hands to its record: the image and the source it was built from.
type outcome struct {
	image   *builderapi.Image
	commit  string
	version string
}

// execute runs the steps and returns the outcome or a fixed error text (tag, env, names only: never build
// output, which may echo passwords from the profile, CLAUDE.md safety rule 4). The work tree is removed
// whatever happens, because it holds the profile files; image and log stay in the build directory.
//
// The env becomes pio's -e value and the image's file name. POST already ran builderapi.BuildRequest.Validate;
// the pattern is checked again here, where it is used, so no other way to a build can hand pio an option or
// name a path outside the work tree. The tag is checked here too, before the build directory and its log exist,
// and a release tag again in srcCache.get, where it becomes a path of the cache.
//
// A release tag comes from the tag cache. builderapi.Development (#898) is a moving branch head, so it never goes
// through the cache: each such build clones it into its own work tree. Commit and version are read before the
// profile files are placed and before pio runs, so build code cannot have changed what they say.
func (s *Server) execute(ctx context.Context, b *build) (*outcome, string) {
	env := b.env
	if !builderapi.EnvPattern.MatchString(env) {
		s.log.Error("refusing a build with an invalid env", "id", b.id)
		return nil, "the builder refused the env: it is not a PlatformIO environment name"
	}
	if !builderapi.ValidRef(b.tag) {
		s.log.Error("refusing a build with an invalid tag", "id", b.id)
		return nil, "the builder refused the tag: it is not a Tasmota release tag or " + builderapi.Development
	}
	dir := filepath.Join(s.cfg.WorkDir, b.id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.log.Error("build directory", "id", b.id, "err", err)
		return nil, "the builder could not create the build directory"
	}
	f, err := os.OpenFile(filepath.Join(dir, logName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: the build's own directory
	if err != nil {
		s.log.Error("build log", "id", b.id, "err", err)
		return nil, "the builder could not create the build log"
	}
	defer func() { _ = f.Close() }() // written through lw only; a failed close loses nothing the build needs
	lw := &cappedLog{w: f, max: s.logCap}
	src := filepath.Join(dir, "src")
	defer func() {
		if err := os.RemoveAll(src); err != nil {
			s.log.Error("removing the work tree", "id", b.id, "err", err)
		}
	}()

	names := slices.Sorted(maps.Keys(b.files))
	if _, err := fmt.Fprintf(lw, "builder: Tasmota %s, env %s, files %v\n", b.tag, env, names); err != nil {
		s.log.Error("build log", "id", b.id, "err", err)
		return nil, "the builder could not write the build log"
	}
	if msg := s.fetchTree(ctx, b, src, lw); msg != "" {
		return nil, msg
	}
	if ctx.Err() != nil {
		return nil, "stopped"
	}
	commit, err := s.cfg.Source.Commit(ctx, src)
	if err != nil {
		s.log.Error("reading the commit", "id", b.id, "err", err)
		return nil, errTextCommit
	}
	version := strings.TrimPrefix(b.tag, "v")
	if b.tag == builderapi.Development {
		if version, err = treeVersion(src); err != nil {
			s.log.Error("reading the version", "id", b.id, "err", err)
			return nil, errTextVersion
		}
	}
	if msg := placeFiles(src, b.files, b.tag); msg != "" {
		return nil, msg
	}
	argv := []string{"nice", "-n", "10", "pio", "run", "-e", env, "-j", strconv.Itoa(s.cfg.Jobs)}
	if _, err := fmt.Fprintf(lw, "builder: %s\n", strings.Join(argv, " ")); err != nil {
		s.log.Error("build log", "id", b.id, "err", err)
		return nil, "the builder could not write the build log"
	}
	if err := s.cfg.Runner.Run(ctx, src, argv, s.env, lw); err != nil {
		s.log.Info("pio run failed", "id", b.id, "exit", exitCode(err))
		return nil, "the build of env " + env + " failed (see the build log)"
	}
	img, msg := takeImage(src, dir, env)
	if msg != "" {
		return nil, msg
	}
	return &outcome{image: img, commit: commit, version: version}, ""
}

// fetchTree creates src holding the tree of the build's tag: a copy of the cached tree of a release tag, or a
// fresh clone of the development branch head. It returns a fixed error text or "".
func (s *Server) fetchTree(ctx context.Context, b *build, src string, lw io.Writer) string {
	if b.tag == builderapi.Development {
		if err := s.cfg.Source.Fetch(ctx, builderapi.Development, src, lw); err != nil {
			s.log.Error("fetching the source", "id", b.id, "tag", b.tag, "exit", exitCode(err))
			return "fetching Tasmota " + b.tag + " failed"
		}
		return ""
	}
	tree, err := s.cache.get(ctx, b.tag, lw)
	if err != nil {
		s.log.Error("fetching the source", "id", b.id, "tag", b.tag, "exit", exitCode(err))
		return "fetching Tasmota " + b.tag + " failed"
	}
	if err := os.CopyFS(src, os.DirFS(tree)); err != nil {
		s.log.Error("copying the source", "id", b.id, "err", err)
		return "copying the Tasmota tree failed"
	}
	return ""
}

// exitCode is what the builder's own log says about a failed command: its exit code, or -1. The error text
// itself is not logged, because it comes from the child's side of the build.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// placeFiles writes each file next to its "_sample" twin (user_config_override.h next to
// user_config_override_sample.h, and so on), so the tree itself says where a file goes at that tag. A file
// whose twin is missing or not unique fails the build; a file that was not sent needs no twin.
func placeFiles(root string, files map[string][]byte, tag string) string {
	if len(files) == 0 {
		return ""
	}
	want := map[string]string{} // sample name -> file name
	for name := range files {
		ext := filepath.Ext(name)
		want[strings.TrimSuffix(name, ext)+"_sample"+ext] = name
	}
	found := map[string][]string{} // file name -> directories holding its twin
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if name, ok := want[d.Name()]; ok && d.Type().IsRegular() {
			found[name] = append(found[name], filepath.Dir(p))
		}
		return nil
	})
	if err != nil {
		return "reading the Tasmota tree failed"
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		ext := filepath.Ext(name)
		sample := strings.TrimSuffix(name, ext) + "_sample" + ext
		switch len(found[name]) {
		case 0:
			return "unsupported Tasmota layout: " + tag + " has no " + sample + " to place " + name
		case 1:
		default:
			return "unsupported Tasmota layout: " + tag + " has more than one " + sample
		}
		dst := filepath.Join(found[name][0], name)
		if st, err := os.Lstat(dst); err == nil && !st.Mode().IsRegular() {
			return "unsupported Tasmota layout: " + name + " in " + tag + " is not a regular file"
		}
		if err := os.WriteFile(dst, files[name], 0o600); err != nil {
			return "writing " + name + " failed"
		}
	}
	return ""
}

// takeImage picks the OTA image by its exact name, <env>.bin.gz before <env>.bin, and moves a copy out of
// the work tree into the build directory (the tree is removed when the build ends). Factory and safeboot
// images have other names and are never picked.
func takeImage(src, dir, env string) (*builderapi.Image, string) {
	for _, name := range []string{env + ".bin.gz", env + ".bin"} {
		p := filepath.Join(src, "build_output", "firmware", name)
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		img, err := copyImage(p, filepath.Join(dir, name))
		if err != nil {
			return nil, "storing the image " + name + " failed"
		}
		return img, ""
	}
	return nil, "the build produced no OTA image " + env + ".bin.gz or " + env + ".bin"
}

func copyImage(from, to string) (*builderapi.Image, error) {
	in, err := os.Open(from) //nolint:gosec // G304: a fixed name inside the build's own work tree
	if err != nil {
		return nil, err
	}
	// read-only: a failed close loses nothing
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: the build's own directory
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return &builderapi.Image{Name: filepath.Base(to), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// logName is the build log inside the build directory.
const logName = "build.log"

// defaultLogCap bounds the build log on the builder; past it one truncation line is written and the rest is
// dropped.
const defaultLogCap = 8 << 20

// cappedLog writes up to max bytes and then drops the rest without an error, so a chatty build is not
// broken by its log.
type cappedLog struct {
	mu        sync.Mutex
	w         io.Writer
	max       int64
	n         int64
	truncated bool
}

func (c *cappedLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.truncated {
		return len(p), nil
	}
	if c.n+int64(len(p)) > c.max {
		_, err := fmt.Fprintf(c.w, "\nbuilder: log truncated at %d bytes\n", c.max)
		c.truncated = true
		return len(p), err
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil {
		return n, err
	}
	return len(p), nil
}
