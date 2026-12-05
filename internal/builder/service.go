// Package builder is TasmoFleet's side of the optional firmware builder (#895, #896): build profiles (a Tasmota
// tag, a PlatformIO env, a chip family and the allow-listed build files), the client of the builder's API
// (internal/builderapi) and the builds. A finished image enters the existing custom firmware path
// (firmware.Custom.AddCustom) only after its checks passed, so the Guard, Select, the update engine and the firmware
// server treat it like an upload. Every build that ends leaves one firmware.builder.build.end audit row. Profile files can hold Wi-Fi and MQTT passwords: they are stored sealed, sent only to the builder
// address the admin set (with its token), and never returned, logged or put into an error (CLAUDE.md safety
// rule 4); the build log is redacted before it is stored. With no builder address the service sends nothing.
package builder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
)

// Errors of the service.
var (
	ErrOff        = errors.New("builder: the firmware builder is off (no builder address or token)")
	ErrNoFirmware = errors.New("builder: the firmware cache is off (FIRMWARE_BASE_URL is not set), so a build has nowhere to go")
	ErrBusy       = errors.New("builder: a build is running")
	ErrInvalid    = errors.New("builder: invalid profile")
	ErrNotRunning = errors.New("builder: this build is not running")
	ErrSharedPart = errors.New("builder: a shared part is not built on its own; build a generated profile that uses it")
)

// Images is where a finished image goes: the custom firmware path of the firmware cache (firmware.Custom).
type Images interface {
	AddCustom(ctx context.Context, in firmware.CustomInput) (firmware.CustomImage, error)
}

// Options configure a Service.
type Options struct {
	Store  store.BuildStore
	Images Images // nil: no firmware cache; builds are refused with ErrNoFirmware
	Log    *slog.Logger
	Poll   time.Duration  // how often a running build is asked; 0 = every 2 s
	Audit  audit.Recorder // where the end of every build is recorded; nil records nothing
	// Index is the cached Tasmota release index FollowReleases reads (#898); nil: no profile follows releases.
	Index firmware.CachedLister
}

// Limits of a build.
const (
	defaultPoll  = 2 * time.Second
	maxSilence   = time.Minute // how long the builder may not answer a poll before the build fails
	maxRemoteLog = 8 << 20     // builderd's log cap: a final log is read to its end, but never beyond this
	maxNameRunes = 40          // a profile name; "<name> #<build id>" stays within the 64 runes of a custom image label
)

// msgTooOld is the fixed reason of a development build on a builder that does not name builderapi.Development among
// its features (a builder from before #898, which would refuse the request as an invalid tag).
const msgTooOld = "This builder is too old for development builds: update the tasmofleet-builder image"

// systemActor starts the builds FollowReleases starts and moves the tags it moves.
const systemActor = "system"

// Service manages the profiles and runs at most one build at a time.
type Service struct {
	st     store.BuildStore
	images Images
	index  firmware.CachedLister
	audit  audit.Recorder
	log    *slog.Logger
	poll   time.Duration
	now    func() time.Time
	roots  *x509.CertPool // nil: the system roots; tests trust their own TLS server

	life context.Context // ends with Close; every poller runs under it
	end  context.CancelFunc
	wg   sync.WaitGroup

	// followMu serialises FollowReleases; it is always taken before mu, never while mu is held.
	followMu sync.Mutex

	mu       sync.Mutex
	cl       *client              // nil: off
	cur      *running             // the active build, nil when none
	starting model.BuildProfileID // the profile StartBuild is sending to the builder (without the lock); 0 when none
}

// running is the build a poller follows. cl is the client it was started with: a settings change replaces the
// service's client, and the poller removes the build from the old builder with the old token.
type running struct {
	id      model.BuildID
	profile model.BuildProfileID
	family  model.ChipFamily
	cl      *client
	red     *redactor
	stop    context.CancelFunc
	reason  string // why stop was called: the final error text; "" while nobody stopped it
	state   model.BuildState
	done    chan struct{}
}

