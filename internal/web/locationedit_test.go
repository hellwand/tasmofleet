package web

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/locexpect"
	"github.com/hellwand/tasmofleet/internal/model"
)

func expectForm(kv ...string) url.Values {
	return locForm("edit", append([]string{"id", "2", "name", "Workshop"}, kv...)...)
}

// Why (#1342): Save must store exactly what the form holds, as lists where a person typed commas, under the signed-in
// admin, and a cleared field must clear the value: the form is the whole record.
func TestLocationEditSavesNameAndExpectedValues(t *testing.T) {
	f := locSeed()
	f.locs[1].Expect = model.LocationExpect{Timezone: "99"}
	e := setupWith(t, withLocations(f))
	resp, _ := e.do(t, "POST", "/devices/locations", "admin", expectForm("broker", "mqtt.workshop.example", "aliases", "192.168.40.2, broker.example", "ranges", "192.168.40.0/24"))
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/tf/devices/locations?ok=location-saved" {
		t.Fatalf("status %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	want := model.LocationExpect{Broker: "mqtt.workshop.example", Aliases: []string{"192.168.40.2", "broker.example"}, Ranges: []string{"192.168.40.0/24"}}
	if got := f.locs[1].Expect; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored %+v, want %+v (and the time zone cleared)", got, want)
	}
	if w := f.Writes(); len(w) != 1 || w[0].Actor != "test:admin" {
		t.Errorf("writes %+v, want one by the admin", w)
	}
	_, body := e.do(t, "GET", "/devices/locations?ok=location-saved", "admin", nil)
	if !strings.Contains(body, "Location saved.") || !strings.Contains(body, "Expected: broker, IP range<") || !strings.Contains(body, "No expected values") {
		t.Error("the list does not say what was saved and which location expects what")
	}
	_, body = e.do(t, "GET", "/devices/locations?edit=2", "admin", nil)
	for _, s := range []string{"<h1>Edit location</h1>", `value="192.168.40.2, broker.example"`, `value="Workshop"`, "Workshop · 5 devices", `aria-current="page"`} {
		if !strings.Contains(body, s) {
			t.Errorf("the edit page lacks %q", s)
		}
	}
}

// Why (#1342): ten fields are a lot to type again. A refused value is an error at its own input, in words that say what
// to enter, and everything else that was typed is still there; nothing is stored.
func TestLocationEditRefusalKeepsWhatWasTyped(t *testing.T) {
	for _, field := range []string{locexpect.FieldBroker, locexpect.FieldAliases, locexpect.FieldRanges, locexpect.FieldGroupTopics, locexpect.FieldTimezone,
		locexpect.FieldNTP, locexpect.FieldLatitude, locexpect.FieldLongitude, locexpect.FieldOTABase} {
		f := locSeed()
		e := setupWith(t, withLocations(f))
		typed := expectForm("name", "Studio", field, "x y?")
		other := locexpect.FieldNTP
		if field == other {
			other = locexpect.FieldRanges
		}
		typed.Set(other, "192.168.40.1")
		if field == locexpect.FieldAliases {
			typed.Set(locexpect.FieldBroker, "a.example")
		}
		resp, body := e.do(t, "POST", "/devices/locations", "admin", typed)
		want := `<span class="ufield-err" id="err-` + field + `">` + msgLocationValueInvalid(field) + `</span>`
		if resp.StatusCode != 422 || !strings.Contains(strings.ReplaceAll(body, "&#43;", "+"), want) || strings.Count(body, "ufield-err") != 1 {
			t.Errorf("%s: status %d, want its one field error", field, resp.StatusCode)
		}
		for _, s := range []string{`value="Studio"`, `value="x y?"`, `value="192.168.40.1"`, "Workshop · 5 devices"} {
			if !strings.Contains(body, s) {
				t.Errorf("%s: the page lost %q", field, s)
			}
		}
		if f.locs[1].Name != "Workshop" || !f.locs[1].Expect.Empty() {
			t.Errorf("%s: a refused save was stored: %+v", field, f.locs[1])
		}
	}
}

func locDevice(d *model.Device) func(*Deps) {
	return func(deps *Deps) { deps.Inventory.(*fakeInv).devs[1] = *d }
}

