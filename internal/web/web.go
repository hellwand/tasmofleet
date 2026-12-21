// Package web is the server-rendered UI: templ pages enhanced with
// vendored HTMX (static/htmx-*.js, no JS build) and an SSE stream
// (/events) for live health and OTA progress. All links are built from
// httpx.BasePath so the UI works under a prefix and behind Home Assistant
// ingress. Templates and static files are embedded.
//
// Handlers depend on service interfaces only (inventory.Service,
// health.Tracker, backup.Service, ...), so each page can be tested with
// fakes via httptest. Roles: every page needs at least the operator role;
// inventory edits, the audit log and backup downloads need admin.
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/audit"
	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/events"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/health"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/snapshot"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/templates"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

//go:embed static
var Assets embed.FS

// OTA is the subset of *ota.Engine the UI uses.
type OTA interface {
	Preview(ctx context.Context, reqs []ota.Request) ([]ota.PreviewItem, error)
	Submit(ctx context.Context, actor string, reqs []ota.Request) (model.BatchID, error)
	Cancel(ctx context.Context, actor string, id model.JobID) error
	CancelBatch(ctx context.Context, actor string, id model.BatchID) error
	// SubmitRetry creates a new batch (transaction) for the failed or
	// cancelled devices of a batch (devices empty = all of them), linked to it
	// (store.Batch.RetryOf), re-planned from the devices' current state. It
	// returns ota.ErrBatchRunning while the batch still has running jobs,
	// ota.ErrNothingToRetry when nothing is left, *ota.RefusedError with
	// per-device reasons, store.ErrNotFound for an unknown batch; devices that
	// need nothing now are in RetryResult.Skipped.
	SubmitRetry(ctx context.Context, actor string, batch model.BatchID, devices []model.DeviceID) (ota.RetryResult, error)
}

// Prober talks to a device to learn its identity. It lives in package app
// (it needs the device client and fwselect); the UI only asks.
type Prober interface {
	// Describe probes d (address, port, credentials) and returns it with MAC,
	// topic, default name, MQTT capability and identity filled in. Nothing is stored.
	Describe(ctx context.Context, d model.Device) (model.Device, error)
	// Refresh probes the stored device and stores what it reports. actor is the admin who asked
	// ("" for automatic refreshes); only an admin's refresh binds the MAC of a device stored
	// without one. A device that reports another MAC is refused with an error that has a
	// Refusal() string method (app.RefreshRefusedError). An error with a Notice() string method
	// (app.TopicKeptError) means the refresh succeeded but one thing needs the admin's attention.
	Refresh(ctx context.Context, id model.DeviceID, actor string) error
}

// HealthHistory lists stored health transitions (store.HealthStore).
type HealthHistory interface {
	ListHealthEvents(ctx context.Context, id model.DeviceID, limit int) ([]store.HealthEvent, error)
}

// AuditLister reads the audit log (store.AuditStore).
type AuditLister interface {
	ListAudit(ctx context.Context, f store.AuditFilter) ([]model.AuditEvent, error)
}

// JobLister reads OTA jobs (store.JobStore). Optional.
type JobLister interface {
	ListJobs(ctx context.Context, f store.JobFilter) ([]model.Job, error)
	JobEvents(ctx context.Context, id model.JobID) ([]model.JobEvent, error)
	GetJob(ctx context.Context, id model.JobID) (model.Job, error)
}

// ArtifactLister lists the cached firmware files (store.ArtifactStore).
type ArtifactLister interface {
	ListArtifacts(ctx context.Context) ([]model.Artifact, error)
}

// Locations manages the locations devices are in (#1341); *inventory.Manager implements it. The writes take the
// acting principal for the audit; a device's location itself is written through Inventory (Device.LocationID).
type Locations interface {
	ListLocations(ctx context.Context) ([]model.Location, error)
	GetLocation(ctx context.Context, id model.LocationID) (model.Location, error)
	CreateLocation(ctx context.Context, actor, name string) (model.LocationID, error)
	UpdateLocation(ctx context.Context, actor string, id model.LocationID, name string, expect model.LocationExpect) error
	DeleteLocation(ctx context.Context, actor string, id model.LocationID) error
}

// Guard protects routes; *auth.Service implements both methods.
type Guard interface {
	Require(min model.Role) func(http.Handler) http.Handler
	CSRFToken(r *http.Request) string
}

