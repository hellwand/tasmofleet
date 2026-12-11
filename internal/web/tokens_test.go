package web

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// The look is the Claude Design v2 prototype's, value for value (design/v2/README.md
// section 1). Re-deriving a colour "by eye" is how a port drifts from its reference, so the token
// layer of app.css is compared with the prototype's own token lines (design/v2/prototype-tokens.css)
// and with the table in docs/spec/design-system.md, which people read instead of the CSS.

// cssDecls returns the custom properties and color-scheme of the first rule whose selector text is
// header (up to the closing brace; token blocks have no nested rules). Whitespace and line breaks in
// header and stylesheet do not matter: a formatter (prettier) may wrap selectors and values, which
// changes no value.
func cssDecls(t *testing.T, css, header string) map[string]string {
	t.Helper()
	loc := headerRe(header).FindStringIndex(css)
	if loc == nil {
		t.Fatalf("no rule %q", header)
	}
	rest := css[loc[1]:]
	j := strings.Index(rest, "}")
	if j < 0 {
		t.Fatalf("rule %q is not closed", header)
	}
	return declMap(rest[:j])
}

// headerRe matches header with any whitespace (or none) between its characters.
func headerRe(header string) *regexp.Regexp {
	var parts []string
	for _, r := range header {
		if !unicode.IsSpace(r) {
			parts = append(parts, regexp.QuoteMeta(string(r)))
		}
	}
	return regexp.MustCompile(strings.Join(parts, `\s*`))
}

var declRe = regexp.MustCompile(`(--[\w-]+|color-scheme)\s*:\s*([^;]+);?`)

func declMap(body string) map[string]string {
	m := map[string]string{}
	body = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(body, "")
	for _, d := range declRe.FindAllStringSubmatch(body, -1) {
		m[d[1]] = normValue(d[2])
	}
	return m
}

var leadingZeroRe = regexp.MustCompile(`(^|[^\d.])0\.`)

// normValue makes "oklch(0.5 0.13 250)" and "oklch(.5 .13 250)", "rgba(0, 0, 0, 0.3)" and
// "rgba(0,0,0,.3)", "color-mix(in oklab, x)" and the same wrapped over lines
// ("color-mix(\n  in oklab,\n  x\n)") equal, and single quotes double.
func normValue(v string) string {
	v = strings.NewReplacer("'", `"`).Replace(strings.TrimSpace(v))
	v = regexp.MustCompile(`\s*,\s*`).ReplaceAllString(v, ",")
	v = regexp.MustCompile(`\(\s+`).ReplaceAllString(v, "(")
	v = regexp.MustCompile(`\s+\)`).ReplaceAllString(v, ")")
	v = regexp.MustCompile(`\s+`).ReplaceAllString(v, " ")
	for prev := ""; prev != v; { // overlapping matches ("0.5 0.13") need a second pass
		prev = v
		v = leadingZeroRe.ReplaceAllString(v, "${1}.")
	}
	return v
}

// ourName maps a prototype token to ours: the --color- prefix, except for the few that are not colours.
func ourName(proto string) string {
	switch proto {
	case "--sans":
		return "--font-sans"
	case "--mono":
		return "--font-mono"
	case "--ctl", "--shadow-lg":
		return proto
	}
	return "--color-" + strings.TrimPrefix(proto, "--")
}

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	lightHeader = ":root,\n[data-theme=\"light\"] {"
	darkHeader  = ":root[data-theme=\"dark\"],\n[data-theme=\"dark\"] {"
	autoHeader  = ":root[data-theme-auto] {"
	baseHeader  = ":root {\n  /* type */"
)

// lightTokens is the light block plus the theme-independent :root block (--font-*, --ctl, --backdrop, ...).
func lightTokens(t *testing.T, css string) map[string]string {
	t.Helper()
	m := cssDecls(t, css, baseHeader)
	for k, v := range cssDecls(t, css, lightHeader) {
		m[k] = v
	}
	return m
}

// Why: app.css is prettier-formatted (the editor hook rewrites it on every edit), so a long value or
// selector may be wrapped over lines. A wrap is not a value change; the token comparison must see
// through it, and must still see a real value change inside a wrapped declaration.
func TestCSSDeclsIgnoreLineWraps(t *testing.T) {
	oneLine := ":root,\n[data-theme=\"light\"] {\n  --a: color-mix(in oklab, var(--b) 30%, transparent);\n  --s: 0 1px 2px rgba(0, 0, 0, 0.3), 0 2px 6px #000;\n}"
	wrapped := ":root,\n  [data-theme=\"light\"]\n{\n  --a: color-mix(\n    in oklab,\n    var(--b) 30%,\n    transparent\n  );\n  --s:\n    0 1px 2px rgba(0, 0, 0, .3),\n    0 2px 6px #000;\n}"
	want := cssDecls(t, oneLine, lightHeader)
	got := cssDecls(t, wrapped, lightHeader)
	if len(want) != 2 || len(got) != len(want) {
		t.Fatalf("parsed %d and %d declarations, want 2 each: %q / %q", len(want), len(got), want, got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: one line %q, wrapped %q", k, v, got[k])
		}
	}
	changed := cssDecls(t, strings.Replace(wrapped, "30%", "31%", 1), lightHeader)
	if changed["--a"] == want["--a"] {
		t.Errorf("a changed value inside a wrapped declaration compares equal: %q", changed["--a"])
	}
}

// Why: the prototype's values are the spec. A token that differs, is missing, or was invented in a
// theme the prototype does not redefine it in, means a page is not what Claude Design drew.
func TestTokensEqualThePrototype(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	proto := readRepoFile(t, "../../design/v2/prototype-tokens.css")
	pl := cssDecls(t, proto, `:root,[data-theme="light"]{`)
	pd := cssDecls(t, proto, `[data-theme="dark"]{`)
	light := lightTokens(t, css)
	dark := cssDecls(t, css, darkHeader)
	// tokens of ours that the prototype writes inline instead of as a token, and the documented deviations
	// (design-system.md "Deviations from the prototype" 13: --color-control-border, WCAG 1.4.11, #829; 14:
	// --color-knob and --color-danger-solid-hover, WCAG 1.4.3 and 1.4.11, #1266 and #1267)
	extra := map[string]bool{"--color-grip-hover": true, "--color-control-border": true, "--color-knob": true, "--color-danger-solid-hover": true}
	// the tokens raised to 7:1 (WCAG 1.4.6, #1269, design-system.md deviation 15), by theme: their values are pinned by
	// TestDesignSystemTokenTableEqualsStylesheet and e2e/tests/wcag-aaa.spec.ts, not copied here a third time
	wcagAAA := map[string]map[string]bool{
		"light": {"--color-text-2": true, "--color-text-3": true, "--color-accent": true, "--color-accent-hover": true, "--color-accent-fg": true, "--color-ok-fg": true, "--color-warn-fg": true, "--color-danger-fg": true, "--color-danger-solid": true, "--color-neutral-fg": true, "--color-term-dim": true},
		"dark":  {"--color-text-3": true, "--color-accent": true, "--color-accent-hover": true, "--color-danger-solid": true},
	}

	for name, want := range pl {
		if name == "color-scheme" {
			continue
		}
		if wcagAAA["light"][ourName(name)] {
			continue
		}
		if got := light[ourName(name)]; got != want {
			t.Errorf("light %s: prototype %q, app.css %q", ourName(name), want, got)
		}
	}
	for name, want := range pd {
		if name == "color-scheme" {
			if dark[name] != want {
				t.Errorf("dark color-scheme: %q, want %q", dark[name], want)
			}
			continue
		}
		if wcagAAA["dark"][ourName(name)] {
			continue
		}
		if got := dark[ourName(name)]; got != want {
			t.Errorf("dark %s: prototype %q, app.css %q", ourName(name), want, got)
		}
	}
	// What the prototype does not redefine in dark (term-fg, term-dim, term-cmd, term-err, sans, mono,
	// ctl) is inherited from the light block, not set again.
	protoDark := map[string]bool{}
	for name := range pd {
		protoDark[ourName(name)] = true
	}
	protoDark["color-scheme"] = true
	for name := range dark {
		if !protoDark[name] && !extra[name] {
			t.Errorf("dark block sets %s, which the prototype does not redefine in dark", name)
		}
	}

	// The no-JS fallback (prefers-color-scheme) must be the explicit dark theme, token for token.
	auto := cssDecls(t, css, autoHeader)
	if len(auto) != len(dark) {
		t.Errorf("auto-dark block has %d declarations, explicit dark %d", len(auto), len(dark))
	}
	for name, want := range dark {
		if auto[name] != want {
			t.Errorf("auto-dark %s = %q, explicit dark %q", name, auto[name], want)
		}
	}
}

