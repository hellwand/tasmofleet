package web

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/config"
	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// SetupService backs the first-run setup. Optional: without it there is no setup page.
type SetupService interface {
	// Done reports whether the setup was finished or skipped, and only that: configured device networks are
	// NetworksConfigured, because a new installation whose container sets them is still new (#1378).
	Done() bool
	// Finish records that the setup is over.
	Finish(ctx context.Context, actor string) error
	// Suggestions are private subnets of the machine's own interfaces. They are only
	// suggestions: nothing is configured until the admin saves them.
	Suggestions() []netip.Prefix
	// NetworksConfigured reports whether device networks are set (without them no device is contacted).
	NetworksConfigured() bool
}

const setupPath = "/setup"

// setupLogCommand is the command that shows the setup link on Docker (setup step 1, #1111). Its last word is the
// container's name, an identifier (the name the README's docker run and compose examples give the container),
// not the product name in text; the token is never shown on a page.
const setupLogCommand = "docker logs tasmofleet"

func (h *handler) registerSetup(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.Setup == nil || h.d.SysConfig == nil {
		return
	}
	route("GET "+setupPath, adm, h.setupPage)
	route("POST "+setupPath+"/mqtt-test", adm, h.setupMQTTTest)
	route("POST "+setupPath+"/finish", adm, h.setupFinish)
}

// setupPage is the last step of the first-run wizard (design v2 "setup", step 3 "Basic
// settings"): the setup token and the admin account (steps 1 and 2, N12) are done when an admin
// can open it. One form: the device networks, the broker, and whether to scan when finishing.
type setupPage struct {
	Base, CSRF      string
	Version, Host   string // the card's footer
	Networks        string // DEVICE_NETWORKS as typed or stored, else the suggestion
	NetworksHelp    string // the help text of the field in System settings, so both pages say the same
	Suggested       string // comma separated suggestions, shown as a proposal only
	NetworksStored  bool   // the field holds the stored value (the container's, or an earlier save), not a suggestion
	MQTT            sysMQTT
	MQTTUser        string
	MQTTHasPassword bool
	MQTTResult      string
	Scan            bool // scan the networks when finishing: ticked beforehand when the field holds a range (#1325)
	CanScan         bool // discovery is available
	Error           string
	Errors          map[string]string
}

// setupFocusOrder are the settings the setup may change, in the order of their inputs on the page: the first refused
// one takes the focus.
var setupFocusOrder = []string{"MQTT_URL", "MQTT_USER", "MQTT_PASSWORD", "DEVICE_NETWORKS"}

// setupKeys are the settings the setup may change; each has an input on the page, where its refusal is shown.
var setupKeys = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range setupFocusOrder {
		m[k] = true
	}
	return m
}()

// refusedCount is how many refused settings the page shows at an input (the summary's number).
func (p setupPage) refusedCount() int {
	n := 0
	for k := range p.Errors {
		if setupKeys[k] {
			n++
		}
	}
	return n
}

// refusedBanner is the message for a refusal that has no input on this page (a cross-check that names another
// setting), so it never disappears; "" when every refusal sits at an input.
func (p setupPage) refusedBanner() string {
	return refusedStray(p.Errors, func(k string) bool { return setupKeys[k] }, p.refusedCount() >= 2)
}

func (h *handler) setupData(r *http.Request, posted, errs map[string]string) setupPage {
	p := setupPage{Base: httpBase(r), CSRF: h.d.Guard.CSRFToken(r), Version: h.d.Version, Host: r.Host,
		Errors: errs, CanScan: h.d.Discovery != nil}
	var sugg []string
	for _, s := range h.d.Setup.Suggestions() {
		sugg = append(sugg, s.String())
	}
	p.Suggested = strings.Join(sugg, ",")
	if f, ok := sysconfig.Lookup("DEVICE_NETWORKS"); ok {
		p.NetworksHelp = strings.TrimSpace(f.Help)
	}
	url := ""
	for _, st := range h.d.SysConfig.State() {
		switch st.Key {
		case "DEVICE_NETWORKS":
			p.Networks = st.Value
			p.NetworksStored = st.Value != ""
		case "MQTT_URL":
			url = st.Value
		case "MQTT_USER":
			p.MQTTUser = st.Value
		case "MQTT_PASSWORD":
			p.MQTTHasPassword = st.HasValue
		}
	}
	if v, ok := posted["DEVICE_NETWORKS"]; ok {
		p.Networks = v
		p.NetworksStored = false
	}
	if v, ok := posted["MQTT_URL"]; ok {
		url = v
	}
	if v, ok := posted["MQTT_USER"]; ok {
		p.MQTTUser = v
	}
	if p.Networks == "" {
		p.Networks = p.Suggested
	}
	p.MQTT = sysMQTTOf(url)
	if posted != nil {
		_, p.Scan = posted["scan"] // a refused form keeps the box as it was posted
	} else {
		p.Scan = scanFitsOnce(p.Networks) // nothing to scan, or a range one scan cannot cover: no promise of a scan
	}
	return p
}

