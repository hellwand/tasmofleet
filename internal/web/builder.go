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
	msgBuilderNameTaken    = "A profile with that name exists. Choose another name."
	msgBuilderNoProfile    = "That profile no longer exists."
	msgBuilderNotStored    = "The profile could not be stored."
	msgBuilderSaved        = "Saved."
	msgBuilderPickProfile  = "Choose the profile to change."
	msgBuilderDeleteBusy   = "A build of this profile is running. Cancel it first, then delete the profile."
)

// The sentences with values inside, each written once as a whole (docs/dev/ground-rules.md, "Text shown to people").
func msgBldStored(f model.BuildFile) string {
	return fmt.Sprintf("Stored: %s. Choose a file to replace it.", bldFileLine(f))
}

func msgBldProfileSub(p model.BuildProfile) string {
	return fmt.Sprintf("Chip family %s, environment %s, Tasmota %s.", p.Family, p.Env, p.TasmotaTag)
}

func msgBldBuildSub(b model.FirmwareBuild) string {
	return fmt.Sprintf("Tasmota %s, environment %s.", b.TasmotaTag, b.Env)
}

func msgBldImageReady(label string) string {
	return fmt.Sprintf("The image is ready as %s in your custom firmware.", label)
}

func msgBldDeleteTitle(name string) string { return fmt.Sprintf("Delete the profile %s?", name) }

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

// bldRow is a profile of the list with its newest build.
type bldRow struct {
	P       model.BuildProfile
	Last    model.FirmwareBuild
	HasLast bool
}

