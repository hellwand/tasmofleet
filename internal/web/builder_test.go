package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/builderapi"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/secretbox"
	"github.com/hellwand/tasmofleet/internal/store"
)

// bldEnv is a web server with the real store, the real firmware cache and the real builder service. The builder is
// pointed at a loopback port nothing listens on: the profile pages never dial it, and a build started here fails at
// once, which the build page then shows.
type bldEnv struct {
	*env
	st    *store.SQLite
	svc   *builder.Service
	cache firmware.Cache
}

const bldDeadURL = "http://127.0.0.1:1"

func builderEnv(t *testing.T, on bool, mutate ...func(*Deps)) *bldEnv {
	t.Helper()
	dir := t.TempDir()
	box, err := secretbox.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "tasmofleet.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cache, err := firmware.New(firmware.Options{Dir: filepath.Join(dir, "fw"), BaseURL: "http://172.31.12.61",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Inspect: func(h []byte) (model.ChipFamily, error) {
			info, err := fwselect.InspectImage(h)
			return info.Family, err
		}}, st)
	if err != nil {
		t.Fatal(err)
	}
	svc := builder.New(builder.Options{Store: st, Images: cache.(builder.Images)})
	t.Cleanup(svc.Close)
	if on {
		svc.Configure(bldDeadURL, "token-0123456789abcdef")
	}
	o := &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
	e := setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts, d.OTA, d.Jobs, d.Batches, d.Builder = cache, st, o, &fakeJobs{}, fakeBatches{}, svc
		for _, m := range mutate {
			m(d)
		}
	})
	return &bldEnv{env: e, st: st, svc: svc, cache: cache}
}

// marker is a secret a build file holds; no page, answer or audit row may ever contain it.
const bldMarker = "WIFI-PASSWORD-hunter2-MARKER"

// bldFiles is the four build files, each holding the marker.
func bldFiles(extra string) map[string][]byte {
	files := map[string][]byte{}
	for _, n := range builderapi.AllowedFiles {
		files[n] = []byte("// " + n + " " + bldMarker + extra + "\n")
	}
	return files
}

func bldValid(name string) [][2]string {
	return [][2]string{{"name", name}, {"family", "esp32"}, {"env", "tasmota32"}, {"tasmota", "v15.0.1"}}
}

