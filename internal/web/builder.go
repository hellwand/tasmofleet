package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The firmware builder pages (#895, #896): build profiles from the person's own Tasmota build files, and the
// builds of those profiles. Admin only. The pages show metadata only (name, size, short SHA-256 of each file,
// never its content): a build file can hold Wi-Fi and MQTT passwords (CLAUDE.md safety rule 4).

// The builder's routes. The two upload routes are fixed paths (the profile is a form field), so the body guard of
// package app keeps its exact-path rule for multipart bodies (uploadLimits).
const (
	BuilderPath       = "/firmware/builder"
	BuilderCreatePath = BuilderPath + "/profiles"
	BuilderFilesPath  = BuilderPath + "/files"
	// BuilderUploadLimit caps the body of an upload: the four files at their limit and the form fields.
	BuilderUploadLimit = builderapi.MaxFilesTotal + 64<<10
)

// builderSettingsPath is the Firmware builder card on System, Advanced, where BUILDER_URL is set.
var builderSettingsPath = sysTabPath("advanced") + "#card-builder"

// Builder is what the pages need of package builder (*builder.Service): the profiles, the builds and the one
// running build. Nil: the pages do not exist.
type Builder interface {
	Enabled() bool
	Profiles(ctx context.Context) ([]model.BuildProfile, error)
	Profile(ctx context.Context, id model.BuildProfileID) (model.BuildProfile, error)
	CreateProfile(ctx context.Context, actor string, in builder.ProfileInput) (model.BuildProfile, error)
	UpdateProfile(ctx context.Context, id model.BuildProfileID, in builder.ProfileInput) (model.BuildProfile, error)
	DeleteProfile(ctx context.Context, id model.BuildProfileID) error
	Builds(ctx context.Context, profile model.BuildProfileID) ([]model.FirmwareBuild, error)
	Build(ctx context.Context, id model.BuildID) (model.FirmwareBuild, error)
	StartBuild(ctx context.Context, actor string, id model.BuildProfileID) (model.FirmwareBuild, error)
	CancelBuild(ctx context.Context, id model.BuildID) error
	// SharedPart, SharedPartUsers and CurrentInputs serve shared parts and generated profiles (#1049).
	SharedPart(ctx context.Context, id model.BuildProfileID) (builder.SharedView, error)
	SharedPartUsers(ctx context.Context, id model.BuildProfileID) ([]string, error)
	CurrentInputs(ctx context.Context, id model.BuildProfileID) (string, error)
}

// builderOn is the one rule for "the builder pages work now": the service exists, is switched on (BUILDER_URL and
// its token are set, which can change while TasmoFleet runs) and the firmware cache is there to keep the image. The
// routes (registerBuilder), Features.Builder (so the menu entry) and the switched-off page all ask it on every
// request, so none can offer a page that answers "switched off".
func (d Deps) builderOn() bool { return d.Builder != nil && d.Firmware != nil && d.Builder.Enabled() }

// The words of the builder pages, written once.
const (
	msgBuilderOff    = "The firmware builder is switched off because its address or token is not set, or the address cannot be used. TasmoFleet sends your build files to the builder container and keeps the image it returns, so it needs the builder's address and token."
	msgBuilderNoFW   = "The firmware builder is switched off because no firmware base URL is set. A finished image is kept in the firmware cache, and devices fetch it from there."
	msgBuilderFiles  = "Choose at least one build file."
	msgBuilderBusy   = "A build is already running. Wait until it ends or cancel it, then start this one."
	msgBuilderGone   = "The firmware builder was switched off."
	msgBuilderNoRoom = "The firmware cache is off, so a finished image has nowhere to go."
	msgBuilderSize   = "The upload is too large."
	msgBuilderRead   = "The upload could not be read."

	msgBuilderNotMultipart = "The upload must be multipart/form-data."
	msgBuilderManyParts    = "Too many form parts."
	msgBuilderBadField     = "Unexpected file field."
	msgBuilderBadText      = "A form field is unreadable or too long."
	msgBuilderBadFollow    = "The switch for new Tasmota releases is on or off, nothing else."
	msgBuilderNameTaken    = "A profile with that name exists. Choose another name."
	msgBuilderNoProfile    = "That profile no longer exists."
	msgBuilderNotStored    = "The profile could not be stored."
	msgBuilderSaved        = "Saved."
	msgBuilderPickProfile  = "Choose the profile to change."
	msgBuilderDeleteBusy   = "A build of this profile is running. Cancel it first, then delete the profile."
	msgBuilderSharedBuild  = "A shared part is not built on its own. Build a generated profile that uses it."
	msgBuilderBadPort      = "The MQTT port must be a number from 1 to 65535."
	msgBuilderPickShared   = "Choose the shared part."
	msgBldOutdated         = "Outdated: the profile or its shared part changed since this build."
	msgBldOutdatedLastGood = "Outdated: the profile or its shared part changed since the last successful build."
	msgBldSharedUnreadable = "The stored fields cannot be opened."
	msgBldSharedNoFields   = "The stored fields of this shared part cannot be opened, for example because the secret key changed. Add a new shared part, move the profiles on this one to it, then delete this one."
)

// The sentences with values inside, each written once as a whole (docs/dev/ground-rules.md, "Text shown to people").
func msgBldStored(f model.BuildFile) string {
	return fmt.Sprintf("Stored: %s. Choose a file to replace it.", bldFileLine(f))
}

// bldSource names what a profile or build is made from: a release tag, or the head of Tasmota's development branch.
func bldSource(tag string) string {
	if tag == builderapi.Development {
		return "Tasmota development branch"
	}
	return "Tasmota " + tag
}

func msgBldProfileSub(p model.BuildProfile) string {
	return fmt.Sprintf("Chip family %s, environment %s, %s.", p.Family, p.Env, bldSource(p.TasmotaTag))
}

func msgBldBuildSub(b model.FirmwareBuild) string {
	return fmt.Sprintf("%s, environment %s.", bldSource(b.TasmotaTag), b.Env)
}

func msgBldImageReady(label string) string {
	return fmt.Sprintf("The image is ready as %s in your custom firmware.", label)
}

func msgBldDeleteTitle(name string) string { return fmt.Sprintf("Delete the profile %s?", name) }

func msgBldSharedDeleteTitle(name string) string {
	return fmt.Sprintf("Delete the shared part %s?", name)
}

func msgBldGeneratedSub(p model.BuildProfile, shared string) string {
	return fmt.Sprintf("Chip family %s, environment %s, %s, shared part %s.", p.Family, p.Env, bldSource(p.TasmotaTag), shared)
}

func msgBldOnShared(name string) string {
	return fmt.Sprintf("Generated from the shared part %s.", name)
}

func msgBldStoredLines(f model.BuildFile) string {
	return fmt.Sprintf("Stored: %s. Paste lines to replace them; they are never shown again.", bldFileLine(f))
}

// msgBldSharedInUse says why a shared part was kept and what to do, naming the profiles that build on it.
func msgBldSharedInUse(name string, users []string) string {
	if len(users) == 1 {
		return fmt.Sprintf("The shared part %s is not deleted because the profile %s uses it. Move that profile to another shared part or delete it, then delete this shared part.", name, users[0])
	}
	return fmt.Sprintf("The shared part %s is not deleted because the profiles %s use it. Move those profiles to another shared part or delete them, then delete this shared part.", name, strings.Join(users, ", "))
}

func msgBldUsedBy(n int) string {
	if n == 1 {
		return "Used by 1 profile."
	}
	return fmt.Sprintf("Used by %d profiles.", n)
}

// builderOffPage is the answer of every builder page while the builder is off: the explanation of a switched-off
// feature, naming the setting an admin has to set (operators never get here: the guard refuses them first).
func (h *handler) builderOffPage(w http.ResponseWriter, r *http.Request) {
	adm := offAdmin{Body: msgBuilderOff, Setting: "BUILDER_URL, BUILDER_TOKEN", Href: builderSettingsPath, Label: "Open the builder settings"}
	if h.d.Firmware == nil {
		adm = offAdmin{Body: msgBuilderNoFW, Setting: "FIRMWARE_BASE_URL", Href: firmwareSettingsPath, Label: "Open the firmware settings"}
	}
	h.offPage(w, r, "Firmware builder is switched off", adm)
}

// registerBuilder adds the builder pages. They are registered whenever the service exists and ask builderOn on every
// request: the builder is switched on and off in the settings without a restart. The role guard runs first, so an
// operator is refused with 403 whatever the state of the builder.
func (h *handler) registerBuilder(route routeFunc, adm func(http.Handler) http.Handler) {
	gate := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !h.d.builderOn() {
				h.builderOffPage(w, r)
				return
			}
			f(w, r)
		}
	}
	route("GET "+BuilderPath, adm, gate(h.builderPage))
	route("POST "+BuilderCreatePath, adm, gate(h.builderCreate))
	route("POST "+BuilderFilesPath, adm, gate(h.builderUpdate))
	route("GET "+BuilderPath+"/profiles/{id}", adm, gate(h.builderProfilePage))
	route("GET "+BuilderPath+"/profiles/{id}/delete", adm, gate(h.builderDeleteConfirm))
	route("POST "+BuilderPath+"/profiles/{id}/delete", adm, gate(h.builderDelete))
	route("POST "+BuilderPath+"/profiles/{id}/build", adm, gate(h.builderStart))
	route("GET "+BuilderPath+"/builds/{id}", adm, gate(h.builderBuildPage))
	route("GET "+BuilderPath+"/builds/{id}/stream", adm, gate(h.builderBuildStream))
	route("POST "+BuilderPath+"/builds/{id}/cancel", adm, gate(h.builderCancel))
}

