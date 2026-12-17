// Package app wires configuration, store, services, listeners and
// background loops together and owns the process lifecycle (graceful
// shutdown on SIGTERM: stop accepting requests, let running work finish,
// close the store). It contains no business logic.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/builder"
	"github.com/hellwand/tasmofleet/internal/changelog"
	"github.com/hellwand/tasmofleet/internal/clock"
	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/devicecmd"
	"github.com/hellwand/tasmofleet/internal/devlock"
	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/fwselect"
	"github.com/hellwand/tasmofleet/internal/health"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
	"github.com/hellwand/tasmofleet/internal/netaddr"
	"github.com/hellwand/tasmofleet/internal/notify"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/settings"
	"github.com/hellwand/tasmofleet/internal/snapshot"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
	"github.com/hellwand/tasmofleet/internal/templates"
	"github.com/hellwand/tasmofleet/internal/web"
)

// tlsConfig builds the UI listener's TLS configuration (nil: plain HTTP,
// which the configuration only allows behind a proxy or with
// ALLOW_INSECURE_HTTP). Certificate files are re-read on SIGHUP.
func (a *runtime) tlsConfig(ctx context.Context) (*tls.Config, error) {
	cfg := a.cfg
	if cfg.TLSCertFile == "" && !cfg.TLSSelfSigned {
		return nil, nil
	}
	hosts := slices.Clone(cfg.TLSSANs)
	if u, err := url.Parse(cfg.PublicURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, u.Hostname())
	}
	tc, reload, err := httpx.TLSConfig(httpx.TLSOptions{
		CertFile: cfg.TLSCertFile, KeyFile: cfg.TLSKeyFile, SelfSigned: cfg.TLSSelfSigned, DataDir: cfg.DataDir, Hosts: hosts,
		OnCert: func(fingerprint string, notAfter time.Time) {
			a.log.Info("serving TLS certificate", "fingerprint", fingerprint, "expires", notAfter.UTC().Format(time.DateOnly))
		},
	})
	if err != nil {
		return nil, err
	}
	if cfg.TLSSelfSigned {
		a.log.Warn("serving a self-signed certificate: browsers will show a warning", "dir", filepath.Join(cfg.DataDir, "tls"))
	}
	httpx.ReloadOnSIGHUP(ctx, reload)
	return tc, nil
}

// Version is set by the binary (main.version).
var Version = "dev"

// DisplayVersion is Version as the UI (header, About) and the startup log show it: a build
// without a release tag gets the release it is based on (changelog.DisplayVersion).
func DisplayVersion() string { return changelog.DisplayVersion(Version, changelog.Embedded()) }

// shutdownGrace bounds the wait for in-flight requests.
const shutdownGrace = 10 * time.Second

// Run starts everything and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg config.Config) error {
	log, level := NewLogger(cfg)
	slog.SetDefault(log)
	svc, err := openServices(cfg, log, Version, true)
	if err != nil {
		return err
	}
	FollowLogLevel(svc.Sys, level, log)
	defer func() {
		if err := svc.Close(); err != nil {
			log.Error("close store", "err", err)
		}
	}()

	a := &runtime{svc: svc, cfg: svc.Cfg, log: log}
	return a.run(ctx)
}

// runtime holds what only the server needs.
type runtime struct {
	svc *Services
	cfg config.Config
	log *slog.Logger

	engine          *ota.Engine
	discovery       *discovery.Manager
	deviceCmd       devicecmd.Service
	fwHolds         *devlock.FirmwareHolds // devices a typed firmware command is still updating (#347)
	bus             mqttbus.Bus
	mqttCmd         *mqttcmd.Channel   // the one place that sends commands over MQTT (#256)
	facts           *TransportFacts    // the router's view of a device (transport.Facts)
	pwFleet         *mqttPasswordFleet // the devices' MQTT passwords: reasons, bulk set, tests (#609); nil without a router
	sw              *mqttbus.Switch
	broker          *brokerWatch       // the broker state the status bar shows (#307)
	backupRun       *scheduledRun      // the scheduled backup run the status bar shows
	snapshots       *snapshot.Manager  // copies of TasmoFleet's own database (download, schedule)
	notifier        *notify.Dispatcher // webhook and e-mail notifications (#249); nil in tests that do not need it
	push            *notify.Push       // Web Push (#610); nil when the VAPID key could not be loaded
	notifiedBatches sync.Map           // transactions whose "update finished" message was sent
	mqttKnown       *knownIndex
	tracker         *health.Service
	fw              *firmwareState // the firmware each device runs right now, for read suppression (#558)
	backups         *backup.Manager
	settings        *settings.Manager
	policy          web.PolicyService
	policyLive      *policyReporter
	livePause       *sysconfig.LivePause // Pause / Resume of the background policy reads
	fixer           *policy.Fixer        // "Make compliant": sends and reads back; nil until setupSettings ran
	templates       *templates.Manager   // the GPIO templates tab and its apply job (#327); nil until setupSettings ran
	rules           *sysconfig.Rules
	cache           firmware.Cache
	builder         *builder.Service // the optional firmware builder (#896); off without BUILDER_URL
	restore         *restore.Manager
	fwReach         *FWReachLearner // what devices reach (D11); nil in tests that do not need it
	buildLinks      buildLinker     // which build profile a device runs (#897); nil in tests that do not need it
	devLocks        *devlock.Locks
	decoder         string // decode-config version, "" if unavailable
	dec             backup.Decoder
	authSvc         *auth.Service
	pages           *web.Pages // sign-in and account pages; Handler attaches the app shell
	fwUp            atomic.Bool
	fwSource        string         // where releases come from, for the firmware page (sourceText)
	fwFeed          string         // its short name
	bgWG            sync.WaitGroup // every goBG task; run waits for it on every exit path, before the store closes
	bgContext       context.Context
	restartAsks     *restartAsks      // restarts TasmoFleet asked for: not a fault (#325)
	brokerHost      *brokerHostReader // re-reads the stored broker host (#598)

	// askProbe is tracker.ProbeHTTP; probeHTTP calls it only when nothing holds the device (#456).
	askProbe func(model.DeviceID)
}