// Why: the spec page is what the next person reads; a value there that app.css does not have is a
// lie. Rows look like | `--color-bg` | `#f4f5f7` | `#0d1013` | (dark "same" = not redefined).
func TestDesignSystemTokenTableEqualsStylesheet(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	light := lightTokens(t, css)
	dark := cssDecls(t, css, darkHeader)
	doc := readRepoFile(t, "../../docs/spec/design-system.md")
	a := strings.Index(doc, "<!-- tokens:start -->")
	b := strings.Index(doc, "<!-- tokens:end -->")
	if a < 0 || b < a {
		t.Fatal("design-system.md has no <!-- tokens:start --> ... <!-- tokens:end --> table")
	}
	row := regexp.MustCompile("^\\| `(--[\\w-]+)` \\| `([^`]+)` \\| (?:`([^`]+)`|same) \\|")
	seen := map[string]bool{}
	for _, line := range strings.Split(doc[a:b], "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[1]
		seen[name] = true
		if got := light[name]; got != normValue(m[2]) {
			t.Errorf("design-system.md light %s = %q, app.css %q", name, m[2], got)
		}
		wantDark := m[3]
		if wantDark == "" {
			if _, ok := dark[name]; ok {
				t.Errorf("design-system.md says %s is the same in dark, app.css redefines it", name)
			}
		} else if got := dark[name]; got != normValue(wantDark) {
			t.Errorf("design-system.md dark %s = %q, app.css %q", name, wantDark, got)
		}
	}
	for name := range light {
		if strings.HasPrefix(name, "--color-") && !seen[name] {
			t.Errorf("%s is in app.css but not in the design-system.md token table", name)
		}
	}
}

// Why: a finger needs 44 px (Apple HIG 44 pt, WCAG 2.5.5 44 px; the status bar row was 44 already), a
// pointer does not, so the phone block of app.css raises the three control tokens and the desktop sizes
// stay (#1169). Every touch target is written as one of these tokens, never as a number, so this block is
// the one place that decides what a phone control measures; the e2e check (mobile-density.spec.ts)
// measures the result. The design system's Controls row states both values; a row that disagrees with the
// stylesheet sends the next person to the wrong number.
func TestPhoneControlTokensAreTouchTargets(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	desktop := cssDecls(t, css, baseHeader)
	phone := cssDecls(t, css, "@media (max-width: 44.99rem) {\n  :root {")
	var controls string
	for _, line := range strings.Split(readRepoFile(t, "../../docs/spec/design-system.md"), "\n") {
		if strings.HasPrefix(line, "| Controls |") {
			controls = line
		}
	}
	if controls == "" {
		t.Fatal("design-system.md has no Controls row in the token table")
	}
	// --ctl-xs (#1270) is the compact control (Copy, the update button, crumb and table links, the info button's hit box): 28 pt with a pointer (Apple HIG), 44 px on a phone
	wantDesktop := map[string]string{"--ctl": "34px", "--ctl-sm": "32px", "--ctl-lg": "40px", "--ctl-xs": "28px"}
	for name, want := range wantDesktop {
		if desktop[name] != want {
			t.Errorf("desktop %s = %q, want %q (a pointer needs no more, desktop density stays)", name, desktop[name], want)
		}
		got, ok := phone[name]
		if !ok {
			t.Errorf("the phone :root does not set %s: a phone control would measure %s", name, want)
			continue
		}
		if px, err := strconv.Atoi(strings.TrimSuffix(got, "px")); err != nil || px < 44 {
			t.Errorf("phone %s = %q, want at least 44px (thumb size)", name, got)
		}
		row := regexp.MustCompile("`" + regexp.QuoteMeta(name) + "` (\\d+px)(?: \\((\\d+px) on phones\\))?[,|:]")
		m := row.FindStringSubmatch(controls)
		if m == nil {
			t.Errorf("design-system.md has no `%s` value with its phone size in the Controls row", name)
			continue
		}
		if m[1] != want || m[2] != got {
			t.Errorf("design-system.md says %s is %s (%s on phones), app.css has %s (%s on phones)", name, m[1], m[2], want, got)
		}
	}
}

