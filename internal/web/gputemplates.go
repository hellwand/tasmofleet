package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/httpx"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/ota"
	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/tasmotacmd"
	"github.com/hellwand/tasmofleet/internal/templates"
	"github.com/hellwand/tasmofleet/internal/transport"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The GPIO templates page, the Templates tab of Devices (/devices/templates, #327, #1457): devices grouped by template
// NAME and chip family, each group compared with its most common template or the one the person
// chose (?ref=<deviceID>, not stored), and the preview and apply pages behind "Make N devices match <name>…".
// The page's words are the person's, not the code's (#1143): the "reference" of the code is the model layout.
// Operators read; admins apply. All decisions are the service's (internal/templates, internal/policy);
// this file only turns them into pages.

// templatesPath is the page and its prefix. It was /policy/templates until #1457 moved the page to Devices: the
// templates are hardware setup, not a rule, so they have no place in the Policy tab row. The old prefix answers
// with a redirect (redirectOldTemplates) and nothing else.
const templatesPath = "/devices/templates"

// oldTemplatesPath is where the page lived before #1457. Only the redirect knows it.
const oldTemplatesPath = policyPath + "/templates"

func (h *handler) registerGPIOTemplates(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), op, adm func(http.Handler) http.Handler) {
	if h.d.Policy == nil || h.d.Templates == nil {
		return
	}
	route("GET "+templatesPath, op, func(w http.ResponseWriter, r *http.Request) { h.gtRender(w, r, false) })
	route("POST "+templatesPath+"/read", op, func(w http.ResponseWriter, r *http.Request) {
		limitBody(w, r)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		h.gtRender(w, r, true)
	})
	// POST only: the preview reads the devices live, so it is not a link anyone can send (CSRF).
	route("POST "+templatesPath+"/preview", adm, h.gtPreview)
	route("POST "+templatesPath+"/apply", adm, h.gtApply)
	// The old address: a bookmark, or a form a person left open before the move (#1457). Any method, the whole subtree.
	route(oldTemplatesPath, op, h.redirectOldTemplates)
	route(oldTemplatesPath+"/", op, h.redirectOldTemplates)
}

// redirectOldTemplates answers every request under /policy/templates with 308 to the same path under
// /devices/templates, query string kept: 308 keeps the method and the body, so a form posted from a page drawn
// before the move still reaches its handler (which then checks the role and the CSRF token as for any request: the
// guards run before this handler and again at the target). The Location is built from the base path and the fixed
// new prefix, never from the Host header or the scheme, and goes through LocalPath. A removable shim (docs/dev/principles.md).
func (h *handler) redirectOldTemplates(w http.ResponseWriter, r *http.Request) {
	target := url.URL{Path: templatesPath + strings.TrimPrefix(r.URL.Path, oldTemplatesPath), RawQuery: r.URL.RawQuery}
	http.Redirect(w, r, httpx.BasePath(r.Context())+httpx.LocalPath(target.String()), http.StatusPermanentRedirect) //nolint:gosec // G710: validated base path + LocalPath
}

// ---- the tab ----

type gtDiffLine struct{ Pin, Have, Want string }

type gtPinRow struct {
	Pin, Ref, Dev string
	Bad           bool
}

type gtPins struct {
	Summary, Fine, Device string
	Rows                  []gtPinRow
	Open                  bool
}

type gtDevice struct {
	ID         model.DeviceID
	Name, Href string
	Chip       string // the status chip ("" = none)
	Tone       ui.Tone
	Meta       string // "live", "live · tasmota-minimal", "from backup"
	At         time.Time
	// Age is how long ago a live or stale reading was taken (#599); nil for a backup, which shows At.
	Age        *readAge
	ReadFailed bool // the newest attempt to read the device failed: Age is older than it should be
	Diff       []gtDiffLine
	WantWord   string // "model layout" or "variant A"
	Why        string
	Ref        bool   // the group's model layout: its first row, in its own colour (#547)
	Pick       bool   // a tick box: the model layout can be applied
	UseRef     string // href of "Use as model layout" ("" = none)
	Pins       *gtPins
}

type gtNote struct {
	Text   string // the plain note
	Choose string // bold lead-in of "Choose a model layout."
	Back   string // href of "Back to most common"
	Tail   string // text after the back link
}

type gtGroup struct {
	Title, Chip, Count string
	Note               gtNote
	Rows               []gtDevice
	Apply              *gtApply
	Fine               string // a line under the rows
}

type gtApply struct {
	FormID string
	Fields []ui.KVRow // the hidden fields of the group's form
	N      int
	Layout string // the device whose layout the others are made to match: "Make 2 devices match <Layout>…"
}

