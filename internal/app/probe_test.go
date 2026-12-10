package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttbus"
	"github.com/hellwand/tasmofleet/internal/simulator"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/tasmota"
)

func probeFixture(t *testing.T, spec simulator.DeviceSpec) (*Prober, model.Device) {
	t.Helper()
	fleet, err := simulator.NewFleet(simulator.FleetOptions{FixturesDir: "../../testdata/fixtures"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fleet.Close() })
	dev, err := fleet.Add(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	host, port := splitAddr(t, dev.Addr())
	client := tasmota.NewHTTPClient(tasmota.Options{AllowedNetworks: loopbackNets()})
	d := model.Device{Name: "", Address: host, Port: port, HTTPUser: spec.User, HTTPPassword: spec.Password}
	return &Prober{Client: client, Gap: time.Millisecond}, d
}

// Why: adding a device must fill MAC, topic and identity from the device so
// that OTA preflight and health can rely on them, and must never send Status 0.
func TestDescribeFillsIdentityWithoutStatus0(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_4M})
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.MAC == "" || got.Topic == "" || got.Name == "" || got.Identity.Family != model.ChipESP8266 || got.Identity.Version == "" {
		t.Fatalf("incomplete: %+v", got)
	}
	if got.MQTT == model.MQTTUnknown {
		t.Fatal("MQTT capability must be probed")
	}
	// The language comes from the locale ID of the Status 4 this probe read, so it is a fact (D10, #686).
	if !got.Identity.LanguageKnown {
		t.Error("an HTTP probe must mark the language as read")
	}
}

// pageCounter counts the main page reads of the client it wraps; root, when set, answers them instead.
type pageCounter struct {
	tasmota.Client
	mu    sync.Mutex
	pages int
	root  *tasmota.RootInfo
}

func (c *pageCounter) RootPage(ctx context.Context, t tasmota.Target) (tasmota.RootInfo, error) {
	c.mu.Lock()
	c.pages++
	c.mu.Unlock()
	if c.root != nil {
		return *c.root, nil
	}
	return c.Client.RootPage(ctx, t)
}

func (c *pageCounter) n() int { c.mu.Lock(); defer c.mu.Unlock(); return c.pages }

// Why (#686): the main page is HTML for people and may change between firmware versions (#616). Full
// firmware is named by Status 2 and its language build by the locale ID of Status 4, so the identity
// probe (adding a device, Refresh identity, the background refresh) reads no page at all, and a German
// build is still German.
func TestTheIdentityProbeOfFullFirmwareReadsNoMainPage(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_4M, Locale: "0407"})
	pages := &pageCounter{Client: p.Client}
	p.Client = pages
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if pages.n() != 0 {
		t.Fatalf("the identity probe of full firmware read the main page %d times", pages.n())
	}
	if !got.Identity.LanguageKnown || got.Identity.Language != "DE" || got.Identity.Family != model.ChipESP8266 {
		t.Fatalf("identity %+v, want the German build of an ESP8266", got.Identity)
	}
}

// Why (#686, MQTT first): minimal firmware still needs a source for its image, and the router names it from
// the INFO1 the device published since its last boot when MQTT carries it; only without one does it read the
// page. So the prober asks the router (its Reads) for it, not its own HTTP client.
func TestTheIdentityProbeAsksTheRouterForTheImageOfMinimalFirmware(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "m", Profile: simulator.ProfileESP8266Min})
	direct := &pageCounter{Client: p.Client}
	router := &pageCounter{Client: p.Client, root: &tasmota.RootInfo{Version: "16.0.0", Image: "release-minimal", Minimal: true}}
	p.Client, p.Reads = direct, router
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if direct.n() != 0 || router.n() != 1 {
		t.Fatalf("page reads: prober's HTTP client %d, router %d; want the router once", direct.n(), router.n())
	}
	if got.Identity.Variant != "minimal" || got.Identity.Family != model.ChipESP8266 || got.Identity.Image != "release-minimal" {
		t.Fatalf("identity %+v", got.Identity)
	}
}