func (a *runtime) run(ctx context.Context) error {
	cfg, svc := a.cfg, a.svc
	bg, cancelBG := context.WithCancel(ctx)
	// Every exit path, the early error returns included, stops the background tasks and waits for
	// them before Run closes the store: health, MQTT and identity goroutines still read and write it.
	// The normal path below does the same before it drains the notifications; a second Wait returns
	// at once. Tasks started with goBG must not be started once this Wait has begun.
	defer func() {
		cancelBG()
		if a.builder != nil {
			a.builder.Close() // a running build is cancelled on the builder and marked failed while the store is open
		}
		a.bgWG.Wait()
	}()
	a.bgContext = bg
	a.restartAsks = newRestartAsks(time.Now)
	a.backupRun = newScheduledRun(svc.Hub)
	if last, ok, err := svc.Store.LastBackupRun(ctx); err != nil {
		a.log.Warn("scheduled backup: reading the last run", "err", err)
	} else if ok {
		a.backupRun.Restore(last)
	}
	a.snapshots = snapshot.New(svc.Store, cfg.DataDir)
	a.snapshots.CleanTemp() // scratch copies a crash left behind
	a.setupNotify(ctx)
	if err := a.setupDecoder(bg); err != nil {
		return err
	}
	a.logStarting()
	for _, w := range cfg.Warnings {
		a.log.Warn(w)
	}

	if err := a.startMQTT(bg); err != nil {
		return err
	}
	a.goBG("mqtt-cmd", func() error { <-bg.Done(); a.mqttCmd.Close(); return nil }) // wakes commands in flight
	// The broker a device reports to is re-read after every restart the tracker records (#598); the
	// reader itself is started below (startBrokerHost), once the fleet list and the firmware holds exist.
	a.brokerHost = newBrokerHostReader(nil, nil, svc.Prober.ReadBroker, nil, a.log)
	a.tracker = health.New(a.healthDeps(), health.Options{
		StaleAfter: staleAfter(cfg.TelePeriod), PollInterval: cfg.PollInterval,
	})
	a.askProbe = a.tracker.ProbeHTTP
	a.goBG("health", func() error { return a.tracker.Run(bg) })
	svc.Broker.aliases.Store(newBrokerAliases(svc.Store.ListDevices, a.tracker.LiveMQTT, time.Now))
	a.fw = newFirmwareState(minimalSeenAt(a.tracker))
	a.setupTransport()
	// Network facts are read in the background, never as part of first contact or a refresh.
	nf := newNetFactsReader(a.fw.list(a.svc.Inventory.List),
		func(id model.DeviceID) bool { return a.tracker.Get(id).State == model.HealthOnline },
		a.svc.Prober.ReadNet, a.log)
	a.svc.Prober.ReadNetLater = nf.later
	a.goBG("netfacts", func() error { nf.run(bg); return nil })
	// Firmware version over MQTT for devices on our broker that HTTP did not identify (#87).
	mid := newMQTTIdentity(a.bus, a.mqttCmd, a.svc.Inventory.List, a.svc.Store, a.svc.Audit,
		func(id model.DeviceID) { a.svc.Prober.announce(id) }, a.log)
	mid.known = a.mqttKnown.Known
	mid.fw = a.fw
	// A new version in a live INFO1 reads the identity at once (#1003).
	mid.onVersion = a.brokerHost.identityChanged
	mid.spawn = func(f func()) { a.goBG("mqtt-identity-ask", func() error { f(); return nil }) } // waited for at shutdown
	a.goBG("mqtt-identity", func() error { mid.run(bg); return nil })

	if err := a.setupBackups(bg); err != nil {
		return err
	}
	a.startMQTTPasswordLearner(bg) // reads the backups setupBackups opened; a pass over every device now (#609)
	if err := a.setupFirmware(); err != nil {
		return err
	}
	a.setupBuilder(bg)                                                           // after the firmware cache: built images go into its custom path
	a.fwReach = newFWReachLearner(a.svc.Store, a.svc.Audit, clock.Real{}, a.log) // before OTA and restore: both report to it
	a.buildLinks = a.svc.Store                                                   // before OTA: a succeeded install writes the device's build profile
	a.setupDeviceCmd()                                                           // before the OTA engine: its "Send command" jobs run through it
	a.startFWRecheck(bg)                                                         // needs a.fwHolds, set by setupDeviceCmd
	if err := a.setupSettings(); err != nil {                                    // before the OTA engine: it runs the policy jobs through the applier built here
		return err
	}
	a.startBrokerHost(bg) // needs a.fwHolds, and the settings, policy and template services it fills
	a.setupOTA()
	if err := a.setupDiscovery(); err != nil {
		return err
	}
	if err := a.setupRestore(); err != nil {
		return err
	}
	if err := a.setupAuth(bg); err != nil {
		return err
	}
	handler, ingressHandler, err := a.handlers()
	if err != nil {
		return err
	}
	a.startBackground() // once, for both listeners: they share one UI

	tlsCfg, err := a.tlsConfig(bg)
	if err != nil {
		return err
	}
	// Server.Shutdown does not cancel the contexts of requests in flight, and an event stream
	// (SSE) only ends with its request context: without this an open browser tab would hold the
	// stop for the whole grace period and make it fail (#497). Only event streams are cut at
	// stop; every other request keeps the grace period (a Settings save sends one command per
	// field on its request context and must not be stopped half way).
	streamCtx, stopStreams := context.WithCancel(context.WithoutCancel(ctx))
	defer stopStreams()
	ui := &http.Server{
		Addr: cfg.Listen, Handler: endStreamsOnStop(streamCtx, handler), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		TLSConfig: tlsCfg,
	}
	uiLn, err := listen(ctx, cfg.Listen)
	if err != nil {
		return fmt.Errorf("ui listener: %w", err)
	}
	errc := make(chan error, 3)
	go func() {
		if tlsCfg != nil {
			errc <- ui.ServeTLS(uiLn, "", "")
			return
		}
		errc <- ui.Serve(uiLn)
	}()
	log := a.log
	log.Info("ui listening", "addr", uiLn.Addr().String(), "tls", tlsCfg != nil, "base_path", cfg.BasePath, "auth", cfg.AuthMode)

	// The Home Assistant ingress listener (#443): plain HTTP (the Supervisor's proxy speaks HTTP to the
	// app's ingress_port), its own chain, the same UI. Off without INGRESS_LISTEN.
	var ingress *http.Server
	if ingressHandler != nil {
		ingress = &http.Server{
			Addr: cfg.IngressListen, Handler: endStreamsOnStop(streamCtx, ingressHandler), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		}
		ingressLn, err := listen(ctx, cfg.IngressListen)
		if err != nil {
			return fmt.Errorf("ingress listener: %w", err)
		}
		go func() { errc <- ingress.Serve(ingressLn) }()
		log.Info("ingress listening", "addr", ingressLn.Addr().String(), "peer", cfg.IngressPeer.String())
	}

	var fw *http.Server
	if a.cache != nil {
		fw = &http.Server{
			Addr: cfg.FWListen, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
			Handler: firmware.NewServer(a.cache, firmware.ServerOptions{OnRequest: a.onFirmwareRequest, Logger: log}),
		}
		fwLn, err := listen(ctx, cfg.FWListen)
		if err != nil {
			return fmt.Errorf("firmware listener: %w", err)
		}
		a.fwUp.Store(true)
		go func() { errc <- fw.Serve(fwLn) }()
		log.Info("firmware server listening", "addr", fwLn.Addr().String(), "base_url", cfg.FWBaseURL)
	} else {
		log.Warn("FIRMWARE_BASE_URL is not set: firmware cache, device-facing server and OTA are disabled")
	}

	var runErr error
	select {
	case runErr = <-errc:
		if errors.Is(runErr, http.ErrServerClosed) {
			runErr = nil
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	stopStreams()
	err = ui.Shutdown(shutdownCtx)
	if ingress != nil {
		err = errors.Join(err, ingress.Shutdown(shutdownCtx))
	}
	if fw != nil {
		err = errors.Join(err, fw.Shutdown(shutdownCtx))
	}
	cancelBG()
	a.bgWG.Wait()
	a.drainNotifications()
	return errors.Join(runErr, err)
}

// endStreamsOnStop cancels the context of every event stream (Accept: text/event-stream, what
// EventSource sends) once stop is done; other requests are left alone.
func endStreamsOnStop(stop context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(stop, cancel)()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// healthDeps is what the health tracker is built from. Its restart history goes through bootWatch, so
// every restart it records also asks for a re-read of the device's broker (#598).
func (a *runtime) healthDeps() health.Deps {
	svc := a.svc
	return health.Deps{
		Store: svc.Store, Client: svc.HTTP, Bus: a.bus, Hub: svc.Hub, OnMQTTSeen: a.onMQTTSeen, Expected: a.expectedRestart, // HTTP only: it measures HTTP
		Reads:     svc.Client, // the router: a restart check's Status 1 is a read, MQTT first (#839)
		Stability: bootWatch{StabilityStore: svc.Store, onBoot: a.brokerHost.restarted},
		// The page's probe must not be skipped for an answer older than the failure the router remembers (#919).
		HTTPFailedSince: func(id model.DeviceID) time.Time {
			if svc.Router == nil {
				return time.Time{}
			}
			_, since, _ := svc.Router.Memory().HTTPFailure(id)
			return since
		},
		// An INFO3 on a topic the router holds as taken by another device is not used for its BootCount and reason (#1692).
		TopicTaken: func(id model.DeviceID, topic string) bool {
			return svc.Router != nil && !svc.Router.TopicTaken().Since(id, topic).IsZero()
		},
		// The restart check's Status 1 reply is used only when the device vouches for it on the transports that answered (#1671).
		VerifyRead: svc.Prober.VerifyRead,
	}
}

// goBG runs f in the background; an error is logged (the process keeps serving).
func (a *runtime) goBG(name string, f func() error) {
	a.bgWG.Go(func() {
		if err := f(); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Error("background task failed", "task", name, "err", err)
		}
	})
}

func listen(ctx context.Context, addr string) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", addr)
}

// startMQTT creates the bus switch and connects it to the configured broker. The
// broker can change on the settings page: the switch then moves every consumer to
// the new connection (or turns MQTT off) without a restart.
func (a *runtime) startMQTT(ctx context.Context) error {
	a.mqttKnown = newKnownIndex()
	a.sw = mqttbus.NewSwitch()
	a.bus = a.sw
	a.broker = newBrokerWatch(a.sw, a.svc.Hub)
	a.goBG("broker-state", func() error { return a.broker.Run(ctx, brokerPoll) })
	a.mqttCmd = mqttcmd.New(a.bus, mqttcmd.Options{Known: a.mqttKnown.Known})
	a.goBG("mqtt-known-index", func() error { return a.runKnownIndex(ctx) })
	a.connectMQTT(ctx, a.cfg)
	a.followMQTT(ctx)
	return nil
}

// mqttKeys are the settings the broker connection is built from: a change of any of them reconnects.
var mqttKeys = []string{"MQTT_URL", "MQTT_USER", "MQTT_PASSWORD", "MQTT_FULLTOPIC", "MQTT_CA"}

// followMQTT reconnects the bus switch when a setting of mqttKeys changes on the settings page.
func (a *runtime) followMQTT(ctx context.Context) {
	a.svc.Sys.Subscribe(func(e sysconfig.Event) {
		if slices.ContainsFunc(mqttKeys, func(k string) bool { return slices.Contains(e.Keys, k) }) {
			a.connectMQTT(ctx, e.New)
		}
	})
}

// mqttConnectError is why the live MQTT client could not connect, for the Broker card on the settings page: the
// classified reason of its latest failed attempt, nil while connected, before a first failure and while MQTT is off
// (the switch answers for the current connection only, so a reconnect starts clean).
func (a *runtime) mqttConnectError() error {
	if ce, ok := a.bus.(mqttbus.ConnectErrorer); ok {
		return ce.LastConnectError()
	}
	return nil
}

// connectMQTT replaces the connection of the bus switch with one made from cfg.
func (a *runtime) connectMQTT(ctx context.Context, cfg config.Config) {
	if cfg.MQTTURL == "" {
		a.sw.Replace(nil, nil)
		a.broker.SetHost("")
		a.log.Info("MQTT is off (no broker URL); health uses HTTP polling only")
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	bus, err := mqttbus.Connect(cctx, mqttbus.Options{
		BrokerURL: cfg.MQTTURL, Username: cfg.MQTTUser, Password: cfg.MQTTPassword, FullTopic: cfg.MQTTFullTopic,
		Prefixes: mqttPrefixes, Known: a.mqttKnown.Known,
		OnDropped: func(reason string) { a.svc.Std.MQTTDropped.With(reason).Inc() },
		AllowAddr: runtimeBrokerAddrAllowed, CACerts: cfg.MQTTCA,
	})
	if err != nil {
		cancel()
		a.log.Error("MQTT broker settings are not usable; MQTT stays as it was", "err", err)
		return
	}
	a.sw.Replace(bus, cancel)
	a.broker.SetHost(cfg.MQTTURL)
	a.log.Info("MQTT connection configured", "broker", netaddr.URLHost(cfg.MQTTURL))
}

// mqttSeenTries bounds how often onMQTTSeen re-reads a record that an edit changed under it.
const mqttSeenTries = 3

// onMQTTSeen records that a device reports to our broker (spec 6.4). The record is read and
// written back as a compare-and-set (inventory.UpdateIf), because inventory.Update replaces the
// whole record, credentials included, with what it is given: a person's edit that lands between
// the read and the write must not be undone by this background flag (#502). The health tracker
// calls this once per device and run, so a conflict re-reads and tries again instead of dropping
// the capability until the next restart.
func (a *runtime) onMQTTSeen(id model.DeviceID, topic string) {
	ctx, cancel := context.WithTimeout(a.bgContext, 10*time.Second)
	defer cancel()
	for range mqttSeenTries {
		d, err := a.svc.Inventory.Get(ctx, id)
		if err != nil || d.MQTT == model.MQTTOurs || d.Topic != topic {
			return
		}
		next := d
		next.MQTT = model.MQTTOurs
		err = a.svc.Inventory.UpdateIf(ctx, "system", d, next)
		if !errors.Is(err, inventory.ErrConflict) {
			if err != nil {
				a.log.Warn("record MQTT capability", "device", id, "err", err)
			}
			return
		}
	}
	a.log.Warn("record MQTT capability: the device kept changing, not recorded", "device", id)
}

// setupDecoder finds out whether decode-config is usable and which version it is.
func (a *runtime) setupDecoder(ctx context.Context) error {
	cfg := a.cfg
	if cfg.DecoderPath == "" {
		return nil
	}
	if _, err := os.Stat(cfg.DecoderPath); err != nil {
		a.log.Info("decode-config not found; backups keep the raw dump only", "path", cfg.DecoderPath)
		return nil //nolint:nilerr // a missing decoder is optional, not an error
	}
	tmp := filepath.Join(cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fmt.Errorf("decoder temp dir: %w", err)
	}
	d := backup.NewExecDecoder(cfg.DecoderPath, tmp)
	if v, err := d.Version(ctx); err == nil {
		a.decoder, a.dec = v, d
	} else {
		a.log.Warn("decode-config is not usable; backups keep the raw dump only", "path", cfg.DecoderPath, "err", err)
	}
	return nil
}

// logStarting is the first info line: the running version, readable without the image tag (#73).
func (a *runtime) logStarting() {
	dec := a.decoder
	if dec == "" {
		dec = "none"
	}
	a.log.Info("tasmofleet starting", "version", DisplayVersion(), "build", Version, "go", goruntime.Version(), "decoder", dec)
}

func (a *runtime) setupBackups(ctx context.Context) error {
	cfg := a.cfg
	dec := a.dec
	m, err := backup.New(backup.Options{
		DataDir: cfg.DataDir, Devices: fwDevices{a.svc.Store, a.fw}, Store: a.svc.Store, Client: a.svc.Client, Decoder: dec,
		Keep: cfg.BackupKeep, MaxAge: cfg.BackupMaxAge, Audit: a.svc.Audit, Events: a.svc.Hub, Log: a.log,
	})
	if err != nil {
		return err
	}
	a.backups = m
	// 0.18 moved backups from backups/<device-id>/ to hostname directories. This
	// runs before the scheduler and any backup; it only moves files whose
	// checksum matches and never deletes one. A failure is logged, not fatal.
	if _, err := m.MigrateLayout(ctx); err != nil {
		a.log.Error("backup layout migration failed; existing backups stay readable where they are", "err", err)
	}
	return nil
}

func (a *runtime) setupFirmware() error {
	cfg := a.cfg
	if cfg.FWBaseURL == "" {
		return nil
	}
	srcs, err := buildSources(cfg.FWSources)
	if cfg.FWUpstreamOverride != "" {
		var src firmware.Source
		if src, err = overrideSource(cfg.FWUpstreamOverride); err == nil {
			srcs = []firmware.Source{src}
			a.log.Warn("FIRMWARE_UPSTREAM_OVERRIDE is set: the official firmware sources are NOT used (tests and development only)", "url", cfg.FWUpstreamOverride)
		}
	}
	if err != nil {
		return err
	}
	a.fwSource, a.fwFeed = sourceText(srcs)
	st := a.svc.Store
	c, err := firmware.New(firmware.Options{
		Dir: filepath.Join(cfg.DataDir, "firmware"), Sources: srcs, BaseURL: cfg.FWBaseURL,
		CrossCheck: len(srcs) > 1, AllowSingleSource: cfg.FWAllowSingleSource,
		HTTPClient: firmwareClient(),
		Inspect: func(header []byte) (model.ChipFamily, error) {
			info, err := fwselect.InspectImage(header)
			return info.Family, err
		},
		InUseBy: jobsByArtifact(st),
		Logger:  a.log,
		// The background refresh keeps the index fresh, so reads must not
		// refetch on their own earlier (see firmware_refresh.go).
		IndexTTL: indexTTL(cfg.FWRefreshInterval),
	}, st)
	if err != nil {
		return err
	}
	a.cache = c
	a.startFirmwareRefresh()
	return nil
}

// onFirmwareRequest logs device downloads; the OTA engine consumes the same
// hint once it is wired.
func (a *runtime) onFirmwareRequest(e firmware.RequestEvent) {
	a.log.Info("firmware request", "component", "firmware", "remote", e.RemoteIP, "method", e.Method,
		"release", e.Release, "file", e.Filename, "status", e.Status, "bytes", e.Bytes)
	// A served image proves the device reaches the firmware server (D11). HEAD and refusals prove nothing.
	if e.Method == http.MethodGet && e.Status == http.StatusOK && e.Release != "" {
		a.learnFWReach(func(ctx context.Context, l *FWReachLearner) error {
			return l.NoteYesFromIP(ctx, e.RemoteIP, FWReachSourceFirmwareServer)
		})
	}
}

// learnFWReach runs one fwreach write in the background: the callers sit on a device-facing
// request or the OTA engine's notifier and must not wait for the database.
func (a *runtime) learnFWReach(f func(ctx context.Context, l *FWReachLearner) error) {
	if a.fwReach == nil {
		return
	}
	a.bgWG.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(a.bgContext), fwReachTimeout)
		defer cancel()
		if err := f(ctx, a.fwReach); err != nil {
			a.log.Warn("firmware reach not recorded", "component", "fwreach", "err", err)
		}
	})
}

