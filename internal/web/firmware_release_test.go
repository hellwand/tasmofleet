package web

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/firmware"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
)

// feedFW is a firmware cache whose in-memory feed is cached (nil = not loaded) and that counts
// every request that could go upstream.
type feedFW struct {
	*fakeMgrFW
	cached  []firmware.Release
	fetches atomic.Int32
}

func (f *feedFW) CachedReleases() []firmware.Release { return f.cached }
func (f *feedFW) Releases(ctx context.Context) ([]firmware.Release, error) {
	f.fetches.Add(1)
	return f.fakeMgrFW.Releases(ctx)
}

// feedReleases is a feed from 15.0.0 to 16.2.0; the fleet's oldest version is 15.0.0 (relFleet).
func feedReleases() []firmware.Release {
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	return []firmware.Release{
		{Version: "16.2.0", Published: day(10, 6), URL: "https://github.com/arendst/Tasmota/releases/tag/v16.2.0", Files: []string{"tasmota.bin.gz", "tasmota-minimal.bin.gz", "tasmota32.bin"},
			Notes: "Maintenance release.\n\n### Breaking Changed\n- `SetOption65` removed\n- minimal first\n\n### Added\n- Berry thing\n\n### Fixed\n- dimmer flicker"},
		{Version: "16.1.0", Published: day(8, 18), Files: []string{"tasmota.bin.gz"}, Notes: "### Added\n- relays stagger"},
		{Version: "16.0.0", Published: day(6, 30), Files: []string{"tasmota.bin.gz"}, Notes: "### Fixed\n- crash"},
		{Version: "15.0.0", Published: day(2, 20), Files: []string{"tasmota.bin.gz"}, Notes: "### Added\n- the oldest"},
	}
}

func relFleet() []model.Device {
	return []model.Device{
		{ID: 1, Name: "lamp", Address: "10.0.0.1", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "15.0.0", Variant: "tasmota"}},
		{ID: 2, Name: "plug", Address: "10.0.0.2", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: "16.1.0", Variant: "tasmota"}},
		{ID: 3, Name: "dimmer", Address: "10.0.0.3", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP32, Version: "16.1.0", Variant: "tasmota"}},
	}
}

func relEnv(t *testing.T, fw *feedFW) *env {
	t.Helper()
	return setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts = fw, fw
		d.Inventory = newInv(relFleet()...)
		d.Jobs = &fakeJobs{}
		d.FirmwareSource = "GitHub releases"
	})
}

func newFeed(cached []firmware.Release) *feedFW {
	return &feedFW{fakeMgrFW: &fakeMgrFW{releases: feedReleases()}, cached: cached}
}

// Why: a page view must never wait for or hit the upstream feed (rate limits, a slow GitHub):
// it reads only the feed in memory. Not loaded yet is an empty state, not an error and not a
// fetch; a version the loaded feed does not have is a 404, not an empty page.
func TestReleasePageReadsOnlyTheCachedFeed(t *testing.T) {
	fw := newFeed(nil)
	e := relEnv(t, fw)
	res, body := e.do(t, "GET", "/firmware/releases/16.2.0", "operator", nil)
	if res.StatusCode != 200 || !strings.Contains(body, "Release list not loaded yet") {
		t.Fatalf("nil feed: status %d, want 200 with the empty state", res.StatusCode)
	}
	if n := fw.fetches.Load(); n != 0 {
		t.Errorf("the page asked upstream %d times", n)
	}
	fw.cached = feedReleases()
	if res, _ := e.do(t, "GET", "/firmware/releases/99.0.0", "operator", nil); res.StatusCode != 404 {
		t.Errorf("unknown version: status %d, want 404", res.StatusCode)
	}
	if res, _ := e.do(t, "GET", "/firmware/releases/16.2.0?view=since", "operator", nil); res.StatusCode != 200 {
		t.Errorf("since view: status %d", res.StatusCode)
	}
	if n := fw.fetches.Load(); n != 0 {
		t.Errorf("the page asked upstream %d times", n)
	}
}

// Why: the release page is what an admin reads before updating: the whole notes with the
// breaking section in its box, and how many devices are still on each older version. The files the fleet needs are on
// the Firmware page only (#1136).
func TestReleasePageShowsNotesAndOlderVersions(t *testing.T) {
	fw := newFeed(feedReleases())
	fw.arts = []model.Artifact{{ID: 1, Release: "16.2.0", Filename: "tasmota.bin.gz", Size: 658 * 1024, Source: "github"}}
	e := relEnv(t, fw)
	_, body := e.do(t, "GET", "/firmware/releases/16.2.0", "admin", nil)
	main := strings.ReplaceAll(body[strings.Index(body, `<main id="main" tabindex="-1">`):], "<wbr>", "") // file names carry soft break points
	for _, want := range []string{"Tasmota 16.2.0", "Latest", `Released <time data-ts="date" datetime="2026-10-06T00:00:00Z">6 Oct 2026</time> · from GitHub releases`, "View on GitHub",
		`class="unotes-breaking rel-breaking"`, "<code>SetOption65</code>", "Berry thing",
		"Still on older versions", "16.1.0", "15.0.0", "Changes since 15.0.0"} {
		if !strings.Contains(main, want) {
			t.Errorf("release page lacks %q", want)
		}
	}
	if strings.Contains(main, "Breaking Changed") {
		t.Error("the breaking heading is drawn besides the box title")
	}
	// 16.1.0 (two devices) before 15.0.0 (one)
	if i, j := strings.Index(main, `<span class="mono">16.1.0</span> <span>2 devices</span>`), strings.Index(main, `<span class="mono">15.0.0</span> <span>1 device</span>`); i < 0 || j < 0 || i > j {
		t.Errorf("older versions not counted newest first (%d, %d)", i, j)
	}
}