type gtListItem struct {
	Name, Href, Why string
	Chip, Title     string // "Used by one device": template name and chip
}

type gtView struct {
	Base, CSRF string
	Admin      bool
	Summary    string
	ReadAt     time.Time
	Groups     []gtGroup
	NotJudged  []gtListItem
	// Nothing is how many devices the "Nothing to compare" section holds: the ones that cannot be compared, the
	// ones on a built-in module and the ones whose template nobody else uses.
	Nothing     int
	CanBackup   bool
	BackupIDs   []model.DeviceID
	BuiltIn     []gtListItem
	OneDevice   []gtListItem
	Empty       bool
	Differ      int
	Stacks      [][]gtCardRef
	Failed      string
	Throttled   bool
	GroupsCount int
	// RefreshHref is where the page asks for fresh readings by itself when it opens (#599): the cached
	// readings are drawn first, with their age. "" on a page that was just refreshed.
	RefreshHref string
	// ReadFailed counts the devices that could not be read in the newest attempt; their last values stay.
	ReadFailed int
}

// gtCardRef places one card in a stack: the group index, or -1 for the "Nothing to compare" card (Fold "nothing").
type gtCardRef struct {
	Group int // index into Groups, -1 for the fold
	Fold  string
	Rank  int // phone place (ui.StackRank): the cards in reading order
}

// gtRefs reads ?ref=<deviceID> (repeatable; "ref" is the query name of the model layout). The group of a device comes from the cached overview, so
// a forged id of a device that is no live member of any group is dropped by the service's planning.
func (h *handler) gtRefs(r *http.Request, base templates.Overview) (templates.Refs, []model.DeviceID) {
	refs := templates.Refs{}
	var ids []model.DeviceID
	for _, s := range r.URL.Query()["ref"] {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		id := model.DeviceID(n)
		for _, g := range base.Groups {
			if g.Key.BuiltIn {
				continue
			}
			if slices.ContainsFunc(g.Devices, func(d templates.DeviceView) bool { return d.ID == id }) {
				refs[g.Key] = id
				ids = append(ids, id)
			}
		}
	}
	return refs, ids
}

