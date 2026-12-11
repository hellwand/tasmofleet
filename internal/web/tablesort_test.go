package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/model"
)

// endedPrefs is the preference store with the rule of a database: a write whose context has ended fails with its error.
type endedPrefs struct{ *fakePrefs }

func (p endedPrefs) SetUserPref(ctx context.Context, u, k, v string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.fakePrefs.SetUserPref(ctx, u, k, v)
}

func (p endedPrefs) DeleteUserPref(ctx context.Context, u, k string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.fakePrefs.DeleteUserPref(ctx, u, k)
}

// leftRequest is a GET of a person whose browser has already gone: its context is cancelled.
func leftRequest(path string) *http.Request {
	ctx, cancel := context.WithCancel(auth.WithPrincipal(context.Background(), model.Principal{Subject: "local:op"}))
	cancel()
	return httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
}

// Why (#1516): the sort the person picked is saved while the page is built. A browser that left before the write
// (a quick second click, a closed tab) must not cost the choice: the preference is a single local write that is
// cheaper to finish than to lose, and the next visit would show the old order.
func TestSortChoiceIsSavedWhenTheBrowserLeaves(t *testing.T) {
	prefs := newFakePrefs()
	h := &handler{d: Deps{Prefs: endedPrefs{prefs}}, log: slog.New(slog.DiscardHandler)}
	h.sortOf(leftRequest("/devices?sort=firmware&dir=desc"), "devices", tableSort{"name", "asc"})
	rows, _ := prefs.UserPrefs(t.Context(), "local:op")
	if rows["sort.devices"] != `{"k":"firmware","d":"desc"}` {
		t.Errorf("saved %q: the choice was lost with the request", rows["sort.devices"])
	}
}

func TestCompareAddresses(t *testing.T) {
	if compareAddresses("172.31.13.9", "172.31.13.10") >= 0 {
		t.Error("addresses must compare numerically")
	}
	if compareAddresses("172.31.13.9", "plug.example.internal") >= 0 {
		t.Error("names go after addresses")
	}
}

func row(name, version, addr string, st model.HealthState, up int64, rssi int) deviceRow {
	return deviceRow{
		Device: model.Device{Name: name, Address: addr, Identity: model.Identity{Version: version}},
		Health: model.Health{State: st, UptimeSec: up, RSSI: rssi, LastSeen: time.Unix(1e9, 0)},
	}
}

func names(rows []deviceRow) string {
	s := ""
	for _, r := range rows {
		s += r.Device.Name + " "
	}
	return s
}

// Why: values must sort by type (numbers, versions, severity), a missing value
// goes last in both directions (never first), and the name breaks ties.
func TestSortDevices(t *testing.T) {
	rows := func() []deviceRow {
		return []deviceRow{
			row("c", "15.10.0", "172.31.13.10", model.HealthOffline, 90, 0),
			row("a", "15.9.0", "172.31.13.9", model.HealthOnline, 3600, 70),
			row("b", "", "172.31.13.100", model.HealthStale, 0, 30),
			row("d", "16.0.0", "172.31.13.2", model.HealthAuthFailed, 7200, 70),
		}
	}
	for _, c := range []struct {
		key, dir, want string
	}{
		{"name", "desc", "d c b a "},
		{"firmware", "asc", "a c d b "},
		{"firmware", "desc", "d c a b "},
		{"address", "asc", "d a c b "},
		{"status", "asc", "a b c d "},
		{"status", "desc", "d c b a "},
		{"uptime", "asc", "c a d b "},
		{"uptime", "desc", "d a c b "},
		{"wifi", "desc", "a d b c "},
	} {
		r := rows()
		sortDevices(r, tableSort{c.key, c.dir})
		if got := names(r); got != c.want {
			t.Errorf("sort %s %s = %q, want %q", c.key, c.dir, got, c.want)
		}
	}
}