// Why: a phone is read at arm's length, and Apple's Body is 17 pt, so 13 to 14 px text is the one size a person with
// weak eyes cannot use there (#1271, row 16 of docs/spec/design-references.md). The scale is carried by the tokens, so
// the phone :root rescales every rule at once; a size written into a component would drift. Desktop keeps its density,
// the titles stay above the body, and WCAG 1.4.8 asks 1.5 for the body line and a heading is not set tighter than 1.3.
func TestPhoneTypeTokens(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	desktop := cssDecls(t, css, baseHeader)
	phone := cssDecls(t, css, "@media (max-width: 44.99rem) {\n  :root {")
	var sizes string
	for _, line := range strings.Split(readRepoFile(t, "../../docs/spec/design-system.md"), "\n") {
		if strings.HasPrefix(line, "| Type sizes |") {
			sizes = line
		}
	}
	if sizes == "" {
		t.Fatal("design-system.md has no Type sizes row")
	}
	wantDesktop := map[string]string{"--fs-base": "14px", "--fs-h2": "14px", "--fs-h2-sm": "13px", "--fs-h2-lg": "15px", "--fs-title-sm": "16px", "--fs-empty": "17px", "--fs-body": "13.5px", "--fs-ui": "13px", "--fs-meta": "12.5px", "--fs-small": "12px", "--fs-badge": "11.5px", "--fs-word": "18px"}
	wantPhone := map[string]string{"--fs-base": "17px", "--fs-body": "17px", "--fs-ui": "17px", "--fs-h2": "17px", "--fs-h2-sm": "15px", "--fs-meta": "15px", "--fs-small": "13px", "--fs-badge": "12px", "--fs-h2-lg": "20px", "--fs-title-sm": "20px", "--fs-empty": "20px", "--fs-word": "20px"}
	for name, want := range wantDesktop {
		if desktop[name] != want {
			t.Errorf("desktop %s = %q, want %q (a pointer reads at desktop density, it stays)", name, desktop[name], want)
		}
	}
	for name, want := range wantPhone {
		got, ok := phone[name]
		if !ok || got != want {
			t.Errorf("phone %s = %q, want %q (iOS Body 17, #1271)", name, got, want)
		}
		row := regexp.MustCompile("`" + regexp.QuoteMeta(name) + "` (\\d+(?:\\.\\d+)?px)(?: \\((\\d+px) on phones\\))?")
		m := row.FindStringSubmatch(sizes)
		if m == nil || m[1] != wantDesktop[name] || m[2] != want {
			t.Errorf("design-system.md Type sizes row does not say %s %s (%s on phones)", name, wantDesktop[name], want)
		}
	}
	// the titles that stay as they are on a phone are not in the phone block
	for _, name := range []string{"--fs-h1", "--fs-auth", "--fs-error", "--fs-stat"} {
		if v, ok := phone[name]; ok {
			t.Errorf("phone :root sets %s = %q, the decision keeps it as on desktop", name, v)
		}
	}
	for _, name := range []string{"--fs-h1", "--fs-h2-lg", "--fs-title-sm", "--fs-empty", "--fs-word"} {
		v := phone[name]
		if v == "" {
			v = desktop[name]
		}
		px, _ := strconv.ParseFloat(strings.TrimSuffix(v, "px"), 64)
		if px <= 17 {
			t.Errorf("phone %s = %q is not above the 17px body: a title must stay larger than the text under it", name, v)
		}
	}
	// WCAG 1.4.8: 1.5 for the body line (every rule that reads the token), headings and titles at 1.3
	if desktop["--lh-body"] != "1.5" {
		t.Errorf("--lh-body = %q, want 1.5 (WCAG 1.4.8)", desktop["--lh-body"])
	}
	if desktop["--lh-tight"] != "1.3" {
		t.Errorf("--lh-tight = %q, want 1.3 (heading line height, #1271)", desktop["--lh-tight"])
	}
	// a title shorthand reads --lh-tight: a literal (/1.2) drifts from the token, and no slash at all resets the
	// line to the body's. The listed rules are not titles: a glyph (one line in a box), a number or a mono value.
	notTitle := []string{".ph-title", ".btn.btn-icon", ".dcard-side .umenu > summary", ".wn-v", ".bk-tile-v", ".sys-sum-value"}
	title := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	short := regexp.MustCompile(`font: 6\d\d var\(--fs-(?:h1|auth|error|title-sm)\)([^;]*);`)
	titles := 0
	for _, m := range title.FindAllStringSubmatch(css, -1) {
		f := short.FindStringSubmatch(m[2])
		if f == nil {
			continue
		}
		sel := strings.TrimSpace(m[1])
		skip := false
		for _, n := range notTitle {
			if strings.HasSuffix(sel, n) {
				skip = true
			}
		}
		if skip {
			continue
		}
		titles++
		if !strings.HasPrefix(strings.TrimSpace(f[1]), "/var(--lh-tight)") && !strings.HasPrefix(strings.TrimSpace(f[1]), "/ var(--lh-tight)") {
			t.Errorf("the title rule %q sets %q without /var(--lh-tight): a literal or a missing line height drifts from the token", sel, strings.TrimSpace(f[0]))
		}
	}
	if titles < 8 {
		t.Errorf("found %d title rules, want at least 8 (page, error, sign-in, dialog titles): the guard no longer sees them", titles)
	}
	// the stat tile value (.stat-value and .itile-v) is set at 1.2, not 1 or any other literal
	stat := regexp.MustCompile(`font: 600 var\(--fs-stat\)\s*/\s*([^\s;]+)`).FindAllStringSubmatch(css, -1)
	if len(stat) < 2 {
		t.Errorf("found %d stat value shorthands, want at least 2 (.stat-value, .itile-v)", len(stat))
	}
	for _, m := range stat {
		if m[1] != "1.2" {
			t.Errorf("a stat tile value is set at line height %s (%q), WCAG 1.4.8 wants 1.2", m[1], m[0])
		}
	}
}

// Why: D2/D3 delete the v1 vocabulary without aliases. A v1 colour name that comes back means a rule is
// written against the old teal/ramp system again, which the prototype does not have.
func TestNoV1ColourVocabulary(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	v1 := regexp.MustCompile(`--(?:color-(?:success|warning|info)\b[\w-]*|color-(?:accent|danger|neutral)-\d{3}|color-(?:divider|rule|overlay|hover|press|link|focus|selected|power-on|on-power|border-overlay|accent-soft[\w-]*|accent-active)\b|prim-[\w-]+|space-\d+|radius-\w+|rule-w|control-[\w-]+|font-heading[\w-]*|font-body)`)
	for _, m := range v1.FindAllString(css, -1) {
		t.Errorf("v1 token %s is still in app.css", m)
	}
}

// ---- the stylesheet writes tokens, not values (#1099) ----------------------------------------------
//
// A value written twice is a value that drifts: the scrim was written four ways, the bottom bars had
// four shadows, the focus ring had nine spellings (UI audit DS-019..DS-032). The design system's tokens
// are only the design system when the stylesheet cannot write the value any other way, so these guards
// read every declaration outside the token blocks.

type cssDecl struct {
	prop, val string
	line      int
}

type cssRule struct {
	header string
	decls  []cssDecl
}

var (
	cssCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssDataURLRe = regexp.MustCompile(`url\((?:"[^"]*"|'[^']*'|[^)]*)\)`)
	cssStringRe  = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'`)
)

// blankKeepingLines replaces every match of re by repl and keeps the line breaks it covered, so line
// numbers of what follows stay the file's.
func blankKeepingLines(re *regexp.Regexp, s, repl string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string { return repl + strings.Repeat("\n", strings.Count(m, "\n")) })
}

// cssRules returns every block of css that holds declarations (nested at-rules included), with its
// selector text. Comments, url() contents and quoted strings are blanked first: a data URI or a
// content string is not a declaration to judge (an SVG cannot read a custom property).
func cssRules(css string) []cssRule {
	css = blankKeepingLines(cssCommentRe, css, " ")
	css = blankKeepingLines(cssDataURLRe, css, "url()")
	css = blankKeepingLines(cssStringRe, css, `""`)
	type frame struct {
		header string
		decls  []cssDecl
	}
	var (
		rules []cssRule
		stack []*frame
		cur   strings.Builder
		line  = 1
		start = 1
	)
	flushDecl := func() {
		text := strings.TrimSpace(cur.String())
		cur.Reset()
		if text == "" || len(stack) == 0 {
			return
		}
		if prop, val, ok := strings.Cut(text, ":"); ok {
			f := stack[len(stack)-1]
			f.decls = append(f.decls, cssDecl{strings.TrimSpace(prop), strings.Join(strings.Fields(val), " "), start})
		}
	}
	for _, r := range css {
		switch r {
		case '{':
			stack = append(stack, &frame{header: strings.Join(strings.Fields(cur.String()), " ")})
			cur.Reset()
		case ';':
			flushDecl()
		case '}':
			flushDecl()
			if len(stack) > 0 {
				f := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if len(f.decls) > 0 {
					rules = append(rules, cssRule{f.header, f.decls})
				}
			}
		default:
			if cur.Len() == 0 || strings.TrimSpace(cur.String()) == "" {
				if !unicode.IsSpace(r) {
					start = line
				}
			}
			cur.WriteRune(r)
		}
		if r == '\n' {
			line++
		}
	}
	return rules
}

