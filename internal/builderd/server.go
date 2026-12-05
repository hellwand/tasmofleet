// Package builderd is the firmware builder service (tasmofleet-builder, #896): one PlatformIO build of a
// Tasmota tag at a time behind a bearer-token HTTP API (internal/builderapi). It talks to no device, no broker
// and not to TasmoFleet; TasmoFleet calls it. Git and the build command sit behind the Source and Runner seams.
package builderd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hellwand/tasmofleet/internal/builderapi"
)

// Config is the builder's configuration; cmd/tasmofleet-builder fills it from the environment.
type Config struct {
	Token      string        // bearer token every request must carry
	WorkDir    string        // /work: one directory per build (work tree, log, image)
	CacheDir   string        // /cache: src (one clone per tag) and platformio (PLATFORMIO_CORE_DIR)
	Jobs       int           // pio run -j
	Timeout    time.Duration // per build: fetch, copy and compile
	Version    string        // the builder's version, reported by /v1/health
	PlatformIO string        // the PlatformIO version, reported by /v1/health
	Env        []string      // the builder's environment; children get it without TASMOFLEET_BUILDER_*
	Logger     *slog.Logger  // the builder's own log: ids, states, tags, never build output
	Source     Source        // nil: shallow git clones of TasmotaRepo
	Runner     Runner        // nil: ExecRunner
}

// keepTags is how many cached Tasmota trees stay after a new clone.
const keepTags = 2

// deleteWait bounds how long DELETE waits for a cancelled build to end before it answers 503.
const deleteWait = time.Minute

// Server is the builder: an http.Handler with at most one build.
type Server struct {
	cfg    Config
	env    []string
	cache  *srcCache
	log    *slog.Logger
	now    func() time.Time
	logCap int64

	mu       sync.Mutex
	cur      *build
	stopping bool
}

