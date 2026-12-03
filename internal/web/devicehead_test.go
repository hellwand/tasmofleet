package web

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hellwand/tasmofleet/internal/discovery"
	"github.com/hellwand/tasmofleet/internal/model"
)

// countedDiscovery counts how often the proposals are read.
type countedDiscovery struct {
	*fakeDiscovery
	reads int
}

func (c *countedDiscovery) Proposals(ctx context.Context) ([]discovery.Proposal, error) {
	c.reads++
	return c.fakeDiscovery.Proposals(ctx)
}

// movedEnv is the page of device 1, stored at 10.0.0.1, whose network facts were read five minutes ago.
func movedEnv(t *testing.T, change func(*model.Device)) (*env, *countedDiscovery) {
	t.Helper()
	disc := &countedDiscovery{fakeDiscovery: &fakeDiscovery{}}
	e := setupWith(t, func(d *Deps) { d.Discovery = disc })
	dev := e.inv.devs[1]
	dev.Net = model.NetFacts{IP: "10.0.0.28", ReadAt: time.Now().Add(-5*time.Minute - 10*time.Second)}
	if change != nil {
		change(&dev)
	}
	e.inv.devs[1] = dev
	return e, disc
}

// movedNoteOf is the header's note about the reported address, as HTML and as the text a person reads.
func movedNoteOf(body string) (html, text string) {
	html = between(deviceHeaderOf(body), `id="devhd-moved"`, "</p>")
	if html == "" {
		return "", ""
	}
	return html, strings.Join(strings.Fields(trailTag.ReplaceAllString(html[strings.Index(html, ">")+1:], "")), " ")
}

// Why (#1333): the header shows the address TasmoFleet uses, also when the device reports another one, so a device that
// moved looked as if nothing had been read: the person saw the old IP for an hour while the device answered over MQTT all
// the time. The header says both and how old the reading is. The reading's time
// is that of the network facts: the identity can be newer (minimal firmware reports no address).
// Since #1404 the wording is the direction: the device reports X, TasmoFleet uses Y.
func TestTheHeaderSaysWhenTheDeviceReportsAnotherAddress(t *testing.T) {
	e, _ := movedEnv(t, func(d *model.Device) { d.Identity.DetectedAt = time.Now() })
	for _, path := range []string{"/devices/1", "/devices/1/backups"} { // the header of every tab
		_, body := e.do(t, "GET", path, "admin", nil)
		_, text := movedNoteOf(body)
		if want := movedSentence + " Change the address"; text != want {
			t.Fatalf("%s: note %q, want %q\n%s", path, text, want, deviceHeaderOf(body))
		}
		at := e.inv.devs[1].Net.ReadAt
		for what, attr := range map[string]string{
			"the time of the network facts":                  `datetime="` + at.UTC().Format(time.RFC3339) + `"`,
			"the full date on hover (the words say only 5m)": `title="` + stamp(at) + `"`,
			"the class that keeps it on a row of its own":    `<p class="devcard-note devhd-moved" id="devhd-moved">`,
		} {
			if !strings.Contains(deviceHeaderOf(body), attr) {
				t.Errorf("%s: the note lacks %s (%s):\n%s", path, what, attr, deviceHeaderOf(body))
			}
		}
	}
	_, body := e.do(t, "POST", "/devices/1/probe", "admin", url.Values{"csrf": {"tok"}}, "HX-Request", "true")
	if _, text := movedNoteOf(body); text == "" {
		t.Errorf("the header that Refresh identity swaps in lacks the note:\n%s", deviceHeaderOf(body))
	}
}

// editHref is the Edit form of device 1 under the test server's base path.
const editHref = "/tf/devices/1/edit"

// movedSentence is what the note says for the default movedEnv device.
const movedSentence = "The device reports 10.0.0.28 (read 5m ago); TasmoFleet uses 10.0.0.1."

// Why (#1404): the facts are stamped only when they were read at the stored address (UpdateDevice resets the stamp when the
// address changes), so a reading that contradicts the address says that the address is the one that is out of date, not
// that nobody can tell. The note then states the direction and offers the one way out, to an admin, who alone can edit.
// An operator reads the same sentence and gets no link to a page they cannot open. A reading that is old stays a reading
// with its age: rows changed before the reset existed keep their stamp, and the age is what keeps the note honest.
func TestTheMovedNoteStatesTheDirectionAndOffersToChangeTheAddress(t *testing.T) {
	for _, c := range []struct {
		role string
		link bool
	}{{"admin", true}, {"operator", false}} {
		e, _ := movedEnv(t, nil)
		_, body := e.do(t, "GET", "/devices/1", c.role, nil)
		html, text := movedNoteOf(body)
		want := movedSentence
		if c.link {
			want += " Change the address"
		}
		if text != want {
			t.Errorf("%s: note %q, want %q:\n%s", c.role, text, want, html)
		}
		if has := strings.Contains(html, `<a href="`+editHref+`">Change the address</a>`); has != c.link {
			t.Errorf("%s: link to Edit present = %v, want %v:\n%s", c.role, has, c.link, html)
		}
	}
	e, _ := movedEnv(t, func(d *model.Device) {
		d.Address, d.Net.IP = "10.0.0.28", "10.0.0.1"
		d.Net.ReadAt = time.Now().Add(-20*time.Hour - 10*time.Second)
	})
	_, body := e.do(t, "GET", "/devices/1", "admin", nil)
	if _, text := movedNoteOf(body); text != "The device reports 10.0.0.1 (read 20h ago); TasmoFleet uses 10.0.0.28. Change the address" {
		t.Errorf("an old reading: note %q", text)
	}
}