// Deps bundles the services the UI needs. Filled by package app.
type Deps struct {
	Guard     Guard
	Inventory inventory.Service
	// Locations is the list of locations (#1341). The Locations page (/devices/locations) uses it; package app always sets it.
	Locations Locations
	// FleetStatus rolls the devices of each location up for the dashboard (#1343); nil draws no location tiles.
	FleetStatus FleetStatus
	Health      health.Tracker
	// ProbeHTTP, if set, asks for one HTTP check of a device when its page is opened (health.Service.ProbeHTTP);
	// it is rate-limited there and never blocks.
	ProbeHTTP   func(model.DeviceID)
	Backups     backup.Service
	Prober      Prober
	DeviceNames DeviceNames // optional: "Keep" on the device-name notice (#125)
	BuildMemory BuildMemory // optional: the update preview preselects the chip build chosen last time (#186)
	// BuildLinks is optional: the build profile each device runs (#897). The device page names it, and the update page
	// lists the newest build of a selected device's profile first. Without it neither happens.
	BuildLinks BuildLinks
	// MQTTOnly, if set, says tasmofleet reaches the device over MQTT only (HTTP is not known to work). A console or
	// bulk command that can cut such a device off then names that consequence on its confirmation.
	MQTTOnly func(ctx context.Context, ids ...model.DeviceID) bool
	// KnownMQTTOnly, if set, says HTTP is known to fail for the device and MQTT reaches it. The bulk preview and Make
	// compliant's plan refuse a change that can cut such a device off up front; for any other device the router
	// decides at the send (it asks HTTP right before the change and refuses it, unconfirmed, where HTTP is silent).
	KnownMQTTOnly func(ctx context.Context, ids ...model.DeviceID) bool
	// TypedRoutes, if set, returns the transport the router sends cmd over now to each of ids when a person typed it
	// (transport.Router.TypedRoute, the send's own decision), and whether TasmoFleet's broker URL uses TLS. The
	// confirmation of a command whose arguments the audit hides (transport.ConfirmsRoute) names that transport, and
	// the send carries it (transport.WithRoute, #826). Nil: HTTP for every device (a router without MQTT).
	TypedRoutes func(ctx context.Context, cmd string, ids ...model.DeviceID) (routes map[model.DeviceID]transport.Path, brokerTLS bool)
	// Templates serves the "GPIO templates" page, the Templates tab of Devices (#327, #1457); nil hides the tab.
	Templates     templates.Service
	FWReach       FWReachForgetter // optional: "Forget" on what the device reaches (D11)
	MQTTPasswords MQTTPasswords    // optional: the MQTT password section of the device edit form (#257)
	// PasswordTest is optional: the password test behind the device page's Test button (#609). PasswordFleet is
	// optional too: the card of the devices' passwords on System, MQTT lists the devices without one and sets the
	// broker password for several. Without them the page has no Test button and the card shows the switch only.
	PasswordTest  PasswordTester
	PasswordFleet MQTTPasswordFleet
	History       HealthHistory
	// Stability is optional: the restarts and Wi-Fi samples behind the Stability card, the list badge and
	// the dashboard reasons (#325). Nil shows none of them.
	Stability store.StabilityStore
	Audit     AuditLister
	Recorder  audit.Recorder
	Jobs      JobLister        // optional
	Batches   store.BatchStore // optional: batch info and retries of a batch
	OTA       OTA              // optional: the transaction engine; it runs backups and commands without a firmware cache too
	DeviceCmd DeviceCmd        // optional: power toggle and console
	Firmware  firmware.Cache   // optional: nil without FIRMWARE_BASE_URL; updates need it and OTA
	Builder   Builder          // optional: the firmware builder (#895); its pages answer "switched off" while BUILDER_URL is empty
	Import    ImportService    // optional: TasmoAdmin web import
	Discovery Discovery        // optional
	Artifacts ArtifactLister
	Hub       *events.Hub
	Clock     clock.Clock

	// FirmwareChecked is optional: it runs after a successful "Check for new releases now" (#1585), where the background
	// refresh runs the builder's follow-releases check. It must return at once (the app starts the check in its own
	// goroutine): the answer to the click never waits for the builder.
	FirmwareChecked func()

	// Transport is optional: the facts the device page and the device list read to show how a
	// device is reached and which actions are available (#261). Nil hides the card and leaves
	// every action to the general reason.
	Transport    transport.FactsSource
	Pages        *Pages           // optional: the account pages of package auth join the app shell
	Settings     SettingsService  // optional (M2-2): per-device settings editor
	Policy       PolicyService    // optional (M2-2): nil hides the policy view
	PolicyFix    PolicyFix        // optional: "Make compliant" on the policy page
	CommandBatch PolicyFix        // optional: "Send command" to several devices (admin)
	BackupBatch  BackupBatch      // optional: "Back up" several devices (admin)
	Restore      RestoreService   // optional: nil without backups (M2-5)
	SysConfig    SysConfigService // optional: system settings page
	Snapshots    SnapshotService  // optional: the System -> Snapshots page (needs SysConfig)
	// SnapshotMissed is when a scheduled snapshot was last skipped because TasmoFleet was down at its time
	// (zero: never); optional, without it the page cannot say so.
	SnapshotMissed func(ctx context.Context) (time.Time, error)
	Notify         NotifyService      // optional: status lines and test buttons of the Notifications tab (needs SysConfig)
	Push           PushService        // optional: Web Push key, subscribe and unsubscribe (#610)
	PolicyRules    PolicyRulesService // the policy rules; required whenever Policy is set

	// SnapshotNow takes a snapshot on request ("Create snapshot now", #921): the scheduled snapshot's copy,
	// name and retention, without a record of a scheduled run. Optional: without it the button is absent.
	SnapshotNow func(ctx context.Context) (snapshot.RunResult, error)

	// PolicyCheck is optional: the on-demand live check (Run now, Check now).
	PolicyCheck PolicyCheck
	// PolicyLivePause is optional: Pause / Resume of the automatic policy live check.
	PolicyLivePause PolicyLivePause
	Setup           SetupService         // optional: first-run setup
	Prefs           store.PrefsStore     // optional: per-user table columns and page size
	Principals      store.PrincipalStore // optional: display names of signed-in users
	// DefaultDevicePassword returns the fleet default device password (N20,
	// settings page); nil or "" means none. Adding a device and accepting a
	// discovery proposal use it when the form asks for it (use_default_password=1).
	DefaultDevicePassword func() string
	Database              DBInfoer // optional: About's database row (N13)
	// StaleAfter is the configured silence after which a device is stale (tooltip text only); nil = the default.
	StaleAfter func() time.Duration
	// SimpleMode says whether the views are in Simple mode (#1051): they leave out Policy, GPIO templates, Locations, the
	// firmware Builder, TasmoFleet backup, Audit log and what belongs to them. Optional: nil is Full, the only mode until the setting exists. It only hides;
	// no permission, check or guard may read it (see simpleMode).
	SimpleMode func() bool
	// CRWarnPercent is the share of the settings text area (StatusFWR CR) above which the Identity
	// card warns (system setting CR_WARN_PERCENT); nil = 90. The Make compliant preview does not
	// use it: it warns when the plan's text values no longer fit.
	CRWarnPercent func() int

	// FirmwareSource names where releases come from ("GitHub releases (arendst/Tasmota)"),
	// FirmwareFeed its short name ("GitHub"); the firmware page's subtitle and status line.
	FirmwareSource, FirmwareFeed string

	// NoteLinkHosts lists the hosts links in firmware release notes may point
	// to ("*.example.org" for subdomains); nil = firmware.DefaultNoteLinkHosts.
	NoteLinkHosts []string

	// SSERecheck is how often an open event stream re-validates its session
	// (default 20 s, also the heartbeat). MaxStreamsPerUser caps concurrent
	// streams per principal (default 8); MaxStreams caps all (default 200).
	SSERecheck        time.Duration
	MaxStreamsPerUser int
	MaxStreams        int

	// BackupCooldown is the minimum time between two manual backups of one
	// device (default 1 minute), so repeated clicks cannot evict restore points.
	BackupCooldown time.Duration

	Version        string
	DecoderVersion string
	// DecoderOwn: the decoder in use is the person's own file in the data folder, not the built-in one (#1777).
	// DecoderProblem says why that file is not in use, or that the built-in one is newer.
	DecoderOwn     bool
	DecoderProblem string
	MQTT           func() string // "connected", "disconnected" or "disabled"
	// MQTTConnectError is why the live MQTT client could not connect, for the Broker card of the settings page (#856): the
	// classified reason of its latest failed attempt (mqttbus.ErrCertUntrusted, mqttbus.ErrCertName, ...), nil while
	// connected or when MQTT is off. nil func: the card shows no cause.
	MQTTConnectError func() error
	// MQTTStatus is the broker connection for the status bar; nil shows nothing about it.
	MQTTStatus func() BrokerInfo
	// ScheduledBackup is the scheduled backup run for the status bar; nil shows nothing about it.
	ScheduledBackup func() BackupRunInfo
	// BackupFleet serves the Devices, Backups page (#409); nil hides what needs it.
	BackupFleet BackupFleet
	// FirmwareVariant, if set, is the firmware variant the device runs now: the stored Identity.Variant, or what the live
	// evidence the app keeps in memory says when that is newer (an INFO1 from the safeboot image, the health poll that
	// finds minimal firmware; app/fwstate.go). The stored variant alone is no good for a device already in the inventory:
	// an identity read from limited firmware is never stored (#558). The device page uses it to say that a device runs
	// safeboot or minimal firmware and to grey out what cannot work there (#1328). The result is a hint for what the
	// page shows and refuses; it is never put back into the device, so nothing that selects firmware reads it. Nil: the
	// stored variant.
	FirmwareVariant func(model.Device) string
	// RefreshFailure, if set, says why the last background refresh of a device's data failed and when the next try is due
	// (#818); false once a refresh worked, or when none failed. The Settings tab shows it beside the age of the values.
	RefreshFailure func(model.DeviceID) (RefreshFailure, bool)
	// MQTTBroker compares a device's configured broker with ours; nil when
	// tasmofleet has no broker.
	MQTTBroker interface {
		Same(host string, port int) bool
		// SameAsURL is Same without the aliases heard on our broker (#597): the Identity card's "Differs from broker
		// host" flag (#1330) compares with the configured broker host alone.
		SameAsURL(host string, port int) bool
	}
}