// bldForm is the values of the profile form: the add form is empty, the change form on a profile's page holds the
// stored values.
type bldForm struct {
	ID                      model.BuildProfileID // 0: a new profile
	Name, Family, Env, Tag  string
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

func bldFamilies(current string) []ui.Option {
	var out []ui.Option
	for _, f := range model.ChipFamilies {
		out = append(out, ui.Option{Value: string(f), Label: string(f), Checked: string(f) == current})
	}
	return out
}

// bldPage is the data of the list page.
type bldPage struct {
	Base, CSRF string
	Rows       []bldRow
	Active     *model.FirmwareBuild // the build that runs now, if any
	Add        bldForm
	Error      string
}

// builderRows lists the profiles with their newest build and finds the active one. One query per profile: a home
// lab has a handful.
func (h *handler) builderRows(ctx context.Context) ([]bldRow, *model.FirmwareBuild, error) {
	ps, err := h.d.Builder.Profiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	var active *model.FirmwareBuild
	rows := make([]bldRow, 0, len(ps))
	for _, p := range ps {
		row := bldRow{P: p}
		bs, err := h.d.Builder.Builds(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		if len(bs) > 0 {
			row.Last, row.HasLast = bs[0], true
			if bs[0].State.Active() && active == nil {
				a := bs[0]
				active = &a
			}
		}
		rows = append(rows, row)
	}
	return rows, active, nil
}

func (h *handler) builderPageData(r *http.Request) (bldPage, error) {
	rows, active, err := h.builderRows(r.Context())
	if err != nil {
		return bldPage{}, err
	}
	base, csrf := httpBase(r), h.d.Guard.CSRFToken(r)
	return bldPage{Base: base, CSRF: csrf, Rows: rows, Active: active,
		Add: bldForm{Base: base, CSRF: csrf, Families: bldFamilies(""), Files: bldFileInputs(nil), SubmitLabel: "Add profile"}}, nil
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

// builderUpload is what a profile form posted: the text fields and the files that were chosen.
type builderUpload struct {
	Profile, Name, Family, Env, Tag string
	Files                           map[string][]byte
}

// maxBuilderParts bounds the parts of one upload: five text fields and the four files, with room for a stray one.
const maxBuilderParts = 16

// readBuilderUpload reads the multipart body as a stream (no form parsing, so no file spills to disk). Only the
// four allowed file inputs are read, each at most MaxFileSize+1 bytes; any other file part is refused. It answers
// the request itself and returns false when the body is not usable.
func (h *handler) readBuilderUpload(w http.ResponseWriter, r *http.Request) (builderUpload, bool) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		h.builderReply(w, r, http.StatusUnsupportedMediaType, ui.ToneDanger, msgBuilderNotMultipart)
		return builderUpload{}, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, BuilderUploadLimit)
	mr := multipart.NewReader(r.Body, params["boundary"])
	up := builderUpload{Files: map[string][]byte{}}
	readErr := func(err error) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			h.builderReply(w, r, http.StatusRequestEntityTooLarge, ui.ToneDanger, msgBuilderSize)
			return
		}
		h.builderReply(w, r, http.StatusBadRequest, ui.ToneDanger, msgBuilderRead)
	}
	for parts := 0; ; parts++ {
		if parts > maxBuilderParts {
			h.builderReply(w, r, http.StatusBadRequest, ui.ToneDanger, msgBuilderManyParts)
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
				h.builderReply(w, r, http.StatusRequestEntityTooLarge, ui.ToneDanger, msgBuilderFileSize(name))
				return up, false
			case len(b) > 0: // an input with no file chosen is an empty part
				up.Files[name] = b
			}
			continue
		}
		if part.FileName() != "" {
			h.builderReply(w, r, http.StatusBadRequest, ui.ToneDanger, msgBuilderBadField)
			return up, false
		}
		b, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
		if err != nil || len(b) > maxFieldBytes {
			h.builderReply(w, r, http.StatusBadRequest, ui.ToneDanger, msgBuilderBadText)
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

// builderInvalid maps the service's refusal of a profile to a status and words. The texts come from package builder
// and builderapi (a file name, a size, the tag or env rule), never from a file's content.
func (h *handler) builderInvalid(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, builder.ErrInvalid):
		h.builderReply(w, r, http.StatusUnprocessableEntity, ui.ToneDanger, builderErrText(err))
	case errors.Is(err, store.ErrConflict):
		h.builderReply(w, r, http.StatusConflict, ui.ToneDanger, msgBuilderNameTaken)
	case errors.Is(err, store.ErrNotFound):
		h.builderReply(w, r, http.StatusNotFound, ui.ToneDanger, msgBuilderNoProfile)
	default:
		h.log.ErrorContext(r.Context(), "firmware builder: profile not stored", "err", err)
		h.builderReply(w, r, http.StatusInternalServerError, ui.ToneDanger, msgBuilderNotStored)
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
	return map[string]any{"name": p.Name, "family": string(p.Family), "env": p.Env, "tasmota": p.TasmotaTag, "files": files}
}

func profileTarget(id model.BuildProfileID) string {
	return "build-profile:" + strconv.FormatInt(int64(id), 10)
}

// builderCreate stores a new profile from the add form.
func (h *handler) builderCreate(w http.ResponseWriter, r *http.Request) {
	up, ok := h.readBuilderUpload(w, r)
	if !ok {
		return
	}
	if len(up.Files) == 0 {
		h.builderReply(w, r, http.StatusUnprocessableEntity, ui.ToneDanger, msgBuilderFiles)
		return
	}
	p, err := h.d.Builder.CreateProfile(r.Context(), actor(r), builder.ProfileInput{Name: up.Name, Family: model.ChipFamily(up.Family),
		Env: up.Env, TasmotaTag: up.Tag, Files: up.Files})
	if err != nil {
		h.builderInvalid(w, r, err)
		return
	}
	h.recordFirmware(r, "firmware.builder.profile.create", profileTarget(p.ID), profileDetail(p, fileNames(up.Files)), "ok")
	h.builderDone(w, r, BuilderPath, "profile-added")
}