// proxy describes the trusted proxies and the external URL. Cookies follow
// the scheme of each request (TLS listener or trusted X-Forwarded-Proto),
// not PublicURL.
func (a *runtime) proxy() httpx.Proxy {
	return httpx.Proxy{TrustedProxies: a.cfg.TrustedProxies, PublicURL: a.cfg.PublicURL, BasePath: a.cfg.BasePath}
}

func (a *runtime) setupAuth(ctx context.Context) error {
	cfg := a.cfg
	a.pages = web.NewPages()
	key, err := auth.LoadOrCreateKey(cfg.DataDir)
	if err != nil {
		return err
	}
	s, err := auth.New(auth.Options{
		SecretKey: key, DataDir: cfg.DataDir, Recheck: cfg.OIDCRecheck,
		Mode:  cfg.AuthMode,
		Proxy: a.proxy(),
		OIDC: auth.OIDCOptions{
			Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecret: cfg.OIDCClientSecret, Scopes: cfg.OIDCScopes,
			GroupsClaim: cfg.OIDCGroupsClaim, UsernameClaim: cfg.OIDCUsernameClaim, NameClaim: cfg.OIDCNameClaim, DisplayName: cfg.OIDCDisplayName, PostLogoutURL: cfg.OIDCPostLogoutURL,
		},
		Header: auth.HeaderOptions{
			User: cfg.HeaderUser, Name: cfg.HeaderName, Email: cfg.HeaderEmail, Groups: cfg.HeaderGroups,
			GroupsSep: cfg.HeaderGroupsSep, LogoutURL: cfg.HeaderLogoutURL,
		},
		Roles: auth.RoleMapping{
			AdminGroups: cfg.AdminGroups, OperatorGroups: cfg.OperatorGroups,
		},
		LocalLogin: cfg.LocalLogin,
		Sessions:   a.svc.Store, LocalUsers: a.svc.Store, Directory: a.svc.Store, Audit: a.svc.Audit, AuditLog: a.svc.Store,
		Idle: cfg.SessionIdle, Max: cfg.SessionMax,
		Pages: a.pages,
	})
	if err != nil {
		return err
	}
	if created, err := s.EnsureInitialAdmin(ctx, cfg.InitialAdminPassword); err != nil {
		return fmt.Errorf("initial admin: %w", err)
	} else if created {
		a.log.Warn("initial admin account created; it must change its password at the first sign-in", "user", auth.InitialAdminName)
	}
	a.authSvc = s
	a.goBG("auth", func() error { s.Run(a.bgContext); return nil })
	return nil
}