// Why: "Changes since" lists exactly what a jump from the oldest version brings: every release
// after it up to the selected one, newest first, the oldest itself left out (the fleet runs it),
// and breaking items flagged so they are not missed.
func TestReleaseSinceView(t *testing.T) {
	e := relEnv(t, newFeed(feedReleases()))
	_, body := e.do(t, "GET", "/firmware/releases/16.2.0?view=since", "operator", nil)
	main := body[strings.Index(body, `<main id="main" tabindex="-1">`):]
	if strings.Contains(main, `id="rel-s-15.0.0"`) {
		t.Error("the oldest version in the fleet is listed")
	}
	a, b, c := strings.Index(main, `id="rel-s-16.2.0"`), strings.Index(main, `id="rel-s-16.1.0"`), strings.Index(main, `id="rel-s-16.0.0"`)
	if a < 0 || b < 0 || c < 0 || a >= b || b >= c {
		t.Fatalf("since list not newest first: %d %d %d", a, b, c)
	}
	first := main[a:b]
	if !strings.Contains(first, "2 breaking changes") || strings.Count(first, "rel-srow-brk") != 2 {
		t.Errorf("16.2.0 does not flag its two breaking items: %s", first)
	}
	if strings.Contains(main[b:], "breaking change") {
		t.Error("a release without a breaking section is flagged")
	}
	if !strings.Contains(main, `aria-current="page">Changes since 15.0.0`) {
		t.Error("the since tab is not current")
	}
	// #1136: the chip of a row is the full word, in the row's own line, so every row starts at the same x whether it
	// has a chip or not; a fixed 68 px column cut "Changelog" to "Changel..." and left the others an empty gap.
	if strings.Contains(main, "rel-slbl") {
		t.Error("the rows still have a fixed-width label column")
	}
	if !strings.Contains(main, `<span class="rel-stxt"><span class="bdg t-warn">Breaking</span> `) || !strings.Contains(main, `<span class="bdg t-neutral">Added</span> `) {
		t.Errorf("a row's chip must stand in front of its text in the same cell:\n%s", main)
	}
}

// Why: release notes are third-party text; on the release page as on the firmware page nothing
// in them may become markup.
func TestReleasePageEscapesNotes(t *testing.T) {
	rels := feedReleases()
	rels[0].Notes = "### Breaking\n- <script>alert(1)</script>\n\n<img src=x onerror=alert(2)> [a](javascript:alert(3))"
	e := relEnv(t, newFeed(rels))
	for _, path := range []string{"/firmware/releases/16.2.0", "/firmware/releases/16.2.0?view=since"} {
		_, body := e.do(t, "GET", path, "operator", nil)
		main := body[strings.Index(body, `<main id="main" tabindex="-1">`):]
		for _, bad := range []string{"<script>alert", "<img src=x", `href="javascript`} {
			if strings.Contains(main, bad) {
				t.Errorf("%s: %q reached the page", path, bad)
			}
		}
	}
}

// Why (#1136): the release page offers one way to start an update, the Update button in its header. A second
// "Start update with <version>" button under the older versions was the same link under another name, and "Files this
// fleet needs" repeated the card of the Firmware page with its Prefetch buttons; the two copies could drift apart. Both
// are gone, and so is the form that answered a Prefetch from this page.
func TestReleasePageHasOneUpdateButtonAndNoFilesCard(t *testing.T) {
	fw := newFeed(feedReleases())
	fw.arts = []model.Artifact{{ID: 1, Release: "16.2.0", Filename: "tasmota.bin.gz", Size: 658 * 1024, Source: "github"}}
	e := setupWith(t, func(d *Deps) {
		d.Firmware, d.Artifacts = fw, fw
		d.Inventory = newInv(relFleet()...)
		d.Jobs, d.OTA = &fakeJobs{}, &fakeOTA{items: map[model.DeviceID]ota.PreviewItem{}}
		d.FirmwareSource = "GitHub releases"
	})
	_, body := e.do(t, "GET", "/firmware/releases/16.2.0", "admin", nil)
	main := body[strings.Index(body, `<main id="main" tabindex="-1">`):]
	if n := strings.Count(main, `href="/tf/updates/new?release=16.2.0"`); n != 1 {
		t.Errorf("the page has %d links to the update form, want the one in the header", n)
	}
	if !strings.Contains(main, "Update 3 devices…") || strings.Contains(main, "Start update with") {
		t.Errorf("the one button must be the header's 'Update 3 devices…':\n%s", visibleText(main))
	}
	for _, gone := range []string{"Files this fleet needs", "Prefetch", "rel-files", `name="from"`, "fw-file"} {
		if strings.Contains(main, gone) {
			t.Errorf("%q: the release page repeats the Firmware page's files", gone)
		}
	}
	if !strings.Contains(main, "Still on older versions") {
		t.Error("the versions still below the release are the page's other card")
	}
}