// tokenBlockRe matches the selector of a token block: :root and the theme attributes, nothing else.
var tokenBlockRe = regexp.MustCompile(`^(?::root|\[data-theme[^\]]*\]|:root\[data-theme[^\]]*\])(?:\s*,\s*(?::root|\[data-theme[^\]]*\]|:root\[data-theme[^\]]*\]))*$`)

// outsideTokens calls fn for every declaration that is not in a token block.
func outsideTokens(t *testing.T, fn func(r cssRule, d cssDecl)) {
	t.Helper()
	rules := cssRules(readRepoFile(t, "static/app.css"))
	if len(rules) < 2000 {
		t.Fatalf("parsed %d rules from app.css, the walker lost its way", len(rules))
	}
	for _, r := range rules {
		if tokenBlockRe.MatchString(r.header) {
			continue
		}
		for _, d := range r.decls {
			fn(r, d)
		}
	}
}

// widthAfter reports whether rule r sets outline-width to want after (the outline-offset of an
// inside ring) and after any outline shorthand, so the shorthand cannot reset it.
func widthAfter(r cssRule, want string) bool {
	last := -1
	for i, x := range r.decls {
		if x.prop == "outline" {
			last = i
		}
	}
	for i, x := range r.decls {
		if x.prop == "outline-width" && stripImportant(x.val) == want && i > last {
			return true
		}
	}
	return false
}

func stripImportant(v string) string { return strings.TrimSpace(strings.TrimSuffix(v, "!important")) }

// splitTop splits v at the commas that are not inside parentheses.
func splitTop(v string) []string {
	var parts []string
	depth, from := 0, 0
	for i, r := range v {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(v[from:i]))
				from = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(v[from:]))
}