// bldPost posts a multipart profile form the way the browser (htmx) does.
func (b *bldEnv) bldPost(t *testing.T, role, path string, fields [][2]string, files map[string][]byte) (*result, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range builderapi.AllowedFiles { // an input with no file chosen sends an empty part
		fw, err := mw.CreateFormFile(n, n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(files[n])
	}
	_ = mw.Close()
	return b.bldPostRaw(t, role, path, mw.FormDataContentType(), &buf)
}

func (b *bldEnv) bldPostRaw(t *testing.T, role, path, ct string, body io.Reader) (*result, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, b.srv.URL+"/tf"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("HX-Request", "true")
	if role != "" {
		req.Header.Set("X-Test-Role", role)
	}
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return &result{StatusCode: resp.StatusCode, Header: resp.Header}, string(out)
}

func (b *bldEnv) addProfile(t *testing.T, name string) model.BuildProfile {
	t.Helper()
	resp, body := b.bldPost(t, "admin", BuilderCreatePath, bldValid(name), bldFiles(""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("add profile: %d %s", resp.StatusCode, body)
	}
	ps, err := b.svc.Profiles(context.Background())
	if err != nil || len(ps) == 0 {
		t.Fatalf("profiles %v %v", ps, err)
	}
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("profile %q not stored", name)
	return model.BuildProfile{}
}

// Why (#895): a build file can hold Wi-Fi and MQTT passwords and the builder sends it to a container, so only an
// admin may add, change, delete or build: an operator is refused with 403 on every route, with the builder on and
// with it off (an operator must never get the page that names BUILDER_URL), has no menu entry, and nothing is
// stored.
func TestBuilderPagesAdminOnly(t *testing.T) {
	for _, on := range []bool{true, false} {
		b := builderEnv(t, on)
		routes := []struct{ method, path string }{
			{"GET", BuilderPath}, {"GET", BuilderPath + "/profiles/1"}, {"GET", BuilderPath + "/profiles/1/delete"},
			{"POST", BuilderPath + "/profiles/1/delete"}, {"POST", BuilderPath + "/profiles/1/build"},
			{"GET", BuilderPath + "/builds/1"}, {"GET", BuilderPath + "/builds/1/stream"}, {"POST", BuilderPath + "/builds/1/cancel"},
		}
		for _, rt := range routes {
			for role, want := range map[string]int{"operator": http.StatusForbidden, "": http.StatusUnauthorized} {
				var form url.Values
				if rt.method == "POST" {
					form = url.Values{"confirm": {"yes"}}
				}
				resp, body := b.do(t, rt.method, rt.path, role, form)
				if resp.StatusCode != want {
					t.Errorf("on=%v %s %s as %q: %d, want %d", on, rt.method, rt.path, role, resp.StatusCode, want)
				}
				if strings.Contains(body, "BUILDER_URL") {
					t.Errorf("on=%v %s %s as %q names the setting to someone who may not change it", on, rt.method, rt.path, role)
				}
			}
		}
		for _, path := range []string{BuilderCreatePath, BuilderFilesPath} {
			if resp, _ := b.bldPost(t, "operator", path, bldValid("nope"), bldFiles("")); resp.StatusCode != http.StatusForbidden {
				t.Errorf("on=%v operator upload to %s: %d, want 403", on, path, resp.StatusCode)
			}
		}
		if ps, _ := b.svc.Profiles(context.Background()); len(ps) != 0 {
			t.Errorf("on=%v a refused caller stored %v", on, ps)
		}
		_, op := b.do(t, "GET", "/firmware", "operator", nil)
		if strings.Contains(op, `href="/tf/firmware/builder"`) {
			t.Errorf("on=%v the operator's menu offers the builder", on)
		}
	}
}

// Why (#895, safety rule 4): the profile's files are secrets. Whatever the person posts, no answer and no audit
// row may carry a byte of a file: not the list, not the profile page with its change form, not the success answer,
// not a refusal (too large, wrong tag, missing name), not a build page. Only the name, size and a short SHA-256
// are shown, so the person can tell the files apart.
func TestBuilderNeverRendersFileContent(t *testing.T) {
	b := builderEnv(t, true)
	files := bldFiles("")
	resp, ans := b.bldPost(t, "admin", BuilderCreatePath, bldValid("sensors"), files)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("HX-Redirect"), "/tf"+BuilderPath) {
		t.Fatalf("create: %d %q %s", resp.StatusCode, resp.Header.Get("HX-Redirect"), ans)
	}
	seen := []string{ans}
	p := b.addProfileNamed(t, "sensors")

	for _, path := range []string{BuilderPath, BuilderPath + "/profiles/" + strconv.Itoa(int(p.ID)), BuilderPath + "/profiles/" + strconv.Itoa(int(p.ID)) + "/delete"} {
		r, page := b.do(t, "GET", path, "admin", nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", path, r.StatusCode)
		}
		seen = append(seen, page)
	}
	_, list := b.do(t, "GET", BuilderPath, "admin", nil)
	for _, n := range builderapi.AllowedFiles {
		sum := sha256.Sum256(files[n])
		short := shortHash(hex.EncodeToString(sum[:]))
		if !strings.Contains(list, n) || !strings.Contains(list, short) || !strings.Contains(list, sizeNoWrap(int64(len(files[n])))) {
			t.Errorf("the list lacks the name, size or short checksum of %s (%s):\n%.2500s", n, short, list)
		}
	}

	// A change that is refused, in each way a refusal can come.
	big := bldFiles("")
	big[builderapi.FileCenv] = append([]byte(bldMarker), bytes.Repeat([]byte("x"), builderapi.MaxFileSize)...)
	for name, tc := range map[string]struct {
		fields [][2]string
		files  map[string][]byte
		status int
	}{
		"file too large": {bldValid("x"), big, http.StatusRequestEntityTooLarge},
		"bad tag":        {[][2]string{{"name", "x"}, {"family", "esp32"}, {"env", "tasmota32"}, {"tasmota", "15.0"}}, bldFiles(""), http.StatusUnprocessableEntity},
		"bad env":        {[][2]string{{"name", "x"}, {"family", "esp32"}, {"env", "a b/c"}, {"tasmota", "v15.0.1"}}, bldFiles(""), http.StatusUnprocessableEntity},
		"no name":        {[][2]string{{"name", ""}, {"family", "esp32"}, {"env", "tasmota32"}, {"tasmota", "v15.0.1"}}, bldFiles(""), http.StatusUnprocessableEntity},
		"no family":      {[][2]string{{"name", "x"}, {"family", ""}, {"env", "tasmota32"}, {"tasmota", "v15.0.1"}}, bldFiles(""), http.StatusUnprocessableEntity},
		"duplicate name": {bldValid("sensors"), bldFiles(""), http.StatusConflict},
		"no file at all": {bldValid("y"), nil, http.StatusUnprocessableEntity},
	} {
		r, body := b.bldPost(t, "admin", BuilderCreatePath, tc.fields, tc.files)
		if r.StatusCode != tc.status {
			t.Errorf("%s: status %d, want %d: %s", name, r.StatusCode, tc.status, body)
		}
		seen = append(seen, body)
	}

	// A replace: only the chosen file changes, and the answer is no echo of it.
	r, body := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(p.ID))}}, map[string][]byte{builderapi.FileCenv: []byte("[env:x] " + bldMarker)})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("replace: %d %s", r.StatusCode, body)
	}
	seen = append(seen, body)

	// A build page of a build seeded in the store.
	id, err := b.st.CreateFirmwareBuild(context.Background(), model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v15.0.1", Env: "tasmota32",
		State: model.BuildFailed, Error: "the build failed: compile error", Log: "Compiling tasmota.ino\n*** [firmware.elf] Error 1\n", StartedBy: "admin", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, bp := b.do(t, "GET", BuilderPath+"/builds/"+strconv.Itoa(int(id)), "admin", nil)
	seen = append(seen, bp)

	for i, s := range seen {
		if strings.Contains(s, bldMarker) || strings.Contains(s, "user_config_override.h "+bldMarker) {
			t.Errorf("answer %d carries file content: %.300s", i, s)
		}
	}
	for _, ev := range b.aud.events {
		if strings.Contains(ev.Detail, bldMarker) || strings.Contains(ev.Target, bldMarker) {
			t.Errorf("audit row %s carries file content: %s", ev.Action, ev.Detail)
		}
	}
}

func (b *bldEnv) addProfileNamed(t *testing.T, name string) model.BuildProfile {
	t.Helper()
	ps, err := b.svc.Profiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("profile %q not stored", name)
	return model.BuildProfile{}
}

// Why (#895): the form posts five text fields and the four allow-listed files and nothing else. A file part under
// any other name (a path, a different file) must be refused before anything is read into memory, and an input with
// no file chosen must not become an empty file.
func TestBuilderReadsOnlyTheFourFiles(t *testing.T) {
	b := builderEnv(t, true)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range bldValid("odd") {
		_ = mw.WriteField(f[0], f[1])
	}
	fw, _ := mw.CreateFormFile("../../etc/passwd", "passwd")
	_, _ = fw.Write([]byte(bldMarker))
	_ = mw.Close()
	r, body := b.bldPostRaw(t, "admin", BuilderCreatePath, mw.FormDataContentType(), &buf)
	if r.StatusCode != http.StatusBadRequest || strings.Contains(body, bldMarker) {
		t.Errorf("unknown file part: %d %s", r.StatusCode, body)
	}
	// Chosen: one file; the other three inputs are empty parts.
	r, body = b.bldPost(t, "admin", BuilderCreatePath, bldValid("one"), map[string][]byte{builderapi.FileUserConfigOverride: []byte("#define X 1\n")})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("one file: %d %s", r.StatusCode, body)
	}
	p := b.addProfileNamed(t, "one")
	if len(p.Files) != 1 || p.Files[0].Name != builderapi.FileUserConfigOverride {
		t.Errorf("an empty file input became a file: %+v", p.Files)
	}
	if ps, _ := b.svc.Profiles(context.Background()); len(ps) != 1 {
		t.Errorf("the refused upload stored a profile: %+v", ps)
	}
}