// ---- the list and the add form ----

// bldRow is a profile of the list with its newest build. For a generated profile, SharedName names its shared part
// and Outdated says that its newest successful build was made from inputs that have changed since (#1049).
type bldRow struct {
	P          model.BuildProfile
	Last       model.FirmwareBuild
	HasLast    bool
	SharedName string
	Outdated   bool
}

// bldSharedRow is a shared part of the list: its fields (never a password) and how many profiles build on it.
// Unreadable says its fields cannot be opened (another secret key, a damaged fields.json): the row is still listed,
// so the admin can open and delete it.
type bldSharedRow struct {
	P          model.BuildProfile
	V          builder.SharedView
	Users      int
	Unreadable bool
}

// bldSharedForm is the form of a shared part: empty to add one, the stored fields to change one. A password is never
// filled in: the form only says whether one is stored.
type bldSharedForm struct {
	ID                      model.BuildProfileID // 0: a new shared part
	Name                    string
	V                       builder.SharedView
	Texts                   []bldTextInput
	Base, CSRF, SubmitLabel string
}

// bldGenForm is the form of a generated profile.
type bldGenForm struct {
	ID                      model.BuildProfileID // 0: a new generated profile
	Name, Family, Env, Tag  string
	Releases                []string // the choices of the Tasmota field (bldTagChoices); none: a text input
	Follow                  bool     // the stored switch for new releases
	Families, Shared        []ui.Option
	Texts                   []bldTextInput
	Base, CSRF, SubmitLabel string
}

// bldTextInput is one of the two boxes of lines of a shared part or a generated profile. Stored lines are never put
// back into the box (they can hold credentials, CLAUDE.md safety rule 4): the help says what is stored, and new
// lines replace it.
type bldTextInput struct {
	Name, Label, Help string
	Stored            *model.BuildFile
}

func bldTextInputs(stored []model.BuildFile, shared bool) []bldTextInput {
	help := map[string]string{
		builderapi.FileUserConfigOverride: "This profile's own defines, after the shared part's lines. To change a value the shared part sets, write #undef NAME before your #define.",
		builderapi.FileCenv:               "This profile's own PlatformIO settings, after the shared part's.",
	}
	if shared {
		help = map[string]string{
			builderapi.FileUserConfigOverride: "Defines every profile on this shared part gets, after the fields above. Leave out the include guard.",
			builderapi.FileCenv:               "PlatformIO settings every profile on this shared part gets.",
		}
	}
	var out []bldTextInput
	for _, name := range builder.TextFiles {
		in := bldTextInput{Name: name, Label: name + " lines", Help: help[name]}
		if i := slices.IndexFunc(stored, func(f model.BuildFile) bool { return f.Name == name }); i >= 0 {
			in.Stored = &stored[i]
		}
		out = append(out, in)
	}
	return out
}

// bldSharedOptions lists the shared parts for the select of a generated profile.
func bldSharedOptions(shared []bldSharedRow, current model.BuildProfileID) []ui.Option {
	var out []ui.Option
	for _, r := range shared {
		out = append(out, ui.Option{Value: strconv.FormatInt(int64(r.P.ID), 10), Label: r.P.Name, Checked: r.P.ID == current})
	}
	return out
}

// bldForm is the values of the profile form: the add form is empty, the change form on a profile's page holds the
// stored values.
type bldForm struct {
	ID                      model.BuildProfileID // 0: a new profile
	Name, Family, Env, Tag  string
	Releases                []string // the choices of the Tasmota field (bldTagChoices); none: a text input
	Follow                  bool     // the stored switch for new releases
	Families                []ui.Option
	Files                   []bldFileInput
	Base, CSRF, SubmitLabel string
}

// bldFileInput is one of the four file inputs; Stored is the file the profile holds now (nil for a new profile).
type bldFileInput struct {
	Name, Help string
	Stored     *model.BuildFile
}

// bldFileHelp says what each allowed file is for, in the order of the form. The names come from builderapi, the one
// allow-list, so a file added there needs its line here (TestBuilderFormOffersEveryAllowedFile).
var bldFileHelp = map[string]string{
	builderapi.FileUserConfigOverride: "Your Tasmota settings, added at build time.",
	builderapi.FileCenv:               "Your own PlatformIO build settings.",
	builderapi.FileLocalCADescriptor:  "The certificate authority descriptor for TLS.",
	builderapi.FileLocalCAData:        "The certificate authority data for TLS.",
}

func bldFileInputs(stored []model.BuildFile) []bldFileInput {
	var out []bldFileInput
	for _, name := range builderapi.AllowedFiles {
		in := bldFileInput{Name: name, Help: bldFileHelp[name]}
		if i := slices.IndexFunc(stored, func(f model.BuildFile) bool { return f.Name == name }); i >= 0 {
			in.Stored = &stored[i]
		}
		out = append(out, in)
	}
	return out
}