var (
	colourLiteralRe = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(`)
	timeLiteralRe   = regexp.MustCompile(`(?:^|[\s,(])(\d*\.?\d+)(ms|s)\b`)
	lengthRe        = regexp.MustCompile(`\d*\.?\d+(?:px|rem|em)\b`)
	radiusPropRe    = regexp.MustCompile(`^border(?:-[a-z]+)*-radius$`)
	zLiteralRe      = regexp.MustCompile(`^-?\d+$`)
	shadowTokenRe   = regexp.MustCompile(`^var\(--shadow-[\w-]+\)$`)
	ringTokenRe     = regexp.MustCompile(`^var\(--focus-ring\)$`)
	offsetTokenRe   = regexp.MustCompile(`^(?:var\(--focus-offset\)|var\(--focus-inside-offset\))$`)
	radiusTokenRe   = regexp.MustCompile(`var\(--r-[\w-]+\)`)
	focusSelectorRe = regexp.MustCompile(`:focus(?:-visible|-within)?\b`)
)

var (
	spacingPropRe = regexp.MustCompile(`^(?:(?:row-|column-|grid-)?gap|(?:padding|margin)(?:-(?:top|right|bottom|left|inline|block)(?:-(?:start|end))?)?)$`)
	absLengthRe   = regexp.MustCompile(`(-?\d*\.?\d+)(px|rem)\b`)
)

// stripFunc removes every name(...) call from v, nested parentheses included, so a fallback inside it
// (var(--x, 8px), env(safe-area-inset-top, 0px)) is not read as a value of the declaration.
func stripFunc(v, name string) string {
	var out strings.Builder
	for {
		i := strings.Index(v, name+"(")
		if i < 0 || (i > 0 && (unicode.IsLetter(rune(v[i-1])) || v[i-1] == '-')) {
			if i >= 0 { // the name ends another identifier: keep that much and go on after it
				out.WriteString(v[:i+len(name)+1])
				v = v[i+len(name)+1:]
				continue
			}
			out.WriteString(v)
			return out.String()
		}
		out.WriteString(v[:i])
		depth := 0
		j := i + len(name)
		for ; j < len(v); j++ {
			if v[j] == '(' {
				depth++
			} else if v[j] == ')' {
				depth--
				if depth == 0 {
					j++
					break
				}
			}
		}
		v = v[min(j, len(v)):]
	}
}

// componentLocalDurations are the animation durations the Motion row of design-system.md lists as
// belonging to one component (spinners, busy pulses, shimmer): the backticked bare times in that row.
func componentLocalDurations(t *testing.T) map[string]bool {
	t.Helper()
	for _, line := range strings.Split(readRepoFile(t, "../../docs/spec/design-system.md"), "\n") {
		if !strings.HasPrefix(line, "| Motion |") {
			continue
		}
		m := map[string]bool{}
		for _, c := range regexp.MustCompile("`(\\d*\\.?\\d+m?s)`").FindAllStringSubmatch(line, -1) {
			m[c[1]] = true
		}
		if len(m) == 0 {
			t.Fatal("the Motion row of design-system.md lists no component-local keyframe duration")
		}
		return m
	}
	t.Fatal("design-system.md has no Motion row in the More tokens table")
	return nil
}

// Why: the design system says a colour, a shadow, a layer, a duration, a radius and the focus ring each
// have one spelling. Without a check the next component copies a neighbour's literal, and a theme
// change or a token change no longer reaches it (the white knob, the scrim in four spellings, three
// bars with their own shadow, radii that equal a token by accident). Every declaration outside the token
// blocks is judged; each subtest fails on the stylesheet before #1099 at the lines the message names.
func TestStylesheetWritesTokens(t *testing.T) {
	report := func(t *testing.T, r cssRule, d cssDecl, why string) {
		t.Helper()
		sel := r.header
		if len(sel) > 70 {
			sel = sel[:70] + "…"
		}
		t.Errorf("app.css:%d %s { %s: %s }: %s", d.line, sel, d.prop, d.val, why)
	}

	t.Run("colours are tokens", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if colourLiteralRe.MatchString(d.val) {
				report(t, r, d, "a colour literal; use a --color-* token (a mask writes black)")
			}
		})
	})

	t.Run("shadows are tokens", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if d.prop != "box-shadow" && d.prop != "text-shadow" {
				return
			}
			v := stripImportant(d.val)
			if v == "none" || v == "0" || shadowTokenRe.MatchString(v) {
				return
			}
			// an inset indicator (selected row, active tab) is written with a colour token or transparent
			inset := true
			for _, part := range splitTop(v) {
				if !strings.HasPrefix(part, "inset ") || (!strings.Contains(part, "var(") && !strings.Contains(part, "transparent")) {
					inset = false
				}
			}
			if !inset {
				report(t, r, d, "a shadow literal; use --shadow-lg, --shadow-bar or --shadow-knob")
			}
		})
	})

	t.Run("z-index is a layer token or a local 0 to 4", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if d.prop != "z-index" || !zLiteralRe.MatchString(stripImportant(d.val)) {
				return
			}
			if n, _ := strconv.Atoi(stripImportant(d.val)); n > 4 {
				report(t, r, d, "a layer above the local stacking values; use a --z-* token")
			}
		})
	})

	t.Run("transitions use duration tokens", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if d.prop != "transition" && d.prop != "transition-duration" && d.prop != "transition-delay" {
				return
			}
			for _, m := range timeLiteralRe.FindAllStringSubmatch(d.val, -1) {
				if f, _ := strconv.ParseFloat(m[1], 64); f != 0 {
					report(t, r, d, "a duration literal; use --dur-fast, --dur-base or --dur-slow")
				}
			}
		})
	})

	t.Run("animations use --pulse or a duration the design system lists", func(t *testing.T) {
		local := componentLocalDurations(t)
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if d.prop != "animation" && d.prop != "animation-duration" {
				return
			}
			for _, one := range splitTop(d.val) {
				m := timeLiteralRe.FindStringSubmatch(one) // the first time of an animation is its duration, the second its delay
				if m == nil {
					continue
				}
				if f, _ := strconv.ParseFloat(m[1], 64); f != 0 && !local[m[1]+m[2]] {
					report(t, r, d, "a duration that is neither --pulse nor listed as component-local in design-system.md (More tokens > Motion)")
				}
			}
		})
	})

	t.Run("radii are --r-* tokens", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if !radiusPropRe.MatchString(d.prop) {
				return
			}
			v := stripImportant(d.val)
			if strings.Contains(v, "var(--sp-") {
				report(t, r, d, "a spacing token as a radius")
			}
			if lengthRe.MatchString(radiusTokenRe.ReplaceAllString(v, "")) {
				report(t, r, d, "a length literal; use a --r-* token (--r-mark for a 2 px mark, --r-pill for a bar)")
			}
		})
	})

	// Why: a ring inside a clipping container (the offset is negative) is smaller than a 2 px perimeter of the box, so
	// WCAG 2.4.13 (#1269) wants it 3 px wide. One token pair draws it: the offset is minus the width, so a rule cannot
	// take the wide offset and keep the 2 px width, or the other way round. The width comes after the `outline`
	// shorthand of the same rule, which would reset it. Outside rings stay on --focus-ring and --focus-offset.
	t.Run("one focus ring", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if !focusSelectorRe.MatchString(r.header) {
				return
			}
			v := stripImportant(d.val)
			switch d.prop {
			case "outline":
				if !ringTokenRe.MatchString(v) {
					report(t, r, d, "a focus rule that does not draw var(--focus-ring)")
				}
			case "outline-offset":
				if !offsetTokenRe.MatchString(v) {
					report(t, r, d, "a focus offset that is not var(--focus-offset) or var(--focus-inside-offset) (inside a clipping container)")
				}
				if v == "var(--focus-inside-offset)" && !widthAfter(r, "var(--focus-inside-width)") {
					report(t, r, d, "an inside ring without outline-width: var(--focus-inside-width) after the outline (WCAG 2.4.13: 3 px inside)")
				}
			case "outline-width":
				if v != "var(--focus-inside-width)" {
					report(t, r, d, "an outline width other than var(--focus-inside-width) in a focus rule")
				}
			}
		})
		css := readRepoFile(t, "static/app.css")
		base := cssDecls(t, css, baseHeader)
		if base["--focus-inside-width"] != "3px" {
			t.Errorf("--focus-inside-width = %q, want 3px (WCAG 2.4.13, #1269)", base["--focus-inside-width"])
		}
		if base["--focus-inside-offset"] != "calc(-1 * var(--focus-inside-width))" {
			t.Errorf("--focus-inside-offset = %q, want minus the inside width", base["--focus-inside-offset"])
		}
	})

	// Why: a font size written as a literal is how the stylesheet got six heading sizes and eleven rem
	// sizes between 12.8 and 16.8 px that no token has: each rule copied a neighbour's number. A size
	// is a --fs-* token, so one heading level is one size everywhere and a change of the scale reaches
	// every rule. An em size (font-size: 0.92em on code, 0.85em on .dv-readat) is
	// relative to the text it sits in and stays; it is the only length a size may still be written in.
	t.Run("font sizes are --fs-* tokens", func(t *testing.T) {
		base := cssDecls(t, readRepoFile(t, "static/app.css"), baseHeader)
		anyVar := regexp.MustCompile(`var\([^)]*\)`)
		fsVar := regexp.MustCompile(`var\((--fs-[\w-]+)\)`)
		absLen := regexp.MustCompile(`\d*\.?\d+(?:px|rem)\b`)
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if d.prop != "font-size" && d.prop != "font" {
				return
			}
			v := stripImportant(d.val)
			for _, m := range fsVar.FindAllStringSubmatch(v, -1) {
				if _, ok := base[m[1]]; !ok {
					report(t, r, d, m[1]+" is not defined on :root; the size would silently be inherited")
				}
			}
			if absLen.MatchString(anyVar.ReplaceAllString(v, "")) {
				report(t, r, d, "a px or rem font size; use a --fs-* token (the table in design-system.md > Type)")
			}
		})
	})

	// Why: the font files carry 400, 500 and 600 (the sans) and 400 and 500 (the mono); a 700, 800 or
	// 550 is a weight the page then synthesises or rounds, and it differs from the design system's
	// three weights by an amount nobody can see on purpose. The @font-face descriptors are skipped:
	// their "400 700" is the range the file offers, not a use.
	t.Run("weights are 400, 500 and 600", func(t *testing.T) {
		allowed := map[string]bool{"400": true, "500": true, "600": true}
		numeric := regexp.MustCompile(`^\d+$`)
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if strings.HasPrefix(r.header, "@font-face") {
				return
			}
			v := stripImportant(d.val)
			switch d.prop {
			case "font-weight":
				if !allowed[v] && v != "inherit" {
					report(t, r, d, "a weight that is not 400, 500 or 600")
				}
			case "font":
				// the weight is a number or a keyword before the size ("italic 600 var(--fs-x) ...")
				for _, f := range strings.Fields(v) {
					if strings.HasPrefix(f, "var(") || lengthRe.MatchString(f) {
						break
					}
					if (numeric.MatchString(f) && !allowed[f]) || f == "bold" || f == "bolder" || f == "lighter" {
						report(t, r, d, "a weight that is not 400, 500 or 600")
					}
				}
			}
		})
	})

	// Why: spacing written as a literal is how the stylesheet got three card gaps (12, 14 and 16 px) and
	// 470 gap, padding and margin values that copy a neighbour's number: 6, 7 and 10 px next to 8, and
	// rem sizes that land between two tokens. A spacing is a --sp-N token (or a calc of tokens, or a
	// --ctl size for a touch target), so one value changes in one place and the scale stays closed.
	// Zero stays, and so do the lengths that are not px or rem: em is relative to the text it sits in (a
	// 0.2em pad on code), the same exception #1100 made for font sizes; an em value may not be used to get
	// a fixed size past this check, a reviewer reads every new one. A literal inside a var() fallback or
	// an env() fallback is not judged (the safe-area insets fall back to 0px); scroll-margin and
	// scroll-padding are not spacing between boxes and are not covered.
	t.Run("spacing is --sp-* tokens", func(t *testing.T) {
		outsideTokens(t, func(r cssRule, d cssDecl) {
			if !spacingPropRe.MatchString(d.prop) {
				return
			}
			rest := stripFunc(stripFunc(stripImportant(d.val), "var"), "env")
			for _, m := range absLengthRe.FindAllStringSubmatch(rest, -1) {
				if f, _ := strconv.ParseFloat(m[1], 64); f != 0 {
					report(t, r, d, "a px or rem spacing ("+m[1]+m[2]+"); use a --sp-N token, a calc of tokens, or calc(-1 * var(--sp-N)) for a negative one")
					return
				}
			}
		})
	})
}

// Why: the spacing guard must not judge a fallback inside var() or env() (the safe-area insets fall
// back to 0px, a token may fall back to a literal) and must still see a literal beside them and inside
// calc(); a guard that skips too much lets a literal through, one that skips too little blocks the
// safe-area rules.
func TestStripFuncKeepsWhatIsOutsideTheCall(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"var(--sp-8, 8px) 12px", " 12px"},
		{"calc(var(--a, calc(1px + 2px)) + 10px)", "calc( + 10px)"},
		{"max(env(safe-area-inset-top, 0px), 6px)", "max(, 6px)"},
		{"var(--sp-4)", ""},
	} {
		got := stripFunc(stripFunc(c.in, "var"), "env")
		if got != c.want {
			t.Errorf("stripFunc(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := stripFunc("somevar(1px)", "var"); got != "somevar(1px)" {
		t.Errorf("a name that ends another identifier was stripped: %q", got)
	}
}

// Why: the design system page is what the next person reads. The tokens #1099 adds (scrim, on-colours,
// focus, motion, the mark radius) are written there with their values; a value that differs from
// app.css, or a token that app.css has and the page does not name, sends them to the wrong number.
func TestMoreTokensRowsEqualStylesheet(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	base := cssDecls(t, css, baseHeader)
	doc := readRepoFile(t, "../../docs/spec/design-system.md")
	a := strings.Index(doc, "More tokens.")
	b := strings.Index(doc, "No element is a size container")
	if a < 0 || b < a {
		t.Fatal("design-system.md has no More tokens table")
	}
	more := doc[a:b]
	written := regexp.MustCompile("`(--[\\w-]+): ([^`]+)`")
	seen := map[string]bool{}
	for _, m := range written.FindAllStringSubmatch(more, -1) {
		seen[m[1]] = true
		if got, ok := base[m[1]]; !ok {
			t.Errorf("design-system.md writes %s in More tokens, app.css has no such token on :root", m[1])
		} else if got != normValue(m[2]) {
			t.Errorf("design-system.md says %s is %q, app.css has %q", m[1], m[2], got)
		}
	}
	for _, name := range []string{"--color-scrim", "--color-on-danger", "--backdrop", "--focus-ring", "--focus-offset", "--dur-fast", "--dur-base", "--dur-slow", "--pulse", "--r-mark"} {
		if _, ok := base[name]; !ok {
			t.Errorf("app.css has no %s on :root", name)
		}
		if !seen[name] {
			t.Errorf("design-system.md does not write %s with its value in More tokens", name)
		}
	}
	// the Type sizes row names every --fs-* token with its pixel value: it is what a reader takes as the
	// scale, so a token the row leaves out (--fs-word was one) is a size nobody knows they may use
	var sizes string
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "| Type sizes |") {
			sizes = line
		}
	}
	if sizes == "" {
		t.Error("design-system.md has no Type sizes row")
	}
	for name, val := range base {
		if !strings.HasPrefix(name, "--fs-") {
			continue
		}
		m := regexp.MustCompile("`" + regexp.QuoteMeta(name) + "` (\\d+(?:\\.\\d+)?px)").FindStringSubmatch(sizes)
		if m == nil || m[1] != val {
			t.Errorf("the Type sizes row of design-system.md does not say `%s` %s", name, val)
		}
	}
	for _, m := range regexp.MustCompile("`(--fs-[\\w-]+)`").FindAllStringSubmatch(sizes, -1) {
		if _, ok := base[m[1]]; !ok {
			t.Errorf("the Type sizes row of design-system.md names %s, app.css has no such token", m[1])
		}
	}
	// the Card gap row sits in the Tokens table above, not in More tokens, but it is the same promise:
	// the gap between sibling cards is the one token, and the page says what it is
	if m := regexp.MustCompile("`--card-gap: ([^`]+)`").FindStringSubmatch(doc); m == nil {
		t.Error("design-system.md does not write --card-gap with its value in the Card gap row")
	} else if got := base["--card-gap"]; got != normValue(m[1]) {
		t.Errorf("design-system.md says --card-gap is %q, app.css has %q", m[1], got)
	}
	// the radii row names every --r-* token with its pixel value
	var radii string
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "| Radii |") {
			radii = line
		}
	}
	for name, val := range base {
		if !strings.HasPrefix(name, "--r-") {
			continue
		}
		m := regexp.MustCompile("`" + regexp.QuoteMeta(name) + "` (\\d+px)").FindStringSubmatch(radii)
		if m == nil || m[1] != val {
			t.Errorf("the Radii row of design-system.md does not say `%s` %s", name, val)
		}
	}
}