// Why (#895): UpdateProfile writes name, family, env and tag exactly as given. A replace that only chooses a file
// must not blank them (the profile would turn invalid, or lose its name), so the handler starts from the stored
// profile. The replaced file's checksum changes, the others stay.
func TestBuilderReplaceKeepsTheProfileMetadata(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "garage")
	before := map[string]string{}
	for _, f := range p.Files {
		before[f.Name] = f.SHA256
	}
	r, body := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(p.ID))}}, map[string][]byte{builderapi.FileUserConfigOverride: []byte("#define Y 2\n")})
	if r.StatusCode != http.StatusOK {
		t.Fatalf("replace: %d %s", r.StatusCode, body)
	}
	got, err := b.svc.Profile(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "garage" || got.Family != model.ChipESP32 || got.Env != "tasmota32" || got.TasmotaTag != "v15.0.1" {
		t.Errorf("the replace changed the metadata: %+v", got)
	}
	for _, f := range got.Files {
		if f.Name == builderapi.FileUserConfigOverride {
			if f.SHA256 == before[f.Name] {
				t.Errorf("the chosen file was not replaced")
			}
		} else if f.SHA256 != before[f.Name] {
			t.Errorf("%s changed though no file was chosen for it", f.Name)
		}
	}
	// The change form posts new metadata too.
	r, body = b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", strconv.Itoa(int(p.ID))}, {"tasmota", "v15.1.0"}}, nil)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("tag change: %d %s", r.StatusCode, body)
	}
	if got, _ = b.svc.Profile(context.Background(), p.ID); got.TasmotaTag != "v15.1.0" || got.Name != "garage" {
		t.Errorf("tag change: %+v", got)
	}
	if r, _ := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", "999"}}, nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("unknown profile: %d", r.StatusCode)
	}
}

// Why (#895, #896): the builder is switched on and off on the settings page while TasmoFleet runs. While it is off
// the pages answer like every switched-off feature, naming the setting an admin has to set (BUILDER_URL and its
// card, or FIRMWARE_BASE_URL when the cache is missing), and the menu has no entry. After it is switched on, the
// very same request works: no restart, no second code path.
func TestBuilderOffShowsExplainAndSwitchesOnLive(t *testing.T) {
	b := builderEnv(t, false, func(d *Deps) { d.SysConfig = aclBrokerService(t) })
	r, body := b.do(t, "GET", BuilderPath, "admin", nil)
	if r.StatusCode != http.StatusNotFound || !strings.Contains(body, "BUILDER_URL") || !strings.Contains(body, "BUILDER_TOKEN") || !strings.Contains(body, "#card-builder") {
		t.Errorf("builder off: %d, want the explain page with BUILDER_URL and its card:\n%.1500s", r.StatusCode, body)
	}
	if strings.Contains(body, `href="/tf/firmware/builder"`) {
		t.Errorf("the menu offers the builder while it is off")
	}
	if r, _ = b.bldPost(t, "admin", BuilderCreatePath, bldValid("x"), bldFiles("")); r.StatusCode != http.StatusNotFound {
		t.Errorf("an upload while the builder is off: %d", r.StatusCode)
	}
	if ps, _ := b.svc.Profiles(context.Background()); len(ps) != 0 {
		t.Errorf("a profile was stored while the builder was off: %v", ps)
	}

	b.svc.Configure(bldDeadURL, "token-0123456789abcdef") // the settings page does this on save
	r, body = b.do(t, "GET", BuilderPath, "admin", nil)
	if r.StatusCode != http.StatusOK || !strings.Contains(body, "Add a profile") {
		t.Errorf("builder switched on: %d, want the page:\n%.800s", r.StatusCode, body)
	}
	_, fw := b.do(t, "GET", "/firmware", "admin", nil)
	if !strings.Contains(fw, `href="/tf/firmware/builder"`) {
		t.Errorf("the menu lacks the builder entry while it is on")
	}

	b.svc.Configure("", "")
	if r, _ = b.do(t, "GET", BuilderPath, "admin", nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("switched off again: %d", r.StatusCode)
	}
}

// Why (#896): the builder keeps the finished image in the firmware cache. Without a firmware base URL there is no
// cache, and the page must name that setting, not BUILDER_URL, which would send the admin to the wrong card.
func TestBuilderWithoutFirmwareCacheNamesTheFirmwareSetting(t *testing.T) {
	st := builderEnv(t, true).st
	svc := builder.New(builder.Options{Store: st})
	t.Cleanup(svc.Close)
	svc.Configure(bldDeadURL, "token-0123456789abcdef")
	e := setupWith(t, func(d *Deps) { d.Builder, d.SysConfig = svc, aclBrokerService(t) })
	r, body := e.do(t, "GET", BuilderPath, "admin", nil)
	if r.StatusCode != http.StatusNotFound || !strings.Contains(body, "FIRMWARE_BASE_URL") || strings.Contains(body, "BUILDER_URL") {
		t.Errorf("no firmware cache: %d\n%.1500s", r.StatusCode, body)
	}
}

// Why (#1051): Simple mode only hides. The builder has no menu entry there, but its address still opens the page,
// exactly as in Full, and the entry is back in Full.
func TestBuilderSimpleModeHidesTheEntryNotThePage(t *testing.T) {
	var simple atomic.Bool
	b := builderEnv(t, true, func(d *Deps) { simpleSwitch(d, &simple) })
	entry := `href="/tf/firmware/builder"`
	_, full := b.do(t, "GET", "/firmware", "admin", nil)
	if !strings.Contains(full, entry) {
		t.Fatalf("Full: no builder entry")
	}
	simple.Store(true)
	if _, page := b.do(t, "GET", "/firmware", "admin", nil); strings.Contains(page, entry) {
		t.Errorf("Simple: the menu still offers the builder")
	}
	if r, body := b.do(t, "GET", BuilderPath, "admin", nil); r.StatusCode != http.StatusOK || !strings.Contains(body, "Add a profile") {
		t.Errorf("Simple: the builder page answers %d", r.StatusCode)
	}
}