// Why (#686, R5): the image of minimal firmware may now come from the INFO1 on its topic instead of the page
// at its address, and only the version of the address's bare Upgrade reply ties that INFO1 to this device.
// A reply the probe cannot read ties nothing, so the probe fails like the update preview does
// (deviceAPI.firmwareInputs) instead of naming the family from the topic alone.
func TestTheIdentityProbeOfMinimalFirmwareNeedsAReadableUpgradeReply(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "m", Profile: simulator.ProfileESP8266Min})
	p.Client = override{Client: p.Client, reply: map[string]string{"Upgrade": `{"Upgrade":"x"}`}}
	p.Reads = &pageCounter{Client: p.Client, root: &tasmota.RootInfo{Version: "16.0.0", Image: "release-minimal", Minimal: true}}
	got, err := p.Describe(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "upgrade probe") {
		t.Fatalf("err = %v, identity %+v; want an upgrade-probe error and no identity", err, got.Identity)
	}
}

// Why: minimal firmware only answers a few commands; the probe has to take
// version and family from Upgrade and the main page instead of failing.
func TestDescribeMinimalFirmware(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "m", Profile: simulator.ProfileESP8266Min})
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity.Variant != "minimal" || got.Identity.Family != model.ChipESP8266 {
		t.Fatalf("identity: %+v", got.Identity)
	}
}

type fixedBroker struct{ host string }

func (b fixedBroker) Same(host string, port int) bool { return host == b.host && port == 1883 }

// override answers selected commands itself and forwards the rest.
type override struct {
	tasmota.Client
	reply map[string]string
}

func (o override) Command(ctx context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	if r, ok := o.reply[c]; ok {
		return json.RawMessage(r), nil
	}
	return o.Client.Command(ctx, t, c)
}

// Why: "another broker" was shown for every device when tasmofleet had no
// broker at all. The probe must record where the device reports to and
// classify it relative to OUR broker.
func TestDescribeMQTTClassification(t *testing.T) {
	const status6 = `{"StatusMQT":{"MqttHost":"mqtt.example.internal","MqttPort":1883,"MqttUser":"secret-user"}}`
	cases := []struct {
		name     string
		broker   brokerMatcher
		reply    map[string]string
		wantCap  model.MQTTCapability
		wantHost string
	}{
		{"no tasmofleet broker", nil, nil, model.MQTTOtherBroker, "mqtt.example.internal"},
		{"same broker", fixedBroker{"mqtt.example.internal"}, nil, model.MQTTOurs, "mqtt.example.internal"},
		{"different broker", fixedBroker{"other.lan"}, nil, model.MQTTOtherBroker, "mqtt.example.internal"},
		{"empty MqttHost", fixedBroker{"mqtt.example.internal"}, map[string]string{"Status 6": `{"StatusMQT":{"MqttHost":"","MqttPort":1883}}`}, model.MQTTNone, ""},
		{"SetOption3 off", fixedBroker{"mqtt.example.internal"}, map[string]string{"Status 6": status6, "SetOption3": `{"SetOption3":"OFF"}`}, model.MQTTNone, "mqtt.example.internal"},
		{"SetOption3 on", fixedBroker{"mqtt.example.internal"}, map[string]string{"Status 6": status6, "SetOption3": `{"SetOption3":"ON"}`}, model.MQTTOurs, "mqtt.example.internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
			p.Client = override{Client: p.Client, reply: tc.reply}
			p.Broker = tc.broker
			got, err := p.Describe(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if got.MQTT != tc.wantCap || got.MQTTHost != tc.wantHost {
				t.Fatalf("MQTT = %q host %q, want %q host %q", got.MQTT, got.MQTTHost, tc.wantCap, tc.wantHost)
			}
			if tc.wantHost != "" && got.MQTTPort != 1883 {
				t.Fatalf("port = %d", got.MQTTPort)
			}
			if b, _ := json.Marshal(got); strings.Contains(string(b), "secret-user") {
				t.Fatal("the device's MQTT user leaked into the device record")
			}
		})
	}
}

