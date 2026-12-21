package web

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Why (#1051): Simple mode only hides. The one way it could become a security hole is a permission, a CSRF or lock
// check, a guard or a masking rule that reads it: then the mode would change what is allowed or what is shown of a
// secret, and a hidden page opened by its address would no longer work "exactly as in Full". So the flag is read in
// view builders only: nothing outside internal/web refers to it (the stores, the services, the policy and safety
// packages, the app wiring), and inside internal/web only the declarations below, each of which builds a view (the
// menu, the dashboard, the device list, the device page, the settings hint) or carries the flag to one (shell.go,
// web.go, ui/data.go). The list names declarations, not files: most of these files also hold handlers and guards, and
// a planted `if h.simpleMode(r) { 403 }` in one of them must fail this test. A new declaration that needs the flag is
// added here on purpose, with the review that asks "is this a view?".
//
// Part 2 of #1051 stores the choice as the setting UI_MODE (config.Config.UIMode) and sets Deps.SimpleMode from it in
// internal/app: the field, its validation and that single assignment are simpleModeWiring, nothing else outside
// internal/web. UIMode is one of the names below, so a guard that read the stored setting directly would fail too.
var simpleModeViews = []string{
	"internal/web/dashboard.go: (*handler).dashboard",       // the policy tile and the policy group
	"internal/web/dashboard.go: type dashView",              // carries the flag to the template
	"internal/web/dashboard_templ.go: dashboardPage",        // the empty text, generated from dashboard.templ
	"internal/web/deviceoverview.go: (*handler).overviewOf", // the Policy tile and the Connection card's path folds
	"internal/web/devicepage.go: (*handler).identityOf",     // the broker host flag stays where the Location card is left out
	"internal/web/devices.go: type rowsData",                // carries the flag to the policy badge
	"internal/web/devices.go: rowsData.devs",                // the policy badge
	"internal/web/devices.go: rowsData.badges",              // the location and backup badges (#1768)
	"internal/web/devices.go: (*handler).devicesPageData",   // the Differs from policy chip
	"internal/web/settings.go: (*handler).policyWants",      // the "Policy expects" hint
	"internal/web/misc.go: (*handler).about",                // About's link to Advanced's container table
	"internal/web/pages.go: (*Pages).Users",                 // the Users page's Roles card (usersView.HideRoles)
	"internal/web/pages.go: (*Pages).UserDetail",            // user detail's Audit log link (userDetailView.HideAudit)
	"internal/web/bulkscope.go: (*handler).bulkResult",      // the bulk result's Audit log button (bulkResultView.HideAudit)
	"internal/web/power.go: (*handler).devicesBulkPower",    // the bulk power result's Audit log button (HideAudit)
	"internal/web/updates.go: (*handler).txnPageData",       // a policy transaction's ways into Policy (txnPage.HideFullLinks)
	"internal/web/sysconfig.go: type sysPage",               // sysPage.Simple
	"internal/web/sysconfig.go: (*handler).sysRender",       // the copy into sysPage.Simple
	"internal/web/syscards.go: sysPage.listed",              // the Sign-in and Advanced tabs in the bar and the picker
	"internal/web/syssettings_templ.go: sysSettingsPage",    // General's link to the TasmoFleet backup page
	"internal/web/shell.go: shellData",                      // the copy into ui.ShellData
	"internal/web/shell.go: (*handler).simpleMode",          // the one reader
	"internal/web/ui/data.go: type ShellData",               // ShellData.Simple
	"internal/web/ui/nav.go: ShellData.Groups",              // the menu entries
	"internal/web/web.go: type Deps",                        // Deps.SimpleMode
	"internal/web/web.go: type view",                        // view.Simple
	"internal/web/web.go: (*handler).view",                  // view.Simple = h.simpleMode(r)

	"internal/web/updates.go: (*handler).refuseTemplateRetry", // the refusal's words only: Simple does not point at "Check again…"; status and refusal are the same in both modes (#1378)
}

// simpleModeWiring is the code outside internal/web that may refer to the mode: the setting, its validation and the
// one assignment of Deps.SimpleMode.
var simpleModeWiring = []string{
	"internal/config/config.go: type Config",              // Config.UIMode, the setting UI_MODE
	"internal/config/load.go: Config.validateOperational", // UI_MODE is simple or full
	"internal/app/app.go: (*runtime).webDeps",             // Deps.SimpleMode = the stored UI_MODE
}

// simpleModeNames are the identifiers that carry the mode.
var simpleModeNames = map[string]bool{"Simple": true, "simpleMode": true, "SimpleMode": true, "UIMode": true}

// simpleModeDecl names the top-level declaration that holds a reference: a function by receiver and name, a type, var
// or const by its name.
func simpleModeDecl(decl ast.Decl, pos token.Pos) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name
		}
		switch r := d.Recv.List[0].Type.(type) {
		case *ast.StarExpr:
			if id, ok := r.X.(*ast.Ident); ok {
				return "(*" + id.Name + ")." + d.Name.Name
			}
		case *ast.Ident:
			return r.Name + "." + d.Name.Name
		}
		return "?." + d.Name.Name
	case *ast.GenDecl:
		for _, sp := range d.Specs {
			if pos < sp.Pos() || pos > sp.End() {
				continue
			}
			switch s := sp.(type) {
			case *ast.TypeSpec:
				return "type " + s.Name.Name
			case *ast.ValueSpec:
				return "var " + s.Names[0].Name
			}
		}
		return d.Tok.String()
	}
	return "?"
}

