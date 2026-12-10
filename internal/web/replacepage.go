package web

import (
	"fmt"
	"strings"

	"github.com/a-h/templ"

	"net"
	"net/http"
	"strconv"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The Replace device tab (design v2 screen "device", tab "replace", WP P10): pick the new
// device, preview what moves onto it, then start the replacement with one acknowledgement.

// replaceView is the tab, before and after the preview.
type replaceView struct {
	Base, CSRF  string
	Head        templ.Component
	Device      model.Device
	OldLine     string // "192.168.20.22 · ESP32"
	Error       string
	Refusal     *ui.BannerData // the refusal as a banner above the card (Error words it), with its one action
	Missing     bool           // the acknowledgement was not ticked
	Targets     []ui.Option
	Address     string // typed address (no candidate list, or "another address")
	Port        string
	Backups     []ui.Option // the dumps to choose from, newest first
	PreviewHref string      // the form's GET address
	// The preview
	Preview    bool
	Copied     []ui.KVRow
	NotCopied  []ui.KVRow // Key: what, Value: why
	Warnings   []string
	Files      *replaceFiles // the files row among the copied items; nil without files to write
	Checks     []string      // the always-on copy options
	Hidden     []ui.KVRow    // the confirmed form's fields
	Ack        ui.Stamped
	StartHref  string
	CancelHref string
}

// replaceFiles is the "Files (6, written first)" row of the preview, shown after the Wi-Fi row.
type replaceFiles struct {
	Key   string
	At    int // index in Copied before which the row is shown
	Names []fileRowView
}

// targetValue is a candidate as the select sends it.
func targetValue(addr string, port int) string {
	if port == 0 {
		return addr
	}
	return net.JoinHostPort(addr, strconv.Itoa(port))
}

func (h *handler) renderReplace(w http.ResponseWriter, r *http.Request, status int, p replacePage) {
	v := h.view(r, "Replace "+p.Device.Name, "device", nil)
	d := p.Device
	rv := replaceView{Base: v.Base, CSRF: v.CSRF, Device: d, Error: p.Error, Address: p.Address, Port: p.Port,
		PreviewHref: fmt.Sprintf("%s/devices/%d/replace/preview", v.Base, d.ID),
		CancelHref:  fmt.Sprintf("%s/devices/%d/replace", v.Base, d.ID)}
	if rv.Error == needConfirm {
		rv.Error, rv.Missing = "", true
	}
	if rv.Error != "" {
		rv.Refusal = h.replaceBanner(r, v.Base, d, p)
	}
	rv.Head = deviceHeader(h.tabsOf(r, v, d, "replace"))
	rv.Checks = []string{"Copy name, topic and MQTT settings", "Copy rules and timers", "Copy Wi-Fi name and password", "Keep this device’s history"}
	rv.OldLine = d.Address
	if d.Identity.Family != "" {
		rv.OldLine += " · " + string(d.Identity.Family)
	}
	chosen := targetValue(p.Address, atoiOr0(p.Port))
	for _, c := range p.Candidates {
		val := targetValue(c.Address, c.Port)
		label := val
		if c.MAC != "" {
			label = c.MAC + " · " + val
		}
		rv.Targets = append(rv.Targets, ui.Option{Value: val, Label: label, Checked: val == chosen})
	}
	if len(rv.Targets) > 0 && p.Address != "" && !anyChecked(rv.Targets) {
		rv.Targets = nil // a typed address that is not in the list: show the fields
	}
	var dumps []model.Backup
	if p.Preview != nil {
		dumps = p.Preview.Dumps
	} else if list, err := h.d.Backups.List(r.Context(), d.ID); err == nil { // newest first
		for _, b := range list {
			if b.Kind == model.BackupConfigDump {
				dumps = append(dumps, b)
			}
		}
	} else {
		h.log.WarnContext(r.Context(), "replace: backups", "err", err) // only the backup choice goes
	}
	sel := p.Backup
	if p.Preview != nil {
		sel = p.Preview.Backup.ID
	}
	for i, b := range dumps {
		label := ui.StampText(b.TakenAt, ui.StampDateTime) // an option holds text only
		if b.Version != "" {
			label += " · Tasmota " + b.Version
		}
		if p.Preview != nil && p.Preview.DumpFiles[b.ID] != "" {
			label += " · " + p.Preview.DumpFiles[b.ID]
		}
		if i == 0 {
			label += " · newest"
		}
		rv.Backups = append(rv.Backups, ui.Option{Value: bkStr(b.ID), Label: label, Checked: b.ID == sel || (sel == 0 && i == 0)})
	}
	if pv := p.Preview; pv != nil {
		rv.Preview = true
		rv.StartHref = fmt.Sprintf("%s/devices/%d/replace", v.Base, d.ID)
		c := pv.Carries
		rv.Copied = append(rv.Copied, ui.KVRow{Key: "Name and history", Value: d.Name + " (the entry keeps its tags, notes and history)"},
			ui.KVRow{Key: "Backup", At: pv.Backup.TakenAt, Tail: " · Tasmota " + pv.Backup.Version, Mono: true})
		if c.Known {
			rv.Copied = append(rv.Copied,
				ui.KVRow{Key: "Hostname", Value: orNotSet(c.Hostname), Mono: true},
				ui.KVRow{Key: "IP address", Value: staticOrDHCP(c.StaticIP), Mono: true},
				ui.KVRow{Key: "MQTT topic and client", Value: orNotSet(c.MQTTTopic) + " · " + orNotSet(c.MQTTClient), Mono: true},
				ui.KVRow{Key: "Wi-Fi", Value: ssidText(c.SSIDs), Mono: true},
				ui.KVRow{Key: "Module and template", Value: moduleText(c.HasModule, c.Module, c.HasTemplate, c.Template, c.TemplateIOs), Mono: true})
		} else {
			rv.Copied = append(rv.Copied, ui.KVRow{Key: "Settings", Value: "the whole configuration (this backup has no decoded copy, so the details cannot be shown)"})
		}
		rv.NotCopied = []ui.KVRow{{Key: "MAC address", Value: "Belongs to the hardware: the entry records " + pv.New.MAC}}
		nFiles := len(pv.Files.Files)
		if pv.Files.Restores() {
			rv.Files = &replaceFiles{Key: fmt.Sprintf("Files (%d, written first)", nFiles), At: len(rv.Copied) - 1}
			if !c.Known {
				rv.Files.At = len(rv.Copied)
			}
			for _, f := range pv.Files.Files {
				rv.Files.Names = append(rv.Files.Names, fileRowView{Name: f.Name(), PrivateKey: f.PrivateKey})
			}
		} else if pv.Files.Why != "" {
			key := "Files"
			if nFiles > 0 {
				key = fmt.Sprintf("Files (%d)", nFiles)
			}
			rv.NotCopied = append(rv.NotCopied, ui.KVRow{Key: key, Value: sentence(pv.Files.Why)})
		}
		for _, n := range pv.Files.NotStored {
			why := "Listed in the backup, not stored (" + strings.ToLower(n.Reason) + "). Copy it in the device's file manager if you need it."
			if strings.Contains(n.Reason, "1 MiB") {
				why = "Over 1 MiB: listed in the backup, not stored. Copy it in the device's file manager if you need it."
			}
			rv.NotCopied = append(rv.NotCopied, ui.KVRow{Key: strings.TrimPrefix(n.Path, "/") + " (" + humanBytes(n.Size) + ")", Value: why})
		}
		rv.NotCopied = append(rv.NotCopied,
			ui.KVRow{Key: "Firmware", Value: "The new device keeps Tasmota " + pv.New.Identity.Version},
			ui.KVRow{Key: "Its factory configuration", Value: factoryText(pv.Files.Restores())})
		// The old-device rule is the page's one bold line (replaceOldRule), not a warning; what stays here is what the
		// person agrees to by starting.
		rv.Warnings = append(rv.Warnings, "The old credentials come back on the new device. The upload is plain HTTP on your device network.")
		if pv.Detail != "" {
			rv.Warnings = append(rv.Warnings, sentence(pv.Detail))
		}
		rv.Hidden = []ui.KVRow{{Key: "address", Value: p.Address}, {Key: "port", Value: p.Port}, {Key: "backup", Value: bkStr(pv.Backup.ID)}, {Key: "files", Value: strconv.Itoa(confirmedFiles(pv.Files))},
			{Key: "expect_mac", Value: pv.New.MAC}} // R21: the start is bound to the board this preview names
		if pv.Major {
			rv.Hidden = append(rv.Hidden, ui.KVRow{Key: "major_ok", Value: "1"})
		}
		if pv.Family {
			rv.Hidden = append(rv.Hidden, ui.KVRow{Key: "family_ok", Value: "1"})
		}
		old := "the old device"
		if pv.Old.MAC != "" {
			old = pv.Old.MAC
		}
		receives := "the configuration"
		if pv.Files.Restores() {
			receives = "the " + filesPlural(nFiles) + " and the configuration"
		}
		ack := ui.Stamped{Lead: "I understand that the new device (" + pv.New.MAC + ") is backed up first, then receives " + receives + " of the backup of ",
			At: pv.Backup.TakenAt, Tail: " and restarts, that " + d.Name + " then stands for it instead of " + old + ", and that the old credentials come back"}
		if pv.Major {
			ack.Tail += "; that the backup is from another firmware major version"
		}
		if pv.Family {
			ack.Tail += "; and I confirm the chip family of the old device matches the new one"
		}
		ack.Tail += "."
		rv.Ack = ack
	}
	h.headPage(w, r, status, "replace", v, d, replaceTab(rv))
}

func atoiOr0(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func anyChecked(opts []ui.Option) bool {
	for _, o := range opts {
		if o.Checked {
			return true
		}
	}
	return false
}

func orNotSet(s string) string {
	if s == "" {
		return "not set"
	}
	return s
}

func staticOrDHCP(ip string) string {
	if ip == "" {
		return "DHCP"
	}
	return ip + " (static: the new device takes this address)"
}

func ssidText(ssids []string) string {
	if len(ssids) == 0 {
		return "none"
	}
	s := ""
	for i, x := range ssids {
		if i > 0 {
			s += ", "
		}
		s += x
	}
	return s + " (passwords come along, not shown)"
}

func moduleText(hasModule bool, module int, hasTemplate bool, name string, ios int) string {
	s := ""
	if hasModule {
		s = "module " + strconv.Itoa(module)
	}
	if hasTemplate {
		if s != "" {
			s += ", "
		}
		t := "(unnamed)"
		if name != "" {
			t = "“" + name + "”"
		}
		s += "template " + t + ", " + plural(ios, "GPIO") + " assigned"
	}
	if s == "" {
		return "not set"
	}
	return s
}

// factoryText says what the safety backup of the new board gives back: a rollback restores its
// settings and files but never deletes a file the restore added.
func factoryText(withFiles bool) string {
	if withFiles {
		return "Backed up first, so it can be put back (files the board did not have before stay on it)"
	}
	return "Backed up first, so it can be put back"
}

// replaceBanner is the refusal above the card: its text, and the one action the kind of refusal has. The link to the
// other device is display only: the request is never changed by it.
func (h *handler) replaceBanner(r *http.Request, base string, d model.Device, p replacePage) *ui.BannerData {
	b := &ui.BannerData{Tone: ui.ToneDanger, Text: p.Error, Alert: true}
	switch p.Link {
	case linkNone:
	case linkBackups:
		b.Action = &ui.Btn{Label: "Open Backups", Href: base + devPath(d.ID, "/backups")}
	case linkOther:
		if o, ok := h.otherDeviceAt(r, d, p.Address, p.Port); ok {
			b.Text += " TasmoFleet has “" + o.Name + "” at this address."
			b.Action = &ui.Btn{Label: "Open the entry at this address", Href: base + devPath(o.ID, "")}
		}
	}
	return b
}

// otherDeviceAt finds the one inventory entry, other than old, that sits at exactly this address and port. restore
// refuses by MAC first and tells the page nothing more, so the entry found here is the one stored at the address,
// not necessarily the device that was refused (a known board that moved to this address is another entry). The
// button therefore claims the address only. Two entries at the address, another stored address, a DNS name that
// resolves to a stored IP or a failed read give no match and no link.
func (h *handler) otherDeviceAt(r *http.Request, old model.Device, address, port string) (model.Device, bool) {
	devs, err := h.d.Inventory.List(r.Context())
	if err != nil {
		h.log.WarnContext(r.Context(), "replace: inventory for the refusal link", "err", err)
		return model.Device{}, false
	}
	want := atoiOr0(port)
	if want == 0 {
		want = 80
	}
	var found []model.Device
	for _, o := range devs {
		have := o.Port
		if have == 0 {
			have = 80
		}
		if o.ID != old.ID && o.Address == address && have == want {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		return model.Device{}, false
	}
	return found[0], true
}