// Why (#1054): the Firmware column must use the one version order (firmware.CompareVersions, internal/tasmotaver)
// that the Firmware page and the "Changes since" link use, not a copy that can drift. Stored versions are plain
// numeric (fwselect applyVersion), so real data sorts as before; the rows use forms the old web copy read
// differently (an image name, "15.6.0abc") to pin that the column calls the shared function. A missing version
// stays last.
func TestSortDevicesFirmwareUsesTheOneVersionOrder(t *testing.T) {
	rows := []deviceRow{
		row("rel", "16.0.0(release-tasmota)", "", model.HealthOnline, 0, 0),
		row("rc", "16.0.0-rc1", "", model.HealthOnline, 0, 0),
		row("old", "15.5.0", "", model.HealthOnline, 0, 0),
		row("junk", "15.6.0abc", "", model.HealthOnline, 0, 0),
		row("none", "", "", model.HealthOnline, 0, 0),
	}
	sortDevices(rows, tableSort{"firmware", "asc"})
	if got, want := names(rows), "junk old rc rel none "; got != want {
		t.Errorf("firmware asc = %q, want %q", got, want)
	}
	sortDevices(rows, tableSort{"firmware", "desc"})
	if got, want := names(rows), "rel rc old junk none "; got != want {
		t.Errorf("firmware desc = %q, want %q", got, want)
	}
}

func TestChannels(t *testing.T) {
	now := time.Unix(10_000, 0)
	win := 11 * time.Minute
	get := func(h model.Health) string {
		s := ""
		for _, c := range channelsOf(now, win, h) {
			s += c.Name + c.Mark + " "
		}
		return s
	}
	// Why: an HTTP-only device has no MQTT channel; an MQTT device is not polled over HTTP; a silent MQTT channel is flagged.
	if got := get(model.Health{SeenHTTP: now.Add(-time.Minute)}); got != "MQTT– HTTP✓ " {
		t.Errorf("http only: %q", got)
	}
	if got := get(model.Health{SeenMQTT: now.Add(-time.Minute), SeenHTTP: now.Add(-time.Hour), LWT: "Online"}); got != "MQTT✓ HTTP– " {
		t.Errorf("mqtt device: %q", got)
	}
	// Why: while MQTT delivers, HTTP is the idle fallback. A bare "–" next to a green MQTT
	// read as "HTTP is down" (maintainer, 2026-10-25): the mark stays quiet, but the tooltip
	// and the screen-reader word say "standby" and why.
	if c := channelsOf(now, win, model.Health{SeenMQTT: now.Add(-time.Minute)})[1]; c.Word != "standby" || !strings.Contains(c.Tip, "checked when the device page opens or MQTT goes quiet") {
		t.Errorf("idle http = %q / %q, want standby with the reason", c.Word, c.Tip)
	}
	if got := get(model.Health{SeenMQTT: now.Add(-time.Hour), LWT: "Online"}); got != "MQTT✕ HTTP– " {
		t.Errorf("silent mqtt: %q", got)
	}
}

// Why (#239): the OTA URL and group topic columns are for checking the fleet at a glance, so
// equal values must sit together (sorted case-insensitively) and devices that never reported one
// go last in both directions, never first.
func TestSortDevicesByOtaURLAndGroupTopic(t *testing.T) {
	mk := func(name, ota, gt string) deviceRow {
		return deviceRow{Device: model.Device{Name: name, OTAURL: ota, GroupTopic: gt}}
	}
	rows := func() []deviceRow {
		return []deviceRow{mk("a", "http://B/x", ""), mk("b", "", "Zeta"), mk("c", "http://a/x", "alpha"), mk("d", "http://b/x", "")}
	}
	for _, c := range []struct{ key, dir, want string }{
		{"otaurl", "asc", "c a d b "},
		{"otaurl", "desc", "a d c b "},
		{"grouptopic", "asc", "c b a d "},
		{"grouptopic", "desc", "b c a d "},
	} {
		r := rows()
		sortDevices(r, tableSort{c.key, c.dir})
		if got := names(r); got != c.want {
			t.Errorf("sort %s %s = %q, want %q", c.key, c.dir, got, c.want)
		}
	}
}

