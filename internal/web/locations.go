package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The Locations page, a tab of Devices (/devices/locations, #1341): the list of the places devices are in, with Add,
// Edit and Delete. Edit is a page of its own (locationedit.go): the name and the expected values
// (#1342). A location is TasmoFleet's own record and is never sent to a device, so nothing here talks to one (no
// transport). Admins only, like the Edit page. The rules (a name is 1-64 characters and unique ignoring
// case, the home base and a location with devices cannot be deleted) are the service's (Deps.Locations,
// inventory.Manager); this file only turns its answers into pages.
//
// There are two routes and no sub-paths: /devices/locations/{id}/delete would overlap /devices/{id}/backups/delete,
// which Go's mux refuses at registration. GET ?edit=<id> is the Edit page of one location and ?delete=<id> the
// confirmation page without JavaScript; a GET never writes. The POST names its operation (op=add, edit or delete) and the
// location (id).

const locationsPath = "/devices/locations"

// locationsTitle is the page's name in the window title, the phone header and the h1.
const locationsTitle = "Locations"

// registerLocations adds the page's two routes; without the service there are none, so the address is no page.
func (h *handler) registerLocations(route func(string, func(http.Handler) http.Handler, http.HandlerFunc), adm func(http.Handler) http.Handler) {
	if h.d.Locations == nil {
		return
	}
	route("GET "+locationsPath, adm, h.locationsGet)
	route("POST "+locationsPath, adm, h.locationsPost)
}

// locProblem is a refusal that belongs to the page and no input: the banner on top. Kind is "home", "inuse" or "gone";
// Verb is what was tried ("edit", "delete"). The words are drawn from the fresh list, so the count is the count now.
type locProblem struct {
	Kind, Verb string
	ID         model.LocationID
}

// locationsView is what the page draws. The zero value of every field after Base and CSRF is the plain page.
type locationsView struct {
	Base, CSRF string
	Locs       []model.Location
	Devices    int // all devices, summed over the locations
	Problem    *locProblem
	// AddName and AddErr are the Add form's typed value and its field error.
	AddName, AddErr string
}

// locID reads a location id from a form or query value; false for anything that is no positive number.
func locID(s string) (model.LocationID, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return model.LocationID(n), err == nil && n > 0
}

// locationName is the name of the location id in locs, "" when it is not among them.
func locationName(locs []model.Location, id model.LocationID) string {
	for _, l := range locs {
		if l.ID == id {
			return l.Name
		}
	}
	return ""
}

func (h *handler) locationsGet(w http.ResponseWriter, r *http.Request) {
	var lv locationsView
	if id, ok := locID(r.URL.Query().Get("edit")); ok {
		l, err := h.d.Locations.GetLocation(r.Context(), id)
		switch {
		case err == nil:
			h.renderLocationEdit(w, r, http.StatusOK, locationFormOf(l))
			return
		case !errors.Is(err, store.ErrNotFound): // an unknown one is an old link: the list says what there is
			h.fail(w, r, err)
			return
		}
	}
	if id, ok := locID(r.URL.Query().Get("delete")); ok {
		locs, err := h.d.Locations.ListLocations(r.Context())
		if err != nil {
			h.fail(w, r, err)
			return
		}
		for _, l := range locs {
			if l.ID == id && locDeletable(l) {
				h.renderActionConfirm(w, r, "locations", actionConfirm{
					Last: "Delete", Action: locationsPath, CancelHref: locationsPath,
					Fields: []confirmField{{"op", "delete"}, {"id", locIDText(l.ID)}},
				}.words(deleteLocationWords(l.Name)))
				return
			}
		}
	}
	h.renderLocations(w, r, http.StatusOK, lv)
}

// renderLocations draws the page from a fresh read of the list: the counts come from the store on every render, so a
// device moved meanwhile shows, and a refused delete is followed by the list as it is now.
func (h *handler) renderLocations(w http.ResponseWriter, r *http.Request, status int, lv locationsView) {
	locs, err := h.d.Locations.ListLocations(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, locationsTitle, "locations", nil)
	lv.Base, lv.CSRF, lv.Locs = v.Base, v.CSRF, locs
	for _, l := range locs {
		lv.Devices += l.Devices
	}
	h.show(w, r, status, "locations", v, locationsPage(lv))
}

// locDeletable is whether a location may be deleted now: not the home base, and no device in it.
func locDeletable(l model.Location) bool { return !l.Home && l.Devices == 0 }

func (h *handler) locationsPost(w http.ResponseWriter, r *http.Request) {
	limitBody(w, r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	op, name := r.PostFormValue("op"), r.PostFormValue("name")
	var id model.LocationID
	if op == "edit" || op == "delete" {
		var ok bool
		if id, ok = locID(r.PostFormValue("id")); !ok {
			http.Error(w, "bad location", http.StatusBadRequest)
			return
		}
	}
	var err error
	var done string
	switch op {
	case "add":
		_, err = h.d.Locations.CreateLocation(r.Context(), actor(r), name)
		done = "location-added"
	case "edit":
		h.locationSave(w, r, id)
		return
	case "delete":
		err = h.d.Locations.DeleteLocation(r.Context(), actor(r), id)
		done = "location-deleted"
	default:
		http.Error(w, "bad operation", http.StatusBadRequest)
		return
	}
	if err == nil {
		redirect(w, r, locationsPath+"?ok="+done)
		return
	}
	h.locationsRefused(w, r, op, id, name, err)
}

// locationsRefused answers a refused write by drawing the page again, with the typed value kept, never by a redirect.
// The specific errors come before ErrInvalid, which two of them wrap: a name another location has is the Name input's
// error in the page's own words, and an unknown id is no input's error at all.
func (h *handler) locationsRefused(w http.ResponseWriter, r *http.Request, op string, id model.LocationID, name string, err error) {
	var lv locationsView
	status := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, inventory.ErrLocationNameTaken) && op != "delete":
		lv.AddName, lv.AddErr = name, msgLocationNameTaken
	case errors.Is(err, store.ErrNotFound), errors.Is(err, inventory.ErrUnknownLocation):
		lv.Problem, status = &locProblem{Kind: "gone", Verb: op, ID: id}, http.StatusNotFound
	case errors.Is(err, inventory.ErrHomeLocation):
		lv.Problem, status = &locProblem{Kind: "home", Verb: op, ID: id}, http.StatusConflict
	case errors.Is(err, inventory.ErrLocationInUse):
		lv.Problem, status = &locProblem{Kind: "inuse", Verb: op, ID: id}, http.StatusConflict
	case errors.Is(err, inventory.ErrInvalid) && op != "delete":
		lv.AddName, lv.AddErr = name, msgLocationNameInvalid
	default:
		h.fail(w, r, err)
		return
	}
	h.renderLocations(w, r, status, lv)
}