// Why: since #856 TasmoFleet can connect to the broker's TLS listener (mqtts://...:8883) while the
// devices stay on its plain listener 1883. The probe stores what it classifies, and a device stored
// as "other broker" gets its writes over HTTP and the "Other broker" hint; a device on our own
// broker must be stored as ours (#1634). The test goes through configuredBroker, the matcher the
// Prober really uses.
func TestDescribeClassifiesPlainListenerOfTLSBrokerAsOurs(t *testing.T) {
	var lb liveBroker
	lb.p.Store(mqttbus.NewBrokerMatcher("mqtts://mqtt.example.internal:8883", noLookup)) // no DNS in unit tests
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
	p.Client = override{Client: p.Client, reply: map[string]string{
		"Status 6": `{"StatusMQT":{"MqttHost":"mqtt.example.internal","MqttPort":1883}}`,
	}}
	p.Broker = configuredBroker{&lb}
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.MQTT != model.MQTTOurs {
		t.Fatalf("MQTT = %q, want %q: the device on the broker's plain listener is on our broker", got.MQTT, model.MQTTOurs)
	}
}

const (
	status5Net  = `{"StatusNET":{"Hostname":"plug-1","IPAddress":"192.0.2.10","Gateway":"192.0.2.1","Mac":"AA:BB:CC:00:00:01"}}`
	status11Net = `{"StatusSTS":{"Wifi":{"SSId":"IoT","BSSId":"02:00:5E:00:00:01","Channel":11,"RSSI":50}}}`
)

// recorder remembers every command, to prove the probe never sends Status 0.
type recorder struct {
	override
	sent *[]string
}

func (r recorder) Command(ctx context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	*r.sent = append(*r.sent, c)
	return r.override.Command(ctx, t, c)
}

// stalling never answers the commands in stall (it waits for the caller to give up), so a
// test sees whether anything waits for them.
type stalling struct {
	tasmota.Client
	stall map[string]bool
	sent  *[]string
}

func (s stalling) Command(ctx context.Context, t tasmota.Target, c string) (json.RawMessage, error) {
	*s.sent = append(*s.sent, c)
	if s.stall[c] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Client.Command(ctx, t, c)
}

// Why (maintainer decision 2026-10-24): the Wi-Fi facts (Status 11) are details for the device
// page. Reading them must never hold up first contact (import, add) or "Refresh identity": a
// device whose Status 11 never answers is identified, listed and its refresh returns at once;
// they are read later in the background.
func TestFirstContactAndRefreshDoNotWaitForNetworkFacts(t *testing.T) {
	p, st, id, d, _ := raceSetup(t)
	var sent []string
	p.Client = stalling{Client: p.Client, stall: map[string]bool{"Status 11": true}, sent: &sent}
	var kicked []model.DeviceID
	p.ReadNetLater = func(id model.DeviceID) { kicked = append(kicked, id) }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := p.Describe(ctx, model.Device{Address: d.Address, Port: d.Port})
	if err != nil {
		t.Fatal(err)
	}
	if got.Identity.Family == "" || got.MAC == "" {
		t.Fatalf("first contact must still identify the device: %+v", got)
	}
	if err := p.Refresh(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("first contact or refresh waited for Status 11")
	}
	for _, c := range sent {
		if c == "Status 11" {
			t.Fatalf("Status 11 sent during first contact or refresh: %v", sent)
		}
	}
	if len(kicked) != 1 || kicked[0] != id {
		t.Fatalf("refresh must queue the background read of its device, queued %v", kicked)
	}
	// The refresh stores what its own Status 5 said (hostname, IP: #91); the Wi-Fi facts of
	// Status 11 come with the background read.
	if dv, _ := st.GetDevice(context.Background(), id); dv.Net.Hostname == "" || dv.Net.SSID != "" {
		t.Fatalf("after the refresh: %+v", dv.Net)
	}
}

