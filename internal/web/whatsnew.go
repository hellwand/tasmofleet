package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/changelog"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// prefNewsSeen is the user preference holding the newest release the user has seen on What's new
// (design v2, N5): a JSON string such as "0.10.1". No row means the user never opened the page.
const prefNewsSeen = "news.seen"

// whatsNewView is the data of GET /whats-new: the changelog of this binary, newest first, with
// the installed release and the releases that are new since the user's last visit marked.
type whatsNewView struct {
	Installed string // this binary's version (may be "dev")
	Seen      string // the release stored at the last visit, "" = never
	NewCount  int    // releases newer than Seen ("N new since your last visit")
	Releases  []whatsNewRelease
	Base      string // base path, for the About link
	IsAdmin   bool   // About is an admin page: the others get no link
}

// whatsNewShown is how many releases the page shows, newest first: the page is for what changed lately, the
// jump card lists exactly these, and the full changelog on GitHub holds the rest (#1108).
const whatsNewShown = 5

// actionNotes is the section title a release uses for upgrade notes the admin must act on; "Breaking" is the
// other section that asks for action. Plain "Upgrade notes" (a migration, nothing to do) stay in Details.
const (
	actionNotes   = "Upgrade notes: action may be required"
	breakingTitle = "Breaking"
	plainNotes    = "Upgrade notes"
)

func isActionSection(title string) bool { return title == breakingTitle || title == actionNotes }

// wnActionBanner is the warn banner at the top of a release that asks the admin to act, with the headline of
// each such change; nil when the release has no Breaking or action-required section.
func wnActionBanner(r whatsNewRelease) *ui.BannerData {
	var lines []string
	for _, s := range r.Sections {
		if isActionSection(s.Title) {
			lines = append(lines, headlines(s)...)
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return &ui.BannerData{Tone: ui.ToneWarn, Title: "Action may be required", Text: strings.Join(lines, "; ")}
}

// wnLines is one section of a release as What's new lists it: its title and one headline per change.
type wnLines struct {
	Title string
	Lines []string
}

// wnHeadlines are the headline lists of a release: every section but the ones that are the banner (the same
// change is not said twice) and the plain upgrade notes (developer detail, in Details).
func wnHeadlines(r whatsNewRelease) []wnLines {
	var out []wnLines
	for _, s := range r.Sections {
		if isActionSection(s.Title) || s.Title == plainNotes {
			continue
		}
		if lines := headlines(s); len(lines) > 0 {
			out = append(out, wnLines{Title: s.Title, Lines: lines})
		}
	}
	return out
}

func headlines(s changelog.Section) []string {
	var out []string
	for _, it := range s.Items {
		if h := changelog.Headline(it); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// current is the installed release's entry (nil for a build that is no release, such as "dev").
func (p whatsNewView) current() *whatsNewRelease {
	for i := range p.Releases {
		if p.Releases[i].Installed {
			return &p.Releases[i]
		}
	}
	return nil
}

type whatsNewRelease struct {
	changelog.Release
	Installed bool // the running version
	New       bool // newer than the user's last visit
}

// seenVersion reads the stored news.seen preference ("" when absent or invalid).
func seenVersion(prefs map[string]string) string {
	var v string
	if json.Unmarshal([]byte(prefs[prefNewsSeen]), &v) != nil {
		return ""
	}
	return v
}

// newsCount is the number behind the avatar's news dot and the user menu's "N new".
func newsCount(prefs map[string]string) int {
	return changelog.NewSince(changelog.Embedded(), seenVersion(prefs))
}

// whatsNewData builds the page data from the state before this visit (prefs as read for the
// request), so the page can still mark what was new although opening it records the visit.
func whatsNewData(installed string, prefs map[string]string) whatsNewView {
	return whatsNewFrom(changelog.Embedded(), installed, prefs)
}

// whatsNewFrom is whatsNewData for the given releases: the newest whatsNewShown released ones, with the news
// counted over all of them.
func whatsNewFrom(rels []changelog.Release, installed string, prefs map[string]string) whatsNewView {
	seen := seenVersion(prefs)
	p := whatsNewView{Installed: installed, Seen: seen, NewCount: changelog.NewSince(rels, seen)}
	latest := changelog.Latest(rels)
	for _, r := range rels {
		if !changelog.Valid(r.Version) {
			continue // Unreleased is not a release a user can be on or catch up with
		}
		isNew := changelog.Compare(r.Version, seen) > 0
		if !changelog.Valid(seen) {
			isNew = r.Version == latest // matches NewSince's single hint for a first visit
		}
		// a local build says "v0.10.1"; the image is stamped "0.10.1"
		inst := r.Version == strings.TrimPrefix(installed, "v")
		if len(p.Releases) < whatsNewShown {
			p.Releases = append(p.Releases, whatsNewRelease{Release: r, Installed: inst, New: isNew})
		}
	}
	return p
}

// markNewsSeen records that the user has seen every release in this binary's changelog; the
// What's new page calls it after reading the old state. A failure only keeps the dot.
func (h *handler) markNewsSeen(r *http.Request) {
	latest := changelog.Latest(changelog.Embedded())
	p, ok := auth.FromContext(r.Context())
	if h.d.Prefs == nil || !ok || p.Subject == "" || latest == "" {
		return
	}
	val, _ := marshalPref(latest)
	// One local write: the mark is stored whether or not the browser still waits for the page (#1516).
	ctx := context.WithoutCancel(r.Context())
	if err := h.d.Prefs.SetUserPref(ctx, p.Subject, prefNewsSeen, val); err != nil {
		h.log.WarnContext(ctx, "record what's new visit", "err", err)
	}
}

// validateNewsSeen accepts news.seen through POST /prefs/news.seen ("Mark all as read" without
// opening the page): only a released version of this binary's changelog, so a client cannot
// store an arbitrary string or a future version that would hide later news.
func validateNewsSeen(raw []byte) (string, error) {
	var v string
	if err := decodeStrict(raw, &v); err != nil {
		return "", err
	}
	rels := changelog.Embedded()
	if v == changelog.Unreleased || !changelog.Known(rels, v) {
		return "", errPref
	}
	return marshalPref(v)
}

// whatsNew is GET /whats-new for every signed-in user: the page is built from the state before
// this visit, then the visit is recorded, so the page still marks what was new while the avatar
// dot (drawn after the mark) is gone.
func (h *handler) whatsNew(w http.ResponseWriter, r *http.Request) {
	p := whatsNewData(h.d.Version, h.userPrefs(r))
	h.markNewsSeen(r)
	v := h.view(r, "What’s new", "about", nil)
	p.Base, p.IsAdmin = v.Base, v.IsAdmin
	v.Crumbs = []ui.Crumb{{Label: "What’s new"}} // About is an admin page: Trail links it for admins only
	h.show(w, r, http.StatusOK, "whatsnew", v, whatsNewPage(p))
}

// sectionTone is the colour of a changelog section's label: fixes green, additions accent,
// security and breaking changes warn, the rest neutral.
func sectionTone(title string) ui.Tone {
	switch title {
	case "Fixed":
		return ui.ToneOK
	case "Added":
		return ui.ToneAccent
	case "Security", "Breaking":
		return ui.ToneWarn
	}
	return ui.ToneNeutral
}

// isoDay turns a changelog date (YYYY-MM-DD) into "8 Oct 2026"; anything else stays as written.
func isoDay(s string) string {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return s
	}
	return ui.StampCalendarDay(t)
}