type handler struct {
	sseMu      sync.Mutex
	sseUsers   map[string]int
	fw         firmwareState // firmware page: prefetcher
	sseTotal   int
	backupMu   sync.Mutex
	plans      importPlans
	reports    importReports
	cmds       pendingCmds
	lastBackup map[model.DeviceID]time.Time
	d          Deps
	started    time.Time // About: uptime
	pr         *principalDir
	// log drops a WARN to debug when its "err" attribute (the record's own, not one added with With) is a
	// context.Canceled from the request's own context: the browser left, see cancelQuiet (#1498). Log with the
	// request's context (WarnContext) and name the error attribute "err" for the rule to see it.
	log *slog.Logger
}

// Handler returns the UI router (without the auth routes and the global
// middleware, which package app adds).
func Handler(d Deps) (http.Handler, error) {
	if d.Policy != nil && d.PolicyRules == nil {
		return nil, errors.New("web: Policy needs PolicyRules (the policy pages list the saved rules)")
	}
	if d.Clock == nil {
		d.Clock = clock.Real{}
	}
	if d.MQTT == nil {
		d.MQTT = func() string { return "disabled" }
	}
	pr := newPrincipalDir(d.Principals)
	if d.SSERecheck == 0 {
		d.SSERecheck = 20 * time.Second
	}
	if d.MaxStreamsPerUser == 0 {
		d.MaxStreamsPerUser = 8
	}
	if d.MaxStreams == 0 {
		d.MaxStreams = 200
	}
	if d.BackupCooldown == 0 {
		d.BackupCooldown = time.Minute
	}
	h := &handler{d: d, pr: pr, started: d.Clock.Now(), log: slog.New(cancelQuiet{slog.Default().Handler()}), lastBackup: map[model.DeviceID]time.Time{}, sseUsers: map[string]int{}}
	if d.Pages != nil {
		d.Pages.h = h
	}
	static, err := fs.Sub(Assets, "static")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))
	mux.HandleFunc("GET /favicon.ico", serveFavicon)
	if d.Push != nil {
		// The service worker of Web Push (#611) at the base path, not under /static/: its scope is then the
		// whole app, start_url of the installed app included. Same file, same caching (revalidated with the
		// ETag, never immutable: the browser must see a new worker at once).
		mux.Handle("GET /sw.js", cacheStatic(http.FileServerFS(static)))
	}
	if d.Guard == nil {
		return mux, nil
	}
	op := d.Guard.Require(model.RoleOperator)
	adm := d.Guard.Require(model.RoleAdmin)
	route := func(pattern string, guard func(http.Handler) http.Handler, f http.HandlerFunc) {
		mux.Handle(pattern, guard(h.recordPrincipal(f)))
	}
	route("GET /{$}", op, h.dashboard)
	route("GET /devices", op, h.devices)
	route("GET /devices/table", op, h.deviceTable)
	route("GET /devices/new", adm, h.deviceNewForm)
	route("POST /devices/new", adm, h.deviceCreate)
	route("GET /devices/{id}", op, h.deviceDetail)
	route("GET /devices/{id}/history", op, h.stateHistory)
	route("GET /devices/{id}/live", op, h.deviceLive)
	route("GET /devices/{id}/edit", adm, h.deviceEditForm)
	route("POST /devices/{id}", adm, h.deviceUpdate)
	route("POST /devices/{id}/delete", adm, h.deviceDelete)
	h.registerDeviceConfirm(route, adm)
	route("POST /devices/{id}/probe", op, h.deviceProbe)
	route("POST /devices/{id}/name/adopt", adm, h.deviceNameAdopt)
	if d.DeviceNames != nil {
		route("POST /devices/{id}/name/keep", adm, h.deviceNameKeep)
	}
	if d.FWReach != nil {
		route("POST /devices/{id}/fwreach/forget", adm, h.fwReachForget)
	}
	route("POST /devices/{id}/backup", op, h.deviceBackup)
	h.registerPasswordTest(route, op)
	route("GET /backups/{id}", adm, h.backupDownload)
	route("GET /audit", adm, h.auditLog)
	h.registerBackupDiff(route, op)
	h.registerBackupAdmin(route, adm)
	h.registerLocations(route, adm)
	h.registerBackupKeep(route, op, adm)
	if d.Restore != nil {
		h.registerRestore(route, adm)
		h.registerReplace(route, adm)
	}
	if d.OTA != nil {
		route("GET /transactions", op, h.transactionsPage)
		route("GET /transactions/{batch}", op, h.batchPage)
		route("GET /transactions/{batch}/live", op, h.batchLive)
		route("GET /transactions/{batch}/cancel", op, h.batchCancelConfirm)
		route("POST /transactions/{batch}/cancel", op, h.batchCancel)
		route("GET /transactions/{batch}/retry", op, h.batchRetryForm)
		route("POST /transactions/{batch}/retry", op, h.batchRetry)
		route("GET /jobs/{id}/cancel", op, h.jobCancelConfirm)
		route("POST /jobs/{id}/cancel", op, h.jobCancel)
	}
	if d.updatesOn() { // starting an update needs a firmware file; without one the pages explain (registerUnavailable)
		route("GET /updates/new", op, h.updateForm)
		route("POST /updates/new", op, h.updateForm) // the device list's bulk bar: the selection as a form post
		route("POST /updates/preview", op, h.updatePreview)
		route("POST /updates", op, h.updateSubmit)
	}
	if d.Firmware != nil {
		route("GET /firmware", op, h.firmwarePage)
		route("GET /firmware/releases/{version}", op, h.firmwareRelease)
		route("POST /firmware/refresh", adm, h.firmwareRefresh)
		route("POST /firmware/fetch", adm, h.firmwareFetch)
		h.registerFirmwareManage(route, adm)
		h.registerFirmwareCustom(route, adm)
	}
	if d.Builder != nil {
		h.registerBuilder(route, adm)
	}
	if d.Prefs != nil {
		route("POST /prefs/{key}", op, h.savePref)
	}
	h.registerSettings(route, adm)
	h.registerSysConfig(route, adm)
	h.registerPush(route, adm)
	h.registerFleetBackups(route, op, adm)
	h.registerSetup(route, adm)
	h.registerPolicy(route, op)
	h.registerPolicyDev(route, op)
	h.registerPolicyLivePause(route, adm)
	h.registerPolicyFix(route, adm)
	h.registerGPIOTemplates(route, op, adm)
	h.registerBulkCommand(route, adm)
	h.registerBulkAction(route, adm)
	h.registerPolicyRules(route, op, adm)
	if d.Import != nil {
		h.registerImport(route, adm)
	}
	h.registerDiscovery(route, op, adm)
	route("GET /about", adm, h.about)
	route("GET /whats-new", op, h.whatsNew) // every signed-in user (N5)
	route("GET /nav", op, h.navPage)
	route("GET /styleguide", op, h.styleguide) // sample data only: every signed-in user (D17)
	route("GET /events", op, h.events)
	route("GET /statusbar", op, h.statusBarFragment)
	h.registerDeviceCmd(route, op)
	h.registerUnavailable(route, op)
	// Every other path answers with the app's own not-found page, not Go's plain text.
	route("/", op, h.notFound)
	return mux, nil
}