// Why (#1333, #1404): a waiting New address can be older than the stored address, so it must never become a way to undo a
// correction. The one link of the note opens the plain Edit form: no reported address and no proposal in it, and the note
// is the same for a device with a waiting proposal as without. Nor does it look anything up: the header is built on every
// page and every live refresh, and reading the proposals lists the inventory, can resolve names and can delete rows.
func TestTheMovedNoteOffersNoProposalAsAWayToUndo(t *testing.T) {
	for _, role := range []string{"admin", "operator"} {
		move := discovery.Proposal{ID: 7, Kind: discovery.KindAddressChange, ExistingID: 1, Device: model.Device{Address: "10.0.0.28"}}
		e, disc := movedEnv(t, nil)
		same, sameDisc := movedEnv(t, func(d *model.Device) { d.Net.IP = d.Address })
		disc.props, sameDisc.props = []discovery.Proposal{move}, []discovery.Proposal{move}
		for _, path := range []string{"/devices/1", "/devices/1/backups"} {
			disc.reads, sameDisc.reads = 0, 0
			_, body := e.do(t, "GET", path, role, nil)
			same.do(t, "GET", path, role, nil)
			html, text := movedNoteOf(body)
			if !strings.HasPrefix(text, movedSentence) {
				t.Errorf("%s as %s: note %q, want it to start with %q:\n%s", path, role, text, movedSentence, html)
			}
			for _, href := range hrefsOf(html) {
				if href != editHref {
					t.Errorf("%s as %s: the note links to %q, want only the plain Edit form", path, role, href)
				}
			}
			if disc.reads != sameDisc.reads {
				t.Errorf("%s as %s reads the proposals %d times for a device that moved and %d times for one that did not", path, role, disc.reads, sameDisc.reads)
			}
		}
	}
}

// hrefsOf lists the targets of the links in html.
func hrefsOf(html string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`href="([^"]*)"`).FindAllStringSubmatch(html, -1) {
		out = append(out, m[1])
	}
	return out
}

// Why (#1333): a note that is wrong for good is worse than none. Only two addresses that can be compared, and that the
// device cannot both have, say that it moved: not a DNS name (it may lead to the new address), not an IPv6 address next to
// the IPv4 one the network facts always hold, not the same address in another spelling, not a device without an address
// (MQTT only), not an interface without one, not an IPv6 address with a zone (any text parses as one), nothing for facts
// nobody read, and not a board with a second interface whose Wi-Fi address was reported (its Ethernet address, which
// TasmoFleet may use, is not in the facts). The overview's IP address row still shows every reading that differs.
func TestTheHeaderSaysNothingWhereTheAddressesCannotBeCompared(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*model.Device)
		note   bool
	}{
		{"another IPv4 address", nil, true},
		{"another port is no other address", func(d *model.Device) { d.Port, d.Net.IP = 8080, d.Address }, false},
		{"the same address", func(d *model.Device) { d.Net.IP = d.Address }, false},
		{"the same address, IPv4 mapped", func(d *model.Device) { d.Net.IP = "::ffff:" + d.Address }, false},
		{"a DNS name", func(d *model.Device) { d.Address = "plug.example" }, false},
		{"a DNS name, IPv6 reported", func(d *model.Device) { d.Address, d.Net.IP = "plug.example", "2001:db8::2" }, false},
		{"a stored IPv6 address", func(d *model.Device) { d.Address = "2001:db8::1" }, false},
		{"two IPv6 addresses", func(d *model.Device) { d.Address, d.Net.IP = "2001:db8::1", "2001:db8::2" }, true},
		{"no stored address", func(d *model.Device) { d.Address = "" }, false},
		{"no reported address", func(d *model.Device) { d.Net.IP = "" }, false},
		{"an interface without an address", func(d *model.Device) { d.Net.IP = "0.0.0.0" }, false},
		{"another address, IPv4 mapped", func(d *model.Device) { d.Net.IP = "::ffff:10.0.0.28" }, true},
		{"the same address, stored IPv4 mapped", func(d *model.Device) { d.Address, d.Net.IP = "::ffff:10.0.0.28", "10.0.0.28" }, false},
		{"another address, stored IPv4 mapped", func(d *model.Device) { d.Address = "::ffff:10.0.0.1" }, true},
		{"not an address", func(d *model.Device) { d.Net.IP = "<b>x</b>" }, false},
		{"not an address, IPv6 stored", func(d *model.Device) { d.Address, d.Net.IP = "2001:db8::1", "<b>x</b>" }, false},
		{"an IPv6 address with a zone, which can be any text", func(d *model.Device) { d.Address, d.Net.IP = "2001:db8::1", "fe80::1%any text" }, false},
		{"a stored IPv6 address with a zone", func(d *model.Device) { d.Address, d.Net.IP = "fe80::1%eth0", "fe80::2" }, false},
		{"facts nobody read", func(d *model.Device) { d.Net.ReadAt = time.Time{} }, false},
		{"a board with Ethernet that reports its Wi-Fi address", func(d *model.Device) { d.MAC, d.MACs = "aa", []string{"aa", "bb"} }, false},
		{"a board with Ethernet on the cable", func(d *model.Device) { d.MAC, d.MACs, d.Net.Wired = "aa", []string{"aa", "bb"}, true }, true},
		{"a board with one interface", func(d *model.Device) { d.MAC, d.MACs = "aa", []string{"aa"} }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := movedEnv(t, c.change)
			_, body := e.do(t, "GET", "/devices/1", "admin", nil)
			if _, text := movedNoteOf(body); (text != "") != c.note {
				t.Errorf("note %q, want one: %v", text, c.note)
			}
			if _, text := movedNoteOf(body); strings.Contains(text, "reports ::ffff:") {
				t.Errorf("note %q shows the reported text, want the parsed address", text)
			}
		})
	}
}