// bldReleaseTags are the release tags of the cached index, newest first, as the builder takes them. It reads the index
// already in memory and never fetches: a page view must not reach out. Nil before the first fetch (and when the
// firmware cache is not the real one).
func (h *handler) bldReleaseTags() []string {
	cl, ok := h.d.Firmware.(firmware.CachedLister)
	if !ok {
		return nil
	}
	var out []string
	for _, r := range cl.CachedReleases() {
		if tag := "v" + r.Version; builderapi.ValidRef(tag) {
			out = append(out, tag)
		}
	}
	return out
}

// bldTagChoices are the release tags the Tasmota field offers: the index's, plus the stored tag when the index does
// not list it (an older release dropped from the feed), so a profile never loses its value. Nil when the index has
// none: the field is then a text input.
func bldTagChoices(index []string, current string) []string {
	if len(index) == 0 {
		return nil
	}
	out := slices.Clone(index)
	if current != "" && current != builderapi.Development && builderapi.ValidRef(current) && !slices.Contains(out, current) {
		out = append(out, current)
		slices.SortStableFunc(out, func(a, b string) int {
			return firmware.CompareVersions(strings.TrimPrefix(b, "v"), strings.TrimPrefix(a, "v"))
		})
	}
	return out
}

func bldFamilies(current string) []ui.Option {
	var out []ui.Option
	for _, f := range model.ChipFamilies {
		out = append(out, ui.Option{Value: string(f), Label: string(f), Checked: string(f) == current})
	}
	return out
}

// bldPage is the data of the list page.
type bldPage struct {
	Base, CSRF   string
	Rows         []bldRow             // uploaded and generated profiles
	Shared       []bldSharedRow       // shared parts
	Active       *model.FirmwareBuild // the build that runs now, if any
	Add          bldForm
	AddShared    bldSharedForm
	AddGenerated bldGenForm
	Error        string
}

// bldLists are the profiles and the shared parts of the list, and the build that runs now.
type bldLists struct {
	Rows   []bldRow
	Shared []bldSharedRow
	Active *model.FirmwareBuild
}

// builderRows lists the profiles with their newest build, the shared parts, and finds the active build. One query
// per profile: a home lab has a handful.
func (h *handler) builderRows(ctx context.Context) (bldLists, error) {
	var out bldLists
	ps, err := h.d.Builder.Profiles(ctx)
	if err != nil {
		return out, err
	}
	names, users := map[model.BuildProfileID]string{}, map[model.BuildProfileID]int{}
	for _, p := range ps {
		names[p.ID] = p.Name
		if p.SharedID != 0 {
			users[p.SharedID]++
		}
	}
	for _, p := range ps {
		if p.Kind == model.BuildKindShared {
			v, err := h.d.Builder.SharedPart(ctx, p.ID)
			if err != nil {
				h.log.WarnContext(ctx, "firmware builder: the fields of a shared part cannot be read", "profile", p.ID, "err", err)
			}
			out.Shared = append(out.Shared, bldSharedRow{P: p, V: v, Users: users[p.ID], Unreadable: err != nil})
			continue
		}
		row := bldRow{P: p, SharedName: names[p.SharedID]}
		bs, err := h.d.Builder.Builds(ctx, p.ID)
		if err != nil {
			return out, err
		}
		if len(bs) > 0 {
			row.Last, row.HasLast = bs[0], true
			if i := slices.IndexFunc(bs, bldSucceeded); i >= 0 {
				now, ok := h.bldInputs(ctx, p)
				row.Outdated = bldOutdated(now, ok, bs[i])
			}
			if bs[0].State.Active() && out.Active == nil {
				a := bs[0]
				out.Active = &a
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// bldInputs is the inputs hash a build of the generated profile p would have now; ok is false for any other kind.
// Nothing is stored; it is worked out on every page. A profile whose inputs cannot be read now is not marked and
// logs why, without a value.
func (h *handler) bldInputs(ctx context.Context, p model.BuildProfile) (now string, ok bool) {
	if p.Kind != model.BuildKindGenerated {
		return "", false
	}
	now, err := h.d.Builder.CurrentInputs(ctx, p.ID)
	if err != nil {
		h.log.WarnContext(ctx, "firmware builder: the inputs of a generated profile cannot be read", "profile", p.ID, "err", err)
		return "", false
	}
	return now, true
}

// bldOutdated reports whether build b was made from inputs that changed since: its profile or its shared part
// (#1049). Only a successful build is marked: its image is in custom firmware with the old values; a failed or
// cancelled build left no image.
func bldOutdated(now string, ok bool, b model.FirmwareBuild) bool {
	return ok && bldSucceeded(b) && now != b.InputsSHA256
}

func bldSucceeded(b model.FirmwareBuild) bool { return b.State == model.BuildSucceeded }

func (h *handler) builderPageData(r *http.Request) (bldPage, error) {
	l, err := h.builderRows(r.Context())
	if err != nil {
		return bldPage{}, err
	}
	base, csrf := httpBase(r), h.d.Guard.CSRFToken(r)
	return bldPage{Base: base, CSRF: csrf, Rows: l.Rows, Shared: l.Shared, Active: l.Active,
		Add:       bldForm{Base: base, CSRF: csrf, Releases: bldTagChoices(h.bldReleaseTags(), ""), Families: bldFamilies(""), Files: bldFileInputs(nil), SubmitLabel: "Add profile"},
		AddShared: bldSharedForm{Base: base, CSRF: csrf, Texts: bldTextInputs(nil, true), SubmitLabel: "Add shared part"},
		AddGenerated: bldGenForm{Base: base, CSRF: csrf, Releases: bldTagChoices(h.bldReleaseTags(), ""), Families: bldFamilies(""), Shared: bldSharedOptions(l.Shared, 0),
			Texts: bldTextInputs(nil, false), SubmitLabel: "Add generated profile"}}, nil
}

func (h *handler) builderPage(w http.ResponseWriter, r *http.Request) {
	p, err := h.builderPageData(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, "Firmware builder", "builder", nil)
	h.show(w, r, http.StatusOK, "builder", v, builderContent(p))
}

// ---- the upload forms ----

// builderUpload is what a profile form posted: the text fields and the files that were chosen (for a shared part and
// a generated profile the boxes of lines, posted under the names of the files they end up in). Kind and Shared come
// from the forms of #1049, Fields and Clear from the shared part's form. The passwords in Fields go only to the
// service: never into an answer, a log line or the audit.
type builderUpload struct {
	Profile, Name, Family, Env, Tag string
	Kind, Shared, Port              string
	Follow                          bool // follow_releases: the switch is on; a missing part is off (#898)
	Fields                          builder.SharedFields
	Clear                           []string
	Files                           map[string][]byte
}

// maxBuilderParts bounds the parts of one upload. The largest form, a shared part's, has thirteen (profile, name,
// six fields, two boxes, up to four Clear boxes, or kind instead of profile); the upload form has ten.
const maxBuilderParts = 16

// readBuilderUpload reads the multipart body as a stream (no form parsing, so no file spills to disk). Only the
// four allowed file inputs are read, each at most MaxFileSize+1 bytes; any other file part is refused. It answers
// the request itself, records the refusal under event (the save the form was for) and returns false when the body
// is not usable.
func (h *handler) readBuilderUpload(w http.ResponseWriter, r *http.Request, event string) (builderUpload, bool) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		h.builderRefused(w, r, event, "", "", http.StatusUnsupportedMediaType, msgBuilderNotMultipart)
		return builderUpload{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, BuilderUploadLimit)
	mr := multipart.NewReader(r.Body, params["boundary"])
	up := builderUpload{Files: map[string][]byte{}}
	readErr := func(err error) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			h.builderRefused(w, r, event, "", up.Name, http.StatusRequestEntityTooLarge, msgBuilderSize)
			return
		}
		h.builderRefused(w, r, event, "", up.Name, http.StatusBadRequest, msgBuilderRead)
	}
	for parts := 0; ; parts++ {
		if parts > maxBuilderParts {
			h.builderRefused(w, r, event, "", up.Name, http.StatusBadRequest, msgBuilderManyParts)
			return up, false
		}
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return up, true
		}
		if err != nil {
			readErr(err)
			return up, false
		}
		name := part.FormName()
		if slices.Contains(builderapi.AllowedFiles, name) {
			b, err := io.ReadAll(io.LimitReader(part, builderapi.MaxFileSize+1))
			if err != nil {
				readErr(err)
				return up, false
			}
			switch {
			case len(b) > builderapi.MaxFileSize:
				h.builderRefused(w, r, event, "", up.Name, http.StatusRequestEntityTooLarge, msgBuilderFileSize(name))
				return up, false
			case len(b) > 0: // an input with no file chosen is an empty part
				up.Files[name] = b
			}
			continue
		}
		if part.FileName() != "" {
			h.builderRefused(w, r, event, "", up.Name, http.StatusBadRequest, msgBuilderBadField)
			return up, false
		}
		b, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
		if err != nil || len(b) > maxFieldBytes {
			h.builderRefused(w, r, event, "", up.Name, http.StatusBadRequest, msgBuilderBadText)
			return up, false
		}
		switch name {
		case "profile":
			up.Profile = string(b)
		case "name":
			up.Name = strings.TrimSpace(string(b))
		case "family":
			up.Family = strings.TrimSpace(string(b))
		case "env":
			up.Env = strings.TrimSpace(string(b))
		case "tasmota":
			up.Tag = strings.TrimSpace(string(b))
		case "kind":
			up.Kind = string(b)
		case "shared":
			up.Shared = string(b)
		case "follow_releases":
			// A checkbox posts its value when on and nothing when off, so a missing part is off and the one
			// value is "true". Whether this profile may follow is the service's rule, not this page's.
			if string(b) != "true" {
				h.builderRefused(w, r, event, "", up.Name, http.StatusBadRequest, msgBuilderBadFollow)
				return up, false
			}
			up.Follow = true
		case builder.FieldMQTTHost:
			up.Fields.MQTTHost = strings.TrimSpace(string(b))
		case builder.FieldMQTTPort:
			up.Port = strings.TrimSpace(string(b))
		case builder.FieldMQTTUser:
			up.Fields.MQTTUser = string(b)
		case builder.FieldMQTTPassword:
			up.Fields.MQTTPassword = string(b)
		case builder.FieldWiFiSSID:
			up.Fields.WiFiSSID = string(b)
		case builder.FieldWiFiPassword:
			up.Fields.WiFiPassword = string(b)
		case "clear":
			up.Clear = append(up.Clear, string(b))
		}
	}
}