// gtRender draws the tab. A plain GET only uses what is cached and asks the page to refresh itself
// (#599); the POST that does so (the "Read again" button, or the page's own htmx request when it opens)
// reads the devices. The page's own request gets the page body only, to swap into the page.
func (h *handler) gtRender(w http.ResponseWriter, r *http.Request, refresh bool) {
	ctx := r.Context()
	// The title is the menu entry's name, so the answer of Read again (a POST below the page) draws no doubled
	// trail "Devices / Templates / GPIO templates"; the h1 says what the page holds.
	v := h.view(r, "Templates", "templates", nil)
	// The first pass uses the most common reference everywhere; it also tells which group a ?ref belongs to.
	base, err := h.d.Templates.Overview(ctx, nil, refresh)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ov := base
	refs, chosen := h.gtRefs(r, base)
	if len(refs) > 0 {
		if ov, err = h.d.Templates.Overview(ctx, refs, false); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	p := h.gtBuild(ov, base, chosen, v.IsAdmin, r.URL.Query())
	p.Base, p.CSRF, p.Admin = v.Base, v.CSRF, v.IsAdmin
	p.ReadFailed = ov.ReadFailed
	if !refresh && !p.Empty {
		p.RefreshHref = v.Base + templatesPath + "/read"
		if q := r.URL.RawQuery; q != "" {
			p.RefreshHref += "?" + q
		}
	}
	p.CanBackup = v.IsAdmin && h.d.BackupBatch != nil
	if r.Header.Get("HX-Request") == "true" { // the page's own refresh: just the page, no flash
		h.component(w, r, http.StatusOK, policyTemplatesPage(p))
		return
	}
	if refresh {
		switch {
		case ov.Throttled:
			v.Flash = "Read again was asked a moment ago; the readings shown are the last ones."
		default:
			v.Flash = "Read again finished."
		}
	}
	h.show(w, r, http.StatusOK, "policy_templates", v, policyTemplatesPage(p))
}

func groupTitle(k policy.GroupKey) string { return k.Name }

// gtBuild turns the overview into the cards.
func (h *handler) gtBuild(ov, base templates.Overview, chosen []model.DeviceID, admin bool, q url.Values) gtView {
	p := gtView{ReadAt: ov.ReadAt, Throttled: ov.Throttled}
	var rank int
	groupsShown := 0
	cannot, needRef := 0, 0
	baseNeeds := map[policy.GroupKey]bool{}
	for _, g := range base.Groups {
		baseNeeds[g.Key] = g.NeedsReference
	}
	// The groups stay in the service's order (chip family, then template name): the page refreshes by
	// itself, so what the devices answered must never move a card (#549). Attention is in the summary
	// line and the row chips.
	for _, g := range ov.Groups {
		if len(g.Devices) < 2 {
			it := gtListItem{Title: groupTitle(g.Key), Chip: chipLabel(g.Key.Family)}
			if len(g.Devices) == 1 {
				it.Name, it.Href = g.Devices[0].Name, h.devHrefOf(g.Devices[0].ID)
			}
			p.OneDevice = append(p.OneDevice, it)
			continue
		}
		groupsShown++
		rank++
		gg, differ, cant := h.gtGroupOf(g, baseNeeds[g.Key], admin, rank, q)
		p.Differ += differ
		cannot += cant
		if g.NeedsReference {
			needRef++
		}
		p.Groups = append(p.Groups, gg)
	}
	for _, g := range ov.BuiltIn {
		for _, d := range g.Devices {
			p.BuiltIn = append(p.BuiltIn, gtListItem{Name: d.Name, Href: h.devHrefOf(d.ID), Why: builtInText(g.Key.Name, d.Reading)})
		}
	}
	for _, d := range ov.NotJudged {
		p.NotJudged = append(p.NotJudged, gtListItem{Name: d.Name, Href: h.devHrefOf(d.ID), Why: d.NotJudgedReason})
		if d.Source == templates.SourceNone && strings.Contains(strings.ToLower(d.NotJudgedReason), "no backup") {
			p.BackupIDs = append(p.BackupIDs, d.ID)
		}
	}
	p.GroupsCount = groupsShown
	p.Nothing = len(p.NotJudged) + len(p.BuiltIn) + len(p.OneDevice)
	p.Summary = plural(groupsShown, "group") + " · " + plural(p.Differ, "device") + " with different pins"
	if needRef > 0 {
		p.Summary += " · " + plural(needRef, "group") + " need a model layout"
		if needRef == 1 {
			p.Summary = strings.Replace(p.Summary, "1 group need a model layout", "1 group needs a model layout", 1)
		}
	}
	if cannot > 0 {
		p.Summary += " · " + strconv.Itoa(cannot) + " cannot be changed here"
	}
	if p.Nothing > 0 {
		p.Summary += " · " + strconv.Itoa(p.Nothing) + " with nothing to compare"
	}
	p.Empty = len(p.Groups)+len(p.NotJudged)+len(p.BuiltIn)+len(p.OneDevice) == 0
	p.Stacks = gtStacks(p)
	return p
}

// devHrefOf is the device page; Base is added by the template through gtHref.
func (h *handler) devHrefOf(id model.DeviceID) string { return "/devices/" + devStr(id) }

func builtInText(module string, r policy.TemplateDevice) string {
	if r.Module != nil {
		return module + " (module " + strconv.Itoa(r.Module.Number) + ")"
	}
	return module
}

// gtStacks deals the cards into the two column stacks (balanced by an estimate of their height) in
// reading order; the "Nothing to compare" card comes after the groups. The estimate counts devices only: a
// verdict, a diff or an opened pin table changes a card's height but never the column it sits in (#549).
func gtStacks(p gtView) [][]gtCardRef {
	cards := make([]gtCardRef, 0, len(p.Groups)+1)
	for i := range p.Groups {
		cards = append(cards, gtCardRef{Group: i})
	}
	if p.Nothing > 0 {
		cards = append(cards, gtCardRef{Group: -1, Fold: "nothing"})
	}
	// size is the card's height in lines of text, close enough to put the next card under the shorter stack.
	size := func(c gtCardRef) int {
		if c.Group >= 0 {
			return 4 + 2*len(p.Groups[c.Group].Rows)
		}
		return 6 + 2*len(p.NotJudged) + len(p.BuiltIn) + 2
	}
	stacks := make([][]gtCardRef, 2)
	var h [2]int
	for i, c := range cards {
		c.Rank = i + 1
		k := 0
		if h[1] < h[0] {
			k = 1
		}
		stacks[k] = append(stacks[k], c)
		h[k] += size(c)
	}
	if len(stacks[1]) == 0 {
		return stacks[:1]
	}
	return stacks
}

func variantLetter(i int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	return letters[i%len(letters) : i%len(letters)+1]
}

// gtGroupOf builds one group card. differ counts the devices that differ and can be changed, cannot
// those that differ but are refused.
func (h *handler) gtGroupOf(g templates.GroupView, baseNeedsRef, admin bool, rank int, q url.Values) (gg gtGroup, differ, cannot int) {
	gg = gtGroup{Title: groupTitle(g.Key), Chip: chipLabel(g.Key.Family), Count: strconv.Itoa(len(g.Devices)) + " devices"}
	fam := string(g.Key.Family)

	var refID model.DeviceID
	var refT *policy.GPIOTemplate
	if g.Reference != nil {
		refID, refT = g.Reference.Device.ID, g.Reference.Device.Template
	}
	// Variants for a group without a reference: layouts of the live devices, most used first.
	variant := map[string]int{}
	var firstLive *policy.GPIOTemplate
	if g.Reference == nil {
		counts := map[string]int{}
		first := map[string]model.DeviceID{}
		var order []string
		for _, d := range g.Devices {
			if d.Reading.Live && d.Reading.State() == policy.OnTemplate {
				fp := d.Reading.Template.Fingerprint()
				if counts[fp] == 0 {
					order = append(order, fp)
					first[fp] = d.ID
				}
				counts[fp]++
			}
		}
		sort.SliceStable(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
		for i, fp := range order {
			variant[fp] = i
		}
		for _, d := range g.Devices {
			if len(order) > 0 && d.ID == first[order[0]] {
				firstLive = d.Reading.Template
			}
		}
		gg.Note = noteChoose(order, counts)
		gg.Fine = "Differences are shown against variant A until you choose. Nothing can be applied without a model layout."
	} else {
		gg.Note = gtNoteOf(g, baseNeedsRef, q, h)
	}

	now := h.d.Clock.Now()
	variantShown := map[int]bool{} // the diff of a variant is listed once, under its first device
	canApply := admin && g.Reference != nil
	for _, d := range g.Devices {
		row := gtDevice{ID: d.ID, Name: d.Name, Href: h.devHrefOf(d.ID), Meta: "live", WantWord: "model layout", At: time.Time{}, ReadFailed: d.ReadFailed}
		switch d.Source {
		case templates.SourceBackup:
			row.Meta, row.At = "from backup", d.ReadAt
		case templates.SourceLive:
			a := newReadAge(now, d.ReadAt)
			row.Age = &a
		case templates.SourceStale:
			a := newReadAge(now, d.ReadAt)
			a.Stale = true // the service decided: it is past the hour
			row.Meta, row.Age = "last read live", &a
		case templates.SourceNone: // never read, no backup: nothing to date
		}
		if d.Reading.Variant == "minimal" {
			row.Meta += " · tasmota-minimal"
		}
		live := d.Reading.Live && d.Reading.State() == policy.OnTemplate
		if live && d.ID != refID {
			row.UseRef = gtRefHref(q, g, d.ID)
		}
		switch {
		case g.Reference != nil && d.ID == refID: // chosen or the most common layout: the yardstick of the group
			row.Chip, row.Tone, row.Ref = "Model layout", ui.ToneAccent, true
		case d.Plan == nil && g.Reference != nil:
			row.Chip, row.Tone = "Can’t be compared", ui.ToneNeutral
			row.Why = d.NotJudgedReason
			if row.Why == "" {
				row.Why = "Its template was read from a backup; backup values are shown, never applied."
			}
		case d.Plan != nil && d.Plan.Refusal != policy.RefuseNone:
			row.Chip, row.Tone = "Cannot apply", ui.ToneDanger
			row.Why = d.Plan.Reason
			row.Diff = gtDiffLines(d.Plan.Diff)
			cannot++
		case d.Plan != nil && d.Plan.Matches:
			row.Chip, row.Tone = "Same", ui.ToneOK
		case d.Plan != nil:
			row.Chip, row.Tone = "Different pins", ui.ToneWarn
			row.Diff = gtDiffLines(d.Plan.Diff)
			differ++
			row.Pick = canApply
			if d.Reading.Template != nil && refT != nil {
				row.Pins = gtPinTable(fam, d.Name, *refT, *d.Reading.Template, false)
			}
		case g.Reference == nil && live:
			i := variant[d.Reading.Template.Fingerprint()]
			row.Chip, row.Tone = "Variant "+variantLetter(i), ui.ToneNeutral
			row.WantWord = "variant A"
			if i > 0 && firstLive != nil && !variantShown[i] {
				variantShown[i] = true
				if diff, err := policy.DiffTemplates(g.Key.Family, *d.Reading.Template, *firstLive); err == nil {
					row.Diff = gtDiffLines(diff)
				}
			}
		default:
			row.Chip, row.Tone = "Can’t be compared", ui.ToneNeutral
			row.Why = d.NotJudgedReason
		}
		if d.Source == templates.SourceStale && row.Why != "" && d.NotJudgedReason == "" {
			// the planner words a non-live reading as "read from a backup"; this one is an old live reading
			row.Why = "Last read live more than an hour ago: shown as stale, never applied. It is read again when this page opens."
			if !d.OfflineSince.IsZero() {
				row.Why = "Last read live more than an hour ago: shown as stale, never applied. The device is offline, so it is read again when it is back."
			}
		}
		gg.Rows = append(gg.Rows, row)
	}
	if g.Reference != nil { // the reference first, the others stay in id order
		if i := slices.IndexFunc(gg.Rows, func(r gtDevice) bool { return r.Ref }); i > 0 {
			gg.Rows = slices.Concat(gg.Rows[i:i+1], gg.Rows[:i], gg.Rows[i+1:])
		}
	}
	if differ == 1 { // one device differs: its pin table is open, with more it stays a line to open
		for i := range gg.Rows {
			if gg.Rows[i].Pins != nil {
				gg.Rows[i].Pins.Open = true
			}
		}
	}
	if canApply && differ > 0 {
		gg.Apply = &gtApply{FormID: "gt-f-" + strconv.Itoa(rank), N: differ, Fields: gtGroupFields(g.Key, refID, g.Reference.How), Layout: deviceName(g, refID)}
		// The devices without a tick box go along, so the preview can say why each one is not included.
		for _, row := range gg.Rows {
			if !row.Pick {
				gg.Apply.Fields = append(gg.Apply.Fields, ui.KVRow{Key: "pick", Value: devStr(row.ID)})
			}
		}
	}
	return gg, differ, cannot
}

// deviceName is the name of a device of the group ("" when it is not a member).
func deviceName(g templates.GroupView, id model.DeviceID) string {
	for _, d := range g.Devices {
		if d.ID == id {
			return d.Name
		}
	}
	return ""
}

func gtGroupFields(k policy.GroupKey, ref model.DeviceID, how policy.RefHow) []ui.KVRow {
	return []ui.KVRow{{Key: "family", Value: string(k.Family)}, {Key: "name", Value: k.Name},
		{Key: "ref", Value: devStr(ref)}, {Key: "how", Value: string(how)}}
}

func noteChoose(order []string, counts map[string]int) gtNote {
	switch {
	case len(order) == 0:
		return gtNote{Choose: "Choose a model layout.", Text: " Fewer than two devices were read live, so none is picked for you."}
	case len(order) >= 2 && counts[order[0]] == counts[order[1]]:
		var tied []string
		for i, fp := range order {
			if counts[fp] == counts[order[0]] {
				tied = append(tied, variantLetter(i))
			}
		}
		return gtNote{Choose: "Choose a model layout.", Text: " Variants " + strings.Join(tied[:len(tied)-1], ", ") + " and " + tied[len(tied)-1] +
			" are used by " + strconv.Itoa(counts[order[0]]) + " devices each, so none is picked for you."}
	}
	return gtNote{Choose: "Choose a model layout.", Text: " No layout is used by most devices."}
}

func gtNoteOf(g templates.GroupView, baseNeedsRef bool, q url.Values, h *handler) gtNote {
	ref := g.Reference
	if ref.How == policy.RefChosen {
		n := gtNote{Text: "Model layout: chosen, " + deviceName(g, ref.Device.ID) + " · ", Back: gtBackHref(q, g, ref.Device.ID)}
		if baseNeedsRef {
			n.Tail = " (none: a tie)"
		}
		return n
	}
	t := "Model layout: most common, " + strconv.Itoa(ref.Count) + " of " + strconv.Itoa(ref.Of) + " read live"
	if ref.Count == ref.Of {
		t += " · all match"
	}
	return gtNote{Text: t}
}

func gtDiffLines(diff []policy.DiffLine) []gtDiffLine {
	out := make([]gtDiffLine, 0, len(diff))
	for _, l := range diff {
		pin := l.Text
		if i := strings.IndexAny(l.Text, ": "); i > 0 {
			pin = l.Text[:i]
		}
		out = append(out, gtDiffLine{Pin: pin, Have: l.Have, Want: l.Want})
	}
	return out
}

// gtRefQuery is the tab address with the other groups' choices kept and this group's set to id (0 = none).
func gtRefQuery(q url.Values, g templates.GroupView, id model.DeviceID) string {
	var keep []string
	for _, s := range q["ref"] {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			continue
		}
		own := slices.ContainsFunc(g.Devices, func(d templates.DeviceView) bool { return int64(d.ID) == n })
		if !own {
			keep = append(keep, s)
		}
	}
	if id != 0 {
		keep = append(keep, devStr(id))
	}
	if len(keep) == 0 {
		return templatesPath
	}
	v := url.Values{"ref": keep}
	return templatesPath + "?" + v.Encode()
}

func gtRefHref(q url.Values, g templates.GroupView, id model.DeviceID) string {
	return gtRefQuery(q, g, id)
}
func gtBackHref(q url.Values, g templates.GroupView, _ model.DeviceID) string {
	return gtRefQuery(q, g, 0)
}

// gtPinTable lists the entries of the model layout and the device side by side. Pins that are None on
// both are left out (counted in the fine print), and so are FLAG and BASE unless they differ; the rows that
// differ are marked.
func gtPinTable(family, device string, ref, dev policy.GPIOTemplate, open bool) *gtPins {
	tab := tasmotacmd.GPIO()
	pins := &gtPins{Device: device, Open: open}
	total, differ, none := len(ref.GPIO), 0, 0
	for i := range ref.GPIO {
		if i >= len(dev.GPIO) {
			break
		}
		a, b := ref.GPIO[i], dev.GPIO[i]
		if a == 0 && b == 0 {
			none++
			continue
		}
		pin, _ := tab.PhysicalPin(family, i)
		label := "GPIO" + strconv.Itoa(pin)
		if family == string(model.ChipESP8266) && pin == 17 {
			label = "ADC0"
		}
		row := gtPinRow{Pin: label, Ref: tab.FunctionName(family, a), Dev: tab.FunctionName(family, b), Bad: a != b}
		if row.Bad {
			differ++
		}
		pins.Rows = append(pins.Rows, row)
	}
	flagBase := gtFlagBase(ref, dev)
	differ += len(flagBase)
	total += len(flagBase) // FLAG and BASE count as entries only when they are shown
	pins.Rows = append(pins.Rows, flagBase...)
	pins.Summary = "Pins · " + strconv.Itoa(differ) + " of " + strconv.Itoa(total) + " different"
	if none > 0 {
		pins.Fine = strconv.Itoa(none) + " more pins are unused on both. "
	}
	pins.Fine += "Pins set on a single device with the Gpio command are not compared."
	return pins
}

// gtFlagBase is the FLAG and BASE rows of two templates that differ. They are numbers of the firmware's
// template format that nobody chooses, so a table shows them only when they are the difference (#1143).
func gtFlagBase(ref, dev policy.GPIOTemplate) []gtPinRow {
	var rows []gtPinRow
	for _, e := range []struct {
		n    string
		a, b int
	}{{"FLAG", ref.Flag, dev.Flag}, {"BASE", ref.Base, dev.Base}} {
		if e.a != e.b {
			rows = append(rows, gtPinRow{Pin: e.n, Ref: strconv.Itoa(e.a), Dev: strconv.Itoa(e.b), Bad: true})
		}
	}
	return rows
}

// ---- preview ----

type gtPrevRow struct {
	ID               model.DeviceID
	Name, Href, Meta string
	ReadAt           time.Time
	Diff             []gtPlanDiff
	Cmd              string
	PowerOn          string // the one sentence about the relays after the restart (the device's own, or the general one)
	Warning          string
}

type gtPlanDiff struct{ Pin, Have, Want string }

type gtExcl struct{ Name, Href, Why string }

type gtPreview struct {
	Base, CSRF  string
	Title       string
	Group       string
	Ref         string
	RefHref     string
	RefHow      string
	RefAt       time.Time
	RefPins     []gtPinRow
	RefFine     string
	RefName     string
	Rows        []gtPrevRow
	Excluded    []gtExcl
	Digest      string
	Steps       string // the banner's line: the backup, one device at a time, and what happens when one fails
	Fields      []ui.KVRow
	N           int
	Cancel      string
	Stale       bool
	NeedConsent bool
	Count       string
}

func parseGroupKey(r *http.Request) (policy.GroupKey, model.DeviceID, []model.DeviceID, bool) {
	k := policy.GroupKey{Family: model.ChipFamily(r.PostForm.Get("family")), Name: r.PostForm.Get("name")}
	n, err := strconv.ParseInt(r.PostForm.Get("ref"), 10, 64)
	if k.Family == "" || k.Name == "" || err != nil || n <= 0 {
		return k, 0, nil, false
	}
	var ids []model.DeviceID
	seen := map[model.DeviceID]bool{}
	for _, s := range r.PostForm["pick"] {
		if m, err := strconv.ParseInt(s, 10, 64); err == nil && m > 0 && !seen[model.DeviceID(m)] {
			seen[model.DeviceID(m)] = true
			ids = append(ids, model.DeviceID(m))
		}
	}
	return k, model.DeviceID(n), ids, true
}

func (h *handler) gtForm(w http.ResponseWriter, r *http.Request) (templates.Request, bool) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return templates.Request{}, false
	}
	k, ref, ids, ok := parseGroupKey(r)
	if !ok {
		h.message(w, r, http.StatusBadRequest, h.view(r, "Nothing to apply", "templates", "Choose a group, a reference and at least one device on the GPIO templates page."))
		return templates.Request{}, false
	}
	if why := h.gtAPIOff(r.Context(), ref, ids); why != "" {
		h.message(w, r, http.StatusConflict, h.view(r, "Apply GPIO template", "templates", "Nothing was sent. "+why))
		return templates.Request{}, false
	}
	return templates.Request{Group: k, Reference: ref, Devices: ids, Chosen: r.PostForm.Get("how") == string(policy.RefChosen)}, true
}

