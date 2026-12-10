package web

import (
	"context"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// SysConfigService is the part of sysconfig.Service the UI uses. Optional: the
// system settings page exists only when it is set.
type SysConfigService interface {
	State() []sysconfig.FieldState
	ReadOnly() []sysconfig.Row
	Skipped() map[string]string
	Apply(ctx context.Context, req sysconfig.Request) (sysconfig.Result, error)
	TestMQTT(ctx context.Context, req sysconfig.TestRequest) (string, error)
	TestSSO(ctx context.Context, req sysconfig.TestRequest) (string, error)
	Reset(ctx context.Context, req sysconfig.ResetRequest) (sysconfig.Result, error)
	// Preview is the effective configuration with form values on top, validated, not stored.
	// The second result lists stored secrets left out because the form names another target.
	Preview(values map[string]string) (config.Config, []string, error)
}

const sysPath = "/settings/system"

func (h *handler) registerSysConfig(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.SysConfig == nil {
		return
	}
	route("GET "+sysPath, adm, h.sysPage)
	route("POST "+sysPath, adm, h.sysSave)
	route("POST "+sysPath+"/mode", adm, h.sysMode)
	route("POST "+sysPath+"/stepup", adm, h.sysStepUpPost)
	route("POST "+sysPath+"/mqtt-test", adm, h.sysMQTTTest)
	route("POST "+sysPath+"/sso-test", adm, h.sysSSOTest)
	route("POST "+sysPath+"/notify-test/{channel}", adm, h.sysNotifyTest)
	route("GET "+sysPath+"/reset", adm, h.sysResetConfirm)
	route("POST "+sysPath+"/reset", adm, h.sysReset)
	h.registerPasswordBulk(route, adm)
	h.registerSnapshots(route, adm)
}

type sysRow struct {
	sysconfig.FieldState
	Posted string // what the admin typed, shown again after an error
	Err    string
	Focus  bool     // the first refused input of the shown tab: it takes the focus (markFocus)
	Deps   []sysRow // settings that only matter while this switch is on (see sysFieldCopy.Dep)
	// Direct is AUTH_MODE under the Home Assistant profile (#443): it decides only the optional direct port.
	Direct bool
	// ViewOnly is a setting of a card that this viewer cannot confirm a change of: its value as text, no control (#443).
	ViewOnly bool
}

// sysPending is a stored setting that waits for a restart of the container, as the banner words it: the value
// the process runs with and the one that is stored. Both come from FieldState, which shows nothing for a secret and
// no user information in a URL, so the banner can say what will change without showing a credential.
type sysPending struct {
	Label, Running, Stored string
	Secret                 bool
}

// ErrField is the input name of a row with an error (the field-error pattern
// compares it with the input's own name).
func (r sysRow) ErrField() string {
	if r.Err == "" {
		return ""
	}
	return r.InputName()
}

func (r sysRow) InputName() string { return "v." + r.Key }

// sysMQTT is the broker of the MQTT tab as host, port and TLS (N18). Legacy is set when the
// stored URL cannot be written as these parts; the page then keeps the URL field.
type sysMQTT struct {
	Host, Port             string
	StoredHost, StoredPort string // the broker that is saved: the keep option shows while the fields differ from it
	KeepTicked             bool   // the keep option was ticked in the save that is shown again
	HasPassword            bool   // a password is stored: the broker row offers to keep it for a changed broker
	TLS                    bool
	StoredTLS              bool   // TLS of the broker that is saved: the save bar compares the switch with it (#1358)
	ACLHidden              bool   // an admin hid the broker ACL warning for this broker (#880, #962)
	ACLOpen                bool   // the broker ACL notice stands at the top of the tab (brokerACLOpen, #1078)
	Off                    bool   // no broker is configured: the tab says MQTT is off instead (#1078)
	ACLReady               bool   // the stored broker can carry the hidden warning (it splits into host and port); else the box is not offered
	Legacy                 string // why the parts cannot hold the stored URL; empty when they can
	Cause                  string // why the live client is not connected (a certificate cause or the client's own words); empty when it is, or MQTT is off (#856)
	CAChanged              bool   // the CA text shown differs from the saved one: the keep option then says the CA changed (#856)
	CAOnly                 bool   // only the CA differs (host and port are the saved ones): the keep option says "CA changed"
	CAKeepHost             string // the host the keep option names: any server with a certificate from the new CA for this host would get the password
}

// brokerFieldsData is what the broker group (host, port, TLS) draws, on the Settings tab and in the setup.
type brokerFieldsData struct {
	Host, Port string
	TLS        bool
	Err        string           // why the broker was refused, shown under the host
	CanReset   bool             // the stored broker can be reset to the default (Settings only)
	Attrs      templ.Attributes // aria attributes of the host input (the error or the help it is described by)
	// The broker that is saved, drawn on the group so the save bar compares host, port and TLS with it and a
	// refused broker edit stays unsaved (#1358). The setup has no save bar: HasStored is false there.
	HasStored  bool
	StoredHost string
	StoredPort string
	StoredTLS  bool
}

// The words of the broker group, one place for the Settings tab and the setup.
const (
	brokerHostLabel       = "Broker host"
	brokerHostPlaceholder = "Leave empty to poll devices over HTTP"
)

// sysDiscovery is the status card of MQTT discovery on the Network & discovery tab: what MQTT discovery does right now.
type sysDiscovery struct {
	Tone        string // ok, warn, danger, neutral
	Title, Text string
	Waiting     int  // new devices waiting to be added
	Link        bool // the Discovered page exists
}

type sysPage struct {
	Base, CSRF   string
	Tabs         []sysTab
	ReadOnly     []sysconfig.Row
	Skipped      map[string]string
	Pending      []sysPending // settings that wait for a restart, in page order
	Error        string
	Refused      map[string]string // the settings the server refused, by key, and why (a refused save); the page shows them at their inputs
	NeedStepUp   bool
	StepUp       ui.StepUpData
	CannotStepUp bool
	StepUpKeys   []string
	MQTTResult   string
	SSOResult    string
	Active       string // slug of the tab shown
	StepUpErr    string // why the last confirmation failed (wrong password, too many attempts)
	MQTT         sysMQTT
	Discovery    sysDiscovery
	Storage      *sysStorage // Backups tab: storage summary and orphans (N9); nil without them
	Resetting    bool        // the step-up dialog is for "Reset settings…"
	PW           *pwCard     // MQTT tab: the devices' passwords (counts, devices without one); nil without the fleet service
	Topics       *topicsCard // MQTT tab: the Topic check card (#1047); nil without the source
	Fleet        *fleetView  // the Devices, Backups page: the last run and the device table (filled by backupsRender)
	DB           *sysDB      // the Snapshots page: stored snapshots and the schedule's status; nil without snapshots (filled by snapshotsRender)
	Notify       sysNotify   // Notifications tab: status lines, test results, the message preview
	Posted       bool        // the page shows what was posted, not what is saved: a refused save (the save bar then stays on screen)
	Simple       bool        // Simple mode (#1051): the tab bar leaves out Sign-in and Advanced (listed), General links no hidden page
	// Ingress is the app running in Home Assistant (#443): INGRESS_LISTEN is set, which is the one source (config, read
	// from the read-only rows). The Sign-in tab then names the sidebar sign-in and calls AUTH_MODE the direct port.
	Ingress bool
	// SignInViewOnly is a viewer from the Home Assistant sidebar, who can never confirm a change (sysStepUp: Possible is
	// false): the Sign-in tab shows its values as text. It is the sign-in case of that rule, limited to ingress on purpose;
	// a header viewer cannot confirm either, and widening this is one change here (and in applyHomeAssistant).
	SignInViewOnly bool
}

// sysStepUp is what the principal can do about a confirmation. Header and
// Home Assistant principals can never confirm: the proxy is their only authority and
// tasmofleet has nothing to re-check (docs/security/web-import.md).
func (h *handler) sysStepUp(r *http.Request) sysconfig.StepUp {
	if p, _ := auth.FromContext(r.Context()); auth.NoStepUp(p) {
		return sysconfig.StepUp{}
	}
	return sysconfig.StepUp{Possible: true, Done: !h.needsStepUp(r)}
}

func (h *handler) sysData(r *http.Request, posted map[string]string, errs map[string]string) sysPage {
	svc := h.d.SysConfig
	p := sysPage{Base: httpBase(r), CSRF: h.d.Guard.CSRFToken(r), Skipped: svc.Skipped(), Refused: errs}
	p.ReadOnly = append(svc.ReadOnly(), sysLockedRows(svc.State())...)
	rows := map[string]sysRow{}
	discoveryOn, hasMQTTPassword := false, false
	var caPosted, caSaved string
	var caLocked bool
	for _, st := range svc.State() {
		row := sysRow{FieldState: st, Posted: st.Value, Err: errs[st.Key]}
		if v, ok := posted[st.Key]; ok && !st.Secret {
			row.Posted = v
		}
		if st.Verbatim && (row.Err != "" || !verbatimShowable(row.Posted)) {
			// A refused text (a private key pasted by mistake) is never shown back: the field shows what is saved. The
			// text is judged here too, because another field (the broker port) can refuse the form before the text is.
			row.Posted = st.Value
		}
		rows[st.Key] = row
		if st.PendingRestart {
			p.Pending = append(p.Pending, sysPending{Label: sysLabel(row), Running: sysPendingValue(st.Key, st.Running), Stored: sysPendingValue(st.Key, st.Value), Secret: st.Secret})
		}
		switch st.Key {
		case "MQTT_URL":
			p.MQTT = sysMQTTOf(row.Posted)
			if host, typed := posted["mqtt.host"]; typed {
				// The broker edit was refused before a URL could be composed (a host that cannot be parsed): the parts
				// are what was typed, not the stored broker; the stored one stays below for the save bar.
				p.MQTT.Host, p.MQTT.Port, p.MQTT.TLS = host, posted["mqtt.port"], slices.Contains([]string{"1", "on", "true"}, posted["mqtt.tls"])
			}
			stored := sysMQTTOf(st.Value)
			p.MQTT.StoredHost, p.MQTT.StoredPort, p.MQTT.StoredTLS = stored.Host, stored.Port, stored.TLS
		case "MQTT_CA":
			caPosted, caSaved, caLocked = row.Posted, st.Value, st.Locked
		case "MQTT_PASSWORD":
			hasMQTTPassword = st.HasValue && !st.Locked // an environment password cannot follow a changed broker
		case "DISCOVERY_MQTT":
			discoveryOn = row.Posted == "true"
		}
	}
	saved := map[string]string{}
	for _, st := range svc.State() {
		saved[st.Key] = st.Value
	}
	p.Posted = posted != nil
	p.Notify = h.sysNotifyOf(saved)
	p.Notify.Push = h.sysPushOf(r, p.Base)
	p.MQTT.HasPassword = hasMQTTPassword
	p.MQTT.CAChanged = !caLocked && caPosted != caSaved
	p.MQTT.CAOnly = p.MQTT.CAChanged && p.MQTT.Host == p.MQTT.StoredHost && p.MQTT.Port == p.MQTT.StoredPort
	p.MQTT.CAKeepHost = p.MQTT.Host
	p.MQTT.Cause = h.brokerCause(h.storedMQTTURL(), caSaved)
	p.MQTT.ACLHidden = h.aclWarningHidden()
	p.MQTT.ACLOpen, p.MQTT.Off = h.brokerACLOpen(), !h.brokerConfigured()
	p.MQTT.ACLReady = aclBinding(h.mqttSettings()) != ""
	p.MQTT.KeepTicked = posted["reuse.MQTT_PASSWORD"] == "1"
	p.Tabs = sysTabsOf(rows)
	p.Ingress = sysIngressOn(p.ReadOnly)
	if pr, ok := auth.FromContext(r.Context()); ok {
		p.SignInViewOnly = p.Ingress && viewerIsIngress(pr)
	}
	p.applyHomeAssistant()
	if !onSnapshots(r) && !onBackups(r) {
		p.PW = h.passwordCardOf(r.Context(), view{Base: p.Base, CSRF: p.CSRF, IsAdmin: true}, r.URL.Query().Get("pw")) // the Settings pages are admin pages
		p.Topics = h.topicCheckOf(r.Context(), p.Base)
	}
	p.Discovery = h.sysDiscoveryOf(r, discoveryOn)
	p.Active = r.URL.Query().Get("tab")
	switch {
	case onSnapshots(r):
		p.Active = sysSnapshotsSlug
	case onBackups(r):
		p.Active = sysBackupsSlug
	case p.Active == sysSnapshotsSlug || p.Active == sysBackupsSlug:
		p.Active = "" // the Snapshots and Backups pages are no tabs of the Settings page
	}
	// An error is shown where it happened, but never by changing the page: Snapshots and Backups are
	// pages of their own, chosen by the route, and a problem on another Settings tab must not turn them
	// into the Settings page (it would show an operator what only admins may see).
	if ownPage := onSnapshots(r) || onBackups(r); !ownPage {
		if slug := sysFirstProblemTab(p.Tabs); slug != "" {
			p.Active = slug
		}
	}
	if !slices.ContainsFunc(p.Tabs, func(t sysTab) bool { return t.Slug == p.Active }) && len(p.Tabs) > 0 {
		p.Active = p.Tabs[0].Slug
	}
	p.markFocus()
	return p
}

// sysMQTTOf splits the broker URL into the parts the MQTT tab edits.
func sysMQTTOf(raw string) sysMQTT {
	b, err := config.SplitMQTTURL(raw)
	if err != nil {
		return sysMQTT{Legacy: err.Error()}
	}
	m := sysMQTT{Host: b.Host, TLS: b.TLS}
	if b.Port != 0 {
		m.Port = strconv.Itoa(b.Port)
	}
	return m
}

// sysDiscoveryOf words the state of MQTT discovery for its card on the Network & discovery tab:
// switched off, waiting for a broker, or listening (with the new devices that wait).
func (h *handler) sysDiscoveryOf(r *http.Request, on bool) sysDiscovery {
	d := sysDiscovery{Link: h.d.Discovery != nil}
	state := ""
	if h.d.MQTT != nil {
		state = h.d.MQTT()
	}
	switch {
	case !on:
		d.Tone, d.Title, d.Text = "neutral", "MQTT discovery is off", "Devices that announce themselves on MQTT are ignored. Switch discovery on below."
	case state == "connected":
		d.Tone, d.Title, d.Text = "ok", "MQTT discovery is listening", "Devices that announce themselves on MQTT are listed under Add devices."
		if d.Link {
			d.Waiting = h.newDeviceCount(r)
		}
	case state == "disconnected":
		d.Tone, d.Title, d.Text = "danger", "MQTT discovery is waiting for the broker", "The broker is not connected; new devices appear once it is."
	default:
		d.Tone, d.Title, d.Text = "warn", "MQTT discovery needs a broker", "Set the broker on the MQTT tab; until then devices are only found by a network scan."
	}
	return d
}

// sysStepUpData is the "Confirm it's you" dialog for a refused save: a local account types its
// password, a single sign-on account signs in at the identity provider again. Both come back to
// the tab with ?restore=1, where form.js puts the typed values back.
func (h *handler) sysStepUpData(r *http.Request, p sysPage) ui.StepUpData {
	pr, _ := auth.FromContext(r.Context())
	name := pr.Name
	if name == "" {
		name = h.pr.Text(pr.Subject)
	}
	sub := "Signed in with a local account"
	if pr.Method == "oidc" {
		sub = "Signed in with " + h.idpName()
	}
	// The dialog reads "To change <field> (<Tab> tab) TasmoFleet asks ..." for a settings save, and "To <what>, TasmoFleet
	// asks ..." for an action that changes no field. A failed password confirmation no longer knows the keys, so
	// the page it comes back to says what it is for.
	var field, tab string
	what := "change the sign-in settings"
	switch first, found := sysStepUpFirst(p.StepUpKeys); {
	case p.Resetting:
		what = "reset all settings"
	case found:
		field, tab = first.Field, first.Tab
	case p.Active == sysSnapshotsSlug:
		what = snapStepUpWhat
	case p.Active == sysBackupsSlug:
		what = "continue"
	}
	back := sysTabPath(p.Active) + "&restore=1"
	keyQuery := ""
	if p.Active == sysBackupsSlug {
		back = fleetPath + "?restore=1"
	}
	if p.Active == sysSnapshotsSlug {
		back = snapPath + "?restore=1"
		if snapKeyChosen(r) {
			keyQuery = "&" + snapKeyParam + "=1" // the snapshot download continues with the box as it was ticked (#387)
			back += keyQuery
		}
	}
	d := ui.StepUpData{ID: "stepup", Name: name, Sub: sub, What: what, Field: field, Tab: tab,
		CSRF: p.CSRF, Next: back, Open: true, Error: p.StepUpErr}
	if h.stepUpKind(r) == stepUpOIDC {
		d.IdP, d.IdPHref, d.Action = h.idpName(), p.Base+"/oidc/stepup", p.Base+"/oidc/stepup"
	} else {
		d.Local, d.Action = true, p.Base+sysPath+"/stepup"+sysTabQuery(p.Active)+keyQuery
		if p.Active == sysBackupsSlug {
			d.Action = p.Base + fleetPath + "/stepup"
		}
		if p.Active == sysSnapshotsSlug {
			d.Action = p.Base + snapPath + "/stepup?" + strings.TrimPrefix(keyQuery, "&")
		}
	}
	return d
}

// idpName is the identity provider as the sign-in button names it (OIDC_DISPLAY_NAME).
func (h *handler) idpName() string {
	for _, st := range h.d.SysConfig.State() {
		if st.Key == "OIDC_DISPLAY_NAME" && st.Value != "" {
			return st.Value
		}
	}
	return "single sign-on"
}

func (h *handler) sysRender(w http.ResponseWriter, r *http.Request, status int, p sysPage) {
	if p.NeedStepUp {
		p.StepUp = h.sysStepUpData(r, p)
	}
	// The page comes from the route, not from which tab happens to be active.
	switch {
	case onSnapshots(r):
		p.Active = sysSnapshotsSlug
		h.snapshotsRender(w, r, status, p)
		return
	case onBackups(r):
		p.Active = sysBackupsSlug
		h.backupsRender(w, r, status, p)
		return
	}
	// Snapshots and Backups have their own places in the menus: the Settings page shows its other tabs.
	p.Tabs = slices.DeleteFunc(p.Tabs, func(t sysTab) bool { return t.Slug == sysSnapshotsSlug || t.Slug == sysBackupsSlug })
	v := h.view(r, "Settings", "system", nil)
	p.Simple = v.Simple
	switch r.URL.Query().Get("ok") {
	case "reset":
		v.Flash = "All settings are back at their defaults."
	case config.UIModeSimple:
		v.Flash = "Simple mode is on. Hidden pages still open by their address."
	case config.UIModeFull:
		v.Flash = "Full mode is on. Everything is shown."
	case "push-removed":
		v.Flash = "Browser removed. It gets no more pushes."
	}
	h.show(w, r, status, "system_settings", v, sysSettingsPage(p))
}

// snapshotsRender draws System -> TasmoFleet backup: only its own tab, with the stored snapshots read now.
func (h *handler) snapshotsRender(w http.ResponseWriter, r *http.Request, status int, p sysPage) {
	p.Tabs = slices.DeleteFunc(p.Tabs, func(t sysTab) bool { return t.Slug != sysSnapshotsSlug })
	v := h.view(r, "TasmoFleet backup", "snapshots", nil)
	if r.URL.Query().Get("ok") == "snapshot-deleted" {
		v.Flash = "Snapshot deleted."
	}
	if r.URL.Query().Get("ok") == "snapshot-created" {
		v.Flash = "Snapshot created."
	}
	if p.DB == nil {
		db, err := h.sysDBOf(r, p.Base)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		p.DB = db
	}
	h.show(w, r, status, "snapshots", v, snapshotsPage(p))
}

func (h *handler) sysPage(w http.ResponseWriter, r *http.Request) {
	h.sysRender(w, r, http.StatusOK, h.sysData(r, nil, nil))
}

// sysResetText is what "Reset settings…" does, in the dialog and on its page.
const sysResetText = "Every setting on this page goes back to its default: the device networks, the MQTT broker, " +
	"the sign-in method, the mode (back to Full) and everything else that was saved here. Settings set by the container configuration stay. " +
	"Devices, backups and users are kept."

// sysResetConfirm is the confirmation of "Reset settings…" as a page (no JavaScript).
func (h *handler) sysResetConfirm(w http.ResponseWriter, r *http.Request) {
	h.renderActionConfirm(w, r, "system", actionConfirm{
		Crumbs: []ui.Crumb{sysTabCrumb("advanced")}, Last: "Reset",
		Action: sysPath + "/reset", CancelHref: sysTabPath("advanced"),
	}.words(resetWords()))
}

// sysReset puts every stored setting back to its default (N9). It always needs the step-up:
// without it the Advanced tab opens the "Confirm it's you" dialog and nothing changes.
func (h *handler) sysReset(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	_, err := h.d.SysConfig.Reset(r.Context(), sysconfig.ResetRequest{Actor: actor(r), StepUp: h.sysStepUp(r), Audit: h.d.Recorder})
	var need *sysconfig.StepUpRequiredError
	switch {
	case err == nil:
		redirect(w, r, sysTabPath("advanced")+"&ok=reset")
	case errors.As(err, &need):
		p := h.sysData(r, nil, nil)
		p.Active = "advanced"
		if need.Possible {
			p.NeedStepUp, p.Resetting = true, true
		} else {
			p.Error = "Nothing was reset. Resetting all settings needs a confirmation that this account cannot give."
		}
		h.sysRender(w, r, http.StatusForbidden, p)
	default:
		h.sysOutcome(w, r, nil, err, nil)
	}
}

// sysPendingValue is a running or stored value as the restart banner words it: the sign-in mode in words, a
// duration in days where the field is in days, a switch as on or off, nothing as "not set".
func sysPendingValue(key, v string) string {
	switch {
	case key == "AUTH_MODE":
		return sysAuthModeWords(v)
	case v == "":
		return "not set"
	}
	if f, ok := sysconfig.Lookup(key); ok && f.Bool {
		// the page shows a Bool as a switch (On/Off): the banner does not print Go's true and false
		if v == "true" {
			return "on"
		}
		return "off"
	}
	return sysValueText(key, v)
}

// sysPendingText is one line of the restart banner. A secret names no value, not even a masked one: a new one is
// stored, which is all the person needs to know.
func sysPendingText(x sysPending) string {
	if x.Secret {
		return x.Label + ": a new value is stored"
	}
	return x.Label + ": running " + x.Running + ", stored " + x.Stored
}

// sysForm reads the posted form. Only keys the page offers are accepted: v.KEY
// for an editable field, clear.KEY to go back to the default, b.KEY for an on/off
// field drawn as a checkbox, and csrf. Any other key fails the whole request (no
// mass assignment). A checkbox sends nothing when it is off, so b.KEY says the
// field was on the page: without v.KEY next to it the field is "false". A ticked clear.KEY wins
// over a v.KEY posted next to it.
func (h *handler) sysForm(w http.ResponseWriter, r *http.Request, allowClear bool, extras ...string) (values map[string]string, clear []string, extra map[string]string, ok bool) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, nil, nil, false
	}
	values, extra = map[string]string{}, map[string]string{}
	var boxes, lists []string // lists: choice fields drawn as one checkbox per choice (m.KEY marks them)
	for k, vs := range r.PostForm {
		switch {
		case k == "csrf":
		case strings.HasPrefix(k, "b."):
			f, known := sysconfig.Lookup(strings.TrimPrefix(k, "b."))
			if !known || !f.Bool || len(vs) != 1 || vs[0] != "1" {
				http.Error(w, "unknown setting", http.StatusBadRequest)
				return nil, nil, nil, false
			}
			boxes = append(boxes, f.Key)
		case strings.HasPrefix(k, "m."):
			f, known := sysconfig.Lookup(strings.TrimPrefix(k, "m."))
			if !known || len(f.Choices) == 0 || len(vs) != 1 || vs[0] != "1" {
				http.Error(w, "unknown setting", http.StatusBadRequest)
				return nil, nil, nil, false
			}
			lists = append(lists, f.Key)
		case slices.Contains(extras, k) && len(vs) == 1:
			extra[k] = vs[0]
		case strings.HasPrefix(k, "v."):
			f, known := sysconfig.Lookup(strings.TrimPrefix(k, "v."))
			if known && len(f.Choices) > 0 {
				for i := range vs {
					vs[i] = strings.TrimSpace(vs[i])
				}
				values[f.Key] = strings.Join(vs, ",")
				continue
			}
			if !known || len(vs) != 1 {
				http.Error(w, "unknown setting", http.StatusBadRequest)
				return nil, nil, nil, false
			}
			v := strings.TrimSpace(vs[0])
			if f.Verbatim {
				v = config.NormalizeCA(vs[0]) // as typed: only CRLF becomes LF and the ends are trimmed, nothing is split
			}
			if sysFieldCopy(f.Key).Days {
				v = sysDaysPosted(v)
			}
			if f.Multiline {
				v = strings.Join(strings.FieldsFunc(v, func(c rune) bool { return c == '\n' || c == '\r' || c == ',' || c == ' ' }), ",")
			}
			if f.Secret && v == "" {
				continue // write-only: empty means unchanged
			}
			values[f.Key] = v
		case allowClear && strings.HasPrefix(k, "reuse."):
			if _, known := sysconfig.Lookup(strings.TrimPrefix(k, "reuse.")); !known || len(vs) != 1 || vs[0] != "1" {
				http.Error(w, "unknown setting", http.StatusBadRequest)
				return nil, nil, nil, false
			}
			extra[k] = "1"
		case allowClear && strings.HasPrefix(k, "clear."):
			if _, known := sysconfig.Lookup(strings.TrimPrefix(k, "clear.")); !known || len(vs) != 1 || vs[0] != "1" {
				http.Error(w, "unknown setting", http.StatusBadRequest)
				return nil, nil, nil, false
			}
			clear = append(clear, strings.TrimPrefix(k, "clear."))
		default:
			http.Error(w, "unknown form field", http.StatusBadRequest)
			return nil, nil, nil, false
		}
	}
	for _, k := range boxes {
		if _, on := values[k]; !on && !slices.Contains(clear, k) {
			values[k] = "false"
		}
	}
	for _, k := range lists {
		if _, on := values[k]; !on && !slices.Contains(clear, k) {
			values[k] = "" // no box ticked: store "no source" instead of silently keeping the old value
		}
	}
	// A ticked reset wins over the field's own value: without script the field is posted next to its
	// reset box, and the box is the explicit choice (#623).
	for _, k := range clear {
		delete(values, k)
	}
	return values, clear, extra, true
}