// recordPrincipal keeps the display name of the signed-in user current (the
// guard has already authenticated the request).
func (h *handler) recordPrincipal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.FromContext(r.Context()); ok {
			h.pr.Record(r.Context(), p)
		}
		next.ServeHTTP(w, r)
	})
}

// view is the data every full page receives.
type view struct {
	Title    string
	Nav      string
	Base     string
	CSRF     string
	User     model.Principal
	IsAdmin  bool
	RoleName string
	Flash    string
	Live     bool   // open the SSE stream (pages with live data; the status bar then shows its state)
	EventSeq uint64 // events published before the page was built (Hub.Seq): the stream resyncs when more followed (#160)
	Path     string // request path below the base path (crumbs)
	// Check is the on-demand policy check as it was before the page read any value: a check that ends while the page is
	// built is still shown as running, and its next progress request brings the new values (#1715).
	Check LiveCheck
	Theme string // the user's theme choice, "" = Auto
	// Crumbs is the end of the page's breadcrumb trail, below its group and sub-navigation entry: those two
	// come from Nav (ui.ShellData.Trail), so a handler never types an area or tab label. Nil ends at the title.
	Crumbs   []ui.Crumb
	Version  string // the running version, as About prints it (shell header)
	News     int    // releases new since the user last opened What's new (N5, avatar dot)
	Simple   bool   // Simple mode for this request (h.simpleMode); only view builders read it, never a permission or guard
	Features struct{ Updates, Transactions, Firmware, Builder, Policy, Templates, Locations, Settings, Import, Discovery, DeviceCmd, SysConfig, Snapshots, Backups, BulkCommand, BulkBackup, BulkRestart bool }
	Banner   string // a standing notice for admins, e.g. no device networks yet
	Static   bool   // style guide only: partials render their open variant (data-static)
	// SortPath is the page URL the sort links of its tables return to when the
	// request is not a GET of that page (the result of a POST).
	SortPath string
	Data     any
}