// Why: the design system promises that motion stops under prefers-reduced-motion, and most
// transitions are not switched off one by one. The duration tokens are zero there, so every
// transition that reads them stops, and the next one does too without its own media query.
func TestDurationTokensStopUnderReducedMotion(t *testing.T) {
	css := cssDecls(t, readRepoFile(t, "static/app.css"), "@media (prefers-reduced-motion: reduce) {\n  :root {")
	for _, name := range []string{"--dur-fast", "--dur-base", "--dur-slow"} {
		if css[name] != "0s" {
			t.Errorf("%s under prefers-reduced-motion is %q, want 0s", name, css[name])
		}
	}
}

// breakpointList is the width list of design-system.md, Usage rules, Breakpoints: phone up to 44.99rem, tablet
// from 45rem to 74.99rem, desktop from 75rem, and the component widths (60rem the bulk bar, 72rem the audit table,
// 50.99rem a half-width card on a narrow tablet, 64.99rem the six dashboard tiles). The same list is in e2e/tests/shell-css.spec.ts (the browser's view of the
// stylesheet); a new width is added in all three places or not at all.
var breakpointList = map[string]map[string]bool{
	"min-width": {"45rem": true, "72rem": true, "75rem": true},
	"max-width": {"44.99rem": true, "50.99rem": true, "60rem": true, "64.99rem": true, "71.99rem": true, "74.99rem": true},
}

var (
	mediaCondRe = regexp.MustCompile(`\(\s*(min-width|max-width)\s*:\s*([^)]*?)\s*\)`)
	mediaPrefRe = regexp.MustCompile(`^\(\s*prefers-[a-z-]+\s*:\s*[a-z-]+\s*\)$`)
)

// offListMedia returns every @media prelude of css whose width is not on the breakpoint list: a width in px (px
// ignores the root font size), a rem value off the list, or a condition that is neither a width nor a user
// preference.
func offListMedia(css string) []string {
	var bad []string
	preludes, _ := cssPreludes(stripCSSComments(css))
	for _, p := range preludes {
		q, ok := strings.CutPrefix(strings.TrimSpace(p), "@media")
		if !ok {
			continue
		}
		q = strings.Join(strings.Fields(q), " ")
		if mediaPrefRe.MatchString(q) {
			continue
		}
		rest := q
		fine := true
		for _, m := range mediaCondRe.FindAllStringSubmatch(q, -1) {
			fine = fine && breakpointList[m[1]][m[2]]
			rest = strings.Replace(rest, m[0], "", 1)
		}
		if rest = strings.TrimSpace(strings.ReplaceAll(rest, "and", "")); rest != "" || !fine || !mediaCondRe.MatchString(q) {
			bad = append(bad, "@media "+q)
		}
	}
	return bad
}

// Why: a width picked per component ignores the root font size (px) and makes layouts switch at points nobody
// can name, so the page jumps between 1090 and 1100 px for no reason a reader of the design system can find. Every
// width is the phone, tablet or desktop edge or a documented component width (#1102).
func TestMediaQueriesUseTheBreakpointList(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	if n := strings.Count(css, "@media"); n < 100 {
		t.Fatalf("found %d @media rules in app.css, the walker lost its way", n)
	}
	for _, q := range offListMedia(css) {
		t.Errorf("app.css has %q, which is not on the breakpoint list (design-system.md, Breakpoints): fold it into the list", q)
	}
}