// locCardText is the Location card of device 1 as text without the soft line breaks, "" when the page has none (only
// the card's empty slot).
func locCardText(t *testing.T, e *env, role string) string {
	t.Helper()
	_, body := e.do(t, "GET", "/devices/1", role, nil)
	i := strings.Index(body, `<section id="devloc" class=`)
	if i < 0 {
		return ""
	}
	return strings.ReplaceAll(body[i:i+strings.Index(body[i:], "</section>")], "<wbr>", "")
}

func expectingWorkshop(x model.LocationExpect) *fakeLocations {
	return newFakeLocations(model.Location{ID: 2, Name: "Workshop", Devices: 1, Expect: x})
}

// Why (#1342): the card is how a person learns that a device still talks to the old broker after a move. It must show
// both values for what differs, say what nobody has read yet instead of calling it wrong, and count only real
// differences. It is for everybody who sees the device, not for admins alone.
func TestLocationCardShowsWhatDiffers(t *testing.T) {
	now := time.Now()
	f := expectingWorkshop(model.LocationExpect{Broker: "mqtt.workshop.example", Ranges: []string{"10.0.0.0/24"}, GroupTopics: []string{"workshop"}, Timezone: "99"})
	e := setupWith(t, func(d *Deps) {
		d.Locations = f
		locDevice(&model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", LocationID: 2, MQTTHost: "mqtt.other.example", GroupTopic: "tasmotas", GroupTopicReadAt: now, MoreGroupTopicsReadAt: now})(d)
		d.Backups = &fakeBackups{}
	})
	card := locCardText(t, e, "operator")
	for _, want := range []string{"Location: Workshop", "2 differ", "mqtt.other.example:1883", "mqtt.workshop.example", "tasmotas", ">1 as expected<", "Not known yet: time zone.", "next decoded backup"} {
		if !strings.Contains(card, want) {
			t.Errorf("the card lacks %q:\n%s", want, card)
		}
	}
	if strings.Count(card, "Differs") != 2 {
		t.Errorf("%d rows are marked, want the broker and the group topics", strings.Count(card, "Differs"))
	}
	// A location that expects nothing, and Simple mode (which leaves Locations out), have no card.
	f.locs[1].Expect = model.LocationExpect{}
	if c := locCardText(t, e, "admin"); c != "" {
		t.Errorf("a location without expected values has a card:\n%s", c)
	}
	e = setupWith(t, func(d *Deps) {
		d.Locations = expectingWorkshop(model.LocationExpect{Broker: "x"})
		locDevice(&model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", LocationID: 2})(d)
		d.SimpleMode = func() bool { return true }
	})
	if c := locCardText(t, e, "admin"); c != "" {
		t.Errorf("Simple mode shows the card:\n%s", c)
	}
}

// Why (#1342): time zone, coordinates and time servers are read from a backup, so they may be old: the card says from
// when they are. A copy an older decoder made may hold wrong values and must not flag a device.
func TestLocationCardReadsThePlaceFromTheNewestUsableBackup(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	doc := []byte(`{"ntp_server":["192.168.40.1","",""],"latitude":52.5201,"longitude":13.405,"timezone":99,"timezone_minutes":0}`)
	x := model.LocationExpect{Timezone: "99", Latitude: "52.52", Longitude: "13.405", NTP: []string{"192.168.40.9"}}
	list := []model.Backup{{ID: 5, DeviceID: 1, Kind: model.BackupDecoded, TakenAt: t0}, {ID: 4, DeviceID: 1, Kind: model.BackupSnapshot, TakenAt: t0.Add(time.Hour)}}
	card := func(l []model.Backup) string {
		e := setupWith(t, func(d *Deps) {
			d.Locations = expectingWorkshop(x)
			locDevice(&model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", LocationID: 2})(d)
			d.Backups = &fakeBackups{data: doc, list: l}
		})
		return locCardText(t, e, "admin")
	}
	c := card(list)
	for _, want := range []string{"1 differs", "192.168.40.9", "2 as expected", "From the backup of ", `datetime="2026-12-01T08:00:00Z"`, "time zone, coordinates and time servers."} {
		if !strings.Contains(c, want) {
			t.Errorf("the card lacks %q:\n%s", want, c)
		}
	}
	list[0].Note = backup.NoteOlderDecoder
	if c := card(list); !strings.Contains(c, "Not all known") || strings.Contains(c, "Differs") {
		t.Errorf("a backup of an older decoder is compared:\n%s", c)
	}
}

// Why (#1342, #1330): two answers to "is this the right broker" on one page would contradict each other. Where the
// location names its broker, only the Location card judges; everywhere else the flag against TasmoFleet's broker stays.
func TestLocationBrokerReplacesTheBrokerHostFlag(t *testing.T) {
	for _, tc := range []struct {
		name   string
		x      model.LocationExpect
		simple bool
		want   bool
	}{
		{"location names a broker", model.LocationExpect{Broker: "mqtt.workshop.example"}, false, false},
		{"location names none", model.LocationExpect{Timezone: "99"}, false, true},
		{"Simple mode has no card", model.LocationExpect{Broker: "mqtt.workshop.example"}, true, true},
	} {
		e := setupWith(t, func(d *Deps) {
			d.Locations = expectingWorkshop(tc.x)
			locDevice(&model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", LocationID: 2, MQTT: model.MQTTOurs, MQTTHost: "mqtt.workshop.example"})(d)
			d.MQTT = func() string { return "connected" }
			d.MQTTBroker = fakeBroker{}
			d.SimpleMode = func() bool { return tc.simple }
		})
		if got := strings.Contains(identityOf(t, e, "1", "admin"), "Differs from broker host"); got != tc.want {
			t.Errorf("%s: flag shown = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Why (#1342, #1003): the live refresh runs every few seconds on an open page. It must bring a changed value, and must
// leave an unchanged card alone, or a fold a person opened would close under their eyes.
func TestLiveRefreshCarriesTheLocationCardOnlyWhenItChanged(t *testing.T) {
	d1 := model.Device{ID: 1, Name: "kitchen", Address: "10.0.0.1", LocationID: 2, MQTTHost: "old.example"}
	f := expectingWorkshop(model.LocationExpect{Broker: "new.example"})
	e := setupWith(t, func(d *Deps) {
		d.Locations = f
		locDevice(&d1)(d)
	})
	card := locCardText(t, e, "admin")
	_, rest, _ := strings.Cut(card, `name="loc" value="`)
	sig, _, _ := strings.Cut(rest, `"`)
	if len(sig) != 16 {
		t.Fatalf("no signature on the card:\n%s", card)
	}
	live := func() string {
		_, body := e.do(t, "GET", fmt.Sprintf("/devices/1/live?loc=%s", sig), "admin", nil)
		return body
	}
	if body := live(); strings.Contains(body, `id="devloc"`) || !strings.Contains(body, "#locsig") {
		t.Error("an unchanged card is swapped, or the next refresh does not send its signature")
	}
	d1.MQTTHost = "new.example"
	e.inv.devs[1] = d1
	if body := live(); !strings.Contains(body, `id="devloc"`) || !strings.Contains(body, "As expected") || !strings.Contains(body, `hx-swap-oob="true"`) {
		t.Error("the device moved to the expected broker, but an open page keeps the difference")
	}
	// Values cleared: the open card goes. A page that had none gets one when values are added: its slot is there.
	if _, body := e.do(t, "GET", "/devices/1/live", "admin", nil); !strings.Contains(body, `id="devloc"`) || strings.Contains(body, `<section id="devloc" hidden`) {
		t.Error("a page without the card does not get it")
	}
	f.mu.Lock()
	for i := range f.locs {
		f.locs[i].Expect = model.LocationExpect{}
	}
	f.mu.Unlock()
	if _, body := e.do(t, "GET", fmt.Sprintf("/devices/1/live?loc=%s", sig), "admin", nil); !strings.Contains(body, `<section id="devloc" hidden hx-swap-oob="true">`) {
		t.Error("cleared values leave the card on an open page")
	}
	if _, page := e.do(t, "GET", "/devices/1", "admin", nil); !strings.Contains(page, `<section id="devloc" hidden></section>`) {
		t.Error("a page without the card has no slot for it")
	}
}