// Why (#1006): the Tags column is for seeing at a glance which devices carry the same tags, so devices whose tags
// read alike must sit together, whatever the letter case. The tags are compared in the order they are stored (the
// order the cell shows them): sorting them first would put "Zoo, kitchen" and "kitchen, Zoo" side by side while
// the cells read differently. Devices without a tag go last in both directions, never first.
func TestSortDevicesByTags(t *testing.T) {
	mk := func(name string, tags ...string) deviceRow {
		return deviceRow{Device: model.Device{Name: name, Tags: tags}}
	}
	rows := func() []deviceRow {
		return []deviceRow{mk("a", "kitchen", "Zoo"), mk("b", "Zoo", "kitchen"), mk("c", "Kitchen"), mk("d"), mk("e", "garden")}
	}
	for _, c := range []struct{ dir, want string }{
		{"asc", "e c a b d "},  // garden, Kitchen (a shorter list before its longer one), kitchen+Zoo, Zoo+kitchen
		{"desc", "b a c e d "}, // the order turns, the untagged device stays last
	} {
		r := rows()
		sortDevices(r, tableSort{"tags", c.dir})
		if got := names(r); got != c.want {
			t.Errorf("sort tags %s = %q, want %q", c.dir, got, c.want)
		}
	}
}

// Why (#1601): the restart instant used to be worked out on every read as LastSeen minus the uptime. LastSeen moves
// with every message of the device (a sensor, a power change), the uptime only with a STATE, so two devices that
// restarted in the same order swapped places and the "Last restart" text jumped while nothing restarted. The column
// reads the instant the health tracker keeps, so order and text depend on it alone.
func TestRestartOrderAndTextHoldWhenOnlyLastSeenMoves(t *testing.T) {
	now := time.Unix(1e9, 0)
	mk := func(name string, boot, seen time.Time) deviceRow {
		return deviceRow{
			Device: model.Device{Name: name},
			Health: model.Health{State: model.HealthOnline, UptimeSec: 3600, BootAt: boot, LastSeen: seen},
		}
	}
	earlier, later := now.Add(-time.Hour), now.Add(-time.Hour+40*time.Second)
	for _, step := range []struct {
		name         string
		seenZ, seenA time.Time
	}{
		{"both heard now", now, now},
		{"the earlier boot's device is heard 60 s later", now.Add(60 * time.Second), now},
		{"the later boot's device is heard 60 s later", now, now.Add(60 * time.Second)},
	} {
		rows := []deviceRow{mk("a", later, step.seenA), mk("z", earlier, step.seenZ)}
		sortDevices(rows, tableSort{"restart", "asc"})
		if got := names(rows); got != "z a " {
			t.Errorf("%s: restart asc = %q, want the earlier boot first (\"z a \")", step.name, got)
		}
		tile := uptimeTile(rows[0].Health, now.Add(5*time.Minute))
		if !tile.At.Equal(earlier) {
			t.Errorf("%s: Last restart %v, want %v", step.name, tile.At, earlier)
		}
	}
	// no restart instant yet: the column stays empty and sorts last, even though an uptime is known
	unknown := deviceRow{Device: model.Device{Name: "0"}, Health: model.Health{State: model.HealthOnline, UptimeSec: 3600, LastSeen: now}}
	rows := []deviceRow{unknown, mk("a", later, now)}
	sortDevices(rows, tableSort{"restart", "asc"})
	if got := names(rows); got != "a 0 " {
		t.Errorf("restart asc with an unknown instant = %q, want it last", got)
	}
	if !uptimeTile(unknown.Health, now).At.IsZero() {
		t.Error("an unknown restart instant must show no Last restart")
	}
}