var flashes = map[string]string{
	"saved":    "Saved.",
	"imported": "Imported.",
	"reverted": "Reverted: a new version with the old rules was saved.",
	"added":    "Device added.",
	"deleted":  "Device deleted.",
	// the firmware builder's profiles (#895)
	"profile-added": "Profile added.", "profile-saved": "Profile saved.", "profile-deleted": "Profile deleted.",
	"restarted": "Restart sent. The device is back in a few seconds.",
	// the Locations page (#1341)
	"location-added": "Location added.", "location-saved": "Location saved.", "location-deleted": "Location deleted.",
}

// flashOf is the flash a redirect asked for. The header's Back up (ok=backup-taken) words what the
// backup held and how it travelled (backupTakenText); Retry on the Backups tab words its answer the same way
// in its list (ok=backed-up, backupsNotice).
func flashOf(q url.Values) string {
	if q.Get("ok") == "backup-taken" {
		return backupTakenText(q)
	}
	switch q.Get("ok") {
	case "pw-bulk":
		return pwBulkText(q)
	case "pw-accepted", "pw-refused":
		return pwTestFlash(q.Get("ok"))
	}
	return flashes[q.Get("ok")]
}

// eventSeq is the hub's event number now. A handler that reads its data before it builds its view
// takes it first and sets view.EventSeq to it, so events published while it read are not lost to
// the page's stream (#160).
func (h *handler) eventSeq() uint64 {
	if h.d.Hub == nil {
		return 0
	}
	return h.d.Hub.Seq()
}

func (h *handler) view(r *http.Request, title, nav string, data any) view {
	p, _ := auth.FromContext(r.Context())
	v := view{
		Title: title, Nav: nav, Base: httpx.BasePath(r.Context()), CSRF: h.d.Guard.CSRFToken(r),
		User: p, IsAdmin: p.Role >= model.RoleAdmin, RoleName: roleName(p.Role),
		Flash: flashOf(r.URL.Query()), Data: data, Path: r.URL.Path, Simple: h.simpleMode(r), Check: h.liveStatus(),
	}
	if p.Method != auth.ModeLocal {
		// A name an SSO or proxy user chose replaces the one the identity provider sends in the header
		// and the avatar. Presentation only: p.Subject, the identity, is untouched.
		if c := h.pr.Custom(p.Subject); c != "" {
			v.User.Name = c
		}
	}
	if h.d.Hub != nil {
		v.EventSeq = h.d.Hub.Seq()
	}
	v.Features.Transactions = h.d.OTA != nil
	v.Features.Updates = h.d.updatesOn() // an update needs a firmware file; the transactions do not
	v.Features.Firmware = h.d.Firmware != nil
	v.Features.Builder = h.d.builderOn() // read per request: the builder is switched on and off in the settings
	v.Features.Policy = h.d.Policy != nil
	v.Features.Templates = h.d.Policy != nil && h.d.Templates != nil // the page is registered under the same condition (registerGPIOTemplates)
	v.Features.Locations = h.d.Locations != nil                      // the page is registered under the same condition (registerLocations)
	v.Features.Settings = h.d.Settings != nil
	v.Features.Import = h.d.Import != nil
	v.Features.Discovery = h.d.Discovery != nil
	v.Features.DeviceCmd = h.d.DeviceCmd != nil
	v.Features.SysConfig = h.d.SysConfig != nil
	v.Features.Snapshots = h.d.SysConfig != nil && h.d.Snapshots != nil // the page needs both
	v.Features.Backups = h.d.SysConfig != nil && h.d.BackupFleet != nil // the page needs both
	v.Features.BulkCommand = h.d.CommandBatch != nil && h.d.DeviceCmd != nil
	v.Features.BulkRestart = v.Features.BulkCommand
	v.Features.BulkBackup = h.d.BackupBatch != nil
	if h.d.Setup != nil && v.IsAdmin && !h.d.Setup.NetworksConfigured() {
		v.Banner = "No device networks are configured: no device is contacted yet."
	}
	return v
}

