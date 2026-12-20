package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/auth"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// prefTheme is the user preference holding the theme choice (D11): "light" or "dark"; no row
// means Auto, which follows the system.
const prefTheme = "theme"

// shellData is what the templ page shell shows of a page view.
func shellData(v view) ui.ShellData {
	return ui.ShellData{
		Title: v.Title, Nav: v.Nav, Path: v.Path, Base: v.Base, CSRF: v.CSRF,
		UserName: v.User.Name, UserMethod: v.User.Method, Ingress: viewerIsIngress(v.User), RoleName: v.RoleName, IsAdmin: v.IsAdmin,
		Flash: v.Flash, Banner: v.Banner, Live: v.Live, EventSeq: v.EventSeq, Theme: v.Theme, News: v.News, Version: v.Version,
		Transactions: v.Features.Transactions, Firmware: v.Features.Firmware, Builder: v.Features.Builder, Policy: v.Features.Policy, Templates: v.Features.Templates, Locations: v.Features.Locations,
		Discovery: v.Features.Discovery, SysConfig: v.Features.SysConfig, Snapshots: v.Features.Snapshots, Backups: v.Features.Backups,
		Crumbs: v.Crumbs, Simple: v.Simple,
		Asset: asset,
	}
}

// viewerIsIngress is the one place that says the viewer came in through the Home Assistant sidebar (#443): the
// shell, the Users pages, the account page and the Sign-in tab all ask it, so none of them compares the method itself.
func viewerIsIngress(p model.Principal) bool { return p.Method == auth.ModeIngress }

// simpleMode is the one place that says whether this request's views are in Simple mode (#1051). The mode only hides:
// h.view copies the answer into view.Simple and shellData into ui.ShellData, and the view builders read it from there
// (the transaction page's data, which its live body builds without a view, asks here directly).
// No permission, CSRF, lock, guard, check or masking may read it, and the routes and handlers do not change, so a
// hidden page opened by its address works exactly as in Full (simplemode_source_test.go enforces who may refer to it).
// internal/app sets Deps.SimpleMode from the stored UI_MODE (webDeps); a nil func or any value other than simple is
// Full, so nothing is hidden.
func (h *handler) simpleMode(*http.Request) bool {
	return h.d.SimpleMode != nil && h.d.SimpleMode()
}

// trailOf is the whole trail of a page, for an htmx out-of-band swap that must replace the page's trail:
// the same one the full page draws, because the group and the lit entry come from Trail, not from the caller.
func trailOf(v view, nav string, steps ...ui.Crumb) []ui.Crumb {
	v.Nav, v.Crumbs = nav, steps
	return shellData(v).Trail()
}

// themeOf reads the stored theme choice; anything but light or dark is Auto.
func themeOf(prefs map[string]string) string {
	var t string
	if json.Unmarshal([]byte(prefs[prefTheme]), &t) == nil && (t == "light" || t == "dark") {
		return t
	}
	return ""
}

// validateTheme accepts the theme preference: a JSON string light, dark or auto. Auto is the
// absence of a choice, so it deletes the row ("").
func validateTheme(raw []byte) (string, error) {
	var t string
	if err := decodeStrict(raw, &t); err != nil {
		return "", err
	}
	switch t {
	case "auto":
		return "", nil
	case "light", "dark":
		return marshalPref(t)
	}
	return "", errPref
}

// page writes a full page: the shell around content.
func (h *handler) page(r *http.Request, v view, prefs map[string]string, content templ.Component) ([]byte, error) {
	v.Theme = themeOf(prefs)
	v.News = newsCount(prefs)
	v.Version = h.d.Version
	d := shellData(v)
	d.Status = h.statusBar(r.Context(), v.Base, v.Live)
	var inner bytes.Buffer
	if err := content.Render(r.Context(), &inner); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := ui.Shell(d, rendered(inner.Bytes())).Render(r.Context(), &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// bare writes a page without the navigation (ui.Bare): the first-run setup.
func (h *handler) bare(r *http.Request, v view, content templ.Component) ([]byte, error) {
	v.Theme = themeOf(h.userPrefs(r))
	var buf bytes.Buffer
	if err := ui.Bare(shellData(v), content).Render(r.Context(), &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// rendered is markup a component has already produced (escaped by its own renderer).
func rendered(b []byte) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		_, err := w.Write(b)
		return err
	})
}

// writePage sends a rendered page with the headers every page has.
func writePage(w http.ResponseWriter, status int, b []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b) // #nosec G705 -- the page was rendered by templ and html/template, which escape every value; a failed write means the client went away
}

// navPage is /nav: the phone drawer as a page, for browsers without JavaScript (the menu button
// is a link here).
func (h *handler) navPage(w http.ResponseWriter, r *http.Request) {
	v := h.view(r, "Menu", "", nil)
	prefs := h.userPrefs(r)
	v.Theme = themeOf(prefs)
	v.Version = h.d.Version // page sets it too, but the drawer content is built from v before that
	b, err := h.page(r, v, prefs, ui.NavList(shellData(v)))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writePage(w, http.StatusOK, b)
}