// Why: each queued network read holds the device's topic for the 1.5 s hear-all window, so it can delay the next
// refresh; a wired board's read only repeats the Status 5 the refresh has just stored, because a wired board is on
// no access point and gets no Status 11 (#1015). The decision follows the refresh's fresh Status 5, never the stored
// facts: a board can move between Ethernet and Wi-Fi, and a wired-to-Wi-Fi board must still get its Status 11.
func TestRefreshQueuesTheWifiReadOnlyForADeviceOnWifi(t *testing.T) {
	eth := strings.Replace(status5Eth, "08:D1:F9:2B:E9:70", "AA:BB:CC:00:00:01", 1) // the stored device's MAC
	wired := model.NetFacts{Hostname: "old", IP: "192.0.2.77", Wired: true, ReadAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	onWifi := model.NetFacts{Hostname: "old", IP: "192.0.2.77", SSID: "IoT", BSSID: "02:00:5E:00:00:01", Channel: 11, ReadAt: wired.ReadAt}
	for _, tc := range []struct {
		name      string
		stored    model.NetFacts
		status5   string
		wantKicks int
	}{
		{"stored on Wi-Fi, now wired: nothing to read", onWifi, eth, 0},
		{"stored wired, now on Wi-Fi: Status 11 is due", wired, status5Net, 1},
		{"on Wi-Fi before and now", onWifi, status5Net, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, st, id, _, _ := raceSetup(t)
			cur, err := st.GetDevice(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.UpdateNet(context.Background(), id, store.ProbeGuard{Address: cur.Address, Port: cur.Port, MAC: cur.MAC}, tc.stored); err != nil {
				t.Fatal(err)
			}
			p.Client = override{Client: p.Client, reply: map[string]string{"Status 5": tc.status5}}
			var kicked []model.DeviceID
			p.ReadNetLater = func(id model.DeviceID) { kicked = append(kicked, id) }
			if err := p.Refresh(context.Background(), id, ""); err != nil {
				t.Fatal(err)
			}
			if len(kicked) != tc.wantKicks {
				t.Fatalf("refresh queued %d network reads, want %d", len(kicked), tc.wantKicks)
			}
			if tc.wantKicks == 0 {
				// The refresh itself must bring everything a wired board shows: nothing follows it.
				dv, _ := st.GetDevice(context.Background(), id)
				if !dv.Net.Wired || dv.Net.SSID != "" || dv.Net.Subnet != "255.255.255.0" || dv.Net.DNS != "192.168.7.1" {
					t.Fatalf("stored Net after a wired refresh: %+v", dv.Net)
				}
			}
		})
	}
}

// Why: the device page shows hostname, IP, gateway and Wi-Fi; they only exist on the device.
// The background read asks Status 5 and Status 11, one command at a time and never Status 0,
// and stores them on the device.
func TestReadNetStoresNetworkFactsWithoutStatus0(t *testing.T) {
	p, st, id, _, _ := raceSetup(t)
	var sent []string
	p.Client = recorder{override{Client: p.Client, reply: map[string]string{"Status 5": status5Net, "Status 11": status11Net}}, &sent}
	p.Now = func() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) }
	if err := p.ReadNet(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	want := model.NetFacts{Hostname: "plug-1", IP: "192.0.2.10", Gateway: "192.0.2.1", SSID: "IoT", BSSID: "02:00:5E:00:00:01", Channel: 11, ReadAt: p.Now()}
	if d.Net != want {
		t.Fatalf("Net = %+v, want %+v", d.Net, want)
	}
	if strings.Join(sent, ",") != "Status 5,Status 11" {
		t.Fatalf("sent %v, want Status 5 then Status 11", sent)
	}
}