// builderUpdate changes a profile: the files that were chosen replace the stored ones, the others stay. A field the
// form leaves out keeps its stored value (UpdateProfile writes name, family, env and tag as given, so the stored
// ones are the starting point).
func (h *handler) builderUpdate(w http.ResponseWriter, r *http.Request) {
	up, ok := h.readBuilderUpload(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(up.Profile, 10, 64)
	if err != nil {
		h.builderReply(w, r, http.StatusBadRequest, ui.ToneDanger, msgBuilderPickProfile)
		return
	}
	cur, err := h.d.Builder.Profile(r.Context(), model.BuildProfileID(id))
	if err != nil {
		h.builderInvalid(w, r, err)
		return
	}
	in := builder.ProfileInput{Name: cur.Name, Family: cur.Family, Env: cur.Env, TasmotaTag: cur.TasmotaTag, Files: up.Files}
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
		h.builderInvalid(w, r, err)
		return
	}
	h.recordFirmware(r, "firmware.builder.profile.update", profileTarget(p.ID), profileDetail(p, fileNames(up.Files)), "ok")
	h.builderDone(w, r, BuilderPath+"/profiles/"+strconv.FormatInt(int64(p.ID), 10), "profile-saved")
}

// bldBuildText says what Build does, as one sentence with its values inside.
func bldBuildText(p model.BuildProfile) string {
	return fmt.Sprintf("Build the firmware of Tasmota %s for %s from this profile. It takes a few minutes, and only one build runs at a time.", p.TasmotaTag, p.Family)
}

// bldRunningText is the line of the banner that points at the build that runs now.
func bldRunningText(b model.FirmwareBuild) string {
	return fmt.Sprintf("A build is running: %s #%d.", b.ProfileName, b.ID)
}

// bldFacts are the facts of a build as rows; an instant is a <time> element the browser repaints.
func bldFacts(d bldBuild) []ui.KVRow {
	rows := []ui.KVRow{{Key: "Started by", Value: d.By}, {Key: "Started", At: d.B.StartedAt}}
	if !d.B.FinishedAt.IsZero() {
		rows = append(rows, ui.KVRow{Key: "Ended", At: d.B.FinishedAt})
	}
	return append(rows, ui.KVRow{Key: "Inputs", Value: shortHash(d.B.InputsSHA256), Mono: true})
}

// ---- a profile ----

// bldProfile is the data of a profile's page.
type bldProfile struct {
	Base, CSRF string
	P          model.BuildProfile
	Builds     []bldBuildRow
	Active     *model.FirmwareBuild
	Change     bldForm
	Error      string
}

// bldBuildRow is one build of the history with its words.
type bldBuildRow struct {
	B  model.FirmwareBuild
	By string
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
	_, active, err := h.builderRows(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return bldProfile{}, false
	}
	base, csrf := httpBase(r), h.d.Guard.CSRFToken(r)
	d := bldProfile{Base: base, CSRF: csrf, P: p, Active: active,
		Change: bldForm{ID: p.ID, Name: p.Name, Family: string(p.Family), Env: p.Env, Tag: p.TasmotaTag, Base: base, CSRF: csrf,
			Families: bldFamilies(string(p.Family)), Files: bldFileInputs(p.Files), SubmitLabel: "Save changes"}}
	for _, b := range bs {
		d.Builds = append(d.Builds, bldBuildRow{B: b, By: h.pr.Text(b.StartedBy)})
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
	h.renderActionConfirm(w, r, "builder", actionConfirm{
		Crumbs: []ui.Crumb{{Label: d.P.Name, Path: BuilderPath + "/profiles/" + id}}, Last: "Delete",
		Facts: []confirmFact{{Name: "Profile", Value: d.P.Name}, {Name: "Chip family", Value: string(d.P.Family), Code: true},
			{Name: "Tasmota", Value: d.P.TasmotaTag + " · " + d.P.Env, Code: true}},
		Action: BuilderPath + "/profiles/" + id + "/delete", Fields: []confirmField{{Name: "confirm", Value: "yes"}},
		CancelHref: BuilderPath + "/profiles/" + id,
	}.words(builderDeleteWords(d.P.Name)))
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
	case err != nil && !errors.Is(err, store.ErrNotFound):
		h.fail(w, r, err)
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