// gtAPIOff names the devices of a template request whose HTTP API is off and which nothing else reaches (#645): the
// reference is read, the others are backed up and written. The request is refused as a whole before any device is
// read or sent anything, as a plan that includes a device it cannot reach would not be the one reviewed.
func (h *handler) gtAPIOff(ctx context.Context, ref model.DeviceID, ids []model.DeviceID) string {
	var b strings.Builder
	name := func(id model.DeviceID) string {
		d, _ := h.d.Inventory.Get(ctx, id) // a vanished device shows as an empty name
		return d.Name
	}
	if why := h.apiOffBlock(ctx, ref, transport.ActCommands); why != "" {
		fmt.Fprintf(&b, "%s: %s ", name(ref), why)
	}
	for _, id := range ids {
		if id == ref {
			continue
		}
		why := h.apiOffBlock(ctx, id, transport.ActWrites)
		if why == "" {
			why = h.apiOffBlock(ctx, id, transport.ActBackup)
		}
		if why != "" {
			fmt.Fprintf(&b, "%s: %s ", name(id), why)
		}
	}
	return strings.TrimSpace(b.String())
}

func (h *handler) gtPreview(w http.ResponseWriter, r *http.Request) {
	req, ok := h.gtForm(w, r)
	if !ok {
		return
	}
	h.gtPreviewRender(w, r, req, http.StatusOK, false, false)
}