// msgBuilderFileSize names the file and its limit; it never holds a byte of the file.
func msgBuilderFileSize(name string) string {
	return fmt.Sprintf("%s is larger than %s.", name, humanBytes(builderapi.MaxFileSize))
}

// builderReply is the answer to an upload: a banner for the result element of the form (htmx swaps it in).
func (h *handler) builderReply(w http.ResponseWriter, r *http.Request, status int, tone ui.Tone, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := bldResult(tone, text).Render(r.Context(), w); err != nil {
		h.log.WarnContext(r.Context(), "builder answer not written", "err", err)
	}
}

// builderRefused answers a profile or shared part save that is not stored and records it (#1550), as
// firmwareCustomUpload records a refused upload: the action the save would have had, result refused (failed when
// TasmoFleet itself could not store it), the words the person reads and the posted name. Never a field value or a
// byte of a file: the words are fixed texts or come from builderInvalid.
func (h *handler) builderRefused(w http.ResponseWriter, r *http.Request, event, target, name string, status int, msg string) {
	result := "refused"
	if status >= http.StatusInternalServerError {
		result = "failed"
	}
	h.recordFirmware(r, event, target, map[string]any{"name": name, "reason": msg}, result)
	h.builderReply(w, r, status, ui.ToneDanger, msg)
}

// builderInvalid maps the service's refusal of a profile to a status and words, and records it under event. The
// texts come from package builder and builderapi (a file name, a size, the tag or env rule), never from a file's
// content.
func (h *handler) builderInvalid(w http.ResponseWriter, r *http.Request, event, target, name string, err error) {
	switch {
	case errors.Is(err, builder.ErrInvalid):
		h.builderRefused(w, r, event, target, name, http.StatusUnprocessableEntity, builderErrText(err))
	case errors.Is(err, store.ErrConflict):
		h.builderRefused(w, r, event, target, name, http.StatusConflict, msgBuilderNameTaken)
	case errors.Is(err, store.ErrNotFound):
		h.builderRefused(w, r, event, target, name, http.StatusNotFound, msgBuilderNoProfile)
	default:
		h.log.ErrorContext(r.Context(), "firmware builder: profile not stored", "err", err)
		h.builderRefused(w, r, event, target, name, http.StatusInternalServerError, msgBuilderNotStored)
	}
}

// builderErrText is a refusal of package builder as a sentence: the package's prefixes dropped, a capital first.
func builderErrText(err error) string {
	s := err.Error()
	for _, p := range []string{builder.ErrInvalid.Error() + ": ", builderapi.ErrInvalid.Error() + ": "} {
		s = strings.TrimPrefix(s, p)
	}
	s = upperFirst(strings.TrimSpace(s))
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// builderDone ends a successful upload: a full page load of the list or the profile shows the result.
func (h *handler) builderDone(w http.ResponseWriter, r *http.Request, to, flash string) {
	w.Header().Set("HX-Redirect", httpx.BasePath(r.Context())+to+"?ok="+flash)
	h.builderReply(w, r, http.StatusOK, ui.ToneOK, msgBuilderSaved)
}

func fileNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for _, n := range builderapi.AllowedFiles {
		if _, ok := files[n]; ok {
			names = append(names, n)
		}
	}
	return names
}

func profileDetail(p model.BuildProfile, files []string) map[string]any {
	return map[string]any{"name": p.Name, "family": string(p.Family), "env": p.Env, "tasmota": p.TasmotaTag, "follow": p.FollowReleases, "files": files}
}

func profileTarget(id model.BuildProfileID) string {
	return "build-profile:" + strconv.FormatInt(int64(id), 10)
}