// Why (#1305): the header scrolled away with the name, the status, the actions and the tabs, so on a long tab the person
// no longer saw which device and which tab they were on. Once scrolled, the header shrinks to ONE line with the name,
// the status and the tabs (and the actions on a wide screen). That line is the same elements, restyled by CSS and a
// sentinel (tabs.js), never a second copy: a copy would duplicate every control and id (two Restart buttons, two
// dialogs' openers) and could drift from the real ones. So the name, status and tabs share one wrapper that can stick,
// every action and tab occurs exactly once, and the live refresh keeps swapping only #devhd by its id.
func TestDeviceHeadStickyLineHoldsNameBadgeAndTabsWithEachActionOnce(t *testing.T) {
	e, _, _ := subPageEnv(t)
	for _, path := range []string{"/devices/1", "/devices/1/settings", "/devices/1/console", "/devices/1/backups"} {
		_, body := e.do(t, "GET", path, "admin", nil)
		sent := `<div class="devhd-sentinel" data-stick-sentinel aria-hidden="true"></div><div class="devhd-stick" data-stick>`
		i := strings.Index(body, sent)
		if i < 0 {
			t.Fatalf("%s: no sentinel followed by the sticky wrapper", path)
		}
		wrap := body[i+len(sent):]
		j := strings.Index(wrap, `id="devhd-slot"`)
		if j < 0 {
			t.Fatalf("%s: no offline slot after the header", path)
		}
		wrap = wrap[:j]
		for _, want := range []string{`<h1>kitchen</h1><span class="bdg dv-st`, `<nav class="utabs" aria-label="Device pages">`, `class="devhd-acts"`} {
			if !strings.Contains(wrap, want) {
				t.Errorf("%s: the sticky wrapper lacks %q", path, want)
			}
		}
		if strings.Index(wrap, `id="devhd"`) > strings.Index(wrap, `<nav class="utabs"`) {
			t.Errorf("%s: the tabs must follow the header block inside the wrapper", path)
		}
		for _, once := range []string{`<h1>`, `<nav class="utabs"`, `id="devhd"`} {
			if n := strings.Count(body, once); n != 1 {
				t.Errorf("%s: %q occurs %d times, want exactly once (the compact line is the same elements)", path, once, n)
			}
		}
		// the buttons of the wide set (the phone's "More" menu is the one existing second set, #1079)
		for _, once := range []string{`>Restart</a>`, `>Back up</button>`, `>Edit</a>`, `>Delete</a>`} {
			if n := strings.Count(wrap, once); n != 1 {
				t.Errorf("%s: the header holds %q %d times, want exactly once (the compact line is the same elements)", path, once, n)
			}
		}
		for _, tab := range []string{"Overview", "Settings", "Console", "Backups"} {
			if n := strings.Count(wrap, ">"+tab+"</a>"); n != 1 {
				t.Errorf("%s: tab %q occurs %d times in the header, want once", path, tab, n)
			}
		}
	}
	// the live refresh swaps #devhd by its id and nothing around it: no second wrapper, no second set of tabs
	_, live := e.do(t, "GET", "/devices/1/live", "admin", nil, "HX-Request", "true")
	if !strings.Contains(live, `id="devhd" hx-swap-oob="true"`) {
		t.Errorf("the live refresh no longer swaps #devhd:\n%.400s", live)
	}
	for _, not := range []string{"devhd-stick", "data-stick", `class="utabs"`} {
		if strings.Contains(live, not) {
			t.Errorf("the live refresh carries %q: it would replace the wrapper the sticky state sits on", not)
		}
	}
}