func (h *handler) setupRender(w http.ResponseWriter, r *http.Request, status int, p setupPage) {
	v := h.view(r, "Set up TasmoFleet", "setup", nil)
	b, err := h.bare(r, v, setupView(p))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writePage(w, status, b)
}

func (h *handler) setupPage(w http.ResponseWriter, r *http.Request) {
	h.setupRender(w, r, http.StatusOK, h.setupData(r, nil, nil))
}

// setupForm reads the setup form: only the setup's own settings, the broker parts and the scan
// box; anything else fails the whole request. The broker parts become MQTT_URL.
func (h *handler) setupForm(w http.ResponseWriter, r *http.Request, extras ...string) (values, extra map[string]string, problem error, ok bool) {
	values, _, extra, ok = h.sysForm(w, r, false, append(extras, append([]string{"scan"}, mqttPartKeys...)...)...)
	if !ok {
		return nil, nil, nil, false
	}
	for k := range values {
		if !setupKeys[k] {
			http.Error(w, "unknown form field", http.StatusBadRequest)
			return nil, nil, nil, false
		}
	}
	return values, extra, composeMQTTURL(values, extra, h.storedMQTTURL()), true
}

// setupShown is what the page shows again after a refused form: the typed values and the box.
func setupShown(values, extra map[string]string) map[string]string {
	shown := map[string]string{}
	for k, v := range values {
		shown[k] = v
	}
	if extra["scan"] == "1" {
		shown["scan"] = "1"
	}
	return shown
}

func (h *handler) setupMQTTTest(w http.ResponseWriter, r *http.Request) {
	values, extra, problem, ok := h.setupForm(w, r)
	if !ok {
		return
	}
	p := h.setupData(r, setupShown(values, extra), nil)
	var ve *sysconfig.ValidationError
	if asValidation(problem, &ve) {
		p.Errors = ve.Fields
		h.setupRender(w, r, http.StatusUnprocessableEntity, p)
		return
	}
	test := map[string]string{}
	for _, k := range []string{"MQTT_URL", "MQTT_USER"} {
		if v, ok := values[k]; ok {
			test[k] = v
		}
	}
	msg, err := h.d.SysConfig.TestMQTT(r.Context(), sysconfig.TestRequest{Actor: actor(r), Values: test, Password: values["MQTT_PASSWORD"], StepUp: h.sysStepUp(r), Audit: h.d.Recorder, InSetup: true})
	switch {
	case err == nil:
		p.MQTTResult = msg
		h.setupRender(w, r, http.StatusOK, p)
	case asValidation(err, &ve):
		p.Errors = ve.Fields
		h.setupRender(w, r, http.StatusUnprocessableEntity, p)
	default:
		p.Error = "The connection test could not run (wait a few seconds between tests)."
		h.setupRender(w, r, http.StatusTooManyRequests, p)
	}
}

// setupFinish saves what the form holds, ends the setup and, when asked, scans the device
// networks (each range of at most /22) and shows that scan. A refused value ends nothing.
func (h *handler) setupFinish(w http.ResponseWriter, r *http.Request) {
	values, extra, problem, ok := h.setupForm(w, r)
	if !ok {
		return
	}
	err := problem
	if err == nil && extra["scan"] == "1" && h.d.Discovery != nil {
		err = h.setupScanCheck(values) // before anything is saved: a scan that cannot run ends nothing
	}
	if err == nil {
		var simple bool
		if simple, err = h.setupStartsSimple(r.Context()); simple {
			values["UI_MODE"] = config.UIModeSimple
		}
	}
	if err == nil && len(values) > 0 {
		_, err = h.d.SysConfig.Apply(r.Context(), sysconfig.Request{Actor: actor(r), Values: values, StepUp: h.sysStepUp(r), Audit: h.d.Recorder})
	}
	if err != nil {
		var ve *sysconfig.ValidationError
		if asValidation(err, &ve) {
			p := h.setupData(r, setupShown(values, extra), ve.Fields)
			h.setupRender(w, r, http.StatusUnprocessableEntity, p)
			return
		}
		h.fail(w, r, err)
		return
	}
	if err := h.d.Setup.Finish(r.Context(), actor(r)); err != nil {
		h.fail(w, r, err)
		return
	}
	if extra["scan"] == "1" && h.d.Discovery != nil {
		if cidrs := setupScanRanges(h.d.SysConfig.State()); len(cidrs) > 0 {
			if id, err := h.d.Discovery.StartScan(r.Context(), actor(r), cidrs); err == nil {
				redirect(w, r, "/discovery/scan/"+string(id))
				return
			}
			redirect(w, r, "/devices/new#card-scan") // the scan was refused (one is running): the page says why when started there
			return
		}
	}
	redirect(w, r, "/")
}