// New prepares the directories and returns the builder. Whatever a previous run left in WorkDir (work trees
// with profile passwords, images, logs) and every unfinished clone is removed: a restart forgets all builds.
// New also makes the whole process not dumpable (hideFromBuilds), and fails where it cannot.
func New(cfg Config) (*Server, error) {
	if cfg.Token == "" {
		return nil, errors.New("builderd: no token")
	}
	if cfg.Jobs < 1 || cfg.Timeout <= 0 {
		return nil, errors.New("builderd: jobs and timeout must be positive")
	}
	// before any build can run: build code must not read the token from the builder's /proc entries
	if err := hideFromBuilds(); err != nil {
		return nil, err
	}
	if cfg.Runner == nil {
		cfg.Runner = ExecRunner{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	env := ChildEnv(cfg.Env, cfg.CacheDir)
	if cfg.Source == nil {
		cfg.Source = gitSource{url: TasmotaRepo, runner: cfg.Runner, env: env}
	}
	s := &Server{cfg: cfg, env: env, log: cfg.Logger, now: time.Now, logCap: defaultLogCap}
	srcDir := filepath.Join(cfg.CacheDir, "src")
	for _, d := range []string{cfg.WorkDir, srcDir, filepath.Join(cfg.CacheDir, "platformio")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(cfg.WorkDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(cfg.WorkDir, e.Name())); err != nil {
			return nil, err
		}
	}
	s.cache = &srcCache{dir: srcDir, keep: keepTags, src: cfg.Source, now: func() time.Time { return s.now() }}
	if err := s.cache.removePartials(); err != nil {
		return nil, err
	}
	return s, nil
}

// LivePath is the one route that answers without the token: GET returns 204 with no body, nothing else. It exists
// for the image's HEALTHCHECK (cmd/tasmofleet-builder/probe, #1563), which cannot hold the token without exposing
// it to build code. It takes no lock, so it says only that the builder process answers on its port.
const LivePath = "/v1/live"

// Handler returns the API. Every request needs the bearer token, except GET LivePath (exactly that method and path;
// HEAD stays behind the token).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("POST /v1/builds", s.create)
	mux.HandleFunc("GET /v1/builds/{id}", s.status)
	mux.HandleFunc("GET /v1/builds/{id}/log", s.logFrom)
	mux.HandleFunc("GET /v1/builds/{id}/image", s.image)
	mux.HandleFunc("DELETE /v1/builds/{id}", s.remove)
	// A plain check on the exact request, not a second ServeMux in front of authorize: a mux answers by itself
	// (a 307 to the clean path for /v1//live or /v1/x/../health, HEAD for a GET pattern) before the token is checked.
	auth := s.authorize(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == LivePath {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		auth.ServeHTTP(w, r)
	})
}

// authorize compares SHA-256 digests of both tokens in constant time (the same check as the metrics gate in
// internal/app/guard.go, without its loopback fallback: the builder always has a token).
func (s *Server) authorize(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(s.cfg.Token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		g := sha256.Sum256([]byte(got))
		if !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(g[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tasmofleet-builder"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	busy := s.cur != nil && s.cur.active()
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, builderapi.Health{Version: s.cfg.Version, PlatformIO: s.cfg.PlatformIO, Busy: busy,
		Features: []string{builderapi.Development}})
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, builderapi.MaxBodySize)
	var req builderapi.BuildRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not a build request of at most "+strconv.Itoa(builderapi.MaxBodySize)+" bytes")
		return
	}
	files, err := req.Validate()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if notOTAImage(req.Env) {
		writeError(w, http.StatusBadRequest, "env "+req.Env+" builds a factory or safeboot image, not an OTA image")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		writeError(w, http.StatusServiceUnavailable, "the builder is shutting down")
		return
	}
	if s.cur != nil && s.cur.active() {
		writeError(w, http.StatusConflict, "a build is running")
		return
	}
	if old := s.cur; old != nil {
		// The old build has ended (not active), so its goroutine no longer touches the directory.
		if err := os.RemoveAll(filepath.Join(s.cfg.WorkDir, old.id)); err != nil {
			s.log.Error("removing the previous build", "id", old.id, "err", err)
			writeError(w, http.StatusInternalServerError, "the previous build could not be removed")
			return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &build{id: rand.Text(), tag: req.Tasmota, env: req.Env, files: files, state: builderapi.StateQueued, cancel: cancel, done: make(chan struct{})}
	s.cur = b
	s.log.Info("build queued", "id", b.id, "tag", b.tag, "env", b.env, "files", len(files))
	go s.run(ctx, b)
	writeJSON(w, http.StatusAccepted, builderapi.BuildCreated{ID: b.id})
}

// lookup returns the current build when it has this id.
func (s *Server) lookup(id string) *build {
	if s.cur == nil || s.cur.id != id {
		return nil
	}
	return s.cur
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	b := s.lookup(r.PathValue("id"))
	if b == nil {
		s.mu.Unlock()
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	out := builderapi.Build{State: b.state, Error: b.errText, Started: timeOrNil(b.started), Finished: timeOrNil(b.finished),
		Commit: b.commit, Version: b.version}
	if b.image != nil {
		img := *b.image
		out.Image = &img
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// logFrom answers the log from byte offset ?from=N to its current end; X-Log-Size is that end, the next from.
func (s *Server) logFrom(w http.ResponseWriter, r *http.Request) {
	from := int64(0)
	if v := r.URL.Query().Get("from"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "from must be a byte offset")
			return
		}
		from = n
	}
	s.mu.Lock()
	b := s.lookup(r.PathValue("id"))
	s.mu.Unlock()
	if b == nil {
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.WorkDir, b.id, logName))
	if err != nil {
		writeError(w, http.StatusNotFound, "no log for this build")
		return
	}
	defer func() { _ = f.Close() }() // read-only
	st, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the log could not be read")
		return
	}
	size := st.Size()
	from = min(from, size)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Log-Size", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, io.NewSectionReader(f, from, size-from)); err != nil {
		s.log.Info("sending the log", "id", b.id, "err", err)
	}
}

func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	b := s.lookup(r.PathValue("id"))
	var img *builderapi.Image
	if b != nil && b.image != nil {
		c := *b.image
		img = &c
	}
	s.mu.Unlock()
	if b == nil {
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	if img == nil {
		writeError(w, http.StatusConflict, "this build has no image")
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.WorkDir, b.id, img.Name))
	if err != nil {
		writeError(w, http.StatusNotFound, "the image is gone")
		return
	}
	defer func() { _ = f.Close() }() // read-only
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+img.Name+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(img.Size, 10))
	if _, err := io.Copy(w, f); err != nil {
		s.log.Info("sending the image", "id", b.id, "err", err)
	}
}

// remove cancels an active build (its process group is killed), waits for it to end and removes its
// directory. The record stays, as cancelled when it was active, until the next POST replaces it.
func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	b := s.lookup(r.PathValue("id"))
	if b == nil {
		s.mu.Unlock()
		writeError(w, http.StatusNotFound, "no such build")
		return
	}
	if b.active() {
		b.cancelled = true
		b.cancel()
	}
	s.mu.Unlock()
	t := time.NewTimer(deleteWait)
	defer t.Stop()
	select {
	case <-b.done:
	case <-t.C:
		writeError(w, http.StatusServiceUnavailable, "the build is still stopping; try again")
		return
	case <-r.Context().Done():
		return
	}
	if err := os.RemoveAll(filepath.Join(s.cfg.WorkDir, b.id)); err != nil {
		s.log.Error("removing a build", "id", b.id, "err", err)
		writeError(w, http.StatusInternalServerError, "the build files could not be removed")
		return
	}
	s.mu.Lock()
	b.image = nil
	s.mu.Unlock()
	s.log.Info("build removed", "id", b.id)
	w.WriteHeader(http.StatusNoContent)
}

// Close refuses new builds, cancels the running one (killing its process group) and waits until it has
// removed its work tree, or until ctx ends.
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	b := s.cur
	if b != nil && b.active() {
		b.cancelled = true
		b.cancel()
	}
	s.mu.Unlock()
	if b == nil {
		return nil
	}
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) //nolint:errchkjson // a failed write means the client went away
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, builderapi.ErrorBody{Error: msg})
}