// Why: the guard above would pass on everything if it judged nothing; it must see a px query, a one-off rem width
// and a width hidden in a range, and pass the list's own widths.
func TestMediaQueryGuardJudges(t *testing.T) {
	for _, q := range []string{
		"(max-width: 719px)", "(min-width: 70rem)", "(min-width: 45rem) and (max-width: 63.99rem)",
		"(max-width:44.99rem) and (min-width: 52rem)", "(orientation: portrait)", "screen",
	} {
		if got := offListMedia("@media " + q + " {\n  .a {\n    color: red;\n  }\n}"); len(got) != 1 {
			t.Errorf("@media %s: judged %v, want it off the list", q, got)
		}
	}
	for _, q := range []string{
		"(max-width: 44.99rem)", "(min-width: 45rem) and (max-width: 74.99rem)", "(min-width: 75rem)",
		"(max-width: 60rem)", "(max-width: 71.99rem)", "(min-width: 72rem)", "(prefers-reduced-motion: reduce)",
	} {
		if got := offListMedia("@media " + q + " {\n  .a {\n    color: red;\n  }\n}"); len(got) != 0 {
			t.Errorf("@media %s: judged %v, want it on the list", q, got)
		}
	}
	if got := offListMedia("/* @media (max-width: 719px) { } */\n.a { color: red; }"); len(got) != 0 {
		t.Errorf("a media query inside a comment is judged: %v", got)
	}
}

// A device name is the accent link at weight 500 on every list of the GPIO templates page (A5-policy-templates-019:
// "the same device name has three looks on one page"). The group rows (.gt-name) and the plain lists (.gt-list li > a)
// must not differ, and .gt-name must not set its own colour, which would turn it back into a text-coloured link.
func TestGPIOTemplateDeviceNamesLookAlike(t *testing.T) {
	weight := map[string]string{}
	for _, r := range cssRules(readRepoFile(t, "static/app.css")) {
		for _, sel := range strings.Split(r.header, ",") {
			sel = strings.TrimSpace(sel)
			if sel != ".gt-name" && sel != ".gt-list li > a" {
				continue
			}
			for _, d := range r.decls {
				if sel == ".gt-name" && d.prop == "color" {
					t.Errorf("app.css:%d .gt-name { color: %s }: a device name is the accent link, not text colour", d.line, d.val)
				}
				if d.prop == "font-weight" {
					weight[sel] = d.val
				}
			}
		}
	}
	for _, sel := range []string{".gt-name", ".gt-list li > a"} {
		if weight[sel] != "500" {
			t.Errorf("%s has font-weight %q, want 500: device names are sans 500 (design-system.md, Inline links)", sel, weight[sel])
		}
	}
}

// Why (#1103, DS-034): the design system reserves the mono font for addresses, MACs, versions, ids and commands. A
// date, and the "MQTT ✓ · HTTP ✓" reachability of the Devices list, are words and numbers a person reads, not values
// to compare character by character, so they are sans 500 like the rest of the page. Each of these classes sat in
// the mono font. cssDecls reads only the first rule of a selector and .dev-act-at appears first in a media query
// that sets no font, so the guard walks every rule of the parser and reads the whole font declaration.
func TestDatesAndReachabilityAreSans(t *testing.T) {
	selectors := []string{".dev-act-at", ".ud-act-when", ".stab-boots .when", ".dv-reach"}
	sans := map[string]bool{}
	for _, r := range cssRules(readRepoFile(t, "static/app.css")) {
		for _, sel := range strings.Split(r.header, ",") {
			sel = strings.TrimSpace(sel)
			for _, want := range selectors {
				if sel != want {
					continue
				}
				for _, d := range r.decls {
					if d.prop != "font" && d.prop != "font-family" {
						continue
					}
					if strings.Contains(d.val, "--font-mono") {
						t.Errorf("app.css:%d %s { %s: %s }: a date or a reachability is not an address, id or version; use --font-sans", d.line, want, d.prop, d.val)
					}
					if d.prop == "font" && strings.HasPrefix(d.val, "500 ") && strings.Contains(d.val, "--font-sans") {
						sans[want] = true
					}
				}
			}
		}
	}
	for _, want := range selectors {
		if !sans[want] {
			t.Errorf("%s has no rule that sets `font: 500 … var(--font-sans)`: it must be sans 500 (design-system.md, Cards and key/value rows)", want)
		}
	}
}

// ---- WCAG AA of the state pairs (#1266, #1267, #1268) ----------------------------------------------------
//
// #1170 measured the pairs a state draws (a hovered button, a checked switch, the segments of a bar) with a
// script that converts every token to 8-bit sRGB and takes the WCAG ratio. Eight of them failed, all in a state
// the base values do not show. These guards redo that arithmetic from the declarations app.css really writes, so
// a token that moves, or a rule that points at another token, fails here instead of in an audit.

// lum is the WCAG relative luminance of an 8-bit sRGB colour.
func lum(c [3]int) float64 {
	var l float64
	for i, w := range []float64{0.2126, 0.7152, 0.0722} {
		v := float64(c[i]) / 255
		if v <= 0.04045 {
			v /= 12.92
		} else {
			v = math.Pow((v+0.055)/1.055, 2.4)
		}
		l += w * v
	}
	return l
}

// contrast is the WCAG contrast ratio of two colours.
func contrast(a, b [3]int) float64 {
	la, lb := lum(a), lum(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// oklchToRGB converts oklch(l c h) to 8-bit sRGB the way #1170's script does: per channel clipped (the gamut is
// not mapped), then rounded.
func oklchToRGB(l, c, hDeg float64) [3]int {
	h := hDeg * math.Pi / 180
	a, b := c*math.Cos(h), c*math.Sin(h)
	l_ := l + 0.3963377774*a + 0.2158037573*b
	m_ := l - 0.1055613458*a - 0.0638541728*b
	s_ := l - 0.0894841775*a - 1.2914855480*b
	lc, mc, sc := l_*l_*l_, m_*m_*m_, s_*s_*s_
	lin := [3]float64{
		4.0767416621*lc - 3.3077115913*mc + 0.2309699292*sc,
		-1.2684380046*lc + 2.6097574011*mc - 0.3413193965*sc,
		-0.0041960863*lc - 0.7034186147*mc + 1.7076147010*sc,
	}
	var out [3]int
	for i, v := range lin {
		v = math.Min(1, math.Max(0, v))
		if v <= 0.0031308 {
			v *= 12.92
		} else {
			v = 1.055*math.Pow(v, 1/2.4) - 0.055
		}
		out[i] = int(math.Round(v * 255))
	}
	return out
}

// colourOf resolves a colour value (var() chains, #rgb, #rrggbb, oklch()) against the tokens of one theme.
func colourOf(t *testing.T, v string, tokens map[string]string) [3]int {
	t.Helper()
	v = strings.TrimSpace(v)
	for depth := 0; strings.HasPrefix(v, "var("); depth++ {
		if depth > 8 {
			t.Fatalf("var() chain too deep at %q", v)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(v, "var("), ")")
		got, ok := tokens[name]
		if !ok {
			t.Fatalf("%s is not a token of this theme", name)
		}
		v = strings.TrimSpace(got)
	}
	switch {
	case strings.HasPrefix(v, "#"):
		hex := v[1:]
		if len(hex) == 3 {
			hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
		}
		n, err := strconv.ParseUint(hex, 16, 32)
		if err != nil || len(hex) != 6 {
			t.Fatalf("cannot read the colour %q", v)
		}
		return [3]int{int(n >> 16), int(n >> 8 & 0xff), int(n & 0xff)}
	case strings.HasPrefix(v, "oklch("):
		f := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(v, "oklch("), ")"))
		if len(f) != 3 {
			t.Fatalf("cannot read the colour %q", v)
		}
		var n [3]float64
		for i := range n {
			x, err := strconv.ParseFloat(f[i], 64)
			if err != nil {
				t.Fatalf("cannot read the colour %q: %v", v, err)
			}
			n[i] = x
		}
		return oklchToRGB(n[0], n[1], n[2])
	}
	t.Fatalf("cannot read the colour %q", v)
	return [3]int{}
}