func (h *handler) gtPreviewRender(w http.ResponseWriter, r *http.Request, req templates.Request, status int, stale, needConsent bool) {
	pv, err := h.d.Templates.Preview(r.Context(), req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, "Apply GPIO template", "templates", nil)
	v.Crumbs = []ui.Crumb{{Label: "Apply"}} // Devices / Templates / Apply: the entry is the second step
	p := h.gtPreviewOf(pv, req, r.PostForm.Get("how"), v)
	p.Stale, p.NeedConsent = stale, needConsent
	h.show(w, r, status, "policy_templates_preview", v, gpioPreviewPage(p))
}

func (h *handler) gtPreviewOf(pv templates.Preview, req templates.Request, how string, v view) gtPreview {
	fam := string(req.Group.Family)
	p := gtPreview{Base: v.Base, CSRF: v.CSRF, Group: req.Group.Name, Ref: pv.Reference.Name, RefHref: h.devHrefOf(pv.Reference.ID),
		RefHow: "Chosen", RefAt: pv.Reference.ReadAt, Digest: pv.Digest, N: len(pv.Rows),
		Steps: pv.BackupLine + " Relays can switch while the pins change. Devices go one at a time, each restarted once and checked afterwards; if one fails, the rest are not started.",
		Count: plural(len(pv.Rows), "device"), Cancel: templatesPath}
	if how == string(policy.RefMostCommon) {
		p.RefHow = "Most common"
	} else {
		p.Cancel = templatesPath + "?" + url.Values{"ref": {devStr(req.Reference)}}.Encode()
	}
	p.Title = "Apply the " + req.Group.Name + " template to " + plural(len(pv.Rows), "device")
	p.Fields = gtGroupFields(req.Group, req.Reference, policy.RefHow(how))
	for _, row := range pv.Rows {
		p.Fields = append(p.Fields, ui.KVRow{Key: "pick", Value: devStr(row.Device.ID)})
		r := gtPrevRow{ID: row.Device.ID, Name: row.Device.Name, Href: h.devHrefOf(row.Device.ID), ReadAt: row.Device.ReadAt, Warning: row.Warning,
			Meta: chipLabel(row.Device.Family) + " · read live",
			Cmd:  strings.Join(row.Plan.Commands, "\n")}
		for _, l := range gtDiffLines(row.Plan.Diff) {
			r.Diff = append(r.Diff, gtPlanDiff(l))
		}
		// One power-on sentence: the device's own PowerOnState when the service could read it, otherwise the
		// general one. That relays can switch while the pins change is said once, in the banner.
		r.PowerOn = row.Device.PowerOnStateText
		if r.PowerOn == "" {
			r.PowerOn = "After the restart the relays follow their PowerOnState."
		}
		p.Rows = append(p.Rows, r)
	}
	for _, e := range pv.Excluded {
		// Apply must judge the same request as this preview, or its digest cannot match.
		p.Fields = append(p.Fields, ui.KVRow{Key: "pick", Value: devStr(e.Device.ID)})
		p.Excluded = append(p.Excluded, gtExcl{Name: e.Device.Name, Href: h.devHrefOf(e.Device.ID), Why: e.Why})
	}
	// The model layout as a table: the entries that are not None, then FLAG and BASE when a device differs in them
	// (each device's own changes list them as well).
	tab := tasmotacmd.GPIO()
	none := 0
	for i, c := range pv.ReferenceTemplate.GPIO {
		if c == 0 {
			none++
			continue
		}
		pin, _ := tab.PhysicalPin(fam, i)
		label := "GPIO" + strconv.Itoa(pin)
		if req.Group.Family == model.ChipESP8266 && pin == 17 {
			label = "ADC0"
		}
		p.RefPins = append(p.RefPins, gtPinRow{Pin: label, Ref: tab.FunctionName(fam, c)})
	}
	shown := map[string]bool{}
	for _, row := range pv.Rows {
		if row.Device.Reading.Template == nil {
			continue
		}
		for _, r := range gtFlagBase(pv.ReferenceTemplate, *row.Device.Reading.Template) {
			if !shown[r.Pin] {
				shown[r.Pin] = true
				p.RefPins = append(p.RefPins, gtPinRow{Pin: r.Pin, Ref: r.Ref})
			}
		}
	}
	if none > 0 {
		p.RefFine = strconv.Itoa(none) + " more pins are unused. "
	}
	p.RefName = pv.ReferenceTemplate.Name
	return p
}