// Why (#895): a profile that is deleted by mistake cannot be brought back (its files are sealed and never shown),
// so the delete asks first. The GET page changes nothing, the POST needs the confirmation field, and a profile
// whose build runs is kept.
func TestBuilderDeleteAsksFirst(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "doomed")
	id := strconv.Itoa(int(p.ID))
	r, page := b.do(t, "GET", BuilderPath+"/profiles/"+id+"/delete", "admin", nil)
	if r.StatusCode != http.StatusOK || !strings.Contains(page, "Delete the profile doomed?") || !strings.Contains(page, "btn-danger-solid") {
		t.Fatalf("confirm page: %d\n%.1200s", r.StatusCode, page)
	}
	if _, err := b.svc.Profile(context.Background(), p.ID); err != nil {
		t.Fatalf("opening the confirmation deleted the profile: %v", err)
	}
	if r, _ = b.do(t, "POST", BuilderPath+"/profiles/"+id+"/delete", "admin", url.Values{}); r.StatusCode == http.StatusSeeOther {
		t.Errorf("a post without the confirmation deleted the profile")
	}
	if _, err := b.svc.Profile(context.Background(), p.ID); err != nil {
		t.Fatalf("an unconfirmed post deleted the profile: %v", err)
	}
	r, _ = b.do(t, "POST", BuilderPath+"/profiles/"+id+"/delete", "admin", url.Values{"confirm": {"yes"}})
	if r.StatusCode != http.StatusSeeOther || !strings.Contains(r.Header.Get("Location"), "profile-deleted") {
		t.Errorf("confirmed delete: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
	if _, err := b.svc.Profile(context.Background(), p.ID); err == nil {
		t.Errorf("the profile is still there")
	}
	if r, _ = b.do(t, "GET", BuilderPath+"/profiles/"+id, "admin", nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("deleted profile page: %d", r.StatusCode)
	}
}

// Why (#896): a build the builder cannot take (here: nothing listens) fails at once and says so on its page; the
// start is audited with its result, and a second start while one is active is refused with words, not a 500.
func TestBuilderStartShowsTheFailureAndAuditsIt(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "start-me")
	r, _ := b.do(t, "POST", BuilderPath+"/profiles/"+strconv.Itoa(int(p.ID))+"/build", "admin", url.Values{})
	loc := r.Header.Get("Location")
	if r.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/tf"+BuilderPath+"/builds/") {
		t.Fatalf("start: %d %q", r.StatusCode, loc)
	}
	rr, page := b.do(t, "GET", strings.TrimPrefix(loc, "/tf"), "admin", nil)
	if rr.StatusCode != http.StatusOK || !strings.Contains(page, "Failed") || strings.Contains(page, "sse-connect") {
		t.Errorf("a failed build page: %d (no stream expected)\n%.2000s", rr.StatusCode, page)
	}
	var started bool
	for _, ev := range b.aud.events {
		if ev.Action == "firmware.builder.build.start" && ev.Result == "failed" && strings.Contains(ev.Detail, "start-me") {
			started = true
		}
	}
	if !started {
		t.Errorf("the start was not audited: %+v", b.aud.events)
	}
}

// Why (#896): the build page has three faces. A running build holds the event stream and offers Cancel; a failed
// one shows why and holds no stream (the browser would reconnect for ever); a successful one links to the update
// page with the image already chosen, and leaves the link out when the image is gone.
func TestBuilderBuildPageStates(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "faces")
	mk := func(s model.FirmwareBuild) string {
		s.ProfileID, s.ProfileName, s.TasmotaTag, s.Env, s.StartedBy, s.StartedAt = p.ID, p.Name, "v15.0.1", "tasmota32", "admin", time.Now()
		id, err := b.st.CreateFirmwareBuild(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		return BuilderPath + "/builds/" + strconv.Itoa(int(id))
	}
	_, running := b.do(t, "GET", mk(model.FirmwareBuild{State: model.BuildRunning, Log: "Compiling\n"}), "admin", nil)
	for _, want := range []string{`sse-connect="/tf` + BuilderPath + `/builds/`, `sse-swap="build"`, `sse-swap="build-done"`, "Cancel build", "Building", "Compiling"} {
		if !strings.Contains(running, want) {
			t.Errorf("running page lacks %q", want)
		}
	}
	_, failed := b.do(t, "GET", mk(model.FirmwareBuild{State: model.BuildFailed, Error: "the build failed: undefined reference"}), "admin", nil)
	if !strings.Contains(failed, "undefined reference") || strings.Contains(failed, "sse-connect") || strings.Contains(failed, "Cancel build") {
		t.Errorf("failed page: stream or cancel offered, or the reason missing:\n%.1500s", failed)
	}

	// A built image: an uploaded custom image stands for what the builder stored.
	ct, body := uploadForm(t, [][2]string{{"label", "faces #9"}, {"version", "15.0.1"}, {"variant", ""}}, "tasmota32.bin", headerOf(t, "tasmota32.bin"))
	if r, out := b.uploadFirmware(t, "admin", ct, body); r.StatusCode != http.StatusOK {
		t.Fatalf("image: %d %s", r.StatusCode, out)
	}
	imgs, err := b.cache.(firmware.Custom).CustomImages(context.Background())
	if err != nil || len(imgs) != 1 {
		t.Fatalf("images %v %v", imgs, err)
	}
	img := imgs[0]
	_, ok := b.do(t, "GET", mk(model.FirmwareBuild{State: model.BuildSucceeded, ArtifactID: img.Artifact.ID}), "admin", nil)
	if want := `href="/tf/updates/new?release=custom:` + img.Artifact.Custom + `"`; !strings.Contains(strings.ReplaceAll(ok, "&amp;", "&"), want) {
		t.Errorf("succeeded page lacks the update link %s:\n%.2500s", want, ok)
	}
	goneURL := mk(model.FirmwareBuild{State: model.BuildSucceeded, ArtifactID: img.Artifact.ID})
	if _, err := b.cache.(firmware.Manager).Delete(context.Background(), img.Artifact.ID); err != nil {
		t.Fatal(err)
	}
	_, gone := b.do(t, "GET", goneURL, "admin", nil)
	if strings.Contains(gone, "updates/new") {
		t.Errorf("the update link is offered for an image that no longer exists")
	}
	if r, _ := b.do(t, "GET", BuilderPath+"/builds/999999", "admin", nil); r.StatusCode != http.StatusNotFound {
		t.Errorf("unknown build: %d", r.StatusCode)
	}
}

// Why (#896): the stream is the live log. It sends the state it finds and, for a build that has ended, exactly one
// fragment without stream attributes and then closes: a stream that stays open for a finished build holds a slot
// of the user's stream budget for ever.
func TestBuilderStreamEndsWithTheBuild(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "streamed")
	id, err := b.st.CreateFirmwareBuild(context.Background(), model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v15.0.1", Env: "tasmota32",
		State: model.BuildSucceeded, Log: "done\n", StartedBy: "admin", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, out := b.do(t, "GET", BuilderPath+"/builds/"+strconv.Itoa(int(id))+"/stream", "admin", nil)
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out, "event: build-done") || !strings.Contains(out, "done") || strings.Contains(out, "sse-connect") {
			t.Errorf("stream of a finished build:\n%.1200s", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream of a finished build stayed open")
	}
}