// ready reports the readiness of the pieces /readyz covers.
func (a *runtime) ready(ctx context.Context) error {
	if err := a.svc.Store.Ping(ctx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if !a.authSvc.Ready() {
		return errors.New("oidc discovery not finished")
	}
	if a.cache != nil && !a.fwUp.Load() {
		return errors.New("firmware listener not up")
	}
	return nil
}

// metricsHandler serves /metrics behind the master switch (N19, read live from
// the settings) and the token / local-scraper gate.
func (a *runtime) metricsHandler() http.Handler {
	return metricsSwitch(func() bool { return a.svc.Sys.Snapshot().MetricsEnabled },
		metricsGate(func() string { return a.svc.Sys.Snapshot().MetricsToken }, a.svc.Metrics.Handler()))
}

// handlers builds the UI once and the chain of each listener around it: the direct listener's (handler)
// and, with INGRESS_LISTEN, the ingress listener's (ingressHandler; nil without it). One UI, so its
// per-instance state (event stream users, rate limits, the principals cache) is shared by both.
func (a *runtime) handlers() (direct, ingress http.Handler, err error) {
	ui, err := web.Handler(a.webDeps(a.authSvc))
	if err != nil {
		return nil, nil, err
	}
	if direct, err = a.handler(ui); err != nil {
		return nil, nil, err
	}
	if a.cfg.IngressListen != "" {
		if ingress, err = a.ingressHandler(ui); err != nil {
			return nil, nil, err
		}
	}
	return direct, ingress, nil
}

// healthRoutes are /healthz and /readyz, on both listeners.
func (a *runtime) healthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := a.ready(r.Context()); err != nil {
			a.log.Warn("not ready", "err", err)
			http.Error(w, "not ready\n", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
}

// handler is the chain of the direct listener (LISTEN): the sign-in of AUTH_MODE, TRUSTED_PROXIES.
func (a *runtime) handler(ui http.Handler) (http.Handler, error) {
	cfg := a.cfg
	mux := http.NewServeMux()
	a.healthRoutes(mux)
	if a.svc.Sys.Snapshot().MetricsToken == "" { // effective: environment or settings page
		a.log.Warn("no metrics token is set: /metrics answers local scrapers only (set one on the settings page)")
	}
	mux.Handle("GET /metrics", a.metricsHandler())
	routes := a.authSvc.Routes()
	for _, p := range a.authSvc.MountPaths() {
		mux.Handle(p, routes)
	}
	mux.Handle("/", ui)

	var formActions []string
	if cfg.AuthMode == auth.ModeOIDC {
		if u, err := url.Parse(cfg.OIDCIssuer); err == nil && u.Host != "" {
			formActions = append(formActions, u.Scheme+"://"+u.Host)
		}
	}
	sec, err := httpx.SecurityHeaders(nil, formActions)
	if err != nil {
		return nil, err
	}
	var origins []string
	if cfg.PublicURL != "" {
		origins = append(origins, cfg.PublicURL)
	}
	guard, err := newUnsafeGuard(a.authSvc, a.pages, origins)
	if err != nil {
		return nil, err
	}
	h := a.countRequests(mux)
	h = guard(h)
	h = a.authSvc.Middleware(h)
	h = sec(h)
	h = httpx.AccessLog(a.log, h)
	h = a.proxy().Middleware(h)
	return h, nil
}

// ingressHandler is the chain of the Home Assistant ingress listener (#443). It differs from handler
// only in authentication and proxy trust: the only trusted peer is INGRESS_PEER (forwarded headers such
// as X-Ingress-Path only from there), and auth.Service.Ingress signs every request in from the
// Supervisor's headers instead of a session. No sign-in, sign-out or setup routes and no /metrics.
func (a *runtime) ingressHandler(ui http.Handler) (http.Handler, error) {
	peer := a.cfg.IngressPeer
	mux := http.NewServeMux()
	a.healthRoutes(mux)
	routes := a.authSvc.Routes()
	for _, p := range a.authSvc.IngressMountPaths() {
		mux.Handle(p, routes)
	}
	mux.Handle("/", ui)
	sec, err := httpx.SecurityHeaders(nil, nil)
	if err != nil {
		return nil, err
	}
	guard, err := newUnsafeGuard(a.authSvc, a.pages, nil)
	if err != nil {
		return nil, err
	}
	h := a.countRequests(mux)
	h = guard(h)
	h = a.authSvc.Ingress(peer, "/healthz", "/readyz", "/static/", "/favicon.ico")(h) // as public as on the direct listener
	h = sec(h)
	h = httpx.AccessLog(a.log, h)
	h = httpx.Proxy{TrustedProxies: []netip.Prefix{netip.PrefixFrom(peer, peer.BitLen())}}.Middleware(h)
	return h, nil
}

// countRequests feeds tasmofleet_http_requests_total with the matched route
// pattern (low cardinality) and the status code.
func (a *runtime) countRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		route := r.Pattern // set in place by the innermost ServeMux that matched
		if route == "" {
			route = "unmatched"
		}
		a.svc.Std.HTTPRequests.With(route, strconv.Itoa(rec.status)).Inc()
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach Flush (SSE).
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// firmwareClient never uses an environment proxy: the per-hop host allowlist
// checks the target URL, so a proxy could otherwise read or rewrite firmware
// downloads.
func firmwareClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the default transport is an *http.Transport
	t.Proxy = nil
	return &http.Client{Timeout: 2 * time.Minute, Transport: t}
}

// webDeps is what the UI needs: its Guard (auth.Service) and the services behind it.
func (a *runtime) webDeps(guard web.Guard) web.Deps {
	mqttState := func() string {
		switch {
		case !a.sw.Enabled():
			return "disabled"
		case a.bus.Connected():
			return "connected"
		default:
			return "disconnected"
		}
	}
	deps := web.Deps{
		Guard: guard, Inventory: a.svc.Inventory, Locations: a.svc.Inventory, Health: a.tracker, ProbeHTTP: a.probeHTTP, Stability: a.svc.Store, Backups: a.backups,
		Prober: a.svc.Prober, DeviceNames: a.svc.Store, BuildMemory: a.svc.Store, BuildLinks: a.svc.Store, FWReach: a.fwReach, MQTTPasswords: a.svc.Store, History: a.svc.Store, Audit: a.svc.Store, Recorder: a.svc.Audit,
		Jobs: a.svc.Store, Batches: a.svc.Store, Artifacts: a.svc.Store, Prefs: a.svc.Store, Principals: a.svc.Store, Database: a.svc.Store, Hub: a.svc.Hub, Version: DisplayVersion(), DecoderVersion: a.decoder, MQTT: mqttState,
		Pages: a.pages, FirmwareSource: a.fwSource, FirmwareFeed: a.fwFeed,
	}
	if a.brokerHost != nil {
		deps.RefreshFailure = a.brokerHost.outcomes.Failure // why the last background refresh failed (#818)
	}
	deps.MQTTBroker = a.svc.Broker
	deps.MQTTConnectError = a.mqttConnectError
	deps.FirmwareChecked = a.followAfterManualCheck
	// What the device page says of the firmware a device runs now (#1328): the same overlay backups, the policy and the
	// network read follow, not the stored variant (an identity read from limited firmware is never stored, #558).
	deps.FirmwareVariant = func(d model.Device) string { return a.fw.effective(d).Identity.Variant }
	deps.MQTTStatus = func() web.BrokerInfo { // nil-safe: the bar says nothing about a broker that was never started
		if a.broker == nil {
			return web.BrokerInfo{}
		}
		return a.broker.Status()
	}
	deps.ScheduledBackup = func() web.BackupRunInfo {
		if a.backupRun == nil {
			return web.BackupRunInfo{}
		}
		return a.backupRun.Status()
	}
	deps.BackupFleet = a.fleetBackups()
	if a.snapshots != nil {
		deps.Snapshots = a.snapshots
		deps.SnapshotNow = a.snapshotNow
		deps.SnapshotMissed = func(ctx context.Context) (time.Time, error) {
			_, missed, err := a.svc.Store.SnapshotRunTimes(ctx)
			return missed, err
		}
	}
	if a.pwFleet != nil {
		deps.PasswordFleet = a.pwFleet
		deps.PasswordTest = a.svc.Router
	}
	deps.MQTTOnly = a.onlyOverMQTT
	deps.KnownMQTTOnly = a.knownOnlyOverMQTT
	if a.templates != nil {
		deps.Templates = a.templates
	}
	if a.facts != nil {
		deps.Transport = webFacts{a.facts} // the router\'s own view: the card shows what the router decides
		deps.TypedRoutes = a.typedRoutes
	}
	deps.DefaultDevicePassword = func() string { return a.svc.Sys.Snapshot().DeviceDefaultPassword }
	deps.CRWarnPercent = func() int { return a.svc.Sys.Snapshot().CRWarnPercent }
	// Simple mode (#1051) follows the stored UI_MODE live; any other value is Full, so nothing is hidden.
	deps.SimpleMode = func() bool { return a.svc.Sys.Snapshot().UIMode == config.UIModeSimple }
	if a.tracker != nil {
		deps.StaleAfter = a.tracker.StaleAfter
	}
	g := deviceGuard{locks: a.deviceLocks(), jobs: a.svc.Store, holds: a.fwHolds}
	if a.deviceCmd != nil {
		deps.DeviceCmd = lockedDeviceCmd{DeviceCmd: a.deviceCmd, g: g}
	}
	if a.builder != nil { // a typed nil in the interface would be "set": the pages ask the service whether it is on
		deps.Builder = a.builder
	}
	if a.engine != nil {
		deps.OTA, deps.Firmware = lockedOTA{OTA: a.engine, g: g}, a.cache
		if a.deviceCmd != nil {
			deps.CommandBatch = lockedCommandBatch{e: a.engine, g: g}
		}
		deps.BackupBatch = lockedBackupBatch{e: a.engine, g: g}
		if a.policy != nil {
			deps.PolicyFix = lockedPolicyFix{e: a.engine, g: g}
		}
	}
	if s := a.settingsDep(); s != nil {
		deps.Settings = lockedSettings{SettingsService: s, g: g, onBroker: a.brokerHost.later}
	}
	deps.Policy = a.policy
	deps.Import = a.svc.Importer()
	deps.Discovery = a.discovery
	deps.SysConfig = a.svc.Sys
	if a.notifier != nil {
		deps.Notify = a.notifier
	}
	if a.push != nil {
		deps.Push = a.push
	}
	deps.PolicyRules = a.rules
	deps.PolicyLivePause = a.livePause
	deps.Setup = newSetupService(a.svc.Sys)
	if a.restore != nil {
		deps.Restore = a.restore
	}
	return deps
}