// builderCreate stores a new profile from one of the add forms: an upload, a shared part or a generated profile.
func (h *handler) builderCreate(w http.ResponseWriter, r *http.Request) {
	up, ok := h.readBuilderUpload(w, r, "firmware.builder.profile.create")
	if !ok {
		return
	}
	switch up.Kind {
	case string(model.BuildKindShared):
		h.builderSave(w, r, model.BuildProfile{}, up)
		return
	case string(model.BuildKindGenerated):
		h.builderSave(w, r, model.BuildProfile{Kind: model.BuildKindGenerated}, up)
		return
	}
	if len(up.Files) == 0 {
		h.builderRefused(w, r, "firmware.builder.profile.create", "", up.Name, http.StatusUnprocessableEntity, msgBuilderFiles)
		return
	}
	p, err := h.d.Builder.CreateProfile(r.Context(), actor(r), builder.ProfileInput{Name: up.Name, Family: model.ChipFamily(up.Family),
		Env: up.Env, TasmotaTag: up.Tag, FollowReleases: up.Follow, Files: up.Files})
	if err != nil {
		h.builderInvalid(w, r, "firmware.builder.profile.create", "", up.Name, err)
		return
	}
	h.recordFirmware(r, "firmware.builder.profile.create", profileTarget(p.ID), profileDetail(p, fileNames(up.Files)), "ok")
	h.builderDone(w, r, BuilderPath, "profile-added")
}

// builderUpdate changes a profile: the files that were chosen replace the stored ones, the others stay. A field the
// form leaves out keeps its stored value (UpdateProfile writes name, family, env and tag as given, so the stored
// ones are the starting point).
func (h *handler) builderUpdate(w http.ResponseWriter, r *http.Request) {
	up, ok := h.readBuilderUpload(w, r, "firmware.builder.profile.update")
	if !ok {
		return
	}
	id, err := strconv.ParseInt(up.Profile, 10, 64)
	if err != nil {
		h.builderRefused(w, r, "firmware.builder.profile.update", "", up.Name, http.StatusBadRequest, msgBuilderPickProfile)
		return
	}
	cur, err := h.d.Builder.Profile(r.Context(), model.BuildProfileID(id))
	if err != nil {
		h.builderInvalid(w, r, "firmware.builder.profile.update", profileTarget(model.BuildProfileID(id)), up.Name, err)
		return
	}
	if cur.Kind != model.BuildKindFiles {
		h.builderSave(w, r, cur, up)
		return
	}
	// The switch is posted whole like a shared part's fields: a missing part is off, which a checkbox needs to say off.
	in := builder.ProfileInput{Name: cur.Name, Family: cur.Family, Env: cur.Env, TasmotaTag: cur.TasmotaTag, FollowReleases: up.Follow, Files: up.Files}
	if up.Name != "" {
		in.Name = up.Name
	}
	if up.Family != "" {
		in.Family = model.ChipFamily(up.Family)
	}
	if up.Env != "" {
		in.Env = up.Env
	}
	if up.Tag != "" {
		in.TasmotaTag = up.Tag
	}
	p, err := h.d.Builder.UpdateProfile(r.Context(), cur.ID, in)
	if err != nil {
		h.builderInvalid(w, r, "firmware.builder.profile.update", profileTarget(cur.ID), in.Name, err)
		return
	}
	h.recordFirmware(r, "firmware.builder.profile.update", profileTarget(p.ID), profileDetail(p, fileNames(up.Files)), "ok")
	h.builderDone(w, r, BuilderPath+"/profiles/"+strconv.FormatInt(int64(p.ID), 10), "profile-saved")
}

// builderSave adds (cur.ID 0) or changes a shared part or a generated profile (#1049). A new shared part comes with
// an empty cur and up.Kind "shared"; a new generated profile with cur.Kind generated. The stored values are the
// starting point of a change, as for an upload; the fields of a shared part are always posted whole, so an empty
// field is cleared (a password only through its Clear box: empty keeps it).
func (h *handler) builderSave(w http.ResponseWriter, r *http.Request, cur model.BuildProfile, up builderUpload) {
	kind := cur.Kind
	if cur.ID == 0 && up.Kind == string(model.BuildKindShared) {
		kind = model.BuildKindShared
	}
	in := builder.ProfileInput{Kind: kind, Name: cur.Name, Family: cur.Family, Env: cur.Env, TasmotaTag: cur.TasmotaTag, SharedID: cur.SharedID,
		FollowReleases: up.Follow, Files: up.Files}
	for _, c := range up.Clear {
		if slices.Contains(builder.TextFiles, c) {
			in.Remove = append(in.Remove, c)
		} else {
			in.Clear = append(in.Clear, c)
		}
	}
	if up.Name != "" {
		in.Name = up.Name
	}
	// The actions are whole literals: the audit key test finds every recorded action in the source.
	event, target := "firmware.builder.profile.update", profileTarget(cur.ID)
	switch {
	case kind == model.BuildKindShared && cur.ID == 0:
		event = "firmware.builder.shared.create"
	case kind == model.BuildKindShared:
		event = "firmware.builder.shared.update"
	case cur.ID == 0:
		event = "firmware.builder.profile.create"
	}
	if cur.ID == 0 {
		target = ""
	}
	var before builder.SharedView
	if kind == model.BuildKindShared {
		in.Fields = up.Fields
		if up.Port != "" {
			n, err := strconv.Atoi(up.Port)
			if err != nil || n < 1 || n > 65535 {
				h.builderRefused(w, r, event, target, in.Name, http.StatusUnprocessableEntity, msgBuilderBadPort)
				return
			}
			in.Fields.MQTTPort = n
		}
		if cur.ID != 0 {
			v, err := h.d.Builder.SharedPart(r.Context(), cur.ID)
			if err != nil {
				h.builderInvalid(w, r, event, target, in.Name, err)
				return
			}
			before = v
		}
	} else {
		if up.Family != "" {
			in.Family = model.ChipFamily(up.Family)
		}
		if up.Env != "" {
			in.Env = up.Env
		}
		if up.Tag != "" {
			in.TasmotaTag = up.Tag
		}
		if up.Shared != "" {
			n, err := strconv.ParseInt(up.Shared, 10, 64)
			if err != nil {
				h.builderRefused(w, r, event, target, in.Name, http.StatusUnprocessableEntity, msgBuilderPickShared)
				return
			}
			in.SharedID = model.BuildProfileID(n)
		}
	}
	var p model.BuildProfile
	var err error
	if cur.ID == 0 {
		p, err = h.d.Builder.CreateProfile(r.Context(), actor(r), in)
	} else {
		p, err = h.d.Builder.UpdateProfile(r.Context(), cur.ID, in)
	}
	if err != nil {
		h.builderInvalid(w, r, event, target, in.Name, err)
		return
	}
	detail := profileDetail(p, fileNames(up.Files))
	to, flash := BuilderPath+"/profiles/"+strconv.FormatInt(int64(p.ID), 10), "profile-saved"
	if cur.ID == 0 {
		to, flash = BuilderPath, "profile-added"
	}
	if kind == model.BuildKindShared {
		detail = map[string]any{"name": p.Name, "fields": changedFields(before, in), "files": fileNames(up.Files)}
	} else if sp, err := h.d.Builder.Profile(r.Context(), p.SharedID); err == nil {
		detail["shared"] = sp.Name
	}
	if len(in.Remove) > 0 {
		detail["removed"] = in.Remove
	}
	h.recordFirmware(r, event, profileTarget(p.ID), detail, "ok")
	h.builderDone(w, r, to, flash)
}