// newDeviceCount is the number of discovered devices waiting for an admin: new devices to add
// and known devices at a new address to confirm (the count on the Devices list's Add devices button,
// #1106, and on the Discovered tab). A failed read shows no count.
func (h *handler) newDeviceCount(r *http.Request) int {
	props, err := h.d.Discovery.Proposals(r.Context())
	if err != nil {
		h.log.WarnContext(r.Context(), "count discovered devices", "err", err)
		return 0
	}
	n := 0
	for _, p := range props {
		if p.Kind == discovery.KindNew || p.Kind == discovery.KindAddressChange {
			n++ // both wait for an admin on the Discovered tab
		}
	}
	return n
}

func roleName(r model.Role) string {
	switch r {
	case model.RoleAdmin:
		return "admin"
	case model.RoleOperator:
		return "operator"
	case model.RoleNone:
		return "none"
	}
	return "none"
}

// actor is the audit identity of the signed-in user.
func actor(r *http.Request) string {
	p, _ := auth.FromContext(r.Context())
	return p.Subject
}

// message writes a notice page (noticePage); v.Data is a messageData or the sentence itself.
func (h *handler) message(w http.ResponseWriter, r *http.Request, status int, v view) {
	m, ok := v.Data.(messageData)
	if !ok {
		m = messageData{Text: fmt.Sprint(v.Data)}
	}
	h.show(w, r, status, "message", v, noticePage(v.Base, v.Title, m))
}

// show writes a full page: content in the shell, the user's table layouts applied. page names
// the page for the tables' sort links after a POST (postSortPaths).
func (h *handler) show(w http.ResponseWriter, r *http.Request, status int, page string, v view, content templ.Component) {
	prefs := h.userPrefs(r)
	b, err := h.page(r, v, prefs, content)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	path := v.SortPath
	if path == "" {
		path = sortPath(r)
	}
	if path == "" {
		// The answer to a POST (a refresh, a failed save) is the same page: its tables keep
		// their sortable headers and layout, linking to the page's GET address.
		if p := postSortPaths[page]; p != "" {
			path = httpBase(r) + p
		}
	}
	writePage(w, status, applyTablePrefsSorted(b, prefs, pageSorts(r, prefs, path)))
}

// postSortPaths maps a page template to the GET path of the page, for pages whose tables
// are sortable and that handlers also render as the answer to a POST.
var postSortPaths = map[string]string{
	"firmware": "/firmware",
}

// component writes a templ fragment (an htmx swap) with the user's table layouts applied.
func (h *handler) component(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	prefs := h.userPrefs(r)
	_, _ = w.Write(applyTablePrefsSorted(buf.Bytes(), prefs, pageSorts(r, prefs, sortPath(r)))) // a failed write means the client went away
}

// statusClientClosed is the status written for a request the client cancelled (nginx's 499).
const statusClientClosed = 499

// fail logs err and answers 500 without leaking its text, by the rule of failRequest.
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	failRequest(h.log, w, r, "web handler failed", err)
}

// failRequest logs err as msg and answers 500 without leaking its text. A request the client cancelled (the person
// left the page while it loaded, or the browser dropped it) is not a failure of the handler: its work stopped
// because nobody waits for the answer, so it is logged at debug level only (#825) and answered 499. The request's
// own context must be the cancelled one: a cancellation from anywhere else is still a defect worth an error line.
// It is the one home of this rule for every page, the auth pages included (#1549).
func failRequest(log *slog.Logger, w http.ResponseWriter, r *http.Request, msg string, err error) {
	if clientGone(r.Context(), err) {
		log.DebugContext(r.Context(), "web request cancelled by the client", "path", r.URL.Path)
		w.WriteHeader(statusClientClosed) // nobody reads it: the client is gone, and it is not a 5xx for the metrics
		return
	}
	log.ErrorContext(r.Context(), msg, "path", r.URL.Path, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// notFound answers 404 for an unknown path or an item the caller has no more
// specific words for. Callers that failed to find a device or batch use
// notFoundDevice / notFoundBatch; the route prefix says nothing about which
// object is missing (a device can exist while one of its backups does not).
func (h *handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r, "Not found", "This page doesn’t exist",
		"Check the address, or go back to the dashboard.",
		ui.Btn{Label: "Go to dashboard", Kind: "primary", Href: "/"}, ui.Btn{Label: "All devices", Href: "/devices"})
}

// notFoundDevice answers 404 for a device that does not exist and links to the list.
func (h *handler) notFoundDevice(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r, "Device not found", "This device doesn’t exist",
		"It may have been deleted, or the link is mistyped.",
		ui.Btn{Label: "All devices", Kind: "primary", Href: "/devices"}, ui.Btn{Label: "Go to dashboard", Href: "/"})
}

// notFoundBatch answers 404 for a job that does not exist and links to the list.
func (h *handler) notFoundBatch(w http.ResponseWriter, r *http.Request) {
	h.renderNotFound(w, r, "Job not found", "This job doesn’t exist",
		"The link may be mistyped.",
		ui.Btn{Label: "Open Activity", Kind: "primary", Href: "/transactions"}, ui.Btn{Label: "Go to dashboard", Href: "/"})
}

// renderNotFound is the 404 error page (design v2 screen e404); the buttons' paths are below
// the base path.
func (h *handler) renderNotFound(w http.ResponseWriter, r *http.Request, title, heading, body string, primary, secondary ui.Btn) {
	base := httpx.BasePath(r.Context())
	primary.Href, secondary.Href = base+primary.Href, base+secondary.Href
	h.errorPageIn(w, r, http.StatusNotFound, title, navOfPath(r.URL.Path), errView{Code: "404 · Not found", Title: heading, Body: body, Path: base + r.URL.Path, Primary: primary, Secondary: secondary})
}