// Why (#1136): a stale tab can still post Prefetch or Retry with the release page's old hidden field. The answer is
// the Firmware page, which lists the files, not a page that no longer has them.
func TestFetchWithAStaleReleasePageFieldAnswersWithFirmware(t *testing.T) {
	fw := newFeed(feedReleases())
	fw.failFile = "tasmota32.bin"
	e := relEnv(t, fw)
	form := map[string][]string{"release": {"16.2.0"}, "filename": {"tasmota32.bin"}, "from": {"release"}}
	res, body := e.do(t, "POST", "/firmware/fetch", "admin", form)
	if res.StatusCode != 502 || !strings.Contains(body, `class="page-firmware"`) || strings.Contains(body, `class="page-release"`) || !strings.Contains(body, "Download failed") {
		t.Errorf("failed fetch with from=release: status %d, want 502 and the Firmware page with the failed row", res.StatusCode)
	}
}

// Why: the firmware page's selected release leads to its release page and, when the fleet runs
// an older version, straight to "Changes since <oldest>".
func TestFirmwareCardLinksTheReleasePage(t *testing.T) {
	e := relEnv(t, newFeed(feedReleases()))
	_, body := e.do(t, "GET", "/firmware", "operator", nil)
	card := fwSection(t, body, "release")
	if !strings.Contains(card, `href="/tf/firmware/releases/16.2.0"`) || !strings.Contains(card, `href="/tf/firmware/releases/16.2.0?view=since">Changes since 15.0.0`) {
		t.Errorf("firmware card lacks the release page links: %s", card)
	}
}

// Why (#1545): "Changes since" starts at the oldest version a device really runs. A device whose version does not
// parse (a custom build's text) used to become the fleet's oldest, so the tab and the firmware card offered
// "Changes since custom" and the list showed every release in the feed. Such a device is skipped, as the device
// list skips it: with an older readable version the range starts there; with none, there is nothing older to read.
func TestReleaseSinceSkipsAnUnreadableVersion(t *testing.T) {
	dev := func(id model.DeviceID, v string) model.Device {
		return model.Device{ID: id, Name: "d" + v, Address: "10.0.0.9", Identity: model.Identity{LanguageKnown: true, Family: model.ChipESP8266, Version: v, Variant: "tasmota"}}
	}
	envOf := func(devs ...model.Device) *env {
		return setupWith(t, func(d *Deps) {
			fw := newFeed(feedReleases())
			d.Firmware, d.Artifacts = fw, fw
			d.Inventory = newInv(devs...)
			d.Jobs = &fakeJobs{}
		})
	}
	t.Run("an older readable version", func(t *testing.T) {
		e := envOf(dev(1, "custom"), dev(2, "16.0.0"), dev(3, "16.1.0"))
		_, body := e.do(t, "GET", "/firmware/releases/16.2.0?view=since", "operator", nil)
		main := body[strings.Index(body, `<main id="main" tabindex="-1">`):]
		if !strings.Contains(main, `aria-current="page">Changes since 16.0.0`) {
			t.Errorf("the since tab must start at 16.0.0, the oldest readable version:\n%.3000s", main)
		}
		if !strings.Contains(main, `id="rel-s-16.2.0"`) || !strings.Contains(main, `id="rel-s-16.1.0"`) ||
			strings.Contains(main, `id="rel-s-16.0.0"`) || strings.Contains(main, `id="rel-s-15.0.0"`) {
			t.Errorf("the list must hold 16.2.0 and 16.1.0 only:\n%.3000s", main)
		}
		_, fw := e.do(t, "GET", "/firmware", "operator", nil)
		if card := fwSection(t, fw, "release"); !strings.Contains(card, `?view=since">Changes since 16.0.0`) {
			t.Errorf("the firmware card must link Changes since 16.0.0: %s", card)
		}
	})
	t.Run("no older readable version", func(t *testing.T) {
		e := envOf(dev(1, "custom"), dev(2, "16.2.0"))
		_, body := e.do(t, "GET", "/firmware/releases/16.2.0?view=since", "operator", nil)
		main := body[strings.Index(body, `<main id="main" tabindex="-1">`):]
		if strings.Contains(main, "Changes since custom") || strings.Contains(main, `id="rel-s-`) {
			t.Errorf("an unreadable version must not open a since list:\n%.3000s", main)
		}
		if !strings.Contains(main, "No device runs a version older than 16.2.0.") {
			t.Errorf("the since tab must say why it is off:\n%.3000s", main)
		}
		_, fw := e.do(t, "GET", "/firmware", "operator", nil)
		if card := fwSection(t, fw, "release"); strings.Contains(card, "?view=since") {
			t.Errorf("the firmware card must not link Changes since: %s", card)
		}
	})
}
