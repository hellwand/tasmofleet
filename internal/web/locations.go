package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/hellwand/tasmofleet/internal/inventory"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The Locations page, a tab of Devices (/devices/locations, #1341): the list of the places devices are in, with Add,
// Rename and Delete. A location is TasmoFleet's own record and is never sent to a device, so nothing here talks to
// one (no transport). Admins only, like the Edit page. The rules (a name is 1-64 characters and unique ignoring
// case, the home base and a location with devices cannot be deleted) are the service's (Deps.Locations,
// inventory.Manager); this file only turns its answers into pages.
//
// There are two routes and no sub-paths: /devices/locations/{id}/delete would overlap /devices/{id}/backups/delete,
// which Go's mux refuses at registration. Without JavaScript the links of one row lead to GET ?rename=<id> (the page
// with that row's dialog drawn open below its header) and ?delete=<id> (the confirmation page); a GET never writes.
// The POST names its operation (op=add, rename or delete) and the location (id).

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
// Verb is what was tried ("rename", "delete"). The words are drawn from the fresh list, so the count is the count now.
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
	// RenameID is the row whose rename dialog is drawn open (a refused rename, or ?rename=): its typed value and error.
	RenameID           model.LocationID
	RenameName, RenErr string
}

// locID reads a location id from a form or query value; false for anything that is no positive number.
func locID(s string) (model.LocationID, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return model.LocationID(n), err == nil && n > 0
}

func (h *handler) locationsGet(w http.ResponseWriter, r *http.Request) {
	var lv locationsView
	if id, ok := locID(r.URL.Query().Get("rename")); ok {
		lv.RenameID = id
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
// device moved meanwhile shows, and a refused delete is followed by the list as it is now. The rename dialog is opened
// only for a row of the list; a refused rename whose location is gone by now says that instead of its field error.
func (h *handler) renderLocations(w http.ResponseWriter, r *http.Request, status int, lv locationsView) {
	locs, err := h.d.Locations.ListLocations(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.view(r, locationsTitle, "locations", nil)
	lv.Base, lv.CSRF, lv.Locs = v.Base, v.CSRF, locs
	renameRow := false
	for _, l := range locs {
		lv.Devices += l.Devices
		renameRow = renameRow || l.ID == lv.RenameID
	}
	if !renameRow {
		if lv.RenErr != "" {
			lv.Problem, status = &locProblem{Kind: "gone", Verb: "rename", ID: lv.RenameID}, http.StatusNotFound
		}
		lv.RenameID, lv.RenameName, lv.RenErr = 0, "", ""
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
	if op == "rename" || op == "delete" {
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
	case "rename":
		err = h.d.Locations.RenameLocation(r.Context(), actor(r), id, name)
		done = "location-renamed"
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
	field := func(msg string) {
		if op == "add" {
			lv.AddName, lv.AddErr = name, msg
		} else {
			lv.RenameID, lv.RenameName, lv.RenErr = id, name, msg
		}
	}
	status := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, inventory.ErrLocationNameTaken) && op != "delete":
		field(msgLocationNameTaken)
	case errors.Is(err, store.ErrNotFound), errors.Is(err, inventory.ErrUnknownLocation):
		lv.Problem, status = &locProblem{Kind: "gone", Verb: op, ID: id}, http.StatusNotFound
	case errors.Is(err, inventory.ErrHomeLocation):
		lv.Problem, status = &locProblem{Kind: "home", Verb: op, ID: id}, http.StatusConflict
	case errors.Is(err, inventory.ErrLocationInUse):
		lv.Problem, status = &locProblem{Kind: "inuse", Verb: op, ID: id}, http.StatusConflict
	case errors.Is(err, inventory.ErrInvalid) && op != "delete":
		field(msgLocationNameInvalid)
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
		if lv.Problem.Verb == "rename" {
			b.Title = msgLocationRenameGone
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

// locRenameBody is the sentence of a rename dialog: what changes, and that the devices stay.
func locRenameBody(l model.Location) string { return msgRenameLocation(l.Devices) }

// locRenameValue is what the rename field of a row holds: what was typed when its rename was refused, else the name.
func locRenameValue(lv locationsView, l model.Location) string {
	if lv.RenameID == l.ID && lv.RenErr != "" {
		return lv.RenameName
	}
	return l.Name
}

// locRenameError is the field error of a row's rename dialog; only the row that was refused has one.
func locRenameError(lv locationsView, l model.Location) string {
	if lv.RenameID == l.ID {
		return lv.RenErr
	}
	return ""
}