// sysMode is the Mode card's switch (#1051): it saves UI_MODE alone and at once, through Apply like every settings
// change (validated, refused while the environment fixes it, audited; the field asks for no step-up). Any other key in
// the form is refused, so the switch never carries or drops another setting.
func (h *handler) sysMode(w http.ResponseWriter, r *http.Request) {
	values, _, _, ok := h.sysForm(w, r, false)
	if !ok {
		return
	}
	mode, set := values["UI_MODE"]
	if !set || len(values) != 1 {
		http.Error(w, "unknown form field", http.StatusBadRequest)
		return
	}
	_, err := h.d.SysConfig.Apply(r.Context(), sysconfig.Request{Actor: actor(r), Values: values, StepUp: h.sysStepUp(r), Audit: h.d.Recorder})
	done := config.UIModeFull
	if mode == config.UIModeSimple {
		done = config.UIModeSimple
	}
	h.sysOutcome(w, r, nil, err, func() { redirect(w, r, sysTabPath("general")+"&ok="+done) })
}

func (h *handler) sysSave(w http.ResponseWriter, r *http.Request) {
	values, clear, extra, ok := h.sysForm(w, r, true, sysFormExtras...)
	if !ok {
		return
	}
	var reuse []string
	// shown is what the page shows again after a refused save: the values, and the keep option as ticked.
	shown := func() map[string]string {
		m := maps.Clone(values)
		for k, v := range extra { // the broker parts still here were refused (a composed URL removes them): draw them as typed
			if slices.Contains(mqttPartKeys, k) {
				m[k] = v
			}
		}
		if slices.Contains(reuse, "MQTT_PASSWORD") {
			m["reuse.MQTT_PASSWORD"] = "1"
		}
		return m
	}
	for k := range extra {
		if strings.HasPrefix(k, "reuse.") {
			reuse = append(reuse, strings.TrimPrefix(k, "reuse."))
		}
	}
	aclTicked, aclOnPage := extra["mqtt.aclhide"] == "1" && !slices.Contains(clear, "MQTT_URL"), extra["mqtt.aclhide.seen"] == "1"
	if slices.Contains(clear, "MQTT_URL") {
		// A reset to the default wins over the broker fields, which the form always posts.
		for _, k := range mqttPartKeys {
			delete(extra, k)
		}
	} else if err := composeMQTTURL(values, extra, h.storedMQTTURL()); err != nil {
		h.sysOutcome(w, r, shown(), err, nil)
		return
	}
	if aclOnPage && !slices.Contains(clear, "MQTT_ACL_WARNING_HIDDEN") {
		values["MQTT_ACL_WARNING_HIDDEN"] = h.aclHiddenValue(aclTicked, values)
	}
	if v, ok := values["FIRMWARE_SOURCES"]; ok {
		values["FIRMWARE_SOURCES"] = keepSourceOrder(v, h.storedValue("FIRMWARE_SOURCES"))
	}
	_, err := h.d.SysConfig.Apply(r.Context(), sysconfig.Request{
		Actor: actor(r), Values: values, Clear: clear, Reuse: reuse, StepUp: h.sysStepUp(r), Audit: h.d.Recorder,
	})
	// Back to the tab that was saved, so the values just written are what the person sees.
	back := sysPath + "?ok=saved"
	if tab := sysTabSlug(r.URL.Query().Get("tab")); tab != "" && tab != sysSnapshotsSlug && tab != sysBackupsSlug {
		back = sysTabPath(tab) + "&ok=saved"
	}
	switch {
	case onSnapshots(r):
		back = snapPath + "?ok=saved"
	case onBackups(r):
		back = fleetPath + "?ok=saved"
	}
	h.sysOutcome(w, r, shown(), err, func() { redirect(w, r, back) })
}