// Why (#896): with the update wizard off (no OTA engine) the link of a finished build leads to the firmware page, and
// the button must say so; "Update devices with it" would promise a page that cannot update devices.
func TestBuilderFinishedBuildLabelsTheButtonForWhereItLeads(t *testing.T) {
	b := builderEnv(t, true, func(d *Deps) { d.OTA = nil })
	p := b.addProfile(t, "noupdates")
	ct, body := uploadForm(t, [][2]string{{"label", "noupdates #1"}, {"version", "15.0.1"}, {"variant", ""}}, "tasmota32.bin", headerOf(t, "tasmota32.bin"))
	if r, out := b.uploadFirmware(t, "admin", ct, body); r.StatusCode != http.StatusOK {
		t.Fatalf("image: %d %s", r.StatusCode, out)
	}
	imgs, err := b.cache.(firmware.Custom).CustomImages(context.Background())
	if err != nil || len(imgs) != 1 {
		t.Fatalf("images %v %v", imgs, err)
	}
	id, err := b.st.CreateFirmwareBuild(context.Background(), model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v15.0.1", Env: "tasmota32",
		State: model.BuildSucceeded, ArtifactID: imgs[0].Artifact.ID, StartedBy: "admin", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, out := b.do(t, "GET", BuilderPath+"/builds/"+strconv.Itoa(int(id)), "admin", nil)
	if !strings.Contains(out, "Open the firmware page") || strings.Contains(out, "Update devices with it") {
		t.Errorf("the button does not say where it leads:\n%.2500s", out)
	}
}

// Why (#896): the element the stream replaces on every message must not be the element that holds the connection.
// htmx closes an EventSource when its element is swapped out and the new element, still carrying sse-connect, opens
// another one: the page then reconnects on every message (measured: 234 connections in 5 s), each one reading the
// whole build with its log, and the Cancel button is torn down several times a second. The connection sits on a
// wrapper that is replaced only when the build ends ("build-done"); the changing part ("build") has none, and the
// Cancel form lies outside it.
func TestBuilderLivePartHoldsNoConnection(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "live")
	id, err := b.st.CreateFirmwareBuild(context.Background(), model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v15.0.1", Env: "tasmota32",
		State: model.BuildRunning, Log: "Compiling\n", StartedBy: "admin", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, page := b.do(t, "GET", BuilderPath+"/builds/"+strconv.Itoa(int(id)), "admin", nil)
	tags := regexp.MustCompile(`<[a-z]+ [^>]*sse-[a-z]+="[^"]*"[^>]*>`).FindAllString(page, -1)
	var connect, swapBuild, swapDone int
	for _, tag := range tags {
		hasConnect, hasBuild, hasDone := strings.Contains(tag, "sse-connect="), strings.Contains(tag, `sse-swap="build"`), strings.Contains(tag, `sse-swap="build-done"`)
		if hasConnect && hasBuild {
			t.Errorf("the element swapped by \"build\" holds the connection, so every message reconnects:\n%s", tag)
		}
		if hasConnect {
			connect++
			if !hasDone {
				t.Errorf("the element that holds the connection does not end with \"build-done\":\n%s", tag)
			}
		}
		if hasBuild {
			swapBuild++
		}
		if hasDone {
			swapDone++
		}
	}
	if connect != 1 || swapBuild != 1 || swapDone != 1 {
		t.Errorf("the running page needs one connection, one \"build\" part and one \"build-done\" wrapper, got %d, %d, %d:\n%v", connect, swapBuild, swapDone, tags)
	}
	// The Cancel button sits outside the part that is replaced.
	live := page[strings.Index(page, `sse-swap="build"`):]
	live = live[:strings.Index(live, `class="btn-row"`)]
	if strings.Contains(live, "Cancel build") {
		t.Errorf("the Cancel button is inside the part that is replaced on every message")
	}
}

// readEvent reads the next server-sent event (its name and data) from the stream.
func readEvent(t *testing.T, rd *bufio.Reader) (name, data string) {
	t.Helper()
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended: %v", err)
		}
		switch line = strings.TrimRight(line, "\n"); {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		case line == "" && name != "":
			return name, data
		}
	}
}

