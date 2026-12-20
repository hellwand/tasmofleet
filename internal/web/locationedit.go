package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The expected values of a location (#1342): the Edit location page that sets them, and the Location card of a device
// that compares. Package locexpect owns the rules; nothing here asks a device anything or writes to one.

// locationForm is the Edit location page: the location as stored and what its inputs hold, which is what was typed after a
// refused save.
type locationForm struct {
	Base, CSRF string
	ID         model.LocationID
	Stored     string // the stored name
	Devices    int
	Name       string
	Values     map[string]string // by input name (locexpect.Field...)
	ErrField   string
	Err        string
}

func locationFormOf(l model.Location) locationForm {
	e := l.Expect
	return locationForm{ID: l.ID, Stored: l.Name, Devices: l.Devices, Name: l.Name, Values: map[string]string{
		locexpect.FieldBroker: e.Broker, locexpect.FieldAliases: strings.Join(e.Aliases, ", "),
		locexpect.FieldRanges: strings.Join(e.Ranges, ", "), locexpect.FieldGroupTopics: strings.Join(e.GroupTopics, ", "),
		locexpect.FieldTimezone: e.Timezone, locexpect.FieldNTP: strings.Join(e.NTP, ", "),
		locexpect.FieldLatitude: e.Latitude, locexpect.FieldLongitude: e.Longitude, locexpect.FieldOTABase: e.OTABase,
	}}
}

// field is one input of the page with its value and, when it is the refused one, its error.
func (e locationForm) field(name, label, help string, wide bool) ui.FieldData {
	f := ui.FieldData{Label: label, Name: name, Value: e.Values[name], Help: help, Wide: wide, Mono: true, Autocomplete: "off", NoAutocapitalize: true, NoSpellcheck: true}
	if name == "name" {
		f.Value, f.Mono, f.NoAutocapitalize, f.NoSpellcheck = e.Name, false, false, false
	}
	if e.ErrField == name {
		f.Error, f.Autofocus = e.Err, true
	}
	return f
}

func (h *handler) renderLocationEdit(w http.ResponseWriter, r *http.Request, status int, e locationForm) {
	v := h.view(r, "Edit "+e.Stored, "locations", nil)
	v.Crumbs = []ui.Crumb{{Label: e.Stored}}
	e.Base, e.CSRF = v.Base, v.CSRF
	h.show(w, r, status, "location-edit", v, locationEditPage(e))
}

// locationSave is op=edit. A refused value is drawn at its input with everything that was typed; a location that is gone
// is the list's banner.
func (h *handler) locationSave(w http.ResponseWriter, r *http.Request, id model.LocationID) {
	val := r.PostFormValue
	name := val("name")
	expect := model.LocationExpect{
		Broker: val(locexpect.FieldBroker), Aliases: strings.Split(val(locexpect.FieldAliases), ","),
		Ranges: strings.Split(val(locexpect.FieldRanges), ","), GroupTopics: strings.Split(val(locexpect.FieldGroupTopics), ","),
		Timezone: val(locexpect.FieldTimezone), NTP: strings.Split(val(locexpect.FieldNTP), ","),
		Latitude: val(locexpect.FieldLatitude), Longitude: val(locexpect.FieldLongitude), OTABase: val(locexpect.FieldOTABase),
	}
	err := h.d.Locations.UpdateLocation(r.Context(), actor(r), id, name, expect)
	if err == nil {
		redirect(w, r, locationsPath+"?ok=location-saved")
		return
	}
	var bad *locexpect.FieldError
	field, msg := "name", msgLocationNameInvalid
	switch {
	case errors.As(err, &bad):
		field, msg = bad.Field, msgLocationValueInvalid(bad.Field)
	case errors.Is(err, inventory.ErrLocationNameTaken):
		msg = msgLocationNameTaken
	case !errors.Is(err, inventory.ErrInvalid) || errors.Is(err, inventory.ErrUnknownLocation):
		h.locationsRefused(w, r, "edit", id, name, err)
		return
	}
	l, gerr := h.d.Locations.GetLocation(r.Context(), id)
	if gerr != nil { // the input is checked before the id, so a refused value can be of a location that is gone
		h.locationsRefused(w, r, "edit", id, name, gerr)
		return
	}
	e := locationFormOf(l)
	e.Name, e.ErrField, e.Err = name, field, msg
	for k := range e.Values {
		e.Values[k] = val(k)
	}
	h.renderLocationEdit(w, r, http.StatusUnprocessableEntity, e)
}

// locExpectLine says on a location's row which values it expects of its devices.
func locExpectLine(e model.LocationExpect) string {
	var w []string
	add := func(set bool, word string) {
		if set {
			w = append(w, word)
		}
	}
	add(e.Broker != "", "broker")
	add(len(e.Ranges) > 0, msgIPRanges(len(e.Ranges)))
	add(len(e.GroupTopics) > 0, "group topics")
	add(e.Timezone != "", "time zone")
	add(len(e.NTP) > 0, "time servers")
	add(e.Latitude != "", "coordinates")
	add(e.OTABase != "", "firmware address")
	if len(w) == 0 {
		return "No expected values"
	}
	return "Expected: " + strings.Join(w, ", ")
}

// locRowView is one compared value on the Location card; Want is empty on a row that is as expected.
type locRowView struct{ Key, Have, Want string }

// locCard is the Location card of a device: its values against what its location expects. Sig names what it shows; the
// live refresh leaves the card alone when that did not change (Unchanged), so an opened fold stays open.
type locCard struct {
	Name        string
	Tone        ui.Tone
	Badge       string
	Differ, OK  []locRowView
	Unknown     []string // whole sentences
	BackupAt    time.Time
	BackupWords string // the values read from that backup
	Off         bool
	Sig         string
	Unchanged   bool
}

var locKindWords = map[locexpect.Kind]string{
	locexpect.Broker: keyMQTTHost, locexpect.IPRange: "IP address", locexpect.GroupTopics: "Group topics",
	locexpect.Timezone: "Time zone", locexpect.Coordinates: "Coordinates", locexpect.NTP: "Time servers", locexpect.OTABase: "OTA URL",
}

// locationOf is the location the device is in; false without the service or when it cannot be read.
func (h *handler) locationOf(ctx context.Context, d model.Device) (model.Location, bool) {
	if h.d.Locations == nil {
		return model.Location{}, false
	}
	l, err := h.d.Locations.GetLocation(ctx, d.LocationID)
	if err != nil {
		h.log.WarnContext(ctx, "location not read for the device page", "device", d.ID, "err", err)
		return model.Location{}, false
	}
	return l, true
}

// locCardOf builds the Location card, nil when the location expects nothing.
func (h *handler) locCardOf(ctx context.Context, d model.Device, off bool) *locCard {
	l, ok := h.locationOf(ctx, d)
	if !ok || l.Expect.Empty() {
		return nil
	}
	f := locexpect.Facts{
		MQTTHost: d.MQTTHost, MQTTPort: d.MQTTPort, IP: d.Net.IP, GroupTopics: d.GroupTopics(), AllTopicsRead: !d.GroupTopicsReadAt().IsZero(),
		OTAURL: d.OTAURL, OTARead: !d.OTAURLReadAt.IsZero(),
	}
	if d.Net.ReadAt.IsZero() || f.IP == "" {
		f.IP = "" // a name says nothing about the range, and an IP of another address is out of date (#1404)
		if ip, err := netip.ParseAddr(d.Address); err == nil {
			f.IP = ip.String()
		}
	}
	var at time.Time
	if e := l.Expect; e.Timezone != "" || e.Latitude != "" || len(e.NTP) > 0 {
		var p policy.Place
		p, at = h.placeOf(ctx, d.ID)
		f.PlaceRead = !at.IsZero()
		f.Timezone, f.Latitude, f.Longitude, f.NTP = p.Timezone, p.Latitude, p.Longitude, p.NTP
	}
	c := locCardFrom(l.Name, locexpect.Compare(l.Expect, f), mqttHostPort(d), at)
	c.Off = off
	return &c
}

// placeOf reads the time and position setup from the newest decoded backup; a zero time when there is no usable one. A
// copy an older decoder made is passed over, as the policy does: its values may be wrong.
func (h *handler) placeOf(ctx context.Context, id model.DeviceID) (policy.Place, time.Time) {
	if h.d.Backups == nil {
		return policy.Place{}, time.Time{}
	}
	list, err := h.d.Backups.List(ctx, id)
	if err != nil {
		h.log.WarnContext(ctx, "location card: backups", "device", id, "err", err)
		return policy.Place{}, time.Time{}
	}
	var newest *model.Backup
	for i := range list {
		if list[i].Kind == model.BackupDecoded && !backup.DecodedByOlder(list[i]) && (newest == nil || list[i].TakenAt.After(newest.TakenAt)) {
			newest = &list[i]
		}
	}
	if newest == nil {
		return policy.Place{}, time.Time{}
	}
	doc, _, err := h.d.Backups.Open(ctx, newest.ID)
	if err != nil {
		h.log.WarnContext(ctx, "location card: backup unreadable", "backup", newest.ID, "err", err)
		return policy.Place{}, time.Time{}
	}
	p, ok := policy.PlaceFromDecoded(doc)
	if !ok {
		return policy.Place{}, time.Time{}
	}
	return p, newest.TakenAt
}

// locCardFrom words the checks. mqttHost is the device's broker with its port, as the Identity card shows it.
func locCardFrom(name string, checks []locexpect.Check, mqttHost string, at time.Time) locCard {
	c := locCard{Name: name}
	var unread, later, fromBackup []string // not reported yet, in the next backup, read from a backup
	for _, k := range checks {
		row := locRowView{Key: locKindWords[k.Kind], Have: k.Have}
		word := strings.ToLower(row.Key[:1]) + row.Key[1:]
		if k.Kind == locexpect.Broker || k.Kind == locexpect.IPRange || k.Kind == locexpect.OTABase {
			word = row.Key // starts with an abbreviation
		}
		if row.Have == "" {
			row.Have = "None"
		}
		if k.Kind == locexpect.Broker {
			row.Have = mqttHost
		}
		switch {
		case k.State == locexpect.Unknown && k.FromBackup:
			later = append(later, word)
			continue
		case k.State == locexpect.Unknown:
			unread = append(unread, word)
			continue
		case k.State == locexpect.Differs:
			row.Want = k.Want
			c.Differ = append(c.Differ, row)
		default:
			c.OK = append(c.OK, row)
		}
		if k.FromBackup {
			fromBackup = append(fromBackup, word)
		}
	}
	if len(unread) > 0 {
		c.Unknown = append(c.Unknown, "Not known yet: "+joinAnd(unread)+". The device has not reported this.")
	}
	if len(later) > 0 {
		c.Unknown = append(c.Unknown, "Not known yet: "+joinAnd(later)+". This is read from the device’s next decoded backup.")
	}
	if len(fromBackup) > 0 {
		c.BackupAt, c.BackupWords = at, joinAnd(fromBackup)
	}
	switch {
	case len(c.Differ) > 0:
		c.Tone, c.Badge = ui.ToneWarn, msgExpectDiffer(len(c.Differ))
	case len(c.Unknown) == 0:
		c.Tone, c.Badge = ui.ToneOK, "As expected"
	default:
		c.Tone, c.Badge = ui.ToneNeutral, "Not all known"
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q %d %q", c.Name, c.Differ, c.OK, c.Unknown, at.UnixNano(), c.BackupWords))
	c.Sig = hex.EncodeToString(sum[:8])
	return c
}

// backupLine says how old the values from the backup are.
func (c locCard) backupLine() ui.Stamped {
	return ui.Stamped{Lead: "From the backup of ", At: c.BackupAt, Tail: ": " + c.BackupWords + "."}
}