// simpleModeRefs parses src and returns, per reference to the mode, the line and the top-level declaration it is in.
func simpleModeRefs(t *testing.T, name string, src any) (lines []int, decls []string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	for _, decl := range f.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && simpleModeNames[id.Name] {
				lines = append(lines, fset.Position(id.Pos()).Line)
				decls = append(decls, simpleModeDecl(decl, id.Pos()))
			}
			return true
		})
	}
	return lines, decls
}

func TestSimpleModeIsReadByViewBuildersOnly(t *testing.T) {
	root := filepath.Join("..", "..")
	var got []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "static", "e2e", "vendor":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		_, decls := simpleModeRefs(t, p, nil)
		for _, decl := range decls {
			if e := filepath.ToSlash(rel) + ": " + decl; !slices.Contains(got, e) {
				got = append(got, e)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	allowed := slices.Concat(simpleModeViews, simpleModeWiring)
	for _, f := range got {
		if !slices.Contains(allowed, f) {
			t.Errorf("%s refers to the Simple mode: only the view builders may (see simpleModeViews); a permission, guard or check must never read it", f)
		}
	}
	for _, f := range allowed {
		if !slices.Contains(got, f) {
			t.Errorf("%s is on the list of declarations that read the Simple mode but does not: remove it, so the list stays the truth", f)
		}
	}
}

// Why: a source test that cannot see a reference proves nothing. The scan must find the mode as a selector, a field
// key, a method and a declaration, must not trip over a comment or a string that only says the word, and must name
// the declaration: a guard planted in a handler of a file that also holds a view builder has to be reported there.
func TestSimpleModeScanFindsReferences(t *testing.T) {
	src := `package x
// Simple mode is mentioned here and in "Simple" strings, which is no reference.
var s = "Simple"
type D struct{ Simple bool }
func f(d D, h *H) bool {
	_ = D{Simple: true}
	return d.Simple || h.simpleMode(nil) || d.SimpleMode()
}
func (h *H) settingsApply(r *http.Request) {
	if h.simpleMode(r) {
		return
	}
}
func (d D) Groups() bool { return d.Simple }`
	lines, decls := simpleModeRefs(t, "x.go", src)
	if want := []int{4, 6, 7, 7, 7, 10, 14}; !slices.Equal(lines, want) {
		t.Errorf("lines of references = %v, want %v", lines, want)
	}
	if want := []string{"type D", "f", "f", "f", "f", "(*H).settingsApply", "D.Groups"}; !slices.Equal(decls, want) {
		t.Errorf("declarations = %v, want %v: a reference in a handler must be named as that handler", decls, want)
	}
}