// Why (#896): while the build runs the stream sends "build" (the part that changes, without a connection) every time
// the log or the state changes, and "build-done" once, with the whole card, when it ends. The change is read from the
// content of the log, not its length: a log held at its cap (the service keeps the last 256 KiB) can change without
// growing, and that update must not wait for the next change.
func TestBuilderStreamSendsEachChangeOfARunningBuild(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "running")
	run := model.FirmwareBuild{ProfileID: p.ID, ProfileName: p.Name, TasmotaTag: "v15.0.1", Env: "tasmota32",
		State: model.BuildRunning, Log: "aaaa\n", StartedBy: "admin", StartedAt: time.Now()}
	id, err := b.st.CreateFirmwareBuild(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	run.ID = id
	req, err := http.NewRequestWithContext(t.Context(), "GET", b.srv.URL+"/tf"+BuilderPath+"/builds/"+strconv.Itoa(int(id))+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Role", "admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	rd := bufio.NewReader(resp.Body)

	name, data := readEvent(t, rd)
	if name != "build" || !strings.Contains(data, "aaaa") || strings.Contains(data, "sse-connect") {
		t.Fatalf("first event %q:\n%.800s", name, data)
	}
	run.Log = "bbbb\n" // the same length
	if err := b.st.UpdateFirmwareBuild(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if name, data = readEvent(t, rd); name != "build" || !strings.Contains(data, "bbbb") {
		t.Fatalf("a log of the same length was not sent; event %q:\n%.800s", name, data)
	}
	run.State = model.BuildFailed
	run.Error = "the build failed"
	if err := b.st.UpdateFirmwareBuild(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	if name, data = readEvent(t, rd); name != "build-done" || !strings.Contains(data, "the build failed") || strings.Contains(data, "sse-connect") {
		t.Fatalf("last event %q:\n%.800s", name, data)
	}
	if _, err := rd.ReadByte(); err == nil {
		t.Errorf("the stream stayed open after the build ended")
	}
}

// Why (#895): the form lists the files of builderapi's allow-list, the one place that says which files a build may
// carry. A file added there without its line of help would show as a bare input, and a file left out of the form
// could never be uploaded; the form and its help follow the list.
func TestBuilderFormOffersEveryAllowedFile(t *testing.T) {
	inputs := bldFileInputs(nil)
	if len(inputs) != len(builderapi.AllowedFiles) {
		t.Fatalf("%d inputs for %d allowed files", len(inputs), len(builderapi.AllowedFiles))
	}
	for i, in := range inputs {
		if in.Name != builderapi.AllowedFiles[i] || in.Help == "" {
			t.Errorf("input %d: %q with help %q, want %q with a help line", i, in.Name, in.Help, builderapi.AllowedFiles[i])
		}
	}
}

// Why (#896): the form's pattern attributes are a second copy of builderapi.EnvPattern and TagPattern, kept for the
// browser's own check. If they drift, the browser lets through what the server then refuses at save ("-h", ".pio",
// ".."), or blocks a name the server would take. Both copies must accept and refuse exactly the same values. The
// Tasmota field takes a release tag or exactly "development" (#898), as builderapi.ValidRef does.
func TestBuilderFormPatternsMatchTheAPI(t *testing.T) {
	var b strings.Builder
	if err := bldFormBody(bldForm{Base: "/tf"}).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		input  string
		api    func(string) bool
		values []string
	}{
		{"env", builderapi.EnvPattern.MatchString, []string{"tasmota32", "tasmota32c3", "tasmota-4M", "my_env.v2", "a..b", strings.Repeat("a", 64),
			"-h", "--project-dir=..", ".pio", ".", "..", "../x", "_", "", strings.Repeat("a", 65), "a b"}},
		{"tasmota", builderapi.ValidRef, []string{"v15.0.1", "v14.2.0.3", "15.0.1", "v15.0", "v15.0.1-rc", "-h", "..", "",
			"development", "develop", "Development", "vdevelopment", "development "}},
	}
	for _, c := range cases {
		m := regexp.MustCompile(`<input name="` + c.input + `"[^>]*\spattern="([^"]*)"`).FindStringSubmatch(b.String())
		if m == nil {
			t.Fatalf("no pattern attribute on the %s input", c.input)
		}
		// The browser anchors a pattern as a whole: ^(?:p)$.
		form := regexp.MustCompile(`^(?:` + html.UnescapeString(m[1]) + `)$`)
		for _, v := range c.values {
			if got, want := form.MatchString(v), c.api(v); got != want {
				t.Errorf("%s %q: the form says %v, the API says %v", c.input, v, got, want)
			}
		}
	}
}

// The two passwords of the shared part form; no page, answer, flash or audit row may ever contain them.
const (
	bldMQTTPass = "MQTT-PASSWORD-hunter2-MARKER"
	bldWiFiPass = "WIFI-PASSWORD-swordfish-MARKER"
)

func bldSharedFields(name string) [][2]string {
	return [][2]string{{"kind", "shared"}, {"name", name}, {"mqtt_host", "broker.lan"}, {"mqtt_port", "1883"}, {"mqtt_user", "fleet"},
		{"mqtt_password", bldMQTTPass}, {"sta_ssid1", "Home"}, {"sta_pass1", bldWiFiPass}, {"user_config_override.h", "#define USE_RULES_COMPRESSION\n"}}
}

// addShared adds a shared part through its form, and a generated profile on it named gen ("" for none).
func (b *bldEnv) addShared(t *testing.T, name, gen string) (shared, generated model.BuildProfile) {
	t.Helper()
	if r, body := b.bldPost(t, "admin", BuilderCreatePath, bldSharedFields(name), nil); r.StatusCode != http.StatusOK {
		t.Fatalf("add shared part: %d %s", r.StatusCode, body)
	}
	shared = b.addProfileNamed(t, name)
	if gen != "" {
		f := append(bldValid(gen), [2]string{"kind", "generated"}, [2]string{"shared", strconv.Itoa(int(shared.ID))}, [2]string{"user_config_override.h", "#define USE_EXPRESSION\n"})
		if r, body := b.bldPost(t, "admin", BuilderCreatePath, f, nil); r.StatusCode != http.StatusOK {
			t.Fatalf("add generated profile: %d %s", r.StatusCode, body)
		}
		generated = b.addProfileNamed(t, gen)
	}
	return shared, generated
}

// Why (#1049, CLAUDE.md safety rule 4): the MQTT and Wi-Fi passwords of a shared part are write-only. The form
// takes them and says only whether one is stored; no page (list, shared part, generated profile, delete
// confirmation), no answer to a save or a refused save, no flash and no audit detail may carry either. The audit
// names the changed field, never its value, and the Clear box removes a stored password.
func TestBuilderNeverRendersThePasswords(t *testing.T) {
	b := builderEnv(t, true)
	sp, gen := b.addShared(t, "home", "plug")
	var seen []string
	sid, gid := strconv.Itoa(int(sp.ID)), strconv.Itoa(int(gen.ID))
	for _, path := range []string{BuilderPath, BuilderPath + "?ok=profile-added", BuilderPath + "/profiles/" + sid, BuilderPath + "/profiles/" + gid,
		BuilderPath + "/profiles/" + sid + "/delete"} {
		r, page := b.do(t, "GET", path, "admin", nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", path, r.StatusCode)
		}
		seen = append(seen, page)
	}
	_, page := b.do(t, "GET", BuilderPath+"/profiles/"+sid, "admin", nil)
	if !strings.Contains(page, "Stored. Type a new one to replace it.") || !strings.Contains(page, `value="broker.lan"`) || !strings.Contains(page, `value="mqtt_password"`) {
		t.Errorf("the shared part's page does not show the stored fields and that the passwords are stored:\n%.3000s", page)
	}
	// Saves: one refused after the password was read (a line break in a field), one refused before (the port), one
	// that changes only the password, one that clears it.
	change := func(extra ...[2]string) [][2]string {
		return append([][2]string{{"profile", sid}, {"name", "home"}, {"mqtt_host", "broker.lan"}, {"mqtt_port", "1883"}, {"mqtt_user", "fleet"}, {"sta_ssid1", "Home"}}, extra...)
	}
	for name, tc := range map[string]struct {
		fields [][2]string
		status int
	}{
		"control character": {append(change(), [2]string{"mqtt_password", bldMQTTPass + "2"}, [2]string{"sta_pass1", bldWiFiPass}, [2]string{"mqtt_host", "a\x01b"}), http.StatusUnprocessableEntity},
		"bad port":          {append(change(), [2]string{"sta_pass1", bldWiFiPass}, [2]string{"mqtt_port", "99999"}), http.StatusUnprocessableEntity},
		"new password":      {change([2]string{"mqtt_password", bldMQTTPass + "3"}), http.StatusOK},
		"clear":             {change([2]string{"clear", "sta_pass1"}), http.StatusOK},
	} {
		r, body := b.bldPost(t, "admin", BuilderFilesPath, tc.fields, nil)
		if r.StatusCode != tc.status {
			t.Errorf("%s: status %d, want %d: %s", name, r.StatusCode, tc.status, body)
		}
		seen = append(seen, body)
	}
	_, page = b.do(t, "GET", BuilderPath+"/profiles/"+sid, "admin", nil)
	seen = append(seen, page)
	if strings.Contains(page, `value="sta_pass1"`) {
		t.Errorf("the Wi-Fi password still offers its Clear box after it was cleared")
	}
	for i, s := range seen {
		for _, secret := range []string{bldMQTTPass, bldWiFiPass} {
			if strings.Contains(s, secret) {
				t.Errorf("answer %d carries a password: %.300s", i, s)
			}
		}
	}
	changed := false
	for _, ev := range b.aud.events {
		if strings.Contains(ev.Detail, "MARKER") || strings.Contains(ev.Target, "MARKER") {
			t.Errorf("audit row %s carries a password: %s", ev.Action, ev.Detail)
		}
		if ev.Action == "firmware.builder.shared.update" && strings.Contains(ev.Detail, `"fields":["mqtt_password"]`) {
			changed = true
		}
	}
	if !changed {
		t.Errorf("no audit row names the changed MQTT password field: %+v", b.aud.events)
	}
}

// Why (#1049): a shared part that a profile builds on is kept, and the admin must learn why and which profiles to
// move first. Before, SQLite's RESTRICT refusal (SQLITE_CONSTRAINT_TRIGGER, 1811) passed mapErr unmapped and the
// delete answered 500: the admin learned neither why nor what to do.
func TestBuilderSharedPartDeleteSaysWhyAndNamesUsers(t *testing.T) {
	b := builderEnv(t, true)
	sp, _ := b.addShared(t, "home", "plug")
	sid := strconv.Itoa(int(sp.ID))
	r, page := b.do(t, "POST", BuilderPath+"/profiles/"+sid+"/delete", "admin", url.Values{"confirm": {"yes"}})
	want := "The shared part home is not deleted because the profile plug uses it."
	if r.StatusCode != http.StatusConflict || !strings.Contains(html.UnescapeString(page), want) {
		t.Fatalf("delete of a used shared part: %d, want 409 with %q:\n%.2000s", r.StatusCode, want, page)
	}
	if _, err := b.svc.Profile(context.Background(), sp.ID); err != nil {
		t.Fatalf("the shared part is gone: %v", err)
	}
	for _, ev := range b.aud.events {
		if strings.HasSuffix(ev.Action, ".delete") {
			t.Errorf("a refused delete was audited: %s %s", ev.Action, ev.Detail)
		}
	}
}

// Why (#1049): an image built before the shared part changed still holds the old broker or Wi-Fi values; the
// profile list and the profile's page must say so after the shared part is edited, and not before. The mark
// follows the image, so it sits on the successful build: a build after the edit that fails leaves no new image,
// and the old one, still in custom firmware, stays marked.
func TestBuilderShowsOutdatedAfterSharedEdit(t *testing.T) {
	b := builderEnv(t, true)
	ctx := context.Background()
	sp, gen := b.addShared(t, "home", "plug")
	// A successful build with the inputs of now, as the service records them.
	now, err := b.svc.CurrentInputs(ctx, gen.ID)
	if err != nil {
		t.Fatal(err)
	}
	good, err := b.st.CreateFirmwareBuild(ctx, model.FirmwareBuild{ProfileID: gen.ID, ProfileName: gen.Name, InputsSHA256: now, TasmotaTag: "v15.0.1",
		Env: "tasmota32", State: model.BuildSucceeded, StartedBy: "admin", StartedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	gid := strconv.Itoa(int(gen.ID))
	for _, path := range []string{BuilderPath, BuilderPath + "/profiles/" + gid} {
		if _, page := b.do(t, "GET", path, "admin", nil); strings.Contains(page, "Outdated:") {
			t.Errorf("%s says outdated before anything changed", path)
		}
	}
	f := [][2]string{{"profile", strconv.Itoa(int(sp.ID))}, {"name", "home"}, {"mqtt_host", "broker2.lan"}, {"mqtt_port", "1883"}, {"mqtt_user", "fleet"}, {"sta_ssid1", "Home"}}
	if r, body := b.bldPost(t, "admin", BuilderFilesPath, f, nil); r.StatusCode != http.StatusOK {
		t.Fatalf("edit shared part: %d %s", r.StatusCode, body)
	}
	// The builder here is a dead address: this build, with the new inputs, fails at once and leaves no image.
	failed, err := b.svc.StartBuild(ctx, "admin", gen.ID)
	if err != nil || failed.State != model.BuildFailed {
		t.Fatalf("build after the edit: %+v %v; want a failed build", failed, err)
	}
	if _, page := b.do(t, "GET", BuilderPath, "admin", nil); !strings.Contains(page, msgBldOutdatedLastGood) {
		t.Errorf("the list does not say the last successful build is outdated after the shared part changed")
	}
	_, page := b.do(t, "GET", BuilderPath+"/profiles/"+gid, "admin", nil)
	if !strings.Contains(page, msgBldOutdatedLastGood) {
		t.Errorf("the profile's Build card does not say the last successful build is outdated")
	}
	// The history marks the successful build #good, and not the failed one made from the new inputs.
	rows := strings.Split(page, "<tr")
	for _, row := range rows {
		switch {
		case strings.Contains(row, ">#"+bldID(int64(good))+"<"):
			if !strings.Contains(row, msgBldOutdated) {
				t.Errorf("the history row of the outdated successful build is not marked:\n%s", row)
			}
		case strings.Contains(row, ">#"+bldID(int64(failed.ID))+"<"):
			if strings.Contains(row, "Outdated:") {
				t.Errorf("the history row of the failed build is marked outdated:\n%s", row)
			}
		}
	}
}

// Why (#1049): fields.json of a shared part is sealed with secret.key. After the key was replaced, or with a
// database from another installation, it cannot be opened (store.ErrUnreadable). Before, that one shared part took
// the whole builder down: the list, every profile's page (uploaded ones too) and the delete answered 500, and the
// admin had no way in the UI to move the profiles off it or delete it. Now the pages stay up, say why, and the
// unused part can be deleted.
func TestBuilderSurvivesASharedPartItCannotOpen(t *testing.T) {
	b := builderEnv(t, true)
	ctx := context.Background()
	sp, gen := b.addShared(t, "home", "plug")
	spare, _ := b.addShared(t, "spare", "")
	up := b.addProfile(t, "uploaded")
	for _, p := range []model.BuildProfile{sp, spare} {
		if err := b.st.UpdateBuildProfile(ctx, model.BuildProfile{ID: p.ID, Name: p.Name}, map[string][]byte{"fields.json": []byte("{not json")}, nil); err != nil {
			t.Fatal(err)
		}
	}
	id := func(p model.BuildProfile) string { return strconv.Itoa(int(p.ID)) }
	for path, want := range map[string]string{
		BuilderPath:                                        msgBldSharedUnreadable,
		BuilderPath + "/profiles/" + id(sp):                msgBldSharedNoFields,
		BuilderPath + "/profiles/" + id(gen):               "plug",
		BuilderPath + "/profiles/" + id(up):                "uploaded",
		BuilderPath + "/profiles/" + id(spare) + "/delete": "Delete shared part",
	} {
		r, page := b.do(t, "GET", path, "admin", nil)
		if r.StatusCode != http.StatusOK || !strings.Contains(html.UnescapeString(page), want) {
			t.Errorf("GET %s: %d, want 200 with %q", path, r.StatusCode, want)
		}
	}
	// The used part's page still names its user, and its delete is refused with the reason, not a 500.
	if _, page := b.do(t, "GET", BuilderPath+"/profiles/"+id(sp), "admin", nil); !strings.Contains(page, "plug") {
		t.Errorf("the unreadable shared part's page does not name the profile that uses it")
	}
	if r, _ := b.do(t, "POST", BuilderPath+"/profiles/"+id(sp)+"/delete", "admin", url.Values{"confirm": {"yes"}}); r.StatusCode != http.StatusConflict {
		t.Errorf("delete of the used unreadable shared part: %d, want 409", r.StatusCode)
	}
	if r, _ := b.do(t, "POST", BuilderPath+"/profiles/"+id(spare)+"/delete", "admin", url.Values{"confirm": {"yes"}}); r.StatusCode != http.StatusSeeOther {
		t.Errorf("delete of the unused unreadable shared part: %d, want a redirect", r.StatusCode)
	}
	if _, err := b.svc.Profile(ctx, spare.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the unused unreadable shared part is still there: %v", err)
	}
}

// Why (#1550): a refused upload of a custom image leaves a firmware.custom.upload row with result refused and the
// reason, so an admin can see who tried what. A refused profile or shared part save must leave the same trace: one
// row with the action the save would have had, result refused (failed when TasmoFleet itself could not store it),
// the reason the person was shown and the posted name, never a field value or a byte of a file.
func TestBuilderRefusedSavesAreAudited(t *testing.T) {
	b := builderEnv(t, true)
	p := b.addProfile(t, "taken")
	pid := strconv.Itoa(int(p.ID))
	shared := bldSharedFields("home")
	for i := range shared {
		if shared[i][0] == "mqtt_port" {
			shared[i][1] = "99999"
		}
	}
	for _, tc := range []struct {
		name           string
		post           func() *result
		action, target string
		status         int
		result, reason string
	}{
		{"not multipart", func() *result {
			r, _ := b.bldPostRaw(t, "admin", BuilderCreatePath, "text/plain", strings.NewReader("name=x"))
			return r
		}, "firmware.builder.profile.create", "", http.StatusUnsupportedMediaType, "refused", msgBuilderNotMultipart},
		{"no name", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderCreatePath, bldValid(""), bldFiles(""))
			return r
		}, "firmware.builder.profile.create", "", http.StatusUnprocessableEntity, "refused", "The name must be"},
		{"no file", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderCreatePath, bldValid("y"), nil)
			return r
		}, "firmware.builder.profile.create", "", http.StatusUnprocessableEntity, "refused", msgBuilderFiles},
		{"name taken", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderCreatePath, bldValid("taken"), bldFiles(""))
			return r
		}, "firmware.builder.profile.create", "", http.StatusConflict, "refused", msgBuilderNameTaken},
		{"shared part with a bad port", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderCreatePath, shared, nil)
			return r
		}, "firmware.builder.shared.create", "", http.StatusUnprocessableEntity, "refused", msgBuilderBadPort},
		{"change with a bad tag", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", pid}, {"tasmota", "15.0"}}, nil)
			return r
		}, "firmware.builder.profile.update", "build-profile:" + pid, http.StatusUnprocessableEntity, "refused", "Tasmota must be a release tag"},
		{"change of no profile", func() *result {
			r, _ := b.bldPost(t, "admin", BuilderFilesPath, [][2]string{{"profile", "x"}}, nil)
			return r
		}, "firmware.builder.profile.update", "", http.StatusBadRequest, "refused", msgBuilderPickProfile},
		{"store fails", func() *result {
			_ = b.st.Close() // the error is the point: every later write fails
			r, _ := b.bldPost(t, "admin", BuilderCreatePath, bldValid("z"), bldFiles(""))
			return r
		}, "firmware.builder.profile.create", "", http.StatusInternalServerError, "failed", msgBuilderNotStored},
	} {
		b.aud.mu.Lock()
		before := len(b.aud.events)
		b.aud.mu.Unlock()
		r := tc.post()
		b.aud.mu.Lock()
		rows := append([]model.AuditEvent(nil), b.aud.events[before:]...)
		b.aud.mu.Unlock()
		if r.StatusCode != tc.status {
			t.Errorf("%s: status %d, want %d", tc.name, r.StatusCode, tc.status)
		}
		if len(rows) != 1 {
			t.Errorf("%s: %d audit rows, want one: %+v", tc.name, len(rows), rows)
			continue
		}
		e := rows[0]
		d := detailOf(e.Detail)
		if reason, _ := d["reason"].(string); e.Action != tc.action || e.Target != tc.target || e.Result != tc.result || e.Actor == "" || !strings.Contains(reason, tc.reason) {
			t.Errorf("%s: row %+v; want %s on %q, result %s, reason with %q", tc.name, e, tc.action, tc.target, tc.result, tc.reason)
		}
		for _, secret := range []string{bldMarker, bldMQTTPass, bldWiFiPass, "broker.lan"} {
			if strings.Contains(e.Detail, secret) {
				t.Errorf("%s: the row carries %q: %s", tc.name, secret, e.Detail)
			}
		}
	}
}