// changedFields names the fields of a shared part a save changed, never their values: a password counts when one
// was typed or its Clear box was ticked.
func changedFields(before builder.SharedView, in builder.ProfileInput) []string {
	f := in.Fields
	var out []string
	add := func(name string, changed bool) {
		if changed {
			out = append(out, name)
		}
	}
	add(builder.FieldMQTTHost, f.MQTTHost != before.MQTTHost)
	add(builder.FieldMQTTPort, f.MQTTPort != before.MQTTPort)
	add(builder.FieldMQTTUser, f.MQTTUser != before.MQTTUser)
	add(builder.FieldMQTTPassword, f.MQTTPassword != "" || slices.Contains(in.Clear, builder.FieldMQTTPassword))
	add(builder.FieldWiFiSSID, f.WiFiSSID != before.WiFiSSID)
	add(builder.FieldWiFiPassword, f.WiFiPassword != "" || slices.Contains(in.Clear, builder.FieldWiFiPassword))
	return out
}

// bldBuildText says what Build does, as one sentence with its values inside.
func bldBuildText(p model.BuildProfile) string {
	if p.TasmotaTag == builderapi.Development {
		return fmt.Sprintf("Build the newest commit of Tasmota's development branch for %s from this profile. It takes a few minutes, and only one build runs at a time.", p.Family)
	}
	return fmt.Sprintf("Build the firmware of Tasmota %s for %s from this profile. It takes a few minutes, and only one build runs at a time.", p.TasmotaTag, p.Family)
}

// msgBldFollows is the sentence a release profile with the switch on adds to its Build card.
const msgBldFollows = "TasmoFleet also builds it for each new Tasmota release."

// msgBldStartedBySystem says who started a build the service started itself when a new release came out (#898).
func msgBldStartedBySystem(tag string) string {
	return "TasmoFleet for release " + tag
}

// bldRunningText is the line of the banner that points at the build that runs now.
func bldRunningText(b model.FirmwareBuild) string {
	return fmt.Sprintf("A build is running: %s #%d.", b.ProfileName, b.ID)
}

// bldFacts are the facts of a build as rows; an instant is a <time> element the browser repaints.
func bldFacts(d bldBuild) []ui.KVRow {
	by := d.By
	if d.B.StartedBy == bldSystemActor {
		by = msgBldStartedBySystem(d.B.TasmotaTag)
	}
	rows := []ui.KVRow{{Key: "Started by", Value: by}, {Key: "Started", At: d.B.StartedAt}}
	if !d.B.FinishedAt.IsZero() {
		rows = append(rows, ui.KVRow{Key: "Ended", At: d.B.FinishedAt})
	}
	// What the build was made from, as the builder reported it: left out while it is empty (a running, failed or
	// pre-0.55 build). The commit links to Tasmota's repository; the core stored it only as a full commit hash.
	if v := d.B.SourceVersion; v != "" {
		rows = append(rows, ui.KVRow{Key: "Version", Value: v, Mono: true})
	}
	if c := d.B.SourceCommit; c != "" {
		rows = append(rows, ui.KVRow{Key: "Commit", Value: bldShortCommit(c), Mono: true, Href: bldCommitURL(c), Title: c})
	}
	return append(rows, ui.KVRow{Key: "Inputs", Value: shortHash(d.B.InputsSHA256), Mono: true})
}

// bldSystemActor is the actor key of the builds the service starts itself: the "system" of package builder, the key
// of systemActors that principals.go turns into "System".
const bldSystemActor = "system"

// bldShortCommit is the first seven characters of a commit hash.
func bldShortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// bldCommitURL is the page of a commit in Tasmota's repository.
func bldCommitURL(sha string) string { return "https://github.com/arendst/Tasmota/commit/" + sha }

// ---- a profile ----

// bldProfile is the data of a profile's page: an uploaded profile (Change), a generated one (ChangeGen, SharedName,
// Outdated) or a shared part (ChangeShared, Users).
type bldProfile struct {
	Base, CSRF   string
	P            model.BuildProfile
	Builds       []bldBuildRow
	Active       *model.FirmwareBuild
	Change       bldForm
	ChangeGen    bldGenForm
	ChangeShared bldSharedForm
	SharedName   string
	Outdated     bool                 // the newest successful build of a generated profile is outdated (#1049)
	Users        []model.BuildProfile // the profiles that build on this shared part
	Error        string
}

// Sub is the line under the page title.
func (d bldProfile) Sub() string {
	switch d.P.Kind {
	case model.BuildKindShared:
		return msgBldUsedBy(len(d.Users))
	case model.BuildKindGenerated:
		return msgBldGeneratedSub(d.P, d.SharedName)
	case model.BuildKindFiles:
	}
	return msgBldProfileSub(d.P)
}

// bldBuildRow is one build of the history with its words. Outdated: a successful build made from inputs that
// changed since (#1049).
type bldBuildRow struct {
	B        model.FirmwareBuild
	By       string
	Outdated bool
}

func pathID(r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n, err == nil && n > 0
}

func (h *handler) builderNotFound(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r, "Not found", "This page doesn’t exist",
		"The profile or build may have been deleted, or the link is mistyped.",
		ui.Btn{Label: "Open the builder", Kind: "primary", Href: BuilderPath}, ui.Btn{Label: "Go to dashboard", Href: "/"})
}