// locProblemBanner words a refusal that belongs to no input, from the list as it is now. A location that is not in
// the list any more is "gone", whatever the service said (it was deleted between the write and this read).
func locProblemBanner(lv locationsView) ui.BannerData {
	var loc *model.Location
	for i := range lv.Locs {
		if lv.Locs[i].ID == lv.Problem.ID {
			loc = &lv.Locs[i]
		}
	}
	b := ui.BannerData{Tone: ui.ToneDanger, Alert: true}
	switch {
	case loc == nil || lv.Problem.Kind == "gone":
		b.Title, b.Text = msgLocationDeleteGone, msgLocationGone
		if lv.Problem.Verb == "edit" {
			b.Title = msgLocationEditGone
		}
	case lv.Problem.Kind == "home":
		b.Title, b.Text = msgLocationNotDeleted(loc.Name), msgLocationIsDefault
	case loc.Devices == 0: // refused as in use, but empty now: the devices moved out meanwhile
		b.Title, b.Text = msgLocationNotDeleted(loc.Name), msgLocationEmptyNow
	default:
		b.Title = msgLocationNotDeleted(loc.Name)
		b.Text = msgLocationInUse(loc.Devices)
		b.Action = &ui.Btn{Label: msgShowLocationDevices(loc.Devices), Href: locDevicesHref(lv.Base, loc.ID)}
	}
	return b
}

// locDevicesHref is the device list filtered by a location. The filter itself is the device list's.
func locDevicesHref(base string, id model.LocationID) string {
	return base + "/devices?location=" + strconv.FormatInt(int64(id), 10)
}

func locIDText(id model.LocationID) string { return strconv.FormatInt(int64(id), 10) }

// locCount is the count line's link text: "7 devices", "1 device", and "No devices" when empty.
func locCount(n int) string { return msgLocationDevices(n) }

// locSubtitle is the page's subtitle.
func locSubtitle(lv locationsView) string { return msgLocationsSubtitle(len(lv.Locs), lv.Devices) }

// locParam is a location as a filter parameter, "" for All.
func locParam(id model.LocationID) string {
	if id == 0 {
		return ""
	}
	return locIDText(id)
}

// knownLocation is id when locs has it, else 0: an id no location has (an old link, a deleted location) reads as All
// instead of hiding the whole fleet, and is not carried into the page's links, as a stale ?environment= is.
func knownLocation(locs []model.Location, id model.LocationID) model.LocationID {
	if slices.ContainsFunc(locs, func(l model.Location) bool { return l.ID == id }) {
		return id
	}
	return 0
}

// filterLocation is knownLocation for the page of r. A live reload swaps only the rows and leaves the filter bar as it
// is: it keeps an id that is gone, which no device has, or a list narrowed to one place would grow to the whole fleet
// under a bar that still names the place. The next page load reads it as All.
func filterLocation(r *http.Request, locs []model.Location, id model.LocationID) model.LocationID {
	if r.Header.Get("HX-Request") != "" {
		return id
	}
	return knownLocation(locs, id)
}

// locations is the list for a page that names locations: none without the service.
func (h *handler) locations(ctx context.Context) ([]model.Location, error) {
	if h.d.Locations == nil {
		return nil, nil
	}
	return h.d.Locations.ListLocations(ctx)
}