// declOf is the value the last rule with the selector sel (alone or in a list) writes for prop.
func declOf(t *testing.T, rules []cssRule, sel, prop string) string {
	t.Helper()
	got, found := lookupDecl(rules, sel, prop)
	if !found {
		t.Fatalf("no rule %q writes %s", sel, prop)
	}
	return got
}

func lookupDecl(rules []cssRule, sel, prop string) (got string, found bool) {
	for _, r := range rules {
		for _, s := range strings.Split(r.header, ",") {
			if strings.TrimSpace(s) != sel {
				continue
			}
			for _, d := range r.decls {
				if d.prop == prop {
					got, found = d.val, true
				}
			}
		}
	}
	return got, found
}

// Why: the pairs below are the ones #1170 found under 4.5:1 (text) or 3:1 (a graphic or the state of a control,
// WCAG 1.4.11) in a state: the label of a hovered or pressed danger-solid button (row 36), the knob of a switch on
// its checked, unchecked and warn tracks (rows 47 and 49), the warn track on the card (row 49), and the segments
// of the health and compliance bars on their track (row 51). A segment of a bar next to another one is told apart
// by the divider (.bar-gap, the track's colour), which each segment meets with 3:1 or more: online next to
// offline does not rest on hue alone. The ratios come from the declarations app.css writes, resolved through the
// light block and through the dark block over it, so moving a token or pointing a rule at another one fails here.
func TestAAContrastOfStatePairs(t *testing.T) {
	css := readRepoFile(t, "static/app.css")
	rules := cssRules(css)
	light := lightTokens(t, css)
	dark := map[string]string{}
	for k, v := range light {
		dark[k] = v
	}
	for k, v := range cssDecls(t, css, darkHeader) {
		dark[k] = v
	}
	themes := []struct {
		name   string
		tokens map[string]string
	}{{"light", light}, {"dark", dark}}

	const (
		hover  = ".btn.btn-danger-solid:hover"
		knob   = ".utoggle .sw::after"
		off    = ".utoggle .sw"
		on     = ".utoggle input:checked + .sw"
		warnOn = ".sf-warn input:checked + .sw"
	)
	for _, th := range themes {
		c := func(v string) [3]int { return colourOf(t, v, th.tokens) }
		check := func(what string, fg, bg string, min float64) {
			t.Helper()
			if got := contrast(c(fg), c(bg)); got < min {
				t.Errorf("%s, %s theme: %.2f:1 (%s on %s), want at least %.1f:1", what, th.name, got, fg, bg, min)
			}
		}
		check("the label on a hovered or pressed danger-solid button (#1266)", declOf(t, rules, hover, "color"), declOf(t, rules, hover, "background"), 4.5)

		knobFill := declOf(t, rules, knob, "background")
		check("the knob on the checked switch track (#1267)", knobFill, declOf(t, rules, on, "background"), 3)
		check("the knob on the unchecked switch track (#1267)", knobFill, declOf(t, rules, off, "background"), 3)
		check("the knob on the checked warn switch track (#1267)", knobFill, declOf(t, rules, warnOn, "background"), 3)
		check("the checked warn switch track on the card (#1267)", declOf(t, rules, warnOn, "background"), "var(--color-surface)", 3)

		track := declOf(t, rules, ".health-bar", "background")
		fill := declOf(t, rules, ".health-bar .bar-seg", "fill")
		for _, tone := range []string{".t-ok", ".t-danger", ".t-warn", ".t-neutral"} {
			tc := map[string]string{}
			for k, v := range th.tokens {
				tc[k] = v
			}
			for _, d := range []string{"--t", "--t-fg"} { // the tone class sets the variables the fill reads
				tc[d] = declOf(t, rules, tone, d)
			}
			seg := colourOf(t, fill, tc)
			if got := contrast(seg, c(track)); got < 3 {
				t.Errorf("a %s segment of the health and compliance bars, %s theme: %.2f:1 on the track, want at least 3:1 (#1268)", tone, th.name, got)
			}
		}
		// the divider is the track's colour, so a segment meets it with the same ratio it meets the track with
		if stroke, ok := lookupDecl(rules, ".health-bar .bar-gap", "stroke"); !ok {
			t.Errorf("no rule .health-bar .bar-gap writes stroke: the segments of a bar have no divider (#1268)")
		} else if gap, tr := c(stroke), c(track); gap != tr {
			t.Errorf("the bar divider is %v in the %s theme, the track %v: it must be the track's colour (#1268)", gap, th.name, tr)
		}
	}
	if got, _ := lookupDecl(rules, ".health-bar .bar-gap", "vector-effect"); got != "non-scaling-stroke" {
		t.Errorf(".bar-gap vector-effect is %q: the bar's 1000-unit width stretches a stroke, the divider must stay a fixed width on every bar", got)
	}
	if got, _ := lookupDecl(rules, ".health-bar .bar-gap", "stroke-width"); got != "2px" {
		t.Errorf(".bar-gap stroke-width is %q, want 2px (the 2-unit gap of the bar drawn at a pixel width that no bar width shrinks)", got)
	}
}

// Why: the guard above is only worth something if its arithmetic is #1170's. These are values the issues quote
// (the ratios of #1266 and #1267 at the base, and the proposed values), so a converter that drifts fails here.
func TestContrastArithmeticMatchesTheAudit(t *testing.T) {
	light := map[string]string{"--a": "oklch(0.47 0.19 27)", "--w": "#fff"}
	dark := map[string]string{"--a": "oklch(0.47 0.17 25)", "--w": "#fff", "--k": "#0b1015", "--acc": "oklch(0.7 0.12 250)"}
	for _, c := range []struct {
		name         string
		fg, bg       string
		tokens       map[string]string
		want, within float64
	}{
		{"light hover", "var(--w)", "var(--a)", light, 7.57, 0.01},
		{"dark hover", "var(--w)", "var(--a)", dark, 7.47, 0.01},
		{"dark knob on accent", "var(--k)", "var(--acc)", dark, 7.18, 0.01},
		{"white knob on dark accent", "var(--w)", "var(--acc)", dark, 2.66, 0.01},
	} {
		if got := contrast(colourOf(t, c.fg, c.tokens), colourOf(t, c.bg, c.tokens)); math.Abs(got-c.want) > c.within {
			t.Errorf("%s: %.2f, the audit says %s", c.name, got, fmt.Sprint(c.want))
		}
	}
}