// builderProfileData reads the profile and its builds; ok is false (and the 404 written) for an unknown id.
func (h *handler) builderProfileData(w http.ResponseWriter, r *http.Request) (bldProfile, bool) {
	id, ok := pathID(r)
	if !ok {
		h.builderNotFound(w, r)
		return bldProfile{}, false
	}
	p, err := h.d.Builder.Profile(r.Context(), model.BuildProfileID(id))
	if errors.Is(err, store.ErrNotFound) {
		h.builderNotFound(w, r)
		return bldProfile{}, false
	}
	if err != nil {
		h.fail(w, r, err)
		return bldProfile{}, false
	}
	bs, err := h.d.Builder.Builds(r.Context(), p.ID)
	if err != nil {
		h.fail(w, r, err)
		return bldProfile{}, false
	}
	l, err := h.builderRows(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return bldProfile{}, false
	}
	base, csrf := httpBase(r), h.d.Guard.CSRFToken(r)
	d := bldProfile{Base: base, CSRF: csrf, P: p, Active: l.Active}
	switch p.Kind {
	case model.BuildKindShared:
		// Fields that cannot be opened do not take the page down: Used by and Delete stay, so the admin can move
		// the profiles and delete the part. builderRows has logged why.
		v, err := h.d.Builder.SharedPart(r.Context(), p.ID)
		if err != nil {
			d.Error = msgBldSharedNoFields
		}
		for _, row := range l.Rows {
			if row.P.SharedID == p.ID {
				d.Users = append(d.Users, row.P)
			}
		}
		d.ChangeShared = bldSharedForm{ID: p.ID, Name: p.Name, V: v, Texts: bldTextInputs(p.Files, true), Base: base, CSRF: csrf, SubmitLabel: "Save changes"}
	case model.BuildKindGenerated:
		for _, row := range l.Shared {
			if row.P.ID == p.SharedID {
				d.SharedName = row.P.Name
			}
		}
		d.ChangeGen = bldGenForm{ID: p.ID, Name: p.Name, Family: string(p.Family), Env: p.Env, Tag: p.TasmotaTag, Releases: bldTagChoices(h.bldReleaseTags(), p.TasmotaTag), Follow: p.FollowReleases, Base: base, CSRF: csrf,
			Families: bldFamilies(string(p.Family)), Shared: bldSharedOptions(l.Shared, p.SharedID), Texts: bldTextInputs(p.Files, false), SubmitLabel: "Save changes"}
	case model.BuildKindFiles:
		d.Change = bldForm{ID: p.ID, Name: p.Name, Family: string(p.Family), Env: p.Env, Tag: p.TasmotaTag, Releases: bldTagChoices(h.bldReleaseTags(), p.TasmotaTag), Follow: p.FollowReleases, Base: base, CSRF: csrf,
			Families: bldFamilies(string(p.Family)), Files: bldFileInputs(p.Files), SubmitLabel: "Save changes"}
	}
	now, ok := h.bldInputs(r.Context(), p)
	for _, b := range bs {
		d.Builds = append(d.Builds, bldBuildRow{B: b, By: h.pr.Text(b.StartedBy), Outdated: bldOutdated(now, ok, b)})
	}
	if i := slices.IndexFunc(bs, bldSucceeded); i >= 0 {
		d.Outdated = d.Builds[i].Outdated
	}
	return d, true
}

func (h *handler) showBuilderProfile(w http.ResponseWriter, r *http.Request, status int, d bldProfile) {
	v := h.view(r, d.P.Name, "builder", nil)
	v.Crumbs = []ui.Crumb{{Label: d.P.Name}}
	h.show(w, r, status, "builder_profile", v, builderProfileContent(d))
}

func (h *handler) builderProfilePage(w http.ResponseWriter, r *http.Request) {
	if d, ok := h.builderProfileData(w, r); ok {
		h.showBuilderProfile(w, r, http.StatusOK, d)
	}
}

// builderStart starts a build of the profile and opens its page.
func (h *handler) builderStart(w http.ResponseWriter, r *http.Request) {
	d, ok := h.builderProfileData(w, r)
	if !ok {
		return
	}
	b, err := h.d.Builder.StartBuild(r.Context(), actor(r), d.P.ID)
	var refused string
	switch {
	case errors.Is(err, builder.ErrBusy):
		refused = msgBuilderBusy
	case errors.Is(err, builder.ErrOff):
		refused = msgBuilderGone
	case errors.Is(err, builder.ErrNoFirmware):
		refused = msgBuilderNoRoom
	case errors.Is(err, builder.ErrSharedPart):
		refused = msgBuilderSharedBuild
	case err != nil:
		h.fail(w, r, err)
		return
	}
	if refused != "" {
		d.Error = refused
		h.showBuilderProfile(w, r, http.StatusConflict, d)
		return
	}
	result := "ok"
	if b.State == model.BuildFailed { // the builder refused it; the build page shows why
		result = "failed"
	}
	h.recordFirmware(r, "firmware.builder.build.start", buildTarget(b.ID), map[string]any{"profile": d.P.Name, "tasmota": b.TasmotaTag, "env": b.Env}, result)
	redirect(w, r, BuilderPath+"/builds/"+strconv.FormatInt(int64(b.ID), 10))
}

func buildTarget(id model.BuildID) string { return "build:" + strconv.FormatInt(int64(id), 10) }

// builderDeleteWords confirm deleting a profile: the page of its Delete link.
func builderDeleteWords(name string) confirmWords {
	return confirmWords{
		Title: msgBldDeleteTitle(name),
		Text:  "The profile and its stored files are removed for good, and TasmoFleet cannot show them again, so keep your own copy. Builds already made keep their log and their image.",
		Verb:  "Delete profile",
	}
}

func (h *handler) builderDeleteConfirm(w http.ResponseWriter, r *http.Request) {
	d, ok := h.builderProfileData(w, r)
	if !ok {
		return
	}
	id := strconv.FormatInt(int64(d.P.ID), 10)
	facts := []confirmFact{{Name: "Profile", Value: d.P.Name}, {Name: "Chip family", Value: string(d.P.Family), Code: true},
		{Name: "Tasmota", Value: d.P.TasmotaTag + " · " + d.P.Env, Code: true}}
	words := builderDeleteWords(d.P.Name)
	if d.P.Kind == model.BuildKindShared {
		facts = []confirmFact{{Name: "Shared part", Value: d.P.Name}}
		words = builderSharedDeleteWords(d.P.Name)
	}
	h.renderActionConfirm(w, r, "builder", actionConfirm{
		Crumbs: []ui.Crumb{{Label: d.P.Name, Path: BuilderPath + "/profiles/" + id}}, Last: "Delete",
		Facts:  facts,
		Action: BuilderPath + "/profiles/" + id + "/delete", Fields: []confirmField{{Name: "confirm", Value: "yes"}},
		CancelHref: BuilderPath + "/profiles/" + id,
	}.words(words))
}

// builderSharedDeleteWords confirm deleting a shared part.
func builderSharedDeleteWords(name string) confirmWords {
	return confirmWords{
		Title: msgBldSharedDeleteTitle(name),
		Text:  "The shared part, its fields and its lines are removed for good, and TasmoFleet cannot show them again, so keep your own copy. A shared part that a profile uses is kept.",
		Verb:  "Delete shared part",
	}
}

func (h *handler) builderDelete(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if r.PostFormValue("confirm") != "yes" {
		h.builderNotFound(w, r)
		return
	}
	d, ok := h.builderProfileData(w, r)
	if !ok {
		return
	}
	switch err := h.d.Builder.DeleteProfile(r.Context(), d.P.ID); {
	case errors.Is(err, builder.ErrBusy):
		d.Error = msgBuilderDeleteBusy
		h.showBuilderProfile(w, r, http.StatusConflict, d)
		return
	case errors.Is(err, store.ErrProfileInUse):
		users, uerr := h.d.Builder.SharedPartUsers(r.Context(), d.P.ID)
		if uerr != nil {
			h.fail(w, r, uerr)
			return
		}
		d.Error = msgBldSharedInUse(d.P.Name, users)
		h.showBuilderProfile(w, r, http.StatusConflict, d)
		return
	case err != nil && !errors.Is(err, store.ErrNotFound):
		h.fail(w, r, err)
		return
	}
	if d.P.Kind == model.BuildKindShared {
		h.recordFirmware(r, "firmware.builder.shared.delete", profileTarget(d.P.ID), map[string]any{"name": d.P.Name}, "ok")
		redirect(w, r, BuilderPath+"?ok=profile-deleted")
		return
	}
	h.recordFirmware(r, "firmware.builder.profile.delete", profileTarget(d.P.ID), profileDetail(d.P, nil), "ok")
	redirect(w, r, BuilderPath+"?ok=profile-deleted")
}