// refusedStray words the refused settings that no input of the page shows (shown says which do), so a message never
// disappears: a setting that this page does not edit (PUBLIC_URL for single sign-on) says where to change it, one on
// another page or tab is named by its label. It starts with "Nothing was saved." unless the form's summary says that
// already. It is "" when every refusal sits at an input.
func refusedStray(refused map[string]string, shown func(key string) bool, summarised bool) string {
	var parts []string
	for _, k := range sortedKeys(refused) {
		if shown(k) {
			continue
		}
		if f, editable := sysconfig.Lookup(k); editable {
			parts = append(parts, f.Label+": "+refused[k])
		} else {
			parts = append(parts, sysEnvName(k)+": "+refused[k]+" (set it in the container configuration).")
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if !summarised {
		parts = append([]string{"Nothing was saved."}, parts...)
	}
	return strings.Join(parts, " ")
}

// sysOutcome renders the answer to Apply or TestMQTT errors, or calls done.
func (h *handler) sysOutcome(w http.ResponseWriter, r *http.Request, posted map[string]string, err error, done func()) {
	var ve *sysconfig.ValidationError
	var need *sysconfig.StepUpRequiredError
	switch {
	case err == nil:
		done()
	case errors.As(err, &ve):
		// The messages sit at their inputs (the page counts them for the summary); one for a setting this page
		// shows no input for is the page's own banner (sysErrors).
		p := h.sysData(r, posted, sysDaysSentences(ve.Fields, posted))
		h.sysRender(w, r, http.StatusUnprocessableEntity, p)
	case errors.Is(err, sysconfig.ErrLocked):
		p := h.sysData(r, nil, nil)
		p.Error = "Nothing was saved. A setting in the request is set by the environment and cannot be changed here."
		h.sysRender(w, r, http.StatusForbidden, p)
	case errors.As(err, &need):
		p := h.sysData(r, posted, nil)
		p.StepUpKeys = need.Keys
		// The dialog sits over the tab of the first protected setting and comes back to it (sysStepUpData reads
		// Active), not over the tab the save was sent from: all tabs are one form (#1113). Snapshots and Backups
		// stay their own pages.
		if first, found := sysStepUpFirst(need.Keys); found && first.Slug != "" && !onSnapshots(r) && !onBackups(r) {
			p.Active = first.Slug
		}
		if need.Possible {
			p.NeedStepUp = true // the dialog says what happens; nothing was saved
		} else {
			p.CannotStepUp = true
			p.Error = "Nothing was saved. These settings need a confirmation that this account cannot give; change them in the container configuration instead."
		}
		h.sysRender(w, r, http.StatusForbidden, p)
	case errors.Is(err, sysconfig.ErrUnknownKey):
		http.Error(w, "unknown setting", http.StatusBadRequest)
	case errors.Is(err, sysconfig.ErrTooSoon):
		p := h.sysData(r, posted, nil)
		p.Error = "Wait a few seconds between connection tests."
		h.sysRender(w, r, http.StatusTooManyRequests, p)
	default:
		h.fail(w, r, err)
	}
}

const mqttTestHelp = "Tries one connection with the values above and saves nothing. A password typed above is the one tested; otherwise the stored one, only for the broker it was entered for."

// sysIssuerFilled is the rule that keeps the sign-in test off while the issuer field is empty: there is nothing to
// test, and an empty field is not a failure to report (sysform.js reads it as it reads every data-depends rule).
const sysIssuerFilled = "v.OIDC_ISSUER!="

// ssoTestHelp names what the sign-in test needs, so a button that is off says why (#1115).
const ssoTestHelp = "Needs the sign-in provider address above. Saves nothing."

// sysTestFragment answers the script-driven test button (HX-Request) with only the test row. The
// page stays as it is, so a password typed into the form survives the test and reaches the save
// that follows; a full reload would blank it, because a secret is never rendered back. The row
// is the one of the button that was pressed (label, action, what, help as on the page), so a
// button never swaps in another test's row (#705).
func (h *handler) sysTestFragment(w http.ResponseWriter, r *http.Request, msg string, err error, label, action string, kind testKind, help, depends string) {
	var ve *sysconfig.ValidationError
	switch {
	case err == nil:
	case errors.As(err, &ve):
		var why []string
		for _, k := range sortedKeys(ve.Fields) {
			why = append(why, ve.Fields[k])
		}
		msg = "failed: " + strings.Join(why, "; ")
	case errors.Is(err, sysconfig.ErrTooSoon):
		msg = "failed: wait a few seconds between connection tests"
	default:
		h.fail(w, r, err)
		return
	}
	h.component(w, r, http.StatusOK, sysTestRow(label, action, kind, msg, help, depends))
}

// sysMQTTFragment and sysSSOFragment are the rows of the two test buttons that answer with
// sysTestFragment; they must match the rows in syssettings.templ.
func (h *handler) sysMQTTFragment(w http.ResponseWriter, r *http.Request, msg string, err error) {
	h.sysTestFragment(w, r, msg, err, "Test connection", httpBase(r)+sysPath+"/mqtt-test"+sysTabQuery("mqtt"), testMQTT, mqttTestHelp, "")
}

func (h *handler) sysSSOFragment(w http.ResponseWriter, r *http.Request, msg string, err error) {
	h.sysTestFragment(w, r, msg, err, "Test sign-in provider", httpBase(r)+sysPath+"/sso-test"+sysTabQuery("signin"), testSignIn, ssoTestHelp, sysIssuerFilled)
}

// sysMQTTTest checks the broker. The "Test MQTT" button sits in the MQTT tab of the settings
// form, so the whole form arrives (every key is still validated by sysForm); only the broker
// fields count, and nothing is saved. A password typed into the form is the one tested,
// otherwise the setup page's test_password, otherwise the stored one (bound to its broker).
func (h *handler) sysMQTTTest(w http.ResponseWriter, r *http.Request) {
	all, _, extra, ok := h.sysForm(w, r, true, append([]string{"test_password"}, sysFormExtras...)...)
	if !ok {
		return
	}
	htmx := r.Header.Get("HX-Request") != ""
	if err := composeMQTTURL(all, extra, h.storedMQTTURL()); err != nil {
		if htmx {
			h.sysMQTTFragment(w, r, "", err)
			return
		}
		h.sysOutcome(w, r, all, err, nil)
		return
	}
	values := map[string]string{}
	for _, k := range []string{"MQTT_URL", "MQTT_USER", "MQTT_FULLTOPIC", "MQTT_CA"} {
		if v, ok := all[k]; ok {
			values[k] = v
		}
	}
	password := extra["test_password"]
	if password == "" {
		password = all["MQTT_PASSWORD"]
	}
	msg, err := h.d.SysConfig.TestMQTT(r.Context(), sysconfig.TestRequest{Actor: actor(r), Values: values, Password: password, StepUp: h.sysStepUp(r), Audit: h.d.Recorder})
	if errors.Is(err, sysconfig.ErrNoTester) {
		http.NotFound(w, r)
		return
	}
	if htmx {
		h.sysMQTTFragment(w, r, msg, err)
		return
	}
	h.sysOutcome(w, r, values, err, func() {
		p := h.sysData(r, values, nil)
		p.MQTTResult = msg
		h.sysRender(w, r, http.StatusOK, p)
	})
}

// sysStepUpPost takes the password of a local admin (OIDC admins use
// POST /oidc/stepup, header principals cannot confirm).
func (h *handler) sysStepUpPost(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		h.fail(w, r, err)
		return
	}
	page := func(status int, msg string) {
		p := h.sysData(r, nil, nil)
		p.NeedStepUp, p.StepUpErr = true, msg
		h.sysRender(w, r, status, p)
	}
	p, _ := auth.FromContext(r.Context())
	su, ok := h.d.Guard.(stepUpper)
	if p.Method != "local" || !ok {
		h.auditImport(r, "sysconfig.stepup", "denied: password step-up needs a local account ("+p.Method+")")
		page(http.StatusForbidden, "A password confirmation is only available for local accounts. Accounts from the identity provider confirm at the identity provider.")
		return
	}
	okPw, limited := su.StepUp(r, r.PostFormValue("current"))
	switch {
	case limited:
		page(http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
	case !okPw:
		page(http.StatusForbidden, "The password is wrong.")
	default:
		back := sysPath + "?restore=1" // form.js puts the typed values back
		if tab := sysTabSlug(r.URL.Query().Get("tab")); tab != "" && tab != sysSnapshotsSlug && tab != sysBackupsSlug {
			back = sysTabPath(tab) + "&restore=1"
		}
		if onBackups(r) {
			back = fleetPath + "?restore=1"
		}
		if onSnapshots(r) {
			back = snapPath + "?restore=1"
			if r.URL.Query().Get(snapKeyParam) == "1" {
				back += "&" + snapKeyParam + "=1"
			}
		}
		redirect(w, r, back)
	}
}

// sysTabSlug accepts a tab name from a URL only when it is one of the page's tabs.
func sysTabSlug(s string) string {
	for _, t := range sysLayout {
		if t.Slug == s {
			return s
		}
	}
	return ""
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// sysSSOTest checks that the issuer answers discovery. Like the MQTT test it is a button of
// the settings form: the whole form arrives, only the issuer counts, nothing is saved.
func (h *handler) sysSSOTest(w http.ResponseWriter, r *http.Request) {
	all, _, _, ok := h.sysForm(w, r, true, sysFormExtras...)
	if !ok {
		return
	}
	values := map[string]string{}
	if v, ok := all["OIDC_ISSUER"]; ok {
		values["OIDC_ISSUER"] = v
	}
	msg, err := h.d.SysConfig.TestSSO(r.Context(), sysconfig.TestRequest{Actor: actor(r), Values: values, Audit: h.d.Recorder})
	if errors.Is(err, sysconfig.ErrNoTester) {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("HX-Request") != "" {
		h.sysSSOFragment(w, r, msg, err)
		return
	}
	h.sysOutcome(w, r, values, err, func() {
		p := h.sysData(r, values, nil)
		p.SSOResult = msg
		h.sysRender(w, r, http.StatusOK, p)
	})
}

// mqttPartKeys are the broker fields of the MQTT tab (N18): host, port and a
// TLS checkbox instead of one URL field. They are not settings themselves:
// composeMQTTURL turns them into MQTT_URL, the stored value.
var mqttPartKeys = []string{"mqtt.host", "mqtt.port", "mqtt.tls"}

// sysFormExtras are the form fields that are no setting: the broker parts.
// Every button that posts the whole form must accept them.
var sysFormExtras = append(slices.Clone(mqttPartKeys), "mqtt.aclhide", "mqtt.aclhide.seen")

// composeMQTTURL replaces the posted broker parts with the MQTT_URL they
// compose (config.JoinMQTTURL). A form without mqtt.host is left alone (the
// plain v.MQTT_URL field still works); a form with both is refused. An empty
// host turns MQTT off. Errors are field errors of MQTT_URL. When the parts
// name the broker stored already (current), current is kept as it is: a
// stored mqtt:// or tls:// URL, or one without a port, would otherwise be
// rewritten on every save, which reconnects MQTT and, because the scheme is
// part of the MQTT password's target, asks for that password again.
func composeMQTTURL(values, extra map[string]string, current string) error {
	host, ok := extra["mqtt.host"]
	if !ok {
		if _, port := extra["mqtt.port"]; port || extra["mqtt.tls"] != "" {
			return &sysconfig.ValidationError{Fields: map[string]string{"MQTT_URL": "enter the broker host"}}
		}
		return nil
	}
	if _, both := values["MQTT_URL"]; both {
		return &sysconfig.ValidationError{Fields: map[string]string{"MQTT_URL": "send the broker either as a URL or as host, port and TLS"}}
	}
	b := config.Broker{Host: host}
	switch extra["mqtt.tls"] {
	case "":
	case "1", "on", "true":
		b.TLS = true
	default:
		return &sysconfig.ValidationError{Fields: map[string]string{"MQTT_URL": "TLS must be on or off"}}
	}
	if p := strings.TrimSpace(extra["mqtt.port"]); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return &sysconfig.ValidationError{Fields: map[string]string{"MQTT_URL": "port must be 1-65535"}}
		}
		b.Port = n
	}
	u, err := config.JoinMQTTURL(b)
	if err != nil {
		return &sysconfig.ValidationError{Fields: map[string]string{"MQTT_URL": err.Error()}}
	}
	if cur, err := config.SplitMQTTURL(current); err == nil && current != "" {
		if now, _ := config.SplitMQTTURL(u); now == cur {
			u = current
		}
	}
	values["MQTT_URL"] = u
	for _, k := range mqttPartKeys {
		delete(extra, k)
	}
	return nil
}

// keepSourceOrder merges the ticked firmware sources with the stored list. The order matters (the
// first source is the primary one), but the checkboxes are drawn in the order of the known sources:
// the same set keeps the stored value untouched (no spurious change, restart notice or audit entry),
// a changed set keeps the stored order for the sources still ticked and appends the new ones.
func keepSourceOrder(posted, current string) string {
	split := func(s string) []string {
		var out []string
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	ticked, stored := split(posted), split(current)
	if len(ticked) == len(stored) && !slices.ContainsFunc(ticked, func(t string) bool { return !slices.Contains(stored, t) }) {
		return current
	}
	var out []string
	for _, c := range stored {
		if slices.Contains(ticked, c) {
			out = append(out, c)
		}
	}
	for _, t := range ticked {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

// storedValue is the current value of a setting from the settings service.
func (h *handler) storedValue(key string) string {
	for _, f := range h.d.SysConfig.State() {
		if f.Key == key {
			return f.Value
		}
	}
	return ""
}

// aclHiddenValue is the value of MQTT_ACL_WARNING_HIDDEN for a save of the MQTT tab (#880, #962): the checkbox binds
// the hidden warning to the broker in use, and only when this very save leaves host, port and user as they are. A save
// that changes one of them stores nothing: the warning returns, and it does not go away by itself if the old broker is
// entered again later.
func (h *handler) aclHiddenValue(ticked bool, values map[string]string) string {
	if !ticked || h.d.SysConfig == nil {
		return ""
	}
	cur := h.mqttSettings()
	next := cur
	if u, ok := values["MQTT_URL"]; ok {
		next.MQTTURL = u
	}
	if u, ok := values["MQTT_USER"]; ok {
		next.MQTTUser = u
	}
	if aclBinding(next) != aclBinding(cur) {
		return ""
	}
	return aclBinding(cur)
}

// storedMQTTURL is the current MQTT_URL from the settings service.
func (h *handler) storedMQTTURL() string {
	for _, f := range h.d.SysConfig.State() {
		if f.Key == "MQTT_URL" {
			return f.Value
		}
	}
	return ""
}

// sysTabLinks are the tabs of the page as links (?tab=), the shown one current.
func sysTabLinks(p sysPage) []ui.Tab {
	out := make([]ui.Tab, 0, len(p.Tabs))
	for _, t := range p.Tabs {
		if !p.listed(t) {
			continue
		}
		out = append(out, ui.Tab{Label: t.Label, Href: p.Base + sysTabPath(t.Slug), Current: t.Slug == p.Active, Badge: len(t.refused())})
	}
	return out
}

// sysLevels are the log levels in the prototype's order and wording (Error, Warn, Info, Debug).
var sysLevels = []string{"error", "warn", "info", "debug"}

func sysLevelOptions(cur string) []ui.Option {
	out := make([]ui.Option, 0, len(sysLevels))
	for _, l := range sysLevels {
		out = append(out, ui.Option{Value: l, Label: strings.ToUpper(l[:1]) + l[1:], Checked: l == cur})
	}
	return out
}

// sysAuthOptions are the sign-in methods as the prototype's radio cards.
func sysAuthOptions(cur string) []ui.Option {
	return []ui.Option{
		{Value: "local", Label: "Local accounts", Text: "Usernames and passwords stored in TasmoFleet.", Checked: cur == "local"},
		{Value: "oidc", Label: "Single sign-on (OpenID Connect)", Text: "Authentik, Keycloak, Authelia and similar. Accounts are created on first sign-in.", Checked: cur == "oidc"},
	}
}

// sysAuthModeWords names a sign-in mode the way the page shows a mode that the environment fixes: in words, not as
// the value of the variable. "header" is not a choice of the radio cards (only the environment can set it), so
// the choices above do not name it. An unknown value is shown as it is.
func sysAuthModeWords(mode string) string {
	switch mode {
	case "header":
		return "Sign-in is handled by your proxy (header)"
	case "local":
		return "Local accounts"
	case "oidc":
		return "Single sign-on"
	}
	return mode
}

// sysMaxDays is the most days a time.Duration holds as hours (about 292 years).
const sysMaxDays = uint64(math.MaxInt64 / int64(24*time.Hour))

// sysDaysPosted is what a days field posts as a duration: a whole number of days becomes that many hours, which is
// the form config parses and stores ("365" is "8760h"), so the environment format and the stored value stay as they
// were and config stays the only validator. Anything else (a value with a unit, a fraction, text) is posted as it was
// typed and judged by config as before. So is a count of days whose hours no time.Duration holds (sysMaxDays): turned
// into hours it would be refused with a number the person never typed, and the field would come back showing it.
func sysDaysPosted(v string) string {
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil || n > sysMaxDays {
		return v
	}
	return strconv.FormatUint(n*24, 10) + "h"
}

// sysStored is the stored value of a setting in the form its control posts it, the baseline the save bar compares
// the control with (data-sys-stored, #1358); false when there is nothing to compare: a secret (never rendered back,
// a blank field is unchanged) and a setting the environment fixes (no control). The page draws the typed value after a
// refused save, so the script cannot take its baseline from the controls. One case per control kind, in the order
// sysInput picks it, and each reads the stored value through the option builders and checks the control itself draws
// from (the row with the stored value as its posted one), so the two cannot disagree: a field that read as changed on a
// fresh page would be a drift between this and sysInput, and the fresh-page test in settings-page.spec.ts walks every
// page for it. sysform.js reads the same forms back (fieldValue).
func sysStored(row sysRow) (string, bool) {
	if row.Locked || row.Secret {
		return "", false
	}
	st := row
	st.Posted = row.Value
	switch {
	case row.Bool:
		return strconv.FormatBool(st.Posted == "true"), true
	case row.Key == "LOG_LEVEL":
		return sysCheckedOption(sysLevelOptions(st.Posted)), true
	case row.Key == "AUTH_MODE":
		return sysCheckedOption(sysAuthOptions(st.Posted)), true
	case sysSegmentedEnum(row.Key):
		return sysCheckedOption(sysEnumOptions(st)), true
	case row.Key == "BACKUP_DAYS", row.Key == "SNAPSHOT_DAYS", len(row.Choices) > 0:
		// the ticked choices, in the order the boxes are drawn; a stored value that is no choice ticks nothing
		var ticked []string
		for _, c := range row.Choices {
			if slices.Contains(sysChecked(st), c) {
				ticked = append(ticked, c)
			}
		}
		return strings.Join(ticked, ","), true
	case len(row.Enum) > 0:
		// a select shows its first option while none is selected
		if slices.Contains(row.Enum, st.Posted) {
			return st.Posted, true
		}
		return row.Enum[0], true
	}
	return sysShown(row.Key, st.Posted), true
}

// sysCheckedOption is the value of the option that is checked, "" when none is (a group with nothing chosen posts nothing).
func sysCheckedOption(opts []ui.Option) string {
	for _, o := range opts {
		if o.Checked {
			return o.Value
		}
	}
	return ""
}

// sysStoredTLS is the stored broker's TLS switch as sysform.js reads the control: "1" when on, else "0".
func sysStoredTLS(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// sysDaysSentences words a days field that holds no duration at all in days: config says what a duration looks like
// ("Enter a duration such as 720h"), which is not what a person typed into a field that takes whole days (#1357).
// It works on a copy, before the page builds the field messages, the summary and the tab badge from it, so the three
// say the same. A value that is a duration keeps config's range text ("must be at least 24h (1 day)").
func sysDaysSentences(fields, posted map[string]string) map[string]string {
	out := make(map[string]string, len(fields))
	for k, msg := range fields {
		if v, ok := posted[k]; ok && sysFieldCopy(k).Days {
			if _, err := time.ParseDuration(v); err != nil {
				msg = "Enter a whole number of days, such as 30."
			}
		}
		out[k] = msg
	}
	return out
}

// sysDaysOf is the number of days of a stored duration when it is a whole number of them ("8760h" is "365"). A
// value that is not (36h, 90m) is not rounded: the field shows it as stored.
func sysDaysOf(v string) (string, bool) {
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d%(24*time.Hour) != 0 {
		return "", false
	}
	return strconv.FormatInt(int64(d/(24*time.Hour)), 10), true
}

// sysShown is a setting's value as its field shows it: whole days for a days field, else as stored.
func sysShown(key, v string) string {
	if sysFieldCopy(key).Days {
		if n, ok := sysDaysOf(v); ok {
			return n
		}
	}
	return v
}

// sysUnit is the unit drawn behind a field's input. A days field that shows a value in another form (36h) has
// none, so the page never says "36h days".
func sysUnit(row sysRow, shown string) string {
	c := sysFieldCopy(row.Key)
	if c.Days && row.Err == "" && !isDigits(shown) {
		return ""
	}
	return c.Unit
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// sysValueText is a value as a read-only line says it: "365 days" for a days field, else as stored.
func sysValueText(key, v string) string {
	shown := sysShown(key, v)
	if isDigits(shown) && sysFieldCopy(key).Days {
		if shown == "1" {
			return "1 day"
		}
		return shown + " days"
	}
	return shown
}

// sysDescribe points a control at its message: the error (and aria-invalid) when the server
// rejected it, else the help line.
func sysDescribe(row sysRow) templ.Attributes {
	if row.Err != "" {
		return templ.Attributes{"aria-invalid": "true", "aria-describedby": ui.SettingErrID(row.Key), "autofocus": row.Focus}
	}
	if sysFieldCopy(row.Key).Help != "" {
		return templ.Attributes{"aria-describedby": ui.SettingHelpID(row.Key)}
	}
	return templ.Attributes{}
}

// sysUnitID is the id of the unit drawn behind a number field ("days", "% full").
func sysUnitID(key string) string { return "unit-" + key }

// sysDescribeUnit is sysDescribe for an input with a unit behind it. The labels read as sentence fragments ("Warn
// when device settings are ... % full"), so the unit comes first in the description: a screen reader says
// "90, % full, Between 50 and 100" and the label makes sense (WCAG 1.3.1).
func sysDescribeUnit(row sysRow) templ.Attributes {
	a := sysDescribe(row)
	ids := sysUnitID(row.Key)
	if d, ok := a["aria-describedby"].(string); ok {
		ids += " " + d
	}
	a["aria-describedby"] = ids
	return a
}

// sysDependsAttrs makes an element follow a switch of the settings form (sysform.js marks it is-off, which fades
// its controls, and makes it inert while the switch is off); no attribute for an empty rule.
func sysDependsAttrs(rule string) templ.Attributes {
	if rule == "" {
		return templ.Attributes{}
	}
	return templ.Attributes{"data-depends": rule}
}

// sysFieldDataGroup is sysFieldData for controls that are a group (segments, radio cards, boxes):
// the label is not tied to one input.
func sysFieldDataGroup(row sysRow) ui.SettingFieldData {
	d := sysFieldData(row)
	d.Group = row.Key == "LOG_LEVEL" || row.Key == "AUTH_MODE" || len(row.Choices) > 0 || sysSegmentedEnum(row.Key)
	if row.Key == "AUTH_MODE" {
		// The radio cards carry their own (hidden) legend and the card's header the confirm badge. The label row
		// (sysCopies) says what the choice is about, "Needs restart" on the right, as on every other field (#1375).
		// No reset.
		d.CanReset, d.Cards = false, true
		// The mode in use, in words, as the locked field shows it: the cards alone only show what is chosen, and
		// what is chosen follows the click and the refused save. Running is what the process was built with, so
		// the line stays true between a save and the restart that applies it.
		d.Help = "In use now: " + sysAuthModeWords(row.Running) + "."
		if row.Direct {
			d.Help = sysDirectPortHelp + " " + d.Help
		}
	}
	return d
}

// sysSwitchData is sysFieldData for an on/off setting: the switch sits left of the label.
func sysSwitchData(row sysRow) ui.SettingFieldData {
	d := sysFieldData(row)
	d.Switch, d.Warn = true, row.Key == "FIRMWARE_ALLOW_SINGLE_SOURCE"
	return d
}

// sysSecretHint is the placeholder of a write-only field: whether a value is stored.
func sysSecretHint(row sysRow) string {
	if row.HasValue {
		return "unchanged (a value is stored)"
	}
	return "not set"
}

func sysPlaceholder(row sysRow) string {
	if row.Key == "DEVICE_NETWORKS" {
		return "192.168.1.0/24"
	}
	return ""
}

// sysEnvName is the name of a setting as the container environment reads it. Only TASMOFLEET_ names
// count there; the short name is valid only inside the env file, so a hint never prints it (#719).
func sysEnvName(key string) string { return config.Prefix + key }

// sysRowSource says where a read-only setting's value comes from: the default, or the container configuration.
func sysRowSource(r sysconfig.Row) string {
	if r.Default {
		return "Default"
	}
	return "Container"
}

// sysEnvNames is sysEnvName for a list.
func sysEnvNames(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = sysEnvName(k)
	}
	return out
}

// sysLockedHelp is the help of a setting the container configuration fixes. It names no variable: that is in the table
// of container settings on Advanced (sysLockedRows). A setting locked only by its partner (the issuer and the client
// secret lock together) is set by nothing outside the app, so "Set outside the app." would be untrue: the line says what
// to do instead, in the same words for either partner. The variables are in the info popover (LockNote).
func sysLockedHelp(row sysRow) string {
	switch {
	case row.LockNote == "":
		return "Set outside the app."
	case row.Key == "OIDC_ISSUER":
		return "The client secret is set outside the app, so the sign-in provider address must be set there too. Until then single sign-on is off."
	default:
		return "The sign-in provider address is set outside the app, so the client secret must be set there too. Until then single sign-on is off."
	}
}

// sysLockedInfo is the text behind the info button of a locked setting: its own, and the reason a lock the environment
// did not set directly holds (the issuer and the client secret lock together), which names the variable to add.
func sysLockedInfo(row sysRow) string {
	info := sysFieldCopy(row.Key).Info
	if row.LockNote != "" {
		return strings.TrimSpace(info + " " + row.LockNote)
	}
	return info
}

// sysLockedRows are the settings the environment fixes, as rows of the table of container settings: a variable the
// operator set is there, with its value as the Settings page shows it (a secret as stars, a URL without credentials,
// both from State), so the field that says "Set outside the app." leaves no question about where to change it. The
// rows follow State on every render: a variable removed from the environment is a row less at the next start. A lock only
// the partner holds (LockNote) is no row: nothing in the container sets that variable.
func sysLockedRows(states []sysconfig.FieldState) []sysconfig.Row {
	var out []sysconfig.Row
	for _, st := range states {
		if !st.Locked || st.LockNote != "" { // a lock only the partner holds sets nothing in the container
			continue
		}
		v := st.Value
		if st.Secret && st.HasValue {
			v = "***"
		}
		if st.Verbatim && v != "" {
			v = sysCAWords(v) // the number of certificates, not the text
		}
		out = append(out, sysconfig.Row{Key: st.Key, Value: v, Secret: st.Secret})
	}
	return out
}

// sysViewOnlyText is a setting as a read-only row says it (#443): its saved value, "Not set" when empty, and for a
// secret only whether a value is stored, never the value. mono is whether the text is a value rather than a word.
func sysViewOnlyText(row sysRow) (text string, mono bool) {
	switch {
	case row.Secret:
		if row.HasValue {
			return sysSecretStored, false
		}
		return sysNotSet, false
	case row.Value == "":
		return sysNotSet, false
	case row.Key == "AUTH_MODE":
		return sysAuthModeWords(row.Value), false
	}
	return sysValueText(row.Key, row.Value), row.Key != "OIDC_DISPLAY_NAME" // the button's name is a name, not a value to compare character by character (mockup #443)
}

// sysViewOnlyData is the frame of a read-only row: the label, the info and the help of the setting, and none of what
// belongs to a control (the restart badge, the reset, the stored value the save bar compares with).
func sysViewOnlyData(row sysRow) ui.SettingFieldData {
	d := sysFieldData(row)
	d.Restart, d.Pending, d.CanReset, d.Err, d.Notice, d.Stored, d.HasStored = false, false, false, "", "", "", false
	d.Group = true // no control: the label is no <label for>
	if row.Direct {
		d.Help = sysDirectPortHelp
	}
	return d
}

// sysSetWord says whether a secret from the environment has a value, never the value.
func sysSetWord(set bool) string {
	if set {
		return "a value is set"
	}
	return "not set"
}

// sysNotice is the message of a stored secret that must be entered again, shown under the field.
func sysNotice(row sysRow) string {
	if row.NeedsReentry {
		return row.Skipped
	}
	return ""
}

// sysCanReset says whether "Reset to default" is offered: a stored value that differs from the
// default (a secret that is stored always does). A stored value equal to the default has nothing to reset.
//
// The days of a schedule offer none: their default is no day, which unticking the chips already does.
func sysCanReset(row sysRow) bool {
	if row.Key == "BACKUP_DAYS" || row.Key == "SNAPSHOT_DAYS" {
		return false
	}
	return row.Source == "stored" && (row.Secret || row.Value != sysDefault(row))
}

// sysDefault is what a ticked "Reset to default" stores, which form.js shows in the field at once. It is
// written the way the page writes a value (TELEPERIOD's default 300s reads 5m), so the field shows after
// the click what it shows after Save.
func sysDefault(row sysRow) string {
	def := config.DefaultValue(row.Key)
	var c config.Config
	if config.Set(&c, row.Key, def) != nil {
		return def
	}
	if v, err := config.Format(c, row.Key); err == nil {
		return v
	}
	return def
}

// sysTabOptionLabel is the tab's name in the phone section picker, with the number of refused settings it holds (the
// tab bar shows it as a badge).
func sysTabOptionLabel(t sysTab) string {
	if n := len(t.refused()); n > 0 {
		return t.Label + " (" + strconv.Itoa(n) + ")"
	}
	return t.Label
}