// messageData is a message page with one extra way on besides the dashboard.
type messageData struct {
	Text, LinkText, Link string
	// LinkLead: the link opens the sentence ("Transaction #7 was started ...") and is the
	// page's primary action; the dashboard link steps back.
	LinkLead bool
	// LinkPrimary: the link is the page's primary action (the way out), the dashboard link steps back.
	LinkPrimary bool
	// LinkOnly: the link is the page's only button (a refusal that leads back to where its cause is fixed).
	LinkOnly bool
	// Code is a name (a setting) set in <code> after the text.
	Code string
	Left []leftItem // devices left out, one line each
}

// leftItem is a device that took no part, with the reason.
type leftItem struct {
	Name, Reason string
	Since        time.Time // the skip reason's time (offline since), zero for none
	SinceText    string
	SinceFull    string
}

// registerUnavailable answers the pages of a switched-off feature with an
// explanation instead of a bare 404: a bookmark to /firmware or /transactions
// keeps making sense when the feature is off.
func (h *handler) registerUnavailable(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), op func(http.Handler) http.Handler) {
	const noOTA = "Firmware updates are switched off because no firmware base URL is set. Devices fetch firmware from TasmoFleet over plain http, so they need an address to reach it at."
	explain := func(title string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			h.offPage(w, r, title, offAdmin{Body: noOTA, Setting: "FIRMWARE_BASE_URL", Href: firmwareSettingsPath, Label: "Open the firmware settings"})
		}
	}
	if h.d.OTA == nil {
		route("GET /transactions", op, explain("Updates are switched off"))
	}
	if !h.d.updatesOn() {
		route("GET /updates/new", op, explain("Updates are switched off"))
	}
	if h.d.Firmware == nil {
		route("GET /firmware", op, explain("Firmware is switched off"))
		route("GET /firmware/releases/{version}", op, explain("Firmware is switched off"))
	}
}

const switchedOffText = "This feature is switched off. An admin can turn it on."

// offAdmin is what an admin's switched-off page says in place of the operator's sentence: why the feature is off,
// the name of the setting in the mono line and the card that holds it (#1326).
type offAdmin struct{ Body, Setting, Href, Label string }

// offPage answers the page of a switched-off feature (404). An operator cannot fix the setting: the page says the
// feature is off and who can turn it on, and shows the address of the page, not the name of a variable. An admin
// gets the setting's name in the mono line and one way on, to the card that holds it; with no settings page the admin
// has the operator's.
func (h *handler) offPage(w http.ResponseWriter, r *http.Request, title string, adm offAdmin) {
	base := httpx.BasePath(r.Context())
	nav := navOfPath(r.URL.Path)
	e := errView{Code: "Feature switched off", Title: title, Body: switchedOffText, Path: base + r.URL.Path}
	v := h.errorView(r, title, nav, e)
	e.Primary, e.Secondary = wayButtons(v, base)
	if v.IsAdmin {
		e.Body, e.Path = adm.Body, adm.Setting
		if h.d.SysConfig != nil {
			e.Primary, e.Secondary = ui.Btn{Label: adm.Label, Kind: "primary", Href: base + adm.Href}, ui.Btn{}
		}
	}
	h.show(w, r, http.StatusNotFound, "error", v, errPage(e))
}

// firmwareSettingsPath is the Firmware source card on System, Advanced, where FIRMWARE_BASE_URL is set (#1326).
var firmwareSettingsPath = sysTabPath("advanced") + "#card-source"

// updatesOn reports whether the update wizard (/updates/new and the pages it posts to) exists: an update needs the
// transactions engine and a firmware file. The routes, the switched-off pages, Features.Updates (and so the
// dashboard's New update button) and the list's Start button all ask this one rule, so none can offer a page that
// answers "Updates are switched off" (#1326).
func (d Deps) updatesOn() bool { return d.OTA != nil && d.Firmware != nil }

// redirect sends a browser (303) or an HTMX request (HX-Redirect) to path
// below the base path.
func redirect(w http.ResponseWriter, r *http.Request, path string) {
	target := httpx.BasePath(r.Context()) + httpx.LocalPath(path)
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: validated base path + LocalPath
}

// limitBody caps form bodies; the UI posts a few short fields.
func limitBody(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
}

// ago is the compact relative time used everywhere: "now", "45s", "5m", "2h",
// "3d". Callers put the full timestamp in a tooltip.
func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < 5*time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// agoWords is ago for running text: "5m ago", "now", "never".
func agoWords(now, t time.Time) string {
	s := ago(now, t)
	if s == "now" || s == "never" {
		return s
	}
	return s + " ago"
}

func humanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

// longDuration is a retention period in words: "30 days", "1 day", "36 hours".
func longDuration(d time.Duration) string {
	if h := int(d.Hours()); d >= 24*time.Hour && h%24 == 0 {
		return msgDays(h / 24)
	} else if d >= time.Hour && d%time.Hour == 0 {
		return msgHours(h)
	}
	if d >= time.Minute && d%time.Minute == 0 {
		return msgMinutes(int(d.Minutes()))
	}
	return humanDuration(d)
}