// Why: Status 11 is a nice-to-have. When it fails the read still stores Status 5's facts, and
// the Wi-Fi facts read earlier stay (a wired board or a flaky reply must not blank them).
func TestReadNetKeepsEarlierWifiFactsWhenStatus11Fails(t *testing.T) {
	p, st, id, _, _ := raceSetup(t)
	base := p.Client
	p.Client = override{Client: base, reply: map[string]string{"Status 5": status5Net, "Status 11": status11Net}}
	if err := p.ReadNet(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	p.Client = override{Client: base, reply: map[string]string{"Status 5": status5Net, "Status 11": `{"Command":"Error"}`}}
	if err := p.ReadNet(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Net.Hostname != "plug-1" || d.Net.Gateway != "192.0.2.1" || d.Net.SSID != "IoT" || d.Net.Channel != 11 {
		t.Fatalf("facts after a Status 11 failure: %+v", d.Net)
	}
}

// Real Tasmota 16.0.0 answers (self-compiled ESP32-S3 on Ethernet, issue #52). Plain "Status"
// resolves the topic; the "Topic" command would return the setting "tasmota_%06X".
const (
	status16 = `{"Status":{"Module":0,"DeviceName":"Tasmota TV Wand","FriendlyName":["Tasmota"],"Topic":"tasmota_2BE970","ButtonTopic":"0","Power":"0","PowerLock":"00","PowerOnState":3,"LedState":1,"LedMask":"FFFF","SaveData":1,"SaveState":1,"SwitchTopic":"0","SwitchMode":[0,0,0,0,0,0,0,0],"ButtonRetain":0,"SwitchRetain":0,"SensorRetain":0,"PowerRetain":0,"InfoRetain":0,"StateRetain":0,"StatusRetain":0}}`
	// Wi-Fi station idle, Ethernet up: the top level carries the Wi-Fi values, "Ethernet" the real ones.
	status5Eth = `{"StatusNET":{"Hostname":"tasmota-2BE970-2416","IPAddress":"0.0.0.0","Gateway":"0.0.0.0","Subnetmask":"0.0.0.0","DNSServer1":"0.0.0.0","DNSServer2":"0.0.0.0","Mac":"08:D1:F9:2B:E9:70",` +
		`"Ethernet":{"Hostname":"tasmota-2BE970-eth","IPAddress":"192.168.7.139","Gateway":"192.168.7.1","Subnetmask":"255.255.255.0","DNSServer1":"192.168.7.1","DNSServer2":"0.0.0.0","Mac":"08:D1:F9:2B:E9:71"},` +
		`"Webserver":2,"HTTP_API":1,"WifiConfig":4,"WifiPower":17.0}}`
)

// Why: the device list and the Identity card showed the hostname ("tasmota-2BE970-2416") where
// the user set a DeviceName ("Tasmota TV Wand") on the device. DeviceName is what Tasmota shows
// as the device's name, so it is the default name; the topic must be the resolved one, since
// the health tracker matches MQTT messages by topic and "tasmota_%06X" never matches any.
func TestDescribeNamesTheDeviceAfterItsDeviceNameAndResolvesTheTopic(t *testing.T) {
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
	p.Client = override{Client: p.Client, reply: map[string]string{"Status": status16, "Topic": `{"Topic":"tasmota_%06X"}`, "Status 5": status5Eth}}
	got, err := p.Describe(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Tasmota TV Wand" {
		t.Errorf("Name = %q, want the DeviceName", got.Name)
	}
	if got.Topic != "tasmota_2BE970" {
		t.Errorf("Topic = %q, want the resolved topic", got.Topic)
	}
	// A device without DeviceName falls back to the hostname.
	p.Client = override{Client: p.Client, reply: map[string]string{"Status": `{"Status":{"DeviceName":"  ","Topic":"t1"}}`}}
	if got, err = p.Describe(context.Background(), d); err != nil || got.Name != "tasmota-2BE970-2416" {
		t.Errorf("fallback name = %q, %v", got.Name, err)
	}
}

// Why: an Ethernet board has no Wi-Fi address; the page showed "IP address 0.0.0.0" and an empty
// Wi-Fi card. The Ethernet object has the real address, and the device is marked wired so the
// page can show an Ethernet card instead.
func TestReadNetTakesTheEthernetAddressWhenWifiHasNone(t *testing.T) {
	p, st, id, _, _ := raceSetup(t)
	eth := strings.Replace(status5Eth, "08:D1:F9:2B:E9:70", "AA:BB:CC:00:00:01", 1) // the stored device's MAC: ReadNet checks it
	p.Client = override{Client: p.Client, reply: map[string]string{"Status 5": eth, "Status 11": status11Net}}
	p.Now = func() time.Time { return time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC) }
	if err := p.ReadNet(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	want := model.NetFacts{Hostname: "tasmota-2BE970-eth", IP: "192.168.7.139", Gateway: "192.168.7.1", Subnet: "255.255.255.0", DNS: "192.168.7.1", Wired: true, ReadAt: p.Now()}
	if d.Net != want {
		t.Fatalf("Net = %+v, want %+v (no SSID: Status 11's Wi-Fi block is not this device's link)", d.Net, want)
	}
}

// Why: with both interfaces up, or Wi-Fi only, the Wi-Fi values stay the device's address.
func TestReadNetKeepsWifiWhenItHasAnAddress(t *testing.T) {
	p, st, id, _, _ := raceSetup(t)
	both := strings.Replace(status5Net, `"Mac":"AA:BB:CC:00:00:01"`, `"Mac":"AA:BB:CC:00:00:01","Ethernet":{"IPAddress":"192.0.2.99","Mac":"AA:BB:CC:00:00:02"}`, 1)
	p.Client = override{Client: p.Client, reply: map[string]string{"Status 5": both, "Status 11": status11Net}}
	if err := p.ReadNet(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.GetDevice(context.Background(), id); d.Net.Wired || d.Net.IP != "192.0.2.10" || d.Net.SSID != "IoT" {
		t.Fatalf("Net = %+v", d.Net)
	}
}

// Why: the stored topic is only a mirror used to match MQTT messages; one that differs from the
// device's real topic breaks matching ("MQTT: Not connected" while online, #111). So a refresh
// always makes it follow the device, whatever the stored value is: unresolved ("tasmota_%06X"),
// typed by a user, or a pre-0.15.0 row whose recorded device_topic is empty.
func TestRefreshMakesTheStoredTopicFollowTheDevice(t *testing.T) {
	for _, tc := range []struct{ name, stored string }{
		{"unresolved", "tasmota_%06X"},
		{"placeholder mix", "%prefix%-%06X"},
		{"pre-0.15.0 row, device changed its topic", "tablet-charger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, st, id, d, _ := raceSetup(t)
			au := &auditSink{}
			p.Audit = au
			d.Topic = tc.stored
			if err := st.UpdateDevice(context.Background(), d); err != nil {
				t.Fatal(err)
			}
			p.Client = override{Client: p.Client, reply: map[string]string{"Status": status16}}
			if err := p.Refresh(context.Background(), id, "admin"); err != nil {
				t.Fatal(err)
			}
			if got, _ := st.GetDevice(context.Background(), id); got.Topic != "tasmota_2BE970" {
				t.Fatalf("Topic = %q, want the device's topic", got.Topic)
			}
			var ev *model.AuditEvent
			for i := range au.events {
				if au.events[i].Action == "device.topic_changed" {
					ev = &au.events[i]
				}
			}
			if ev == nil || !strings.Contains(ev.Detail, tc.stored) || !strings.Contains(ev.Detail, "tasmota_2BE970") {
				t.Fatalf("topic change not audited with old and new topic: %+v", au.events)
			}
		})
	}
}

// Why: topic is unique across the inventory. A topic another device holds must not be taken (that
// would break the other device's matching too), but the admin has to be told why MQTT stays
// disconnected, and the audit trail records it.
func TestRefreshKeepsTheTopicAnotherDeviceHoldsAndSaysSo(t *testing.T) {
	p, st, id, d, _ := raceSetup(t)
	au := &auditSink{}
	p.Audit = au
	d.Topic = "old-topic"
	if err := st.UpdateDevice(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	other := d
	other.ID, other.Name, other.MAC, other.Port, other.Topic = 0, "other", "aa:bb:cc:00:00:02", d.Port+1, "tasmota_2BE970"
	if _, err := st.CreateDevice(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	p.Client = override{Client: p.Client, reply: map[string]string{"Status": status16}}
	err := p.Refresh(context.Background(), id, "admin")
	var kept *TopicKeptError
	if !errors.As(err, &kept) || !strings.Contains(kept.Notice(), "tasmota_2BE970") {
		t.Fatalf("err = %v, want a TopicKeptError naming the topic", err)
	}
	if got, _ := st.GetDevice(context.Background(), id); got.Topic != "old-topic" {
		t.Fatalf("Topic = %q, want it kept", got.Topic)
	}
	found := false
	for _, e := range au.events {
		found = found || e.Action == "device.topic_kept"
	}
	if !found {
		t.Fatalf("collision not audited: %+v", au.events)
	}
}

// Why: topic and DeviceName come from the device and end up in MQTT subscriptions and the UI.
// A topic that is a wildcard, a path, an unresolved placeholder or contains control characters
// must never be stored; a name has its control and invisible characters removed.
func TestDescribeRejectsUnsafeTopicsAndCleansTheName(t *testing.T) {
	for _, topic := range []string{"#", "a/b", "a+b", "tasmota_%06X", "a\x00b", "a\nb", "a b", "a" + string(rune(0x202e)) + "b", strings.Repeat("x", 101), ""} {
		t.Run(topic, func(t *testing.T) {
			p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
			reply, _ := json.Marshal(map[string]any{"Status": map[string]string{"DeviceName": "x", "Topic": topic}})
			p.Client = override{Client: p.Client, reply: map[string]string{"Status": string(reply)}}
			got, err := p.Describe(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if got.Topic != "" {
				t.Fatalf("Topic = %q was taken from the device", got.Topic)
			}
		})
	}
	p, d := probeFixture(t, simulator.DeviceSpec{Name: "plug", Profile: simulator.ProfileESP8266_1M})
	p.Client = override{Client: p.Client, reply: map[string]string{"Status": "{\"Status\":{\"DeviceName\":\"  Wand\u202e\\u0007 TV \",\"Topic\":\"t1\"}}"}}
	if got, err := p.Describe(context.Background(), d); err != nil || got.Name != "Wand TV" || got.Topic != "t1" {
		t.Fatalf("name %q topic %q err %v", got.Name, got.Topic, err)
	}
}

// Why (#747): a device, or anything answering at its address, chooses the hostname in its
// Status 5 reply. The scheduled-backup notification lists that hostname (#685), so a line break
// in it would forge an extra failed-device line, and a very long one bloats the message. The
// probe must store it with the same cleaning rule discovery applies: no control or format
// characters, capped. Wi-Fi and Ethernet hostnames both take this path.
func TestReadNetCleansTheHostnameTheDeviceReports(t *testing.T) {
	forged := "x\n- Heater (192.0.2.9): The device did not answer"
	long := strings.Repeat("h", 300)
	eth := func(host string) string {
		return strings.Replace(strings.Replace(status5Eth, "08:D1:F9:2B:E9:70", "AA:BB:CC:00:00:01", 1), "tasmota-2BE970-eth", host, 1)
	}
	jsonStr := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for name, tc := range map[string]struct{ status5, want string }{
		"line break (Wi-Fi)":    {strings.Replace(status5Net, `"plug-1"`, jsonStr(forged), 1), "x- Heater (192.0.2.9): The device did not answer"},
		"bidi override (Wi-Fi)": {strings.Replace(status5Net, `"plug-1"`, jsonStr("plug"+string(rune(0x202e))+"-1"), 1), "plug-1"},
		"overlong (Wi-Fi)":      {strings.Replace(status5Net, `"plug-1"`, jsonStr(long), 1), long[:100]},
		"line break (Ethernet)": {eth(jsonStr(forged)[1 : len(jsonStr(forged))-1]), "x- Heater (192.0.2.9): The device did not answer"},
		"overlong (Ethernet)":   {eth(long), long[:100]},
	} {
		t.Run(name, func(t *testing.T) {
			p, st, id, _, _ := raceSetup(t)
			p.Client = override{Client: p.Client, reply: map[string]string{"Status 5": tc.status5, "Status 11": status11Net}}
			if err := p.ReadNet(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			d, err := st.GetDevice(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if d.Net.Hostname != tc.want {
				t.Errorf("stored hostname = %q, want %q", d.Net.Hostname, tc.want)
			}
		})
	}
}

// Why (#747): a refresh (the admin's button and the background refresh) stores the network
// facts of Status 5 as well, so it must hand on the cleaned hostname, not the reported one.
func TestRefreshCleansTheHostnameTheDeviceReports(t *testing.T) {
	p, st, id, _, _ := raceSetup(t)
	forged := `"x\n- Heater (192.0.2.9): The device did not answer"`
	p.Client = override{Client: p.Client, reply: map[string]string{"Status 5": strings.Replace(status5Net, `"plug-1"`, forged, 1)}}
	if err := p.Refresh(context.Background(), id, "admin"); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Net.Hostname != "x- Heater (192.0.2.9): The device did not answer" {
		t.Errorf("stored hostname = %q", d.Net.Hostname)
	}
}