// ---- apply ----

func (h *handler) gtApply(w http.ResponseWriter, r *http.Request) {
	req, ok := h.gtForm(w, r)
	if !ok {
		return
	}
	// The Apply button is the confirmation that devices restart and relays may switch (maintainer decision on
	// #327): its own name and value, confirm=1, is what is read here; since #1143 there is no tick box besides it.
	// A post without it, from a hand-made form or a script, gets the preview again and nothing is sent.
	if r.PostForm.Get("confirm") != "1" {
		h.gtPreviewRender(w, r, req, http.StatusUnprocessableEntity, false, true)
		return
	}
	pr, _ := auth.FromContext(r.Context())
	batch, refused, err := h.d.Templates.Apply(ota.WithActorKind(r.Context(), pr.Method), actor(r), req, r.PostForm.Get("digest"))
	switch {
	case errors.Is(err, templates.ErrStaleDigest):
		h.gtPreviewRender(w, r, req, http.StatusConflict, true, false)
		return
	case errors.Is(err, templates.ErrNothingToApply):
		h.message(w, r, http.StatusConflict, h.view(r, "Nothing to change", "templates", "Nothing was sent: no device of the selection can be sent the template any more."))
		return
	case err != nil:
		h.fail(w, r, err)
		return
	}
	if len(refused) == 0 {
		redirect(w, r, "/transactions/"+strconv.FormatInt(int64(batch), 10))
		return
	}
	s := fixStarted{Batch: batch}
	for _, x := range refused {
		d, _ := h.d.Inventory.Get(r.Context(), x.DeviceID) // a vanished device shows as an empty name
		s.Skipped = append(s.Skipped, fixSkipView{Label: d.Name, Reason: x.Reason})
	}
	v := h.view(r, "Apply GPIO template", "templates", nil)
	v.Crumbs = []ui.Crumb{{Label: "Apply"}} // Devices / Templates / Apply: the entry is the second step
	h.show(w, r, http.StatusOK, "policy_templates_started", v, gpioStartedPage(v.Base, s))
}