// plural renders "1 device" / "3 devices" for an int or int64 count.
//
// Do not use it in new text (#1513): it glues an "s" to a noun, so a translation cannot reach the whole sentence.
// Write one sentence per count form in msg.go. The calls that remain are counted by TestPluralDoesNotGrow and
// converted by their own changes (#1525).
func plural(n any, noun string) string {
	var c int64
	switch v := n.(type) {
	case int:
		c = int64(v)
	case int64:
		c = v
	}
	if c == 1 {
		return "1 " + noun
	}
	return strconv.FormatInt(c, 10) + " " + noun + "s"
}

// snapshotGaps returns the part list of an incomplete-snapshot backup note
// ("snapshot incomplete: Status 2, Status 5" gives "Status 2, Status 5"),
// empty for any other note.
func snapshotGaps(note string) string {
	if rest, ok := strings.CutPrefix(note, "snapshot incomplete: "); ok {
		return rest
	}
	return ""
}

// healthDetail returns the detail of a state change only when it says more
// than the Source column next to it ("http" + "http poll ok" repeats itself).
func healthDetail(source model.HealthSource, detail string) string {
	d := strings.TrimSpace(detail)
	s := strings.ToLower(string(source))
	switch strings.ToLower(d) {
	case "", s, s + " poll ok", s + " ok":
		return ""
	case health.DetailMQTTLWT:
		return "MQTT LWT topic" // the will topic carries Offline (the broker's will) and Online (the device's own message): the topic is true for both
	}
	return d
}

func humanBytes(n int64) string {
	const k = 1024
	switch {
	case n < k:
		return fmt.Sprintf("%d B", n)
	case n < k*k:
		return fmt.Sprintf("%.1f KiB", float64(n)/k)
	default:
		return fmt.Sprintf("%.1f MiB", float64(n)/(k*k))
	}
}

// errText turns service errors into short, user-facing sentences. Device
// output and credentials never reach it: services already redact them.
func errText(err error) string {
	switch {
	case errors.Is(err, inventory.ErrOutsideNetwork):
		return "That address is outside the configured device networks."
	case errors.Is(err, inventory.ErrInvalid):
		return err.Error()
	case errors.Is(err, store.ErrConflict):
		return "A device with the same name, MAC or topic already exists."
	default:
		return err.Error()
	}
}

// httpBase returns the base path for templates that receive their own data.
func httpBase(r *http.Request) string { return httpx.BasePath(r.Context()) }

// channelInfo is one contact channel of a device in the Status cell.
type channelInfo struct {
	Name string // "MQTT", "HTTP"
	Mark string // glyph: "✓", "✕", "–" (the prototype's marks)
	Word string // the same for screen readers
	Tone string // ok, bad, off
	Tip  string
}

// channelsOf says, per channel, whether the device was heard from within the
// stale window. It only presents what the health tracker already knows; the
// health state itself is decided there. A channel the device does not use
// shows "–" (HTTP is just not polled while MQTT delivers; the device page checks it when opened).
func channelsOf(now time.Time, window time.Duration, h model.Health) []channelInfo {
	fresh := func(t time.Time) bool { return !t.IsZero() && now.Sub(t) <= window }
	tip := func(name string, t time.Time, none string) string {
		if t.IsZero() {
			return name + ": " + none
		}
		return name + ": last contact " + agoWords(now, t)
	}
	mk := func(name string, ok, bad bool, tip string) channelInfo {
		switch {
		case ok:
			return channelInfo{name, "\u2713", "ok", "ok", tip}
		case bad:
			return channelInfo{name, "\u2715", "failing", "bad", tip}
		}
		return channelInfo{name, "\u2013", "not used", "off", tip}
	}
	mqttFresh := fresh(h.SeenMQTT)
	httpc := mk("HTTP", fresh(h.SeenHTTP), !h.SeenHTTP.IsZero() && !mqttFresh, tip("HTTP", h.SeenHTTP, "not checked"))
	if refusedNow(h) {
		// The device answers but its HTTP API is off (#447): that is a fault of the channel, not idleness.
		httpc = channelInfo{"HTTP", "\u2715", "failing", "bad", ""}
		httpc.Tip = "HTTP: " + apiOffName + ", seen " + ago(now, h.HTTPRefusedAt)
	} else if httpc.Tone == "off" && mqttFresh {
		// A bare "–" next to a green MQTT read as "HTTP is down": the tooltip (and the
		// screen-reader word) says it is the idle fallback; the mark stays a quiet "–".
		httpc.Word = "standby"
		httpc.Tip = "HTTP: standby, checked when the device page opens or MQTT goes quiet"
		if !h.SeenHTTP.IsZero() {
			httpc.Tip += "; " + strings.TrimPrefix(tip("HTTP", h.SeenHTTP, ""), "HTTP: ")
		}
	}
	return []channelInfo{
		mk("MQTT", mqttFresh, h.LWT != "" || !h.SeenMQTT.IsZero(), tip("MQTT", h.SeenMQTT, "no messages from this device")),
		httpc,
	}
}

// setHXTrigger sets the HX-Trigger response header to the JSON of events. Header bytes are not
// UTF-8 for a browser (it reads them as Latin-1, so "Küche" arrives garbled), hence every non-ASCII
// rune is written as a \uXXXX escape, with surrogate pairs above U+FFFF; htmx decodes it as JSON.
// All HX-Trigger headers go through here.
func setHXTrigger(w http.ResponseWriter, events any) {
	raw, err := json.Marshal(events)
	if err != nil {
		return
	}
	var b strings.Builder
	for _, r := range string(raw) {
		switch {
		case r < 0x80:
			b.WriteRune(r)
		case r < 0x10000:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, "\\u%04x\\u%04x", hi, lo)
		}
	}
	w.Header().Set("HX-Trigger", b.String())
}