// New returns the service, off until Configure gets an address and a token.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Poll <= 0 {
		o.Poll = defaultPoll
	}
	life, end := context.WithCancel(context.Background())
	return &Service{st: o.Store, images: o.Images, index: o.Index, audit: o.Audit, log: o.Log, poll: o.Poll, now: time.Now, life: life, end: end}
}

// Configure applies the builder settings (at start and on every change, without a restart). Off when the
// address or the token is empty. A running build is stopped: it was sent to the previous builder, which is
// told to cancel it with the previous token.
func (s *Service) Configure(rawURL, token string) {
	var cl *client
	if strings.TrimSpace(rawURL) != "" && token != "" {
		var err error
		if cl, err = newClient(rawURL, token, s.roots); err != nil {
			s.log.Warn("firmware builder off: the address is not usable", "err", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cl = cl
	if s.cur != nil {
		s.stopLocked(s.cur, model.BuildFailed, "the builder settings changed")
	}
}

// Enabled reports whether the builder is on.
func (s *Service) Enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cl != nil
}

// Recover ends the builds a previous run left queued or running: the poller that followed them is gone. Each
// is removed from the builder (when one is set) so it does not refuse new builds while the orphan runs, and is
// marked failed. Call it once at start, after Configure.
func (s *Service) Recover(ctx context.Context) error {
	builds, err := s.st.ActiveFirmwareBuilds(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	cl := s.cl
	s.mu.Unlock()
	for _, b := range builds {
		if cl != nil && b.RemoteID != "" {
			if err := cl.remove(ctx, b.RemoteID); err != nil && !isNotFound(err) {
				s.log.Warn("firmware build: the builder did not remove an orphaned build", "build", b.ID, "err", newRedactor(nil, cl.token).errText(err.Error()))
			}
		}
		b.State, b.Error, b.FinishedAt = model.BuildFailed, "TasmoFleet restarted during the build", s.now()
		s.endBuild(ctx, b, nil)
	}
	return nil
}

// Close stops the running build (it is cancelled on the builder and marked failed), ends a start that is still
// sending, and waits for both. life ends under the lock, so a StartBuild either counted itself in wg before or
// sees the service closed.
func (s *Service) Close() {
	s.mu.Lock()
	if s.cur != nil {
		s.stopLocked(s.cur, model.BuildFailed, "TasmoFleet stopped during the build")
	}
	s.end()
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) stopLocked(r *running, state model.BuildState, reason string) {
	if r.reason == "" {
		r.state, r.reason = state, reason
	}
	r.stop()
}

// save writes the build row; a store error is logged (the build itself goes on or has ended).
func (s *Service) save(ctx context.Context, b model.FirmwareBuild) {
	if err := s.st.UpdateFirmwareBuild(context.WithoutCancel(ctx), b); err != nil {
		s.log.Error("firmware build: storing the build", "build", b.ID, "err", err)
	}
}

// endBuild writes the final build row and records the end of the build in the audit log (#1550): one
// firmware.builder.build.end row per build, whichever way it ended, by the person who started it. On success it
// names the stored image (artifact id, label, release, file, family, SHA-256, size); otherwise the reason, which is
// the redacted Error the build page shows.
func (s *Service) endBuild(ctx context.Context, b model.FirmwareBuild, img *firmware.CustomImage) {
	s.save(ctx, b)
	d := map[string]any{"profile": b.ProfileName, "tasmota": b.TasmotaTag, "env": b.Env, "state": string(b.State)}
	result := "failed"
	if img != nil {
		a := img.Artifact
		d["artifact"], d["label"], d["release"], d["file"] = a.ID, img.Label, a.Release, a.Filename
		d["family"], d["sha256"], d["size"] = string(a.Family), a.SHA256, a.Size
		result = "ok"
	} else {
		d["reason"] = b.Error
	}
	s.record(ctx, b.StartedBy, "firmware.builder.build.end", buildTarget(b.ID), d, result)
}

// record writes one audit row; d holds names, tags and numbers only, never file contents.
func (s *Service) record(ctx context.Context, actor, action, target string, d map[string]any, result string) {
	if s.audit == nil {
		return
	}
	raw, _ := json.Marshal(d) // a plain map of strings and numbers always encodes
	s.audit.Record(ctx, model.AuditEvent{At: s.now(), Actor: actor, Action: action, Target: target, Detail: string(raw), Result: result})
}

func buildTarget(id model.BuildID) string { return "build:" + strconv.FormatInt(int64(id), 10) }

// ProfileInput is a new profile, or the change of one: Files are added or replaced, Remove names the files to drop.
// For a shared part and a generated profile (#1049) Files are the two boxes of text (TextFiles). A shared part has
// Fields and no family, env or tag; a generated profile names its shared part in SharedID.
type ProfileInput struct {
	Kind       model.BuildProfileKind // on create: "" is BuildKindFiles; a profile never changes its kind
	Name       string
	Family     model.ChipFamily
	Env        string
	TasmotaTag string
	SharedID   model.BuildProfileID // kind generated: the shared part it builds on
	Fields     SharedFields         // kind shared: an empty password keeps the stored one, unless Clear names it
	Clear      []string             // kind shared: the password fields to empty (FieldMQTTPassword, FieldWiFiPassword)
	Files      map[string][]byte
	Remove     []string
	// FollowReleases: rebuild for each new Tasmota release (#898); refused for a development profile and a shared part.
	FollowReleases bool
}

var familyPattern = regexp.MustCompile(`^esp[0-9a-z]{1,12}$`)

// check validates the profile with the builder's own rules (builderapi: allow-listed names, sizes, tag and env
// patterns), so a profile that is stored can be sent.
func (in ProfileInput) check(files map[string][]byte) error {
	if err := checkName(in.Name); err != nil {
		return err
	}
	if !familyPattern.MatchString(string(in.Family)) {
		return fmt.Errorf("%w: choose the chip family", ErrInvalid)
	}
	if _, err := request(in.TasmotaTag, in.Env, files).Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// checkFollow refuses the follow switch on a development profile: it builds the newest commit of the development
// branch, so there is no release for it to follow (#898).
func checkFollow(p model.BuildProfile) error {
	if p.FollowReleases && p.TasmotaTag == builderapi.Development {
		return fmt.Errorf("%w: only a profile on a release tag can be rebuilt for each new Tasmota release", ErrInvalid)
	}
	return nil
}

func checkName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return fmt.Errorf("%w: the name must be 1 to %d printable characters", ErrInvalid, maxNameRunes)
	}
	return nil
}

func request(tag, env string, files map[string][]byte) builderapi.BuildRequest {
	req := builderapi.BuildRequest{Tasmota: tag, Env: env, Files: map[string]string{}}
	for name, b := range files {
		req.Files[name] = base64.StdEncoding.EncodeToString(b)
	}
	return req
}

// Profiles lists every profile with its files by name, size and SHA-256, never their contents.
func (s *Service) Profiles(ctx context.Context) ([]model.BuildProfile, error) {
	return s.st.ListBuildProfiles(ctx)
}

// Profile returns one profile with its files by name, size and SHA-256.
func (s *Service) Profile(ctx context.Context, id model.BuildProfileID) (model.BuildProfile, error) {
	return s.st.BuildProfile(ctx, id)
}

// CreateProfile stores a profile of the kind in.Kind (files when empty). It works while the builder is off.
func (s *Service) CreateProfile(ctx context.Context, actor string, in ProfileInput) (model.BuildProfile, error) {
	if in.Kind == "" {
		in.Kind = model.BuildKindFiles
	}
	p, put, err := s.prepare(ctx, in.Kind, in, map[string][]byte{})
	if err != nil {
		return model.BuildProfile{}, err
	}
	p.CreatedBy = actor
	id, err := s.st.CreateBuildProfile(ctx, p, put)
	if err != nil {
		return model.BuildProfile{}, err
	}
	return s.st.BuildProfile(ctx, id)
}

// UpdateProfile changes a profile; the files it ends up with are checked as a whole. Its kind stays.
func (s *Service) UpdateProfile(ctx context.Context, id model.BuildProfileID, in ProfileInput) (model.BuildProfile, error) {
	cur, err := s.st.BuildProfile(ctx, id)
	if err != nil {
		return model.BuildProfile{}, err
	}
	stored, err := s.st.BuildProfileFiles(ctx, id)
	if err != nil {
		return model.BuildProfile{}, err
	}
	p, put, err := s.prepare(ctx, cur.Kind, in, stored)
	if err != nil {
		return model.BuildProfile{}, err
	}
	p.ID = id
	if err := s.st.UpdateBuildProfile(ctx, p, put, in.Remove); err != nil {
		return model.BuildProfile{}, err
	}
	return s.st.BuildProfile(ctx, id)
}

// prepare checks a new profile or a change of one against the rules of its kind, starting from the stored files
// (none for a new one), and returns the row to write and the files to put.
func (s *Service) prepare(ctx context.Context, kind model.BuildProfileKind, in ProfileInput, stored map[string][]byte) (model.BuildProfile, map[string][]byte, error) {
	p := model.BuildProfile{Name: strings.TrimSpace(in.Name), Kind: kind, Family: in.Family, Env: in.Env, TasmotaTag: in.TasmotaTag, FollowReleases: in.FollowReleases}
	files := maps.Clone(stored)
	for _, name := range in.Remove {
		if kind != model.BuildKindFiles && !isTextFile(name) {
			return p, nil, fmt.Errorf("%w: %s cannot be removed", ErrInvalid, name)
		}
		delete(files, name)
	}
	maps.Copy(files, in.Files)
	switch kind {
	case model.BuildKindFiles:
		if err := in.check(files); err != nil {
			return p, nil, err
		}
		return p, in.Files, checkFollow(p)
	case model.BuildKindShared:
		p.Family, p.Env, p.TasmotaTag = "", "", ""
		if p.FollowReleases {
			return p, nil, fmt.Errorf("%w: a shared part is not built on its own, so it cannot be rebuilt for new releases", ErrInvalid)
		}
		if err := checkName(p.Name); err != nil {
			return p, nil, err
		}
		if err := checkTexts(in.Files); err != nil {
			return p, nil, err
		}
		f, err := readFields(stored[FileFields])
		if err != nil {
			return p, nil, store.ErrUnreadable
		}
		next := in.Fields
		if next.MQTTPassword == "" && !slices.Contains(in.Clear, FieldMQTTPassword) {
			next.MQTTPassword = f.MQTTPassword
		}
		if next.WiFiPassword == "" && !slices.Contains(in.Clear, FieldWiFiPassword) {
			next.WiFiPassword = f.WiFiPassword
		}
		if err := next.check(); err != nil {
			return p, nil, err
		}
		b, _ := json.Marshal(next) // a struct of strings and an int always marshals
		put := maps.Clone(in.Files)
		if put == nil {
			put = map[string][]byte{}
		}
		put[FileFields] = b
		return p, put, nil
	case model.BuildKindGenerated:
		p.SharedID = in.SharedID
		if err := checkTexts(in.Files); err != nil {
			return p, nil, err
		}
		f, shared, err := s.sharedPart(ctx, in.SharedID)
		if err != nil {
			return p, nil, err
		}
		// The generated files are checked like uploaded ones, so a profile that is stored can be sent.
		if err := in.check(generate(f, shared, files)); err != nil {
			return p, nil, err
		}
		return p, in.Files, checkFollow(p)
	}
	return p, nil, fmt.Errorf("%w: unknown profile kind %q", ErrInvalid, kind)
}

// sharedPart reads the fields and the text files of the shared part id. Anything other than a shared part is
// refused: the database only knows that shared_id names some profile.
func (s *Service) sharedPart(ctx context.Context, id model.BuildProfileID) (SharedFields, map[string][]byte, error) {
	sp, err := s.st.BuildProfile(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && sp.Kind != model.BuildKindShared {
		return SharedFields{}, nil, fmt.Errorf("%w: choose the shared part", ErrInvalid)
	}
	if err != nil {
		return SharedFields{}, nil, err
	}
	files, err := s.st.BuildProfileFiles(ctx, id)
	if err != nil {
		return SharedFields{}, nil, err
	}
	f, err := readFields(files[FileFields])
	if err != nil {
		return SharedFields{}, nil, store.ErrUnreadable
	}
	return f, files, nil
}

// SharedPart returns what a page may show of a shared part's fields: never a password.
func (s *Service) SharedPart(ctx context.Context, id model.BuildProfileID) (SharedView, error) {
	f, _, err := s.sharedPart(ctx, id)
	return f.view(), err
}

// SharedPartUsers lists the names of the profiles that build on the shared part id.
func (s *Service) SharedPartUsers(ctx context.Context, id model.BuildProfileID) ([]string, error) {
	return s.st.SharedPartUsers(ctx, id)
}

// inputs returns the files a build of p sends and the passwords in them the log must hide as typed. One function
// for the build (submit) and for CurrentInputs, so the outdated check compares exactly what a build would send.
func (s *Service) inputs(ctx context.Context, p model.BuildProfile) (map[string][]byte, []string, error) {
	switch p.Kind {
	case model.BuildKindShared:
		return nil, nil, ErrSharedPart
	case model.BuildKindGenerated:
		f, shared, err := s.sharedPart(ctx, p.SharedID)
		if err != nil {
			return nil, nil, err
		}
		own, err := s.st.BuildProfileFiles(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		return generate(f, shared, own), f.passwords(), nil
	case model.BuildKindFiles: // the files as uploaded, below
	}
	files, err := s.st.BuildProfileFiles(ctx, p.ID)
	return files, nil, err
}

// CurrentInputs is the inputs SHA-256 a build of the profile would have now. A build whose InputsSHA256 differs
// was made from inputs that have changed since (the profile or its shared part): it is outdated (#1049).
func (s *Service) CurrentInputs(ctx context.Context, id model.BuildProfileID) (string, error) {
	p, err := s.st.BuildProfile(ctx, id)
	if err != nil {
		return "", err
	}
	files, _, err := s.inputs(ctx, p)
	if err != nil {
		return "", err
	}
	return inputsSHA256(p.TasmotaTag, p.Env, files), nil
}

// DeleteProfile removes a profile and its files; its builds stay as history. A profile whose build runs or is
// being started is kept.
func (s *Service) DeleteProfile(ctx context.Context, id model.BuildProfileID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starting == id || (s.cur != nil && s.cur.profile == id) {
		return ErrBusy
	}
	return s.st.DeleteBuildProfile(ctx, id)
}

// Builds lists the builds of a profile, newest first, without logs.
func (s *Service) Builds(ctx context.Context, profile model.BuildProfileID) ([]model.FirmwareBuild, error) {
	return s.st.ListFirmwareBuilds(ctx, profile)
}

// Build returns one build with its redacted log.
func (s *Service) Build(ctx context.Context, id model.BuildID) (model.FirmwareBuild, error) {
	return s.st.FirmwareBuild(ctx, id)
}

// inputsSHA256 names the inputs of a build: tag, env and every file by name and content.
func inputsSHA256(tag, env string, files map[string][]byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00", tag, env) // a hash never fails to write
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", name, len(files[name]))
		_, _ = h.Write(files[name])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// StartBuild sends the profile to the builder and follows the build in the background. The returned build is
// queued, or already failed when the builder refused it (the reason is in its Error). The request to the builder
// is sent without the lock (it can wait up to requestTimeout), so Enabled, Configure and the other calls are not
// held up; the slot is marked as starting meanwhile.
func (s *Service) StartBuild(ctx context.Context, actor string, id model.BuildProfileID) (model.FirmwareBuild, error) {
	return s.start(ctx, actor, id, "")
}

// start is StartBuild at the tag tag; "" is the profile's own tag.
func (s *Service) start(ctx context.Context, actor string, id model.BuildProfileID, tag string) (model.FirmwareBuild, error) {
	s.mu.Lock()
	cl := s.cl
	var err error
	switch {
	case cl == nil || s.life.Err() != nil:
		err = ErrOff
	case s.images == nil:
		err = ErrNoFirmware
	case s.cur != nil || s.starting != 0:
		err = ErrBusy
	}
	if err != nil {
		s.mu.Unlock()
		return model.FirmwareBuild{}, err
	}
	s.starting = id
	s.wg.Add(1) // Close waits for the start too
	s.mu.Unlock()
	defer s.wg.Done()

	b, r, err := s.submit(ctx, cl, actor, id, tag)
	s.mu.Lock()
	s.starting = 0
	if err != nil || r == nil {
		s.mu.Unlock()
		return b, err
	}
	var reason string
	switch {
	case s.life.Err() != nil:
		reason = "TasmoFleet stopped during the build"
	case s.cl != cl:
		reason = "the builder settings changed"
	default:
		pctx, stop := context.WithCancel(s.life)
		r.stop, s.cur = stop, r
		s.wg.Add(1)
		go s.follow(pctx, r, b)
		s.mu.Unlock()
		s.log.Info("firmware build started", "build", b.ID, "profile", id, "tag", b.TasmotaTag, "env", b.Env, "by", actor)
		return b, nil
	}
	// The settings changed or Close ran while the builder was asked: the build went to a builder TasmoFleet no
	// longer follows, which is told to drop it with the client (and token) it was sent with.
	s.mu.Unlock()
	if err := cl.remove(ctx, b.RemoteID); err != nil && !isNotFound(err) {
		s.log.Warn("firmware build: the builder did not remove the build", "build", b.ID, "err", r.red.errText(err.Error()))
	}
	b.State, b.Error, b.FinishedAt = model.BuildFailed, reason, s.now()
	s.endBuild(ctx, b, nil)
	return b, nil
}

// submit creates the build row and posts the profile to the builder at tag ("" is the profile's tag), without the lock.
// A development build is sent only to a builder that names the feature; otherwise it ends failed with msgTooOld and
// nothing is posted. The requests end with ctx or with Close. It returns the running build to follow, or nil with the
// build already failed (or an error before anything was sent).
func (s *Service) submit(ctx context.Context, cl *client, actor string, id model.BuildProfileID, tag string) (model.FirmwareBuild, *running, error) {
	p, err := s.st.BuildProfile(ctx, id)
	if err != nil {
		return model.FirmwareBuild{}, nil, err
	}
	if tag == "" {
		tag = p.TasmotaTag
	}
	files, passwords, err := s.inputs(ctx, p)
	if err != nil {
		return model.FirmwareBuild{}, nil, err
	}
	b := model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, InputsSHA256: inputsSHA256(tag, p.Env, files),
		TasmotaTag: tag, Env: p.Env, State: model.BuildQueued, StartedBy: actor, StartedAt: s.now()}
	if b.ID, err = s.st.CreateFirmwareBuild(ctx, b); err != nil {
		return model.FirmwareBuild{}, nil, err
	}
	red := newRedactor(files, append(passwords, cl.token)...)
	pctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(s.life, cancel)
	if tag == builderapi.Development {
		err = developmentReady(pctx, cl)
	}
	if err == nil {
		b.RemoteID, err = cl.create(pctx, request(tag, p.Env, files))
	}
	unhook()
	cancel()
	if err != nil {
		b.State, b.Error, b.FinishedAt = model.BuildFailed, red.errText(err.Error()), s.now()
		if s.life.Err() != nil {
			b.Error = "TasmoFleet stopped during the build"
		}
		s.endBuild(ctx, b, nil)
		return b, nil, nil
	}
	s.save(ctx, b)
	return b, &running{id: b.ID, profile: p.ID, family: p.Family, cl: cl, red: red, done: make(chan struct{})}, nil
}

// developmentReady asks the builder whether it builds the development branch. A builder from before #898 names no
// such feature: msgTooOld, before the request is sent (it would refuse 'development' as an invalid tag).
func developmentReady(ctx context.Context, cl *client) error {
	h, err := cl.health(ctx)
	if err != nil {
		return fmt.Errorf("asking the builder what it can build failed: %w", err)
	}
	if !slices.Contains(h.Features, builderapi.Development) {
		return errors.New(msgTooOld) //nolint:staticcheck // ST1005: the fixed text the build page shows as written
	}
	return nil
}

// CancelBuild stops the running build and waits until it has ended (or ctx ends).
func (s *Service) CancelBuild(ctx context.Context, id model.BuildID) error {
	s.mu.Lock()
	r := s.cur
	if r == nil || r.id != id {
		s.mu.Unlock()
		return ErrNotRunning
	}
	s.stopLocked(r, model.BuildCancelled, "cancelled")
	s.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// follow polls the build until it ends, stores its redacted log as it grows and, on success, the image.
func (s *Service) follow(ctx context.Context, r *running, b model.FirmwareBuild) {
	defer s.wg.Done()
	defer close(r.done)
	logs := &lineRedactor{r: r.red}
	var from int64
	answered := s.now() // when the builder last answered a poll
	t := time.NewTicker(s.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-t.C:
		}
		if ctx.Err() != nil {
			s.mu.Lock()
			b.State, b.Error = r.state, r.reason
			s.mu.Unlock()
			s.finish(ctx, r, b, logs, nil)
			return
		}
		st, err := r.cl.status(ctx, b.RemoteID)
		switch {
		case err != nil && ctx.Err() != nil:
			continue // stopped: handled at the top
		case isNotFound(err):
			b.State, b.Error = model.BuildFailed, "the builder no longer knows this build (it restarted)"
			s.finish(ctx, r, b, logs, nil)
			return
		case err != nil:
			// Time, not a count of polls: a builder that accepts the connection and never answers makes each
			// poll wait requestTimeout, so a count would take many minutes.
			if s.now().Sub(answered) >= maxSilence {
				b.State, b.Error = model.BuildFailed, "the builder did not answer: "+r.red.errText(err.Error())
				s.finish(ctx, r, b, logs, nil)
				return
			}
			continue
		}
		answered = s.now()
		// The log after the status: once the status is final the builder writes no more, so the log is read to
		// its end (more than one chunk when it grew by more than maxLogChunk since the last read, for example
		// after polls that failed); while the build runs, one chunk per poll.
		final := st.State != builderapi.StateQueued && st.State != builderapi.StateRunning
		changed := false
		for {
			chunk, err := r.cl.logFrom(ctx, b.RemoteID, from)
			if err != nil || len(chunk) == 0 {
				break
			}
			from += int64(len(chunk))
			b.Log, changed = appendTail(b.Log, logs.write(chunk)), true
			if !final || len(chunk) < maxLogChunk || from >= maxRemoteLog {
				break
			}
		}
		var img *firmware.CustomImage
		switch st.State {
		case builderapi.StateSucceeded:
			b, img = s.publish(ctx, r, b, st)
		case builderapi.StateQueued, builderapi.StateRunning:
			if state := model.BuildState(st.State); changed || state != b.State {
				b.State = state
				s.save(ctx, b)
			}
			continue
		case builderapi.StateFailed, builderapi.StateCancelled:
			fallthrough
		default: // a state this version does not know is no success either
			b.State, b.Error = model.BuildFailed, "the build failed: "+r.red.errText(st.Error)
		}
		s.finish(ctx, r, b, logs, img)
		return
	}
}

// finish writes and audits the final state (img: the stored image of a successful build), removes the build from
// the builder and frees the slot.
func (s *Service) finish(ctx context.Context, r *running, b model.FirmwareBuild, logs *lineRedactor, img *firmware.CustomImage) {
	if err := r.cl.remove(ctx, b.RemoteID); err != nil && !isNotFound(err) {
		s.log.Warn("firmware build: the builder did not remove the build", "build", b.ID, "err", r.red.errText(err.Error()))
	}
	b.Log, b.FinishedAt = appendTail(b.Log, logs.flush()), s.now()
	s.endBuild(ctx, b, img)
	s.mu.Lock()
	if s.cur == r {
		s.cur = nil
	}
	// The builder is free: a following profile that waited for it is started now (#898), in its own goroutine, so
	// CancelBuild and Close, which wait for this build to end, never wait for the next one's requests.
	if s.index != nil && s.life.Err() == nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.FollowReleases(s.life)
		}()
	}
	s.mu.Unlock()
	s.log.Info("firmware build ended", "build", b.ID, "state", b.State)
}

// publish fetches the image of a successful build and publishes it in the custom firmware path only after its checks
// (#1550): the bytes must be the ones the builder described (size and SHA-256), checked on the image held in memory
// (at most firmware.MaxCustomUpload bytes; one build runs at a time) before AddCustom is called, and AddCustom refuses
// an image whose header names another chip family than the profile's before it stores anything. A refused image is
// never listed. The source the builder reports is checked first (reportedSource), and the image is filed under the
// reported version, never under the word development. It returns the stored image, or nil when the build failed.
func (s *Service) publish(ctx context.Context, r *running, b model.FirmwareBuild, st builderapi.Build) (model.FirmwareBuild, *firmware.CustomImage) {
	fail := func(why string) (model.FirmwareBuild, *firmware.CustomImage) {
		b.State, b.Error = model.BuildFailed, r.red.errText(why)
		return b, nil
	}
	commit, version, err := reportedSource(b.TasmotaTag, st)
	if err != nil {
		return fail(err.Error())
	}
	img := st.Image
	switch {
	case img == nil:
		return fail("the builder reported success without an image")
	case img.Size > firmware.MaxCustomUpload:
		return fail(fmt.Sprintf("the builder described an image of %d bytes, larger than custom firmware takes", img.Size))
	}
	body, err := r.cl.image(ctx, b.RemoteID)
	if err != nil {
		return fail("fetching the image failed: " + err.Error())
	}
	defer func() { _ = body.Close() }() // read to its end (or the cap) below
	data, err := io.ReadAll(io.LimitReader(body, firmware.MaxCustomUpload+1))
	if err != nil {
		return fail("fetching the image failed: " + err.Error())
	}
	if sum := sha256.Sum256(data); int64(len(data)) != img.Size || hex.EncodeToString(sum[:]) != img.SHA256 {
		return fail("the image received is not the one the builder described (size or SHA-256)")
	}
	ci, err := s.images.AddCustom(ctx, firmware.CustomInput{
		Body: bytes.NewReader(data), FileName: img.Name, Label: fmt.Sprintf("%s #%d", b.ProfileName, b.ID), Version: version,
		Variant: "tasmota", SingleCore: strings.Contains(b.Env, "solo1"), ExpectFamily: r.family, Actor: b.StartedBy,
	})
	if err != nil {
		return fail("storing the image failed: " + err.Error())
	}
	b.State, b.ArtifactID, b.SourceCommit, b.SourceVersion = model.BuildSucceeded, ci.Artifact.ID, commit, version
	return b, &ci
}

// commitPattern is a full git commit hash as the builder reports it.
var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// reportedSource checks the source a succeeded build reports (#898) and returns the commit and the version to store.
// A development build has no tag that says what it built, so it needs both: the version the image is filed under and
// the commit. A release build is its tag: a builder from before #898 reports neither (the version is then the tag
// without "v" and the commit stays empty), but a reported version other than the tag means the builder built something
// else, and nothing is stored. A commit that is not a full hash is refused for both.
func reportedSource(tag string, st builderapi.Build) (commit, version string, err error) {
	if st.Commit != "" && !commitPattern.MatchString(st.Commit) {
		return "", "", errors.New("the builder reported a commit that is not a full commit hash")
	}
	if tag == builderapi.Development {
		if st.Version == "" || st.Commit == "" {
			return "", "", errors.New("the builder reported no version or no commit for a development build")
		}
		return st.Commit, st.Version, nil
	}
	want := strings.TrimPrefix(tag, "v")
	if st.Version != "" && st.Version != want {
		return "", "", fmt.Errorf("the builder reported version %q for the tag %s", st.Version, tag)
	}
	return st.Commit, want, nil
}