// ---- a build ----

// bldBuild is the data of a build's page and of the fragment its stream sends.
type bldBuild struct {
	Base, CSRF  string
	B           model.FirmwareBuild
	By          string
	ProfileURL  string // "" once the profile is deleted
	UpdateURL   string // the update page with the image chosen (the firmware page while updates are off); "" without an image
	UpdateLabel string // what the button to UpdateURL says
	ImageLabel  string
	Error       string
}

// Running reports that the build has not ended: the page holds the stream.
func (b bldBuild) Running() bool { return b.B.State.Active() }

// cardAttrs are the stream attributes of the build card: while the build is active it holds the connection and
// swaps itself once, with the last state ("build-done", which has none, so the browser closes the connection). It
// must not be the element that changes on every message: htmx closes an EventSource when its element is replaced,
// and the new element would open another one (see liveAttrs).
func (b bldBuild) cardAttrs() templ.Attributes {
	if !b.Running() {
		return nil
	}
	return templ.Attributes{
		"hx-ext":      "sse",
		"sse-connect": b.Base + BuilderPath + "/builds/" + strconv.FormatInt(int64(b.B.ID), 10) + "/stream",
		"sse-swap":    "build-done",
		"hx-swap":     "outerHTML",
	}
}

// liveAttrs are the attributes of the part of the card that changes while the build runs (state, reason, facts and
// log): the stream replaces its content with every change ("build"). It holds no connection and sits inside the card
// that does, and the Cancel button lies outside it, so a click is not lost to a re-render.
func (b bldBuild) liveAttrs() templ.Attributes {
	if !b.Running() {
		return nil
	}
	return templ.Attributes{"sse-swap": "build", "hx-swap": "innerHTML"}
}

func (h *handler) buildData(r *http.Request, b model.FirmwareBuild) bldBuild {
	d := bldBuild{Base: httpBase(r), CSRF: h.d.Guard.CSRFToken(r), B: b, By: h.pr.Text(b.StartedBy)}
	if b.ProfileID != 0 {
		d.ProfileURL = BuilderPath + "/profiles/" + strconv.FormatInt(int64(b.ProfileID), 10)
	}
	if b.State == model.BuildSucceeded && b.ArtifactID != 0 {
		if cu, ok := h.customService(); ok {
			if imgs, err := cu.CustomImages(r.Context()); err == nil {
				for _, img := range imgs {
					if img.Artifact.ID == b.ArtifactID && img.Artifact.Source == firmware.CustomSource {
						d.ImageLabel = img.Label
						d.UpdateURL, d.UpdateLabel = "/firmware", "Open the firmware page"
						if h.d.updatesOn() {
							d.UpdateURL, d.UpdateLabel = "/updates/new?release="+customReleasePrefix+img.Artifact.Custom, "Update devices with it"
						}
					}
				}
			}
		}
	}
	return d
}

// builderBuild reads the build of the path; ok is false (and the 404 written) for an unknown id.
func (h *handler) builderBuild(w http.ResponseWriter, r *http.Request) (model.FirmwareBuild, bool) {
	id, ok := pathID(r)
	if !ok {
		h.builderNotFound(w, r)
		return model.FirmwareBuild{}, false
	}
	b, err := h.d.Builder.Build(r.Context(), model.BuildID(id))
	if errors.Is(err, store.ErrNotFound) {
		h.builderNotFound(w, r)
		return b, false
	}
	if err != nil {
		h.fail(w, r, err)
		return b, false
	}
	return b, true
}

func (h *handler) builderBuildPage(w http.ResponseWriter, r *http.Request) {
	b, ok := h.builderBuild(w, r)
	if !ok {
		return
	}
	title := b.ProfileName + " #" + strconv.FormatInt(int64(b.ID), 10)
	v := h.view(r, title, "builder", nil)
	v.Crumbs = []ui.Crumb{{Label: title}}
	h.show(w, r, http.StatusOK, "builder_build", v, builderBuildContent(h.buildData(r, b)))
}

// buildKey changes whenever what the page shows of the build changes. The log enters by its content, not its length:
// the service keeps only the tail of a long log, which can change while its length stays the same.
func buildKey(b model.FirmwareBuild) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(b.Log))
	return fmt.Sprint(b.State, h.Sum64(), b.Error, b.ArtifactID)
}

// builderBuildStream pushes the build as an HTML fragment whenever its state or log changes: "build" (the part that
// changes) while it runs, then once "build-done" (the whole card, without stream attributes, so the browser drops the
// connection instead of reconnecting). The service saves the log as it grows, so the stored build is polled once a
// second. It ends when the build ends, the client leaves, the session
// or the admin role is gone (the re-check of every admin stream), or the server stops.
func (h *handler) builderBuildStream(w http.ResponseWriter, r *http.Request) {
	b, ok := h.builderBuild(w, r)
	if !ok {
		return
	}
	user := actor(r)
	if !h.acquireStream(user) {
		http.Error(w, "too many open event streams", http.StatusTooManyRequests)
		return
	}
	defer h.releaseStream(user)
	checker, _ := h.d.Guard.(sessionChecker)
	rc := http.NewResponseController(w)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	lastCheck := h.d.Clock.Now()
	lastKey := ""
	for {
		if key := buildKey(b); key != lastKey {
			lastKey = key
			event, view := "build", builderBuildLive(h.buildData(r, b))
			if !b.State.Active() {
				event, view = "build-done", builderBuildCard(h.buildData(r, b))
			}
			var frag bytes.Buffer
			if err := view.Render(r.Context(), &frag); err != nil {
				return
			}
			var buf bytes.Buffer
			writeSSE(&buf, event, frag.String())
			if _, err := buf.WriteTo(w); err != nil || rc.Flush() != nil {
				return
			}
			if !b.State.Active() {
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		}
		if now := h.d.Clock.Now(); now.Sub(lastCheck) >= h.d.SSERecheck {
			lastCheck = now
			if !adminStreamOpen(r, checker) {
				return
			}
		}
		next, err := h.d.Builder.Build(r.Context(), b.ID)
		if err != nil {
			return // gone, or the store failed: the browser reconnects and the page answers
		}
		b = next
	}
}

// builderCancel stops the running build and opens its page.
func (h *handler) builderCancel(w http.ResponseWriter, r *http.Request) {
	b, ok := h.builderBuild(w, r)
	if !ok {
		return
	}
	switch err := h.d.Builder.CancelBuild(r.Context(), b.ID); {
	case err == nil:
		h.recordFirmware(r, "firmware.builder.build.cancel", buildTarget(b.ID), map[string]any{"profile": b.ProfileName}, "ok")
	case errors.Is(err, builder.ErrNotRunning): // it ended meanwhile: the page shows how
	default:
		h.fail(w, r, err)
		return
	}
	redirect(w, r, BuilderPath+"/builds/"+strconv.FormatInt(int64(b.ID), 10))
}

func msgBldRemoveLines(name string) string { return fmt.Sprintf("Remove the stored %s lines", name) }