// scanTooWide is the refusal of a range the scan cannot cover (#1325). The numbers are discovery.MaxScanAddresses
// and the /22 it makes for IPv4.
const scanTooWide = "A scan covers at most /22 (1,024 addresses) per range. Enter smaller ranges or untick the scan."

// setupScanCheck refuses, with the scan ticked, a device network that one scan cannot cover. It reads the networks
// the form would leave in force (the parser and validator of the settings, nothing stored), so Finish never ends
// in a scan that quietly covers nothing. A value the settings refuse keeps their message. IPv6 networks are
// neither scanned nor refused.
func (h *handler) setupScanCheck(values map[string]string) error {
	cfg, _, err := h.d.SysConfig.Preview(values)
	if err != nil {
		return err
	}
	for _, n := range cfg.DeviceNetworks {
		if n.Addr().Is4() && !discovery.FitsOneScan(n) {
			return &sysconfig.ValidationError{Fields: map[string]string{"DEVICE_NETWORKS": scanTooWide}}
		}
	}
	return nil
}

// scanFitsOnce reports whether the field holds a network and every IPv4 range in it fits one scan, the same test
// setupScanRanges applies. The field may hold the container's value, which can be far wider than a scan (#1693).
func scanFitsOnce(networks string) bool {
	any := false
	for _, c := range strings.Split(networks, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		pf, err := netip.ParsePrefix(c)
		if err != nil {
			return false
		}
		if pf.Addr().Is4() && !discovery.FitsOneScan(pf) {
			return false
		}
		any = true
	}
	return any
}

// setupScanRanges are the stored device networks a scan may cover: IPv4, at most /22 each.
func setupScanRanges(state []sysconfig.FieldState) []netip.Prefix {
	var out []netip.Prefix
	for _, st := range state {
		if st.Key != "DEVICE_NETWORKS" {
			continue
		}
		for _, c := range strings.Split(st.Value, ",") {
			if pf, err := netip.ParsePrefix(strings.TrimSpace(c)); err == nil && pf.Addr().Is4() && discovery.FitsOneScan(pf) {
				out = append(out, pf.Masked())
			}
		}
	}
	return out
}

func asValidation(err error, target **sysconfig.ValidationError) bool { return errors.As(err, target) }

// setupInvalid marks a field the server rejected and points to its message. The first refused input in page order
// also takes the focus: the refusal is a full page render, and without it a phone shows the top of the page while the
// refused input sits below the fold.
func setupInvalid(p setupPage, key string) templ.Attributes {
	if p.Errors[key] == "" {
		return templ.Attributes{}
	}
	a := templ.Attributes{"aria-invalid": "true", "aria-describedby": "err-v." + key}
	for _, k := range setupFocusOrder {
		if p.Errors[k] != "" {
			a["autofocus"] = k == key
			break
		}
	}
	return a
}

func setupSecretHint(stored bool) string {
	if stored {
		return "unchanged (a password is stored)"
	}
	return "not set"
}

// installIsNew is the one rule for a new installation (#1693): the setup never ran and there is no device. The device
// networks do not decide it (the container may set them from the first start), and an upgraded installation, which
// already holds devices, is not new (S17). The dashboard sends an admin to the setup by it and the setup stores Simple
// by it.
func installIsNew(done bool, devices int) bool { return !done && devices == 0 }

// setupStartsSimple says whether finishing the setup stores Simple mode (#1051): a new installation starts in Simple.
// Not when the container configuration fixes the mode (the setting's own lock, the one Apply checks: Apply refuses a
// whole request that names a locked setting, and the configured mode wins), and not when the installation is not new
// (installIsNew): an upgraded installation keeps its mode, and the setup opened again by its address does not undo a
// choice. The inventory is read from the stored records; a failed read ends the setup instead of guessing a mode.
func (h *handler) setupStartsSimple(ctx context.Context) (bool, error) {
	if h.d.Setup.Done() {
		return false, nil
	}
	devs, err := h.d.Inventory.List(ctx)
	if err != nil || !installIsNew(false, len(devs)) {
		return false, err
	}
	for _, st := range h.d.SysConfig.State() {
		if st.Key == "UI_MODE" {
			return !st.Locked, nil
		}
	}
	return false, nil
}
