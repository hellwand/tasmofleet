# TasmoFleet design system

Status: binding since the design v2 port. The look is the
**Claude Design v2 prototype** ("v2"): rounded 7/10/12 px surfaces, hairline borders, Geist and Geist
Mono, one blue accent (`oklch` hue 250), light and dark as equal themes. The prototype
(`design/v2/`) is the binding source and is compared pixel by pixel (`make visual`, see
`design/v2/README.md`); the v1 Modernist component layer (`.button`, `.badge`, `.card`, `.empty-state`,
`.stats`, `.tabs`, `.theme-switch`, `.navpanel`, `.tone-info`, `.tone-bad`) was removed from `app.css` (#1069):
`TestNoPreV2ComponentSelectors` in `internal/web/legacycss_test.go` fails when one of them comes back in the
stylesheet or in a template, and `TestBulkBarIsOneBlock` keeps the bulk bar in one block. The parallel tone
classes (`.tone-*`, `.t-bad`, the `--tone`, `--banner-*` and `--note-*` variables) are gone too (#1102):
`TestNoParallelToneClasses` fails when one comes back in the stylesheet, a template, Go, a script or an e2e
spec. `.notice` is still used (#1091 replaces it).
Wording follows the prototype
(design plan D14) except for the rows of the wording table below.

This document is the style guide in the repository: tokens, type, spacing, every component with its
variants and states, the usage rules and the deviations. The same components live on the page
**`/styleguide`** (linked from About, no menu entry since #1106), open to every signed-in user: it shows
sample data only (design plan D17). If a component is neither on the style guide nor in Patterns without a style guide section yet, it is not part of the design system.

## Where things live

| What | Where |
| --- | --- |
| Tokens | the top of `internal/web/static/app.css`: theme-independent `:root`, then the light block, the no-JS `prefers-color-scheme` block and the explicit dark block |
| Shell | templ `ui.Shell` (`internal/web/ui/shell.templ`): skip link, top bar, sub-navigation, user menu, phone header, drawer, account sheet, crumbs, live indicator and banners, toast region; one navigation model (`ui/nav.go`: `Groups` lists the pages this role may open, `Trail` the crumbs a page draws) feeds all of them |
| Components | the templ components of `internal/web/ui` (`components.templ`, `stacks.templ`, `table.templ`, `settings.templ`, `shell.templ`, `statusbar.templ`, `plans.templ`; props beside them), CSS block "Components (design v2, WP F4)" in `app.css` |
| Style guide page | `internal/web/styleguide.templ` (`sgSections` lists the sections), route `GET /styleguide` |
| Style guide screenshots | `docs/design/styleguide/`, written by `make styleguide-docs` |
| Base values against Apple HIG and WCAG | [design-references.md](design-references.md): one row per value (control sizes, type, contrast, focus, targets), the reference it is held to and, where it is weaker, the reason or the proposed change (#1170) |
| Pages without a prototype screen | templ pages built from the components (design plan 3.3), e.g. the notice page (`messagepage.templ`) and the retry page; the live device cells are `cells.templ` |
| Tables, Columns chooser, bulk bar | `tableprefs.go`, `tables.js`, `select.js`, the bulk bar partials (WP F5) |
| Prototype source | `design/v2/` (`template.html`, `prototype-tokens.css`; the self-contained bundle is kept outside the repository) |
| Fonts | `internal/web/static/geist-latin*.woff2`, `geist-mono-latin*.woff2` (OFL, see `NOTICE`), same origin; versioned with `?v=<hash>` and preloaded |

## Tokens

Where a value here is weaker than Apple's HIG or WCAG 2.2, [design-references.md](design-references.md) rates it: the text and fill pairs in rows 26 to 43 (the white label on a hovered danger-solid button, row 36, was an AA failure until 0.48.1: `--color-danger-solid-hover`).

Names are the prototype's with the app's `--color-` prefix (`--bg` is `--color-bg`). Values are copied
verbatim, `oklch()` included. Light is `:root, [data-theme="light"]`; dark is
`:root[data-theme="dark"]`, `[data-theme="dark"]` and, for the no-JS fallback,
`@media (prefers-color-scheme: dark) { :root[data-theme-auto] }`. "same" means the dark theme does not
redefine the token. `tokens_test.go` parses this table, `app.css` and the prototype's token lines and
fails on any difference.

<!-- tokens:start -->
| Token | Light | Dark |
| --- | --- | --- |
| `--color-bg` | `#f4f5f7` | `#0d1013` |
| `--color-surface` | `#fff` | `#14181c` |
| `--color-surface-2` | `#f0f2f4` | `#1a1f24` |
| `--color-surface-3` | `#e5e8ec` | `#242a31` |
| `--color-border` | `#dfe3e7` | `#262c33` |
| `--color-border-strong` | `#c2c9d0` | `#3a424b` |
| `--color-control-border` | `#808a94` | `#68737f` |
| `--color-text` | `#13171c` | `#e4e7ea` |
| `--color-text-2` | `#47525d` | `#a9b2bb` |
| `--color-text-3` | `#47525d` | `#a1abb5` |
| `--color-accent` | `oklch(0.44 0.13 250)` | `oklch(0.715 0.12 250)` |
| `--color-accent-hover` | `oklch(0.38 0.13 250)` | `oklch(0.785 0.11 250)` |
| `--color-accent-bg` | `oklch(0.95 0.025 250)` | `oklch(0.27 0.05 250)` |
| `--color-accent-fg` | `oklch(0.425 0.13 250)` | `oklch(0.8 0.1 250)` |
| `--color-on-accent` | `#fff` | `#0b1015` |
| `--color-ok` | `oklch(0.63 0.14 155)` | `oklch(0.72 0.15 155)` |
| `--color-ok-fg` | `oklch(0.42 0.1 155)` | `oklch(0.8 0.13 155)` |
| `--color-ok-bg` | `oklch(0.95 0.035 155)` | `oklch(0.27 0.05 155)` |
| `--color-warn` | `oklch(0.76 0.14 75)` | `oklch(0.8 0.14 80)` |
| `--color-warn-fg` | `oklch(0.44 0.1 65)` | `oklch(0.85 0.12 85)` |
| `--color-warn-bg` | `oklch(0.96 0.045 85)` | `oklch(0.29 0.05 75)` |
| `--color-danger` | `oklch(0.58 0.19 27)` | `oklch(0.68 0.18 25)` |
| `--color-danger-fg` | `oklch(0.45 0.17 27)` | `oklch(0.8 0.13 25)` |
| `--color-danger-bg` | `oklch(0.96 0.025 27)` | `oklch(0.29 0.07 25)` |
| `--color-danger-solid` | `oklch(0.485 0.19 27)` | `oklch(0.485 0.17 25)` |
| `--color-danger-solid-hover` | `oklch(0.435 0.19 27)` | `oklch(0.435 0.17 25)` |
| `--color-neutral` | `#98a1ab` | `#6b7581` |
| `--color-neutral-fg` | `#464f5a` | `#b0b8c1` |
| `--color-neutral-bg` | `#eceff2` | `#242a31` |
| `--color-term-bg` | `#12161b` | `#090c0f` |
| `--color-term-fg` | `#d3d9df` | same |
| `--color-term-dim` | `#99a3af` | same |
| `--color-term-cmd` | `#93c3ff` | same |
| `--color-term-err` | `#ff9d8f` | same |
| `--color-grip-hover` | `color-mix(in oklab, var(--color-accent) 30%, transparent)` | `color-mix(in oklab, var(--color-accent) 30%, transparent)` |
| `--shadow-lg` | `0 14px 44px rgba(16, 24, 32, 0.18), 0 2px 6px rgba(16, 24, 32, 0.08)` | `0 14px 44px rgba(0, 0, 0, 0.6)` |
| `--color-console-rule` | `rgba(255, 255, 255, 0.08)` | same |
| `--color-console-line` | `rgba(255, 255, 255, 0.14)` | same |
| `--color-scrim` | `rgb(10 14 18)` | same |
| `--color-on-danger` | `#fff` | same |
| `--color-knob` | `#fff` | `#0b1015` |
<!-- tokens:end -->

`--color-info*` does not exist: informational banners and badges use the accent set
(`--color-accent-bg` / `--color-accent-fg`), as the prototype's "info" toasts do. A filled destructive
button uses `--color-danger-solid`.

Theme-independent tokens (all on `:root`):

| Group | Tokens |
| --- | --- |
| Fonts | `--font-sans: "Geist", ui-sans-serif, system-ui, sans-serif`; `--font-mono: "Geist Mono", ui-monospace, Menlo, monospace`. Body is `400 14px/1.5` (`--fs-base`, `--lh-body`; 17px below 45rem) |
| Type sizes | `--fs-h1` 22px (weight 600), `--fs-h2-lg` 15px (20px on phones), release notes only, `--fs-h2` 14px (17px on phones), `--fs-h2-sm` 13px (15px on phones), `--fs-title-sm` 16px (20px on phones), `--fs-empty` 17px (20px on phones), `--fs-auth` 20px, `--fs-error` 26px, `--fs-base` 14px (17px on phones), `--fs-body` 13.5px (17px on phones), `--fs-ui` 13px (17px on phones), `--fs-meta` 12.5px (15px on phones), `--fs-small` 12px (13px on phones), `--fs-badge` 11.5px (12px on phones), `--fs-stat` 28px (the stat tile value, `600 28px/1.2`, tabular figures; measured in F4), `--fs-word` 18px (20px on phones), `600 18px/1.25`, a word as a tile value. Below 45rem the phone `:root` rescales the scale (iOS Body is 17pt, a phone is read at arm's length, #1271): body text, controls and the regular card headings (`--fs-h2`) 17px, the device-overview card headings (`--fs-h2-sm`) 15px, the titles stay above the body, `--fs-h1`, `--fs-auth`, `--fs-error` and `--fs-stat` keep their size; desktop keeps its density. Line heights are `--lh-body` 1.5 for text blocks and `--lh-tight` 1.3 for headings and titles, at every width (WCAG 1.4.8). `TestStylesheetWritesTokens` fails on a px or rem font size, and on a weight other than 400, 500 and 600, written outside the token blocks; `TestMoreTokensRowsEqualStylesheet` fails when this row leaves out a `--fs-*` token or states another value |
| Radii | `--r-control` 7px, `--r-card` 10px, `--r-panel` 12px, `--r-banner` 9px, `--r-code` 8px, `--r-sm` 6px, `--r-badge` 5px, `--r-xs` 4px, `--r-mark` 2px, `--r-pill` 999px; dots and avatars use `50%`. `--r-mark` is for marks (a pin, a column handle's focus, a locked checkbox); a bar, a track or a count pill whose ends are round uses `--r-pill`. A radius is never a px value and never a `--sp-*` token |
| Spacing | `--sp-N` is N pixels, for the values the prototype uses: 1-12, 14, 16, 18, 20, 22, 24, 28, 32, 36, 40. The prototype is not on a 4px grid, nothing is rounded |
| Card gap | `--card-gap: var(--sp-16)`: the space between sibling cards, down and across, on every page: card stacks, the device overview, including the tile row's distance to the card below it (the tiles inside the row keep `--sp-10`, see Stat tiles), the policy pages. It is the only card gap: every container that spaces cards (`.cstacks`, `.cstack`, `.devlive`, `.dev-pair`) writes the token, and a card in one of them has no bottom margin of its own, so a gap is one value, not a gap plus a margin. `card-stacks.spec.ts` measures 16 px between sibling cards on the Dashboard, the device overview (tile row included), System settings and the policy pages; `device-layout.spec.ts` fails when two cards come closer |
| Controls | `--ctl` 34px (44px on phones), `--ctl-sm` 32px (44px on phones), `--ctl-lg` 40px (44px on phones): the full-width row targets (fold summaries, the drawer, row menus), `--ctl-xs` 28px (44px on phones): the compact controls (Copy, the update button, crumb and table cell links, the select-checkbox target, the info button's hit box, the setting switch's target, #1270), `--ctl-pad` 14px, `--ctl-pad-sm` 10px, `--gap-btn` `--sp-12`: the space between bezeled buttons side by side (a button row, a page header's actions, a dialog's footer, the device header, the console's quick buttons, the pager's page sizes; Apple HIG: about 12 pt, #1270) |
| Layout | `--container` 1640px, `--page-pad: clamp(12px, 2.4cqw, 32px)`, `--gutter` 16px, `--hair-w` 1px |
| Inline values made tokens | `--backdrop`, `--color-scrim`, `--color-on-danger`, `--shadow-knob`, `--shadow-bar`, `--color-console-rule` (theme independent), `--color-grip-hover` (per theme: it mixes the accent), `--color-knob` (per theme: `#fff` in light, `#0b1015` in dark, #1267) |
| Layers | `--z-sticky` 10, `--z-menu` 20, `--z-header` 30, `--z-header-menu` 40, `--z-dialog` 1000, `--z-toast` 1001 |

More tokens. `app.css` writes none of these values anywhere else: `TestStylesheetWritesTokens` fails on a colour,
shadow, layer above 4, transition duration, radius or focus ring written as a literal outside the token blocks, and
`TestMoreTokensRowsEqualStylesheet` fails when a value below differs from `app.css`.

| Group | Tokens |
| --- | --- |
| Bars | `--sb-line` 32px (status bar row; 44px on phones), `--sb-h` (row + safe area), `--header-h` (sticky header with sub-navigation) |
| Overlay | `--color-scrim: rgb(10 14 18)`, `--backdrop: color-mix(in srgb, var(--color-scrim) 50%, transparent)` for every `::backdrop` (drawer and dialogs alike); the scrollbar gutter behind a modal paints `color-mix(in srgb, var(--color-bg) 50%, var(--color-scrim))`, which is what the backdrop would make of the page colour |
| On colours | `--color-on-danger: #fff` (text on `--color-danger-solid` and `--color-danger-solid-hover`), both themes. `--color-knob` (switch knobs) is not here: it is `#fff` in light and `#0b1015` in dark, so it is a row of the Tokens table (Deviation 14) |
| Focus | `--focus-ring: 2px solid var(--color-accent)`, `--focus-offset: 2px`, `--focus-inside-width: 3px`, `--focus-inside-offset: calc(-1 * var(--focus-inside-width))`: every `:focus-visible` and `:focus-within` rule writes `outline: var(--focus-ring)`. Inside a clipping container and on text fields the ring sits inside and is 3 px wide, `outline-offset: var(--focus-inside-offset)` and `outline-width: var(--focus-inside-width)` after the `outline` (WCAG 2.4.13: a 2 px ring inside the box is smaller than a 2 px perimeter around it; #1269); outside rings stay 2 px. The outlines that mark a state, not focus (an invalid label or checkbox in `--color-danger`, a locked checkbox in `--color-text-3`), are not the ring |
| Motion | `--dur-fast: 0.12s` (hover, press, chevrons), `--dur-base: 0.15s` (switch knob, status bar chevron), `--dur-slow: 0.6s` (progress width), `--pulse: 1.6s` (live dot). The three durations are `0s` under `prefers-reduced-motion`, so every transition that reads them stops; `--pulse` is not, the live dot's animation is turned off by its own rule. Component-local keyframe durations stay literal: `0.8s` spinners, `0.9s` and `2.4s` busy pulses, `1.4s` shimmer, `1s` indeterminate bar, `0.01s` the busy indicator's delayed show |
| Marks | `--r-mark: 2px` |
| Other | `--lh-tight` 1.3, `--grid-cols` 12, `--busy-ring` (the busy indicator's ring), `--stick-h` (the compact sticky head line, see Sticky page heads) |

The focus ring is held to HIG and WCAG in [design-references.md](design-references.md), rows 55 to 58: inputs and the ring inside a clipping container (rows 55 and 56) are 3 px inside since 0.59.0 (#1269); focus hidden by the fixed bars and by pinned table columns is done (rows 57 and 58, #1274, #1275). Focus is kept clear of the sticky header and the fixed status bar by the root's `scroll-padding-block: var(--header-h) calc(var(--sb-h) + var(--sp-8))` (row 57, #1274); a target's own `scroll-margin` adds to it, so none writes a bar's height again. A strip that scrolls sideways (the tab rows, the filter chips) keeps a tab or chip that takes keyboard focus whole and clear of its fade the same way: `scroll-padding-inline: var(--sp-32)`, the fade's width, and a `focusin` handler in `tabs.js` that scrolls it into view (#1274); the browser alone leaves a half-visible one where it is.

No element is a size container (F3 as built): `cqw` in `--page-pad` resolves against the viewport
width including the scrollbar, which is what the prototype's root measures, and fixed elements
(bulk bar, toasts, drawer) stay positioned against the window.

## Type

[design-references.md](design-references.md) rates the type values against HIG and WCAG: phone body size (row 16), the sizes below the scale (row 19) and the line heights (rows 21 to 25).

Body is `400 14px/1.5 var(--font-sans)` (17px below 45rem). Font sizes are the `--fs-*` tokens; a component writes
`font: <weight> var(--fs-x)[/<line-height>] var(--font-sans|--font-mono)` or `font-size: var(--fs-x)`. Weights
are 400, 500 and 600 only. A size that is not in the table below is not used; a new one needs a token and a row
here. `app.css` writes no px or rem font size and no other weight outside the token block (an `em` size on
`code` and `.dv-readat` is relative to the text around it and stays). The base `h1` to `h4` rules
set the heading sizes, so a heading needs no size of its own unless the table gives it one. The recurring sizes:

| Use | Font |
| --- | --- |
| Page title (h1) | `600 22px/1.3` (`--fs-h1`), letter-spacing -0.015em |
| Error page title | `600 26px/1.3` (`--fs-error`), -0.02em |
| Sign-in card title | `600 20px/1.3` (`--fs-auth`) |
| Dialog title | `600 16px/1.3` (`--fs-title-sm`); the same token sizes the phone header title and the text glyph icons (close sign, kebab menu) |
| Empty state heading | `600 17px` (`--fs-empty`; 20px below 45rem) |
| Card and section heading (h2, h3) | `600 14px` (`--fs-h2`, the base `h2` and `h3` rules; 17px below 45rem); `600 13px` (`--fs-h2-sm`) in device overview cards and for small sub headings (`h4`; 15px below 45rem); `600 15px` (`--fs-h2-lg`) in release notes only |
| Stat tile value | `600 28px/1.2` (`--fs-stat`), tabular figures, -0.02em |
| Info tile value that is a word | `600 18px/1.25` (`--fs-word`), -0.01em; the token also sizes the other 18 px text: the about page name, a sensor value, the one-time code, the next-run time, the sign-in brand |
| List rows, inputs | `400 13.5px` (`--fs-body`; 17px below 45rem) |
| Table cells | `400 13px` (`--fs-ui`; 17px below 45rem) |
| Buttons | `500 13px` (`--fs-ui`; primary `600 13px`; 17px below 45rem) |
| Tabs, top-bar groups | `500 13.5px` (`--fs-body`; 17px below 45rem) |
| Field labels, secondary lines | `500 12.5px` / `400 12.5px` (`--fs-meta`; 15px below 45rem) |
| Help, error lines, hints | `400 12px` (`--fs-small`; 13px below 45rem) |
| Badges, counters | `500 11.5px` (`--fs-badge`; 12px below 45rem), also the smallest text: carets, avatar initials, key caps |
| Mono values (addresses, MACs, versions, ids, commands) | `400 12.5px var(--font-mono)`; job ids `500 12px`; a version in a tile `600 14px`; an address that is a link in a table cell is `500` like every cell link. A device name, a date and a count are never mono: they are `500` in the page font (`--font-sans`) |

On Devices → Device backups, explanations that govern a decision are `--fs-ui` 13 px in `text-2` (#1127), scoped to `.syspage.bk-page`; the device Backups tab keeps 12 px.

## Spacing, shape and layout

[design-references.md](design-references.md) rates control heights, hit boxes, the checkbox, table header links and button spacing against HIG and WCAG (rows 3, 6 to 8 and 10 to 13).

- Spacing tokens are named by pixel value (`--sp-N`); the prototype is not on a 4 px grid and nothing
  is rounded. The gaps that recur: 12 between buttons (`--gap-btn`), 10 inside cards, 16 between cards
  (`--card-gap`), 16 card padding and below the page header. Spacing in `gap`, `padding` and `margin`
  uses the `--sp-N` tokens, never a px or rem literal: `TestStylesheetWritesTokens` fails on one outside the token blocks. A negative
  margin is `calc(-1 * var(--sp-N))`; a size the scale has no step for (the room above a fixed bar, a column
  left of a checkbox, a chevron's room) is a calc of tokens with the role in a comment, or `--ctl` where it is
  a touch target. `em` stays for a pad relative to the text it sits in; `scroll-margin` is not spacing between
  boxes.
- Radii: controls 7, cards 10, dialogs and the auth card 12, banners and toasts 9, code 8, menu items
  6, badges 5, marks 2, pills 999 (bars, tracks, count pills), dots and avatars 50 %. Menus use the card
  radius, 10 (`--r-card`). Always a `--r-*` token.
- Heights: controls 34 px (44 px on phones), small buttons 32 (44 px on phones), top bar 52,
  sub-navigation 40, phone header 56, row targets 44. A phone target is 44 px because a thumb is not a
  pointer: Apple's HIG asks for 44 pt, WCAG 2.5.5 (AAA) for 44 px, Material for 48 dp. 40 px had no
  reference behind it. The status bar row and the table rows were 44 already. Desktop keeps its sizes. A
  phone target comes from `--ctl`, `--ctl-sm`, `--ctl-lg` or `--ctl-xs`, never from a number, so the next change is
  one token; a control drawn smaller than its target (a crumb link, the info button) takes the target
  from the token and a negative margin computed from the drawn size, so the layout does not move.
- `main` is at most 1640 px wide with `clamp(12px, 2.4cqw, 32px)` gutters and no bottom padding
  of its own: the room below the content is the body's (the status bar's height plus `--sp-16`,
  #773).
- Shadows: `--shadow-lg` for menus, dialogs, toasts and the phone status sheet; `--shadow-bar` for every bar
  fixed to the bottom edge (status bar, bulk bar, save bar, phone action bar); `--shadow-knob` for switch
  knobs. No other shadow is written; an inset indicator (a selected row's edge, the active tab's line) is
  written with a colour token or `transparent`. The phone status sheet sits above the status bar and takes
  `--shadow-lg`.

## Components

Every component is a templ component in `internal/web/ui/components.templ` with typed props (values
are text, templ escapes them; no `templ.Raw`, no style attribute) and one CSS block in `app.css`
("Components (design v2, WP F4)"). `/styleguide` shows each section below, the first three as the
prototype's UI-states screen; `make styleguide-docs` writes the screenshots embedded here
(`docs/design/styleguide/<section>-<desktop|phone>-<light|dark>.png`). `styleguide_doc_test.go` fails
when a section of `/styleguide` has no entry here or no screenshot, so run `make styleguide-docs` and
commit the images after changing a component.

### Inline banners

A dot, a bold lead, the text and at most one action, in the tones ok, accent (information), warn, danger and neutral (a state that is neither good nor bad, e.g. a deactivated user). A banner is at most 820 px wide (`.banner { max-width: 820px }`), also above a full-width table. Above the page content, under the page header (never above the crumbs); a banner stays until its cause is gone (one named exception: the list's "Too many requests" refusal under Toasts has no cause to wait for and stays until the next answer from any row or a reload). A failure the user has to act on is `role=alert`, everything else `role=status`. The shell's flash, the setup notice and the connection banners are banners too: the shell draws them in the page flow under the crumbs, above the page's own header, and none of them floats over the page or covers the title (#1089). The text of a banner's live region changes with the state only: a number that ticks inside it is `aria-hidden` and the region carries a static sentence instead (WCAG 2.2.2, 4.1.3). Pages render banners only through `ui.Banner` and `ui.ErrorSummary`; the hand-written banners and the second action of three pages are gone (#1091). Where a banner had two answers, one is its action and the other is a link in its text or a button on the page: the policy overview's deviation banner has Show, and Make compliant is on the Deviating devices tab (the banner stands above the rule table, under the tabs: it is the urgent message of the page, #1137; on a phone its action moves under the text); the device name offer has "Use device name", and Keep stands in the Device name row of the Identity card while the offer does; the add-devices confirmation has "Apply" or "Apply without proof" and "go back" is a link in its text. The policy rules that overlap are one accent banner with the conflicts as its list, not a look of their own. `ui.ErrorSummary` is the danger banner of a rejected form and reads "Fix N field(s). Nothing was saved yet."; it shows only when two or more fields fail (#1098).

Component: `ui.Banner(BannerData{Tone, Title, Text, Action, Alert, ID, Class, Attrs, Pulse, Flash})`. Rich text follows `Text` as the templ children of the banner (a list in a `ul.banner-list`, a link, a `<time>`, a `<code>`); the children sit in the same text block, so they wrap with it and a page never writes the markup itself. `Class` is the page's hook after the tone's (`cmd-check`, `name-offer`, `ud-off`, `add-confirm`, `conn-banner conn-re`), `Attrs` the data attributes a script needs (`data-cooldown`; the same refusals as `ui.Button`), `Pulse` the pulsing dot of Reconnecting, `Flash` the `data-flash` mark of the answer to the last action (toast.js turns it into a toast). The dot is `aria-hidden`. There is exactly one `Action`, a `ui.Btn`, so it can be a link, a dialog trigger, a submit (the banner stands inside its form) or an htmx post; a second action field is a test failure (`TestBannerProps`). A lead that holds a time (the offline banner, "Offline since 2:17 PM.") takes it as `TitleAt` with its fallback `TitleAtText` and `TitleAfter`, so the browser shows it in its own zone; `ID` is the target of `aria-describedby` for a control that cannot act (#1072, #1082). An action that leads off TasmoFleet keeps its `Target` and `Rel` (`_blank`, `noopener noreferrer`) and says to a screen reader that it opens a new tab. The broker ACL notice is such a banner (`ui.BrokerACLNotice`, #1078): tone warn, the lead "Your MQTT broker has no ACL.", one sentence and the action "Set up the ACL" (the guide), the same on every page; where it stands is `docs/security/mqtt-transport.md` T18.

![Inline banners, desktop, light](../design/styleguide/banners-desktop-light.png)

Also: [desktop, dark](../design/styleguide/banners-desktop-dark.png) · [phone, light](../design/styleguide/banners-phone-light.png) · [phone, dark](../design/styleguide/banners-phone-dark.png)

### Toasts

Bottom right, newest last. Success and information fade after 4.5 s; warnings and failures stay until dismissed and carry ×. Sources: the server flash after a redirect (an inline banner without JavaScript), the htmx event `toast` (`HX-Trigger`) and any button with `data-toast` (and `data-toast-tone`). The in-flow `ui.ToastStatic` (style guide) can show an action before ×; live toasts have none.

A refusal that is no failure is not a toast (#1132): "Back up now" within the cooldown answers 429 with a warn banner in
the list's notice slot, "Too many requests. Try again in a few seconds." (the same sentence on the device page), which
the next answer from any row replaces. It names no time, so it stays true until then. The answer scrolls the slot into
view (`HX-Reswap: innerHTML show:#list-notice:top`), as the Backups tab does for its status line, because the slot sits
above the toolbar and does not stick.

Component: `toast.js`, `ui.ToastStatic` (in the flow, style guide only).

![Toasts, desktop, light](../design/styleguide/toasts-desktop-light.png)

Also: [desktop, dark](../design/styleguide/toasts-desktop-dark.png) · [phone, light](../design/styleguide/toasts-phone-light.png) · [phone, dark](../design/styleguide/toasts-phone-dark.png)

### Live connection indicator

In the status bar at the bottom (the Live pill), only on pages that hold the event stream (S6). Live pulses green. Reconnecting... pulses amber faster and shows the warn banner "Reconnecting..." with one sentence (live updates are paused, values may be out of date); it names no attempt and no countdown. Offline is red and shows the danger banner with the time of the last values, the countdown to the next try and Retry now. The banners sit in the page flow under the crumbs (`.conn-banners`), never over the title: the space is reserved only while one shows, is the taller banner's height, and so the page moves down once when the stream goes down and once when it is back, never between Reconnecting and Offline. Only the Offline banner counts down, and the ticking number is `aria-hidden` (WCAG 2.2.2, 4.1.3: a number that changes every second inside a live region is read out again every second, and auto-updating information needs a way to hide it): the region says "Retrying automatically." and changes with the state only. Pages whose subtitle states how fresh the values are (the dashboard, `ui.PageHeaderLive`) count the items only and add "Values from HH:MM" while the stream is down, the time `live.js` keeps for the status bar. The pulse stops under reduced motion.

Component: shell (`live.js`), `ui.LivePill` (style guide).

![Live connection indicator, desktop, light](../design/styleguide/live-desktop-light.png)

Also: [desktop, dark](../design/styleguide/live-desktop-dark.png) · [phone, light](../design/styleguide/live-phone-light.png) · [phone, dark](../design/styleguide/live-phone-dark.png)

### Buttons

The hovered and pressed fill of danger-solid is `--color-danger-solid-hover` (7.57:1 in light, 7.47:1 in dark under the white label); `--color-danger` would give 3.13:1 in dark (WCAG 1.4.3, [design-references.md](design-references.md), row 36, #1266).

Default (surface, control border `--color-control-border`, `500 13px`), primary (accent, `600 13px`, padding 14), danger (outlined text in danger-fg), danger-solid (the confirming button of a destructive dialog), ghost, link (text only, 32 px target) and the icon button (⋯). Height `--ctl` (34 px, 44 px on phones), small 32 px (44 px on phones). A Btn with `Href` is a link (it only navigates or opens the dialog named by `Dialog`); without it a `type=button` that never submits by accident. One action, one component; the confirming button repeats the trigger's verb and tone.

Component: `ui.Button(Btn{Label, Kind, Href, Rel, Target, Type, Name, Value, Small, Tall, Icon, Aria, Disabled, DisabledReason, ReasonID, ReasonShared, Dialog, Current, Mask, ID, Form, FormAction, NoValidate, Class, Attrs})`. `Tall` is the tall size below; `ID` is the element's id (the single sign-on link, the update start button a script finds), `Form` the id of the form a submit button belongs to when it stands outside it, `FormAction` the address a submit button posts to instead of its form's and `NoValidate` skips the form's validation for that post (single sign-on next to a required password). `Name` and `Value` make a submit button that sends a value (the console's quick commands); `Aria` is the accessible name of an icon button. `Class` is the page's own class after the button's (`bk-del`, the hook of a page selector or test) and `Attrs` the attributes a script or htmx needs and no field covers (`hx-*`, `data-*`, `title`, `download`, `aria-pressed`): text, never markup. Keys a typed field already writes (`class`, `id`, `href`, `type`, `name`, `value`, `data-dialog`, the form and aria names), `style` and `on*` are dropped, and the keys come out sorted after the typed attributes, so a swapped fragment is the same string every time. Children (templ) follow the label (a count, an icon); a button with no label is its children. `Rel` and `Target` belong to a link (a pager's `prev` and `next`; an external link's `noopener noreferrer` and `_blank`). `Current` marks the one a row of buttons is on (the pager's page size): `aria-current="page"` and the class `btn-current`, drawn in the selected look below. `Mask` is `data-visual-mask` for text the pixel comparison cannot reproduce (a version). `Disabled` is the native `<button disabled>`, for a button that is off for a moment and says nothing (a request in flight); a disabled link keeps `aria-disabled`. A button that cannot act now and has a reason sets `DisabledReason` (#1072): the blocked variant is `<button type="button" aria-disabled="true" aria-describedby="<id>">`, so Tab still reaches it, and the reason is visible text, never a `title` alone (a title shows on a mouse hover only). It carries no action (no `href`, `Dialog`, `Name`, `Value`, submit type or `Attrs`), so pressing it does nothing with or without JavaScript. `ReasonID` is the id of the element that holds the reason: its own one-line `span.btn-why` under the button, or, with `ReasonShared`, a line the page shows already (the offline banner, one line that names several buttons such as "Restart and Back up: …"). A button the server always re-renders with its state (the device header, Retry failed, the user page, the Backups tab) uses the blocked variant; one the page follows live without a swap (Refresh identity) keeps its action and gets `aria-disabled` and its reason line from the server and from `live.js`. The click guard for such a button is the one in `select.js` (`[data-needs-device][aria-disabled="true"]`). A blocked button is drawn at half opacity like a disabled one, but while it has keyboard focus it is drawn at full strength (`button.btn[aria-disabled="true"]:focus-visible`, buttons only), because the half opacity would cut the 2px focus ring to about 2:1 against the page, below the 3:1 a focus indicator needs. A blocked button is never `primary`: the focus rule above draws its label in the grey text colour, which on the accent fill of a primary is about 1:1 (a primary that cannot act is the plain look, and "Update 0 devices…" is one). A blocked button in a page header (Retry failed) names a `p.pghead-why` line under the header (`ReasonShared`), so the header's buttons stay side by side.

Sizes: default (`--ctl`), small (`--ctl-sm`) and tall (`--ctl` plus 4 px, 38 px and 48 px on phones: the sign-in button and the update
preview's start button). A danger link is text in danger-fg for a row's Delete when the row has no other
button. A button that opens a dialog asking for more input ends with "…" ("Import…", "Make compliant…"); a
button that only asks for confirmation does not ("Restart", "Delete"). The tall size is `Btn{Tall: true}` (not a
size enum: `Small` stays the other size, and a button is at most one of them) and the danger link is
`Btn{Kind: "danger-link"}`; both have samples on the style guide. A page never writes `btn-tall` itself.
The Copy button is one component, `ui.CopyButton(CopyData{Label, Text | From, Aria})`: a small default button
(never primary), hidden in the markup until `copy.js` shows it, so a page without JavaScript has no dead button.
Named exception: the Copy button beside a value in a key/value list (`.ukv-copy`) is compact from 45rem: `--ctl-xs`
(28 px) high with the badge text size; phones keep `--ctl-sm`. The checksum Copy button of the firmware summary
(`.fw-sum`) is `--ctl-xs` at every width, so 28 px with a pointer and 44 px on a phone ([design-references.md](design-references.md),
row 11, #1270). The device header's update button (`.devhd-upd`) and the crumb links take the same token.
`Text` is the value; `From` is the selector of an element whose text is copied, for a secret shown once that must
not be in the markup twice.
The trigger of a destructive action is a default button (or the danger link in a row); its confirming
button is danger-solid and repeats the verb with the object ("Power off 6 devices", "Restore backup",
"Cancel remaining"); a destructive dialog opens with the focus on Cancel (#1093). Restart, Power off, Restore,
Cancel remaining, Delete and Reset settings are destructive; Deactivate is a default entry in the row menu and a
default button on the user page, and danger-solid in its dialog. A trigger that only asks for the confirmation
has no "…" (Restart, Restore, Reset settings, Deactivate, Delete of a device, a user, a rule or a file; "Cancel remaining…" keeps its dots: the dialog asks which devices it stops, #1147; the device's
Delete asks one question, "Also delete its backups", inside its dialog, #1123); one that leads to a page asking for more
input keeps it. The edit page's "Delete device" (no dots) stands after the form, set apart from Cancel and Save, and opens the same dialog (#1122); a form cannot nest, so the dialog is drawn after the form too. The Reset
settings strip keeps its frame, neutral, and its trigger is a default button. A quick command of the console that
interrupts the device (Restart 1) is a link to the confirmation of the header's button, offered to whoever gets
that button (the restart routes are admin-only), never a submit that sends at once; the typed line is unchanged.

**Inline links** (#1103): a link looks one way wherever it is, so a person sees at a glance what can be clicked.
It is accent text (`--color-accent-fg`), underlined in running text (the base `a` rule) and underlined on hover
everywhere. In a table cell it is weight 500 and has no underline at rest; the rule `td a` is the one cell link
style, and a cell's address link (`.dv-mono`) and an external link (`a.ext`) have no rule of their own. The link
button (`Btn{Kind: "link"}`: a card header's "All devices", "History", "Refresh identity") and the "Show N older
releases" link are the same accent text, no underline at rest and an underline on hover; the hover keeps the colour
(there is no darker hover colour). Crumbs keep `--color-text-2` with their underline: they are navigation, not
content. A button (`.btn`), a tag and a row-menu item are not inline links and keep their own look; so does the
one link of a row that `ui.RowHead` makes the whole row's target; so do the title links of a list row or card
(`.dcard-title`, `.upd-dev-head a`, `.add-move-name a`, `.bk-namelink`): text colour, underline on hover.
A device name in the GPIO templates lists (`.gt-name`, `.gt-list`) is the accent link at weight 500. A new link rule for a place is a reason to
change the base rule, not a new look. `e2e/tests/links-one-style.spec.ts` reads the computed style of every
table-cell link of the Devices, Policy and Audit pages and expects exactly that one.

![Buttons, desktop, light](../design/styleguide/buttons-desktop-light.png)

Also: [desktop, dark](../design/styleguide/buttons-desktop-dark.png) · [phone, light](../design/styleguide/buttons-phone-light.png) · [phone, dark](../design/styleguide/buttons-phone-dark.png)

### Badges, status dots and avatars

Badges are 20 px tinted labels (`500 11.5px`, radius 5) for states, results and counters. A status is a dot with its word (Online / Offline / Unknown), never the colour alone. Tones: ok, warn, danger, neutral, accent (`.t-*` classes); an unknown tone renders neutral. The avatar shows the initials; its colour follows the username, so a user keeps one colour everywhere. A setting that applies only after the container restarts carries one "Needs restart" badge in its label row, never in a card header (#1114): neutral while nothing waits, warning while its stored value waits for the restart.

A badge never leaves its cell: in a list, the badges of a row stack in their own cell, and the badge column is
at least as wide as the longest badge (the users list: 140 px, every row a subgrid of one column set).
On a phone a row with more than one badge (a role and Deactivated or Password change due) puts its badges side by
side on a line under the name instead; the name never gives way to a badge.
On a phone the Users list's second line (source and last sign-in, `.urow-meta`) uses `--fs-small` (13 px), so both
fit on one line in the 334 px row (#1271).

A badge is `ui.Badge(tone, label)`. One that needs more is `ui.BadgeOf(BadgeData{Tone, Label, Class, Title, Href, Large, ID, Attrs})`:
`Class` adds the page's own class after the tone's (it renders `bdg t-<tone>` first, so a page selector keeps
working), `Title` is the hint on hover, `Href` makes it a link, `Large` is the larger size beside a page title
(`bdg-lg`) `ID` is the id of a badge that is updated live and `Attrs` the attributes a script needs (`data-push-this`, `hidden`; same rules as a button's). The classes come in a fixed order, so a swapped
fragment is the same string every time. A key/value row can carry one badge about its value (`ui.KVRow.Badge`, drawn through `ui.BadgeOf` after the value and before the row's action, inside the same cell, so it never leaves the value it flags): the Identity card's MQTT host row says "Differs from broker host" in the neutral tone when the host is not the broker host configured in TasmoFleet (#1330; the aliases heard on the broker do not count, nothing is flagged while MQTT is off, nor where the device's location names its own broker, #1342). Known limit: every device is flagged whenever the MQTT_URL host shares no address with the host the devices use (loopback or co-located brokers, container or add-on service names, the devenv itself). A page never writes `class="bdg` itself: `internal/web/ui_markup_test.go`
fails on it, and its exemption blocks list what is still hand-written (they only shrink).

Badge labels are sentence case ("Update", "Failed"). A device's connection status is a badge with the dot
before the word, `ui.StatusBadge(StatusBadgeData{State, Tone, Label, Title})`, wherever it is shown (device
list and its phone cards, device header, dashboard attention list): one class set (`bdg dv-st t-<tone>`) and
`data-state` carrying the health state, which the list's script reads. The page builds it from the one state table
(`statusBadgeOf`), so the colour and the word cannot differ between pages; the header says "Updating" in the accent
tone while an operation holds the device. The bare `ui.StatusDot` marks a tone where no status word is needed
(stat tiles); an attention entry that is no connection state (weak signal, policy deviation, the broker's ACL)
keeps the dot.

A badge that stands for an outcome the user may want to tell apart without the colour carries a glyph before its
word: New `+`, Matched an existing device `⇄`, Not imported `–` in the import plan and its result (the counts say "new", "matched", "not imported"), `ui.BadgeMark(tone, mark, label)`. The glyph is
decoration (`aria-hidden`), the word is the label. A rejected row of an import is a warning, not a failure: it is the
input, and the rest of the plan goes on. A badge that needs a reason says it as text, not in a `title`: the Status
cell of the device list shows the short reason of every state but Online under its badge ("no message for over 11m",
"no answer", "login refused") and "MQTT down · HTTP only" in the badge itself; both come from the one entry of
`hints` (`internal/web/hints.go`) that also holds the tooltip. "Update 14.3.0" and "1 off policy" say which
update and what differs; the title repeats them as an extra.

Component: `ui.Badge(tone, label)`, `ui.BadgeMark(tone, mark, label)`, `ui.StatusBadge(StatusBadgeData)`, `ui.StatusDot(tone, label)`, `ui.Avatar(name, username)`.

![Badges, status dots and avatars, desktop, light](../design/styleguide/badges-desktop-light.png)

Also: [desktop, dark](../design/styleguide/badges-desktop-dark.png) · [phone, light](../design/styleguide/badges-phone-light.png) · [phone, dark](../design/styleguide/badges-phone-dark.png)

### Cards and key/value rows

A card is a surface with a hairline border and radius 10: padded (16 px, h2 `600 14px`, an optional line under it) or a list card (a header row with the title and a link, then rows separated by hairlines). Key/value rows are a 118 px label column (136 px below 45rem, so a label with its info icon fits on one line, #1271) and the value; addresses, MACs, versions, ids and commands are monospace. A device name, a date and a count are not values to compare character by character: they are the page font at weight 500, so the Identity card's Device name is `KVRow{IsName: true}` (class `ukv-name`), never `Mono`, and the dates of the activity lists (`.dev-act-at`, `.ud-act-when`, `.stab-boots .when`) and the Devices list's reachability (`.dv-reach`) are sans 500 (`TestDatesAndReachabilityAreSans`). The "TasmoFleet ID" row is an id and stays mono; so do the policy tables' "Have", "Expected" and "Actual" values and a command's name. `TagData.Mono` is for an address or an id, never a name.

Component: `ui.Card(title, sub)`, `ui.CardOf(CardData{Title, Sub, ID, Class, Rank, Tag, LabelledBy, Aria, Attrs})`, `ui.ListCard(title, linkLabel, linkHref)`, `ui.KV(rows)`. `CardOf` is `Card` for a page that needs more, and with none of those fields it is `Card` byte for byte. `Rank` is the phone stack place (`ui.StackRank`) and `Class` the page's own class; the classes come out as rank, `ucard`, class (`r2 ucard fw-sel`), so the page CSS and the class-string tests keep working. `Tag` is `section` (the default), `article`, `aside`, `form` or `div` (an element a live swap replaces keeps its element); any other value is `section`, never free text. `LabelledBy` is the id of the card's heading: with a `Title` the h2 carries it, without one the heading is in the children (an h2 with a link, a heading that changes with the state). `Aria` is an `aria-label` for a card with no visible heading. `Attrs` follows the button's rules (a form card's `method` and `action`, the stream attributes of a live card).

![Cards and key/value rows, desktop, light](../design/styleguide/cards-desktop-light.png)

Also: [desktop, dark](../design/styleguide/cards-desktop-dark.png) · [phone, light](../design/styleguide/cards-phone-light.png) · [phone, dark](../design/styleguide/cards-phone-dark.png)

### Form fields

Label above (`500 12.5px`, text-2), the control (34 px, radius 7, strong border), then the help line (`400 12px`, text-3) or, when the server rejected the value, the error (`400 12px`, danger-fg) instead of the help. A rejected input carries `aria-invalid` and `aria-describedby` pointing at its message; validation stays on the server. Mono fields for addresses and ports. Forms lay out in a grid of 260 px columns (`gap 14px 18px`); the style guide sample is at most 820 px wide, the add-user form 760 px.

Component: `ui.Field(FieldData{...})`, `ui.SelectField`, `ui.ErrorSummary(n)`.

A setting that the container configuration fixes (a locked setting) has no control and no dashed box: its label row carries the Environment badge, its value is plain text (`.sf-ro`; a secret says only that a value is set) and the help line says "Set outside the app." It never names the variable: the table of container settings on Advanced lists every variable, the locked ones too, secrets as stars. A fixed value that is no setting is plain text in the field's place (`.sf-ro`, mono for a name or address): the web user "admin" of Add by address and of the default device credentials, and the username of the first admin in setup; the one who can change it opens a fold ("Use other login") that holds a real input. A read-only input is never used for it: it looks editable and sends nothing. The dashed box (`.in.ro`) is used only for the operator's read-only Schedule card on the fleet backups page; the default device credentials card of System settings shows its fixed web user as text too (#1130). A lock only the partner holds (the issuer and the client secret lock together, while the other is not set) says what to do instead, in words that name no variable ("... must be set there too. Until then single sign-on is off."), and has no row in the table. A setting may carry a technical name after its label (`Term`, `.lbl-term`, mono, `--fs-meta`, `--color-text-3`), outside the `<label>`, for the word the provider's own page uses ("Issuer URL"). A field whose input may hold a secret by mistake (the MQTT CA certificate, a text kept as typed in a `textarea.mono`) never shows a refused value back, the field shows what is saved, and is kept out of the form draft (`data-no-draft`); the certificates it holds are listed under it (`.ca-certs`: name and "valid until" date), and as the value of its locked row.

`ui.ErrorSummary(n)` takes the number of inputs the server rejected, never a text: from 2 up it is the danger banner "Fix N fields." with "Nothing was saved yet.", below 2 it draws nothing, because one rejected input has its own message and the focus (the style guide sample shows two). A page counts the messages it shows at an input of any tab of its form, so the number cannot say more than the page shows; System settings marks every tab that holds one with a count badge, and the first refused input of the shown tab takes the focus (#1098).

A setting that has a stored value shows "Reset to default" after its label, in words on every field width (never a bare glyph), as a `--ctl-xs` high target, 28 px with a pointer and 44 px on a phone (a checkbox in a label: `clear.KEY`). Ticked, the control reads "Undo" (named "Undo reset to default" for a screen reader) and the field already shows the default; a second click brings the old value back. The control keeps the width of "Reset to default" in both states, so the row does not move when it is ticked. On a narrow field that shares its row with another one, a label row that cannot hold label, info button and the words wraps, and the control sits on its own line under a one-line label (the rule hangs on the control being there, never on its state). Typing in the field unticks it. The info button (ⓘ) after a label is drawn 16 px with a 28 px hit box (`--ctl-xs`, 44 px on phones); the label row keeps 8 px between the button and what follows it, so its box ends before the next control.

![Form fields, desktop, light](../design/styleguide/forms-desktop-light.png)

Also: [desktop, dark](../design/styleguide/forms-desktop-dark.png) · [phone, light](../design/styleguide/forms-phone-light.png) · [phone, dark](../design/styleguide/forms-phone-dark.png)

### Choices and switches

The knob is `--color-knob` (`#fff` in light, `#0b1015` in dark): 3:1 or more on the accent, the off and the warn track in both themes (WCAG 1.4.11, #1267, [design-references.md](design-references.md), rows 47 and 49); the setting switch is a `--ctl-xs` target (28 px high, 44 px on phones; row 60).

Radio cards (auth method) are `label > input[type=radio]` with a title and a line; the checked card takes the accent tint. The radio cards of the update flow (the release choice, drawn by `ui.RadioCards`, the preview's When card and its build choice) draw the unselected border with `--color-control-border` (`.upd-rel .rcard`, `.upd-when .rcard`, `.upd-prow-build .rcard`, #1135: 3:1 against the card, both themes); the other `.rcard` keep the hairline colour, see deviation 13. Segmented controls (Advisory / Required, Operator / Admin, Side by side / Unified) are radio inputs in one frame, so they work without JavaScript; the theme switch in the shell is the same look. Checkboxes are 18 px in the accent colour (15 px in a table, drawn inside their target). The select checkbox of a table (a row's and the header's select-all) sits in a `label.hit`, the 28 x 28 px target (`--ctl-xs`, 44 px on phones; the label is removed with the box when the header has none); the device list's 43 px select column holds it. There are two switches and no third (#1096). A setting switch is a checkbox with `role=switch` (38 x 22, knob `--shadow-knob`; its target is 38 x 28 with a pointer, `--ctl-xs`, and reaches 44 x 44 on a phone): `ui.Toggle(ToggleData{Name, Value, ID, Label, Text, On, Disabled, Attrs})` draws the setting's card with a `Label`, and the switch alone without one, for a setting whose label is drawn elsewhere (System settings and the broker's TLS, named by their `<label for>`; the rule editor's Enabled). It posts `Value` ("true" unless a page names another) when on and nothing when off. The power switch of a row, a card, the header and a relay is `ui.PowerSwitch(PowerSwitchData{Label or LabelledBy, On, Disabled, Submit, Class, Attrs})`, 34 x 20 inside a 48 x 44 px target (44 px wide where a row has several relays), disabled while the device is offline. Every switch has one off state, the `--color-control-border` fill, and the accent when on (a setting that warns takes `--color-warn-fg`: `--color-warn` is 2.19:1 on a light card). `Attrs` of both are `hx-*`, `data-*`, `aria-describedby` and the like; `role`, `aria-checked`, `checked` and the keys the component writes are its own. A row's power switch is `role="switch"` with `aria-checked` (the state is never in its name) and is named by its row through `aria-labelledby`: the device name in the Name cell (`dvn-<id>`) and the page's hidden `relay N` text (`rly-N`), so the live fragment the stream sends needs no device name and carries no id of its own (#1074).

The weekday picker of a schedule (Snapshots and Device backups, `sysDayChips`, #1119) is a group of seven `ui.Chip`
checkboxes in a grid of seven equal columns (`.cks.chips.days`), so the row never wraps (it used to leave "Sun" alone on a
second line and split 5 + 2 on a phone). A chip shows two letters (Mo Tu We Th Fr Sa Su) and the input is named by its
whole day through `ChipData.AriaLabel` ("Monday"; `Long` stays empty so a screen reader does not hear "Mo Monday";
`Attrs` cannot carry an `aria-label`, `pageAttrs` drops it). It stays plain checkboxes with no script: none ticked is
off or manual only. A ticked day is the accent tint with the accent border, the one selected look of every chip: the
issue's "accent fill" is read as that tint, because a solid accent fill would be the inverted look the Selected rule
forbids. The cells are the column width (about 40 px of a 310 px card on a phone) by 44 px high: the width is below
the 44 px HIG target, the height and WCAG 2.5.8 (24 px) are met, like the setting switch above.

Component: `ui.RadioCards`, `ui.Segmented`, `ui.Check`, `ui.Toggle`, `ui.PowerSwitch`.

![Choices and switches, desktop, light](../design/styleguide/controls-desktop-light.png)

Also: [desktop, dark](../design/styleguide/controls-desktop-dark.png) · [phone, light](../design/styleguide/controls-phone-light.png) · [phone, dark](../design/styleguide/controls-phone-dark.png)

### Stat tiles and fleet health

A tile is a link to the filtered list: dot and label (`500 12.5px`), the value (`--fs-stat`, tabular figures) and a hint. Tiles sit in a grid of 150 px columns; on a phone they are compact (two columns, the label and the value on one line, the hint under them) so that "Needs attention" starts above 640 px at 375 (`dashboard-attention.spec.ts`). A tile and the list's chip for the same fact have the same name: Online, Offline, Unknown, Update available, Differs from policy (hint "3 devices differ from 2 rules; 6 not checked yet", and "Not checked yet" while nothing is read); the words are constants in `fleetsummary.go`. The Offline tile keeps its number and its link; while an offline device is development or lab, its hint splits the number as "3 production · 2 development or lab", otherwise it reads "not reachable". The health bar shows online, offline and unknown as three segments, filled with the tone's text colour (`--t-fg`, 6.1 to 10.5:1 on the track in both themes) and divided by a 2 px line in the track's colour on each boundary (`.bar-gap`, kept at 2 px by `vector-effect: non-scaling-stroke`; `ui.barGaps`); their widths come from the server as SVG attributes (no inline style under the CSP). `TestAAContrastOfStatePairs` holds the ratios. Text meets WCAG AA in both themes (4.5:1; 3:1 only for text of 24 px or more, or 18.66 px bold and more): a number in a tone is coloured with the tone's `-fg` token, never with its fill (`--t`, `--color-*`), which is for dots, bars and backgrounds. The info tile values (`.itile-v`, numbers and words) follow this; `shell-css.spec.ts` guards it.

Location tiles (#1343) are stat tiles whose value is a word: OK, Warning, Critical or Unknown in the text colour, the dot carries
the tone, "–" where no production device is. They stand under the health bar in their own section "Locations"
(`.dash-locs`, `.loc-grid`): columns of at least 230 px, one column on a phone and compact there like the tiles above, the value in `--fs-title-sm`, the counters as the
hint. A long name wraps. A tile that counts a warning links to `?chip=raised`; its chip "Critical or warning" is in the list only while
that filter is on (#1768).

An info tile (device overview, rule page) is `ui.InfoTile(InfoTileData{Key, Label, Value, Tone, Word, Mask, Bar,
BarTone, Hint, ...})`. It is not a link: label, value, hint and optionally a bar, a note beside the label ("Last
reported") or a small button (its children). It describes one device or one rule, where a stat tile counts the
fleet. A number uses `--fs-stat`; a word ("Ethernet", "MQTT · HTTP", "Login refused") is set with `Word` and uses
`600 18px` (`--fs-word`); the page says which it is, the component never guesses from the text. On the device overview the tiles are one compact row (#1305: `.devlive .itile`, a value of `--fs-word` whatever it is, from 45rem the label and the value on one line with the hint under them, two stacked columns on a phone) and a value carries a tone only when it needs attention: a healthy signal bar is neutral grey, a working Reachability and a compliant Policy have no tone, while a weak signal, a missing channel and a deviating rule keep amber or red. The rule page and the style guide keep the full tile. Values in a tone use
the tone's `-fg` token; a value without a tone keeps the text colour. `Key` is `data-tile`, which the live refresh
and the tests find a tile by; the row of tiles is a layout `div.itiles` (the live region `#devlive`, the rule page's
`#rule-tiles`). On a phone the row has two columns and a lone last tile takes the whole row; "MQTT · HTTP" must
still fit half a tile at 320 px.

The Policy header is no tile row (#1086). Rules and Deviating devices show one summary block under the title (`.pol-sum`, no
frame): the fleet counts as one sentence ("52 of 60 compliant · 3 deviating · 6 not judged", `policy.FleetTally`, the numbers
in their tone's `-fg` text colour) and the live check (state, when it ran, Run now, Pause or Resume, Retry now), the state text
sharing a phone row with the buttons so the rule list starts above 400 px at 375. While an on-demand check runs, the state
reads "Checking · started by adam at 02:28 PM · 3 of 24 devices" in the accent tone and Cancel is the only button (#1715). After a failed live check the counts are left
out and the state says why. A paused check is in the warn tone with its word, never grey (grey reads as "fine"), and the deviating
count then says "(values from 02:28 PM)", the time of the newest live reading, so a stale number is marked where it stands. History shows no rule counts at all: "Not judged" is the word of the rules. The GPIO templates are no Policy tab since #1457 (see Navigation: they are a Devices tab, with their own header and no rule counts; their page says "Can’t be compared"), and Import / export (#1088) is a tab of the same shell with no summary and no Deviating badge (it judges no device); its Export and Import cards are full width, and the replace note of the import is a warn banner above the button. The Rules count lives in the tab badge. `shell-css.spec.ts` guards the text contrast of
the summary in both themes and `policy-overview.spec.ts` the phone height.

Component: `ui.StatTile(StatTileData{...})`, `ui.InfoTile(InfoTileData{...})`, `ui.HealthBar(ok, off, unk)`; `ui.ComplianceBar(match, deviate, unknown)` draws a policy rule's compliance the same way.

![Stat tiles and fleet health, desktop, light](../design/styleguide/tiles-desktop-light.png)

Also: [desktop, dark](../design/styleguide/tiles-desktop-dark.png) · [phone, light](../design/styleguide/tiles-phone-light.png) · [phone, dark](../design/styleguide/tiles-phone-dark.png)

### Attention list and transactions

"Needs attention" has the number of its entries in the heading ("Needs attention (15)": the proposals, every device of every group and the broker item, each once; no number while there is nothing) and one line on what it holds. It lists the proposals first (new devices, then address changes), with two inline actions each (POST forms with the CSRF token), in a group of their own under the title "Waiting for a decision" (`AttentionData.PropsTitle`, the Discovered card's name for the same set), then one group per reason, worst first (Offline, Unknown, Auth failed, Stale, Boot loop, Weak Wi-Fi, Differs from policy), each with a small heading (`ui.AttGroup`): every row of the card is under a title. A device is in one group, for its worst reason, and an address change is worse than any of them: a device with a pending address change is listed as that proposal only (also when the card cuts the proposal), not again in its health or policy group, and the heading counts it once. Operators get no proposals, so for them such a device stays in its group. A group shows at most five devices; under a cut group `ui.AttMore` says "Show all N", a link to the device list filtered by the reason (`health=offline`, `unknown`, `auth_failed`, `stale`, `chip=noncompliant`) where N is what that list holds, counted by the list's own matcher, or "N more" as plain text where the list has no such filter (boot loop, weak Wi-Fi). The proposal block shows at most five and "Show all N: Waiting for a decision" leads to the Discovered card. The broker ACL notice is a group of its own right after Offline and is not capped. A device row ends in its status badge when its connection is the reason, any other entry starts with the dot of its tone. The job card is for a job that is still at work (#1199): it shows id, title, state badge on the right, the progress (done, failed, running; each state has its own shape, see Steps and progress), a summary and when it started ("started Today 17:20", a `<time>` day stamp; the word is outside the element). A finished job (completed, failed, cancelled, mixed, not started) is a compact row: id, title, result badge on the right and the time it ran. The dashboard lists four entries: every active job as a card first, then the finished ones as rows; the state decides, never the position, and the dashboard switches on its own re-fetch when a job ends. A row's progress is a mini bar with the percentage.

Component: `ui.AttentionList(ui.AttentionData{Note, PropsTitle, Props, PropsMore, Groups, CSRF})`, `ui.TxnCard`, `ui.TxnRow`, `ui.SegBar`, `ui.MiniBar`.

![Attention list and transactions, desktop, light](../design/styleguide/lists-desktop-light.png)

Also: [desktop, dark](../design/styleguide/lists-desktop-dark.png) · [phone, light](../design/styleguide/lists-phone-light.png) · [phone, dark](../design/styleguide/lists-phone-dark.png)

### Page header, crumbs and tabs

The page header is the h1 (`600 22px/1.3`), a subtitle line and the page's buttons on the right. The crumbs sit above it (`/` separators). One rule builds every trail (#1000): `ui.ShellData.Trail` puts the area (the lit top-bar group) and the lit sub-navigation tab in front, both read from the model that draws the tabs, and the page adds only its own steps (`Crumbs` is the end of the trail, never a full one). So the trail and the lit tab agree by construction, and a handler never types an area or tab label. The rules: (1) a page under a tab names that tab (`Devices / List / Bulk action`); (2) a device is reached from several tabs, so it hangs directly under the area and lights no tab (`Devices / kitchen / Edit`; nav key `device`), while a job lives on the Activity tab (`Updates / Activity / TX-0012`); (3) one name per place: System pages start with `System`, a device is named by its name, never "Device"; a page below a Settings tab names that tab (`System / Settings / Advanced / Reset`, label from `sysLayout`); (4) the trail shows where the page lives, not where the person came from (the way back is Cancel's job); (5) a trail is drawn only from three steps on (#1106): "Devices / List" above the h1 "Devices" only repeats the top bar, the lit tab and the title, so the dashboard, the lists and every page one step below a tab draw no crumbs. The one exception is a device's page (`Devices / kitchen`): its Devices crumb carries `data-keep-query` and leads back to the list as the person left it (#127), which the top-bar Devices does not. A page that is no menu entry lights the entry it is reached from: Add devices lights List (`Devices / List / Add devices`), the style guide lights About. A crumb is a link only when the person may open it (every entry of their menu is), and System has no page of its own. `TestEveryTrailAgreesWithTheLitTab` holds the rules over the pages. A group with one page (the dashboard; Updates with only Firmware) has no tab row: its top-bar button is the page's link, and the drawer shows it as one link under no heading. Tabs are links with an underline (`inset 0 -2px 0` accent) and an optional count; a tab that cannot be used now is disabled with the reason as its title. On a phone the tab row scrolls sideways, and so does every filter chip row that does not wrap. A strip that scrolls shows that there is more (#1079): `tabs.js` sets `data-more-start` / `data-more-end` on the strip while there is more on that side (updated on scroll, on resize and when a swap brings a strip in), `app.css` fades that edge with a colour mask (`mask-image`, 32 px) and the selected tab or chip is scrolled to the middle on load. A strip that fits or wraps carries neither attribute and no fade; without JavaScript there is no fade. The phone's top bar names the area, the lit top-bar group (`ui.AreaLabel`: Dashboard, Devices, Updates, System), and never the page's own title: the bar is one line that cannot break at a word, so the page's name (a device's name, "Users" above the h1 "Users") is the h1 below and the bar does not repeat it. The setup steps keep their numbers on a phone and show only the current step's label, under the row; and the device header shows Restart and Back up there, with Edit, Replace device, a rule and Delete in one "⋯" menu (`hx-preserve`, so the live refresh does not close it); a wide screen shows the four buttons as before.

Component: `ui.PageHeader(title, sub)`, `ui.Crumbs(trail, base)`, `ui.Tabs(label, tabs)`.

![Page header, crumbs and tabs, desktop, light](../design/styleguide/tabs-desktop-light.png)

Also: [desktop, dark](../design/styleguide/tabs-desktop-dark.png) · [phone, light](../design/styleguide/tabs-phone-light.png) · [phone, dark](../design/styleguide/tabs-phone-dark.png)

### Menus

A row menu is a `<details>` with the ⋯ button and a 250 px panel (radius 10, `--shadow-lg`); items are links or buttons (`400 13px`), destructive ones in danger-fg after a rule, disabled ones in text-3 with the reason on a second line (a `<button type="button" aria-disabled="true">` that carries the reason in its own text and no action, so Tab still reaches it). It is a plain disclosure, not an ARIA menu: no `role="menu"` or `role="menuitem"` (they promise arrow keys and roving focus that `menu.js` does not have; a source test fails when a template claims them), and the trigger is named by its row, `Actions for <name>` (#1074). `menu.js` keeps one menu open, closes on Escape and on a click elsewhere; `up` opens above the button (the server marks the last rows, the script decides by the viewport). In a table frame (`.tablescroll`) `tables.js` places the open panel with `position: fixed` at its button; the frame does not clip it, but what lies outside the frame (the filter bar, the Columns button) is drawn over it, so where the frame holds the panel on one side of the button only, that side wins even when the window has more room on the other, and the page scrolls to the rest (#1335). The style guide shows menus open in the flow with `data-static`, which every script leaves alone.

A destructive action of a row is an entry of its row menu, in danger-fg, not a red link beside the row's own text: a cached firmware file has one, its Delete (#1093); the action of the whole list ("Delete 6 unused") is a default button at the end of the list.

Row menu on a list row whose items post or open a dialog (the Backups tab, #1124): `<details class="rowmenu umenu">` with `ui.MenuButton` as its summary and an own `.rowmenu-body.menu-panel` (the pattern of the device list's `deviceMenu`), because `ui.RowMenu`'s `MenuItem` carries only a link. A submit item uses the `form` attribute to post a form outside the row (a form cannot nest), a dialog item is a link with `data-dialog` and its `data-dlg-*` attributes. The non-destructive item comes first, the destructive item (`danger`, ending in an ellipsis because it asks) comes after a rule. The summary's aria-label names the row ("Actions for the backup of 18 Oct 2026, 11:00"). A state the menu changes is shown as a badge on the row (Kept), and the item names the action ("Keep forever", "Stop keeping forever"), not the state. The list frame's `overflow: hidden` is lifted while a menu is open (`.bk-list:has(details.rowmenu[open])`), as for the table scroller.

Drag handle of an ordered list (the rule table, #1138): the handle is the only drag source, never the row. It is a `ui.HandleMenu(label, up)`, a `<summary class="btn btn-ghost btn-icon btn-sm icon drag-handle" draggable="true">` with the glyph ⋮⋮, named after its row (`aria-label="Move <name>"`, not `aria-hidden`), 32 px wide (the 24 px minimum of WCAG 2.5.8), inside a `<details class="rowmenu umenu handle-menu">` whose panel (the component's children, forms that post) holds Move up / Move down: the same forms as the row menu, so the order changes by keyboard and by touch too (the first row has no Move up, the last no Move down; a list of one has no handle). The row is not `draggable`, so its links and text keep their native press, and `user-select: none` is set on the row only while it is dragged (`is-drag`). `touch-action: none` sits on the handle only. The entries keep the short visible text Move up / Move down; their accessible name starts with the visible text and names the row (`Move up: <name>`, WCAG 2.5.3 Label in Name), because every row carries them. Below 45rem the handle is not drawn (no drag on a phone; the row menu has the moves) and the hint under the list drops its "or drag the handle" half.

The phone's two header buttons open two different things (#1077). The burger opens the navigation drawer: the brand,
the pages and a foot with Account, What's new, the theme and Sign out; the list scrolls and the foot does not
(in the dialog the nav is the scroller, `dialog.drawer .dr > nav`, so the foot is never laid over a link that keyboard focus
scrolled to; on a screen too short for the list's floor of three rows the whole drawer scrolls), and the drawer's head carries a close
button (a 44 px icon button, "Close navigation"; `/nav`, the same list as a page, has none: outside a dialog it
has nothing to close and could not act without JavaScript). The avatar, named Account, opens the account sheet
(`ui.AccountSheet`, `dialog.sheet` under the header): the content of the desktop user menu, one component
(`accountMenu`) in both places, so they cannot say different things. The account entry has one name, Account, in the user
menu, the sheet and the drawer; the page it opens says what it holds. The line under the name is the role (Admin,
Operator) and nothing about how the person signed in. An ingress principal (Home Assistant) has no Sign out: its place, in the menu,
the sheet and the drawer foot, holds the plain line "Signed in through Home Assistant" (`ShellData.Ingress`; `.um-via`, `.dr-via`:
small text-2 text, no action), because Home Assistant owns the session and a button that ends nothing would only invite a click. The first thing in the body is the skip link, "Skip to content"
(`.skip`): out of sight until it has focus, then fixed over the header; it leads to `<main id="main" tabindex="-1">`,
which takes the focus without a ring and is no Tab stop of its own (WCAG 2.4.1).

Component: `ui.RowMenu(label, items, up)`, the shell's user menu, drawer and account sheet. `ui.MenuButton(label, title)` is the ⋯ button alone (the `<summary>`), for a menu whose items are not a plain list of links (the device list's, whose entries post).

![Menus, desktop, light](../design/styleguide/menus-desktop-light.png)

Also: [desktop, dark](../design/styleguide/menus-desktop-dark.png) · [phone, light](../design/styleguide/menus-phone-light.png) · [phone, dark](../design/styleguide/menus-phone-dark.png)

### Dialogs

A confirmation dialog has the title (`600 16px`), the consequence, optionally the list of what changes or a command input, Cancel and the verb (danger-solid for destructive actions, primary otherwise); it posts with the CSRF token. `dialog.js` opens it from any `[data-dialog]` and closes the menu it was opened from. A dialog whose verb is danger-solid opens with the focus on its Cancel (the first `[data-close]`), so Enter on a dialog that just opened never runs the action. A shared dialog (`dlg-row`, `dlg-txn`, the rules' delete dialog) is filled from the `data-dlg-*` attributes of its opener: title, text, action, verb, `data-dlg-dismiss` and `data-dlg-field-<name>` (the hidden input `data-fill-field="<name>"`, emptied by an opener without it); `data-dlg-opt-<name>` shows the option marked `data-fill-opt="<name>"` (a checkbox with its label) and enables its input, an opener without it hides the option and disables the input, so a hidden option never posts (the device list's Delete offers "Also delete its backups" to Delete only); an input marked `data-dlg-reset` is unticked on every open of its dialog, whichever opener, so a tick never survives a close (#1123); `data-dlg-danger` makes the verb danger-solid and its absence primary, on every open. The dialog and the page of an action ask one question: both take their words from one builder (`confirmwords.go`), and the page draws no card heading that repeats its title (`ConfirmData.Heading` only when it differs from `Title`); without JavaScript the trigger's link goes to the confirmation page (`ui.ConfirmPage`, the same look). The step-up dialog ("Confirm it's you") offers the identity provider's re-authentication and, for local accounts, the password. It explains itself in one sentence that names what is asked, never a gerund glued into a template: for a change of a setting "To change <b>Client ID</b> (Sign-in tab) TasmoFleet asks for your password once." (the first protected setting of the save in page order, `StepUpData.Field` and `Tab`); for an action that changes no setting a whole action, "To download a snapshot of the database, TasmoFleet asks for your password once." (`StepUpData.What`, a verb phrase); with the identity provider "asks you to sign in with <name> once."; always followed by "You will not be asked again for 5 minutes."

Component: `ui.Dialog(DialogData{...})`, `ui.StepUp(StepUpData{...})`, `ui.ConfirmPage(ConfirmData{...})`.

![Dialogs, desktop, light](../design/styleguide/dialogs-desktop-light.png)

Also: [desktop, dark](../design/styleguide/dialogs-desktop-dark.png) · [phone, light](../design/styleguide/dialogs-phone-light.png) · [phone, dark](../design/styleguide/dialogs-phone-dark.png)

### Empty, no match and loading

An empty list shows an icon tile, a heading, one line and up to three buttons in a dashed frame; one primary at most, and none where the viewer may not act (the dashboard of an empty fleet has one, Add devices, for an admin and "An admin adds them." for an operator, and no button in its header). Where the first run has an order, the line is a numbered list of plain sentences instead (the empty Devices page: connect the broker, add the devices, back them up, with Add devices as the primary button and MQTT settings beside it); an operator keeps the one line. A filter without results says so and offers Clear filters. The skeleton is only for lazily loaded fragments (design plan D12); server-rendered pages never show it. Its shimmer stops under reduced motion.

Component: `ui.Empty(title, text)`, `ui.EmptySteps(title, steps)`, `ui.NoMatch(text, clearHref)`, `ui.Skeleton(label, rows)`.

![Empty, no match and loading, desktop, light](../design/styleguide/states-desktop-light.png)

Also: [desktop, dark](../design/styleguide/states-desktop-dark.png) · [phone, light](../design/styleguide/states-phone-light.png) · [phone, dark](../design/styleguide/states-phone-dark.png)

### Error page

The status code (mono), a title (`600 26px`), what happened, the path that failed and two ways on, in a card centred on the page (560 px at most, the sign-in card's surface and radius). Used for 404, 403 and a feature that is switched off. The browser tab's `<title>` is the title, so the tab and the heading say one thing.

- **The place stays.** An error page lights the group its address belongs to and ends the trail in "Not found" or "Not allowed" (`navOfPath`; `TestDeniedPageLightsTheAdminPagesGroup` compares it with the admin pages). An operator's menu has no admin-only entry (#1106), so their refusal of an admin page below Devices lights Devices (`Devices / List / Not allowed`), and one of a System page lights nothing (System holds only admin pages) and leads back to the dashboard.
- **Two ways on** (one exception below). The way back first and primary, the dashboard second: "Back to Policy" (the entry the page lights, when the person may open it and it is more than the group's first page) or "Back to Devices" / "Back to System" (the group button's own target, its first page this role may open; `ShellData.WayBack`), then "Go to dashboard". A page outside every group leads to the dashboard and the devices. A button never leads to the page that refused.
- **The path line** shows the address that failed, in mono. A switched-off feature shows an admin the setting that turns it on instead (`FIRMWARE_BASE_URL`), with "Open the firmware settings" as the one button: it opens the card that holds the setting (System, Advanced, Firmware source), and a way back to the dashboard would only repeat the menu (#1326). The dashboard offers New update only where the update page works, so this page is the fallback for a bookmark.
- **Words by role.** 403 for an operator: "Only admins can do this" and "You are signed in as olivia with the operator role. Ask an admin if you need this." A switched-off feature for an operator: "This feature is switched off. An admin can turn it on." (no setting name: the operator cannot change it). 404: "This page doesn’t exist" with "Check the address, or go back to the dashboard." (typographic apostrophe, no guess at a cause).
- **A device's page keeps the device.** A refused page below `/devices/{id}/` (a GET the person reads, the device exists) is drawn inside the device's header with its tabs: the device's name is the page's one h1, the refusal is the card's h2 (`ui.ErrorCard`) and the `<title>`, and the trail reads Devices / name / Not allowed. This is the one page whose `<title>` is not its h1. A refused POST or htmx request draws no header.
- **No role, no shell.** A person who signed in but holds no role has no page to go to, so they get the standalone card of the sign-in family (below): "Access denied", "You can sign in, but your account has no access to TasmoFleet yet. Ask an admin to give you a role.", and Sign out as its one button. Nothing about devices is read for them.

Component: `ui.ErrorPage(code, title, body, path, primary, secondary)`; `ui.ErrorCard` is the same card with an h2 for a page that has its own h1.

![Error page, desktop, light](../design/styleguide/errors-desktop-light.png)

Also: [desktop, dark](../design/styleguide/errors-desktop-dark.png) · [phone, light](../design/styleguide/errors-phone-light.png) · [phone, dark](../design/styleguide/errors-phone-dark.png)

### Sign-in card

Sign-in, setup and password pages: the brand above, a 420 px card (radius 12, padding 24) with the h1 (`600 20px`), banners, fields and the button, and the footer "TasmoFleet x.y.z · host" in mono (design plan D15).

The same card carries the short messages that come before any role is known, so they draw no navigation: a failed or refused single sign-on (`messagePage`), the answer to a person who signed in without a role (Sign out is its one button, a primary `ui.Button` in its own form) and the stale form (`stalePage`, #1084: "This page is out of date", a form whose sign-in changed since it was opened). Their ways on are one `ui.ButtonRow` of `ui.Button`s at the default size, the way back first and primary: Back to sign-in, then "Sign out of <provider>" (the provider's end-session link, only when it has one) on the refused sign-on; Reload (the page the form was on) and Dashboard on the stale form. The tall size is `Btn{Tall: true}` (see Buttons); the sign-in card makes it full width (`.auth-card .btn-tall`).

Component: `ui.AuthCard(base, version, host)`.

![Sign-in card, desktop, light](../design/styleguide/auth-desktop-light.png)

Also: [desktop, dark](../design/styleguide/auth-desktop-dark.png) · [phone, light](../design/styleguide/auth-phone-light.png) · [phone, dark](../design/styleguide/auth-phone-dark.png)

### Console

The console is a terminal panel in `--color-term-*` in both themes, with its own focus ring in `--color-term-cmd` (about 9:1; the page's accent ring is 3.04:1 on the light theme's panel). The header holds the live dot, the connection and Clear. Under it, in `--color-term-dim`, the line "Send a command straight to the device." (the prompt's `aria-describedby`). The lines sit in a `role="log"` with `aria-live="polite"`, each with its time; commands are in `term-cmd`, refusals in `term-err`. A reply of several lines (a device's JSON, indented) is a native `details`, open, with its first line as the summary; no script. A reply that holds only relay states is followed by "Relay N is now on/off". The quick commands sit inside the panel, above the prompt, each with a short description in `term-dim` ("Status 5 · network", "Status 11 · state", "TelePeriod 300 · report every 5 min", "Power TOGGLE · switch the relay"); they are submit buttons that send their command (no JavaScript). The placeholder and the quick commands never offer `Status 0` (design plan D9). Restart 1 is a link to its confirmation. Clear history is a bordered small button. Chips and small buttons are 28 px with a pointer and `--ctl-sm` (44 px) on phones. The summary of a folded reply is a 44 px target on a phone and a line of text with a pointer (#1391). The panel is as tall as its lines, at least 320 px, and the lines never scroll inside it (#1121).

Component: `ui.Console(ConsoleData{...})`.

![Console, desktop, light](../design/styleguide/console-desktop-light.png)

Also: [desktop, dark](../design/styleguide/console-desktop-dark.png) · [phone, light](../design/styleguide/console-phone-light.png) · [phone, dark](../design/styleguide/console-phone-dark.png)

### Backup comparison

Side by side (setting, older, newer; changed rows tinted warn) or unified (− and + lines in the danger and ok tints). The layout and "show all" are query parameters, so the comparison works without JavaScript.

Component: `ui.Diff(DiffData{...})`.

![Backup comparison, desktop, light](../design/styleguide/diff-desktop-light.png)

Also: [desktop, dark](../design/styleguide/diff-desktop-dark.png) · [phone, light](../design/styleguide/diff-phone-light.png) · [phone, dark](../design/styleguide/diff-phone-dark.png)

### Release notes

Headings, paragraphs, lists, code blocks and the breaking-change box in the warn tone. Release notes are text only: nothing from the feed becomes markup (the firmware/notes.go contract).

Component: `ui.Notes(blocks)`.

Release notes have one name and one place (#1136): the release page, where the whole notes are. The Firmware page shows
an excerpt in the selected release's card and links to the page as "Release notes" (in the line "Released 6 Oct 2026 ·
Release notes · Changes since 15.0.0"); there is no notes dialog. The link to the release on GitHub is always "View on
GitHub". The release page has one Update button, in its header. The releases on the Firmware page are rows of version,
date and "N devices on this version" (the count of devices running it, not of updates in progress); the older ones are
the same row in a compact variant, never tags. In "Changes since" a row's chip (Breaking, Added, Fixed) stands in front
of its text in full, so every row starts at one x.

![Release notes, desktop, light](../design/styleguide/notes-desktop-light.png)

Also: [desktop, dark](../design/styleguide/notes-desktop-dark.png) · [phone, light](../design/styleguide/notes-phone-light.png) · [phone, dark](../design/styleguide/notes-phone-dark.png)

### Data tables

A sort link in a header is at least 24 x 24 px (`min-width`, `min-height`; WCAG 2.5.8, #1272, [design-references.md](design-references.md), row 10), and the device list's name link wraps in full, with no line clamp, so the text-spacing override of WCAG 1.4.12 loses none of it (row 25, #1273). Pinned columns keep a focused cell clear (row 58, #1275, the `focusin` handler in `tables.js`).

A table sits in a card frame edge to edge (no inner padding), with a hairline under the header and between
rows. Header cells are `500 12px` text-2, sentence case, on a `--color-surface-2` band 38 px tall: the prototype's
header and the one style of every table (the base `thead th` rule; no page paints another). A sortable header
carries the sort icon (3:1 against the header) and `aria-sort`. Rows are at least 44 px tall, cells `400 13px` (`--fs-ui`),
values that are addresses, MACs, versions, ids and commands in mono (a device name is not: it is a link in the page font); an empty cell reads "-". At most two row actions, more go
into the row menu (⋯). Pinned columns, column widths and the Columns chooser come from `tableprefs.go`. Below
45rem a table either scrolls sideways (`.dense` tables with few columns) or turns into phone cards, one block
per row with label before value. A table without rows shows `ui.Empty` instead of a header.

The Columns chooser (#1133) has two parts, because the common job and the rare one differ. It opens on a plain list:
one checkbox per column in the user's order, the columns fixed to an edge (Name, Actions) ticked and disabled with
their "Pinned left · always" note, and "Reset to default" at the foot. Pinning, the arrows and dragging by the grip
sit in a closed fold of the menu, "Customize order" (`details.colorder`), with the help for them ("Drag ⋮⋮ or use ↑ ↓
to reorder …") and the note on pinned columns. A column has one checkbox, in the list; the fold's rows have none. The
fold belongs to the menu: closing the menu (Escape, a click elsewhere) closes it, a page load starts with it closed, and
only the reload that a pin, a move or a row drag asks for opens menu and fold again, so a second pin is one click away.
A list swap keeps an open fold open (`tables.js`). A list swap also keeps the keyboard focus (#1568, WCAG 2.4.3): the control that has it when a swap begins is put back when the new content is in, found by its table, row (`data-id`), column id and place in the cell (a phone card by its `data-id` and place), not by an id; the neighbour in the same column (else the box) takes it when the control is gone, and a focus outside the swapped box is never taken. The control is noted already when a request is sent (`htmx:beforeSend`), because a control that is disabled for its request (the power switch, `hx-disabled-elt`) loses the focus to the page a frame later (its place in the cell counts it while it is disabled, so the focus comes back to that relay's switch, not the first of the cell); a swap that begins with the focus on the page keeps that note, so a click on empty page space during a request is undone by the swap of its answer (the note lives one request long, and a focus on any other element drops it). A control that was on screen when the swap began, clear of the bars (the root's `scroll-padding`, read, not repeated; a control noted at its request is measured again then, while it is still in the page, since the person may have scrolled on), is focused so that the browser scrolls it into view if the new content moved it, as a Tab would; one that was off screen gets the focus with `preventScroll`, so a mouse user's own scroll stays. A `[data-live-region]` is no scroll anchor while it swaps (`overflow-anchor: none` on `.htmx-swapping`): the browser's scroll anchoring otherwise moved a phone's page by hundreds of pixels at the reload and left the focused control off screen. The saved layout (`table.KEY`) and the `data-colid`, `data-colrow`,
`data-pin` and `data-move` hooks are what they were.

A column is as wide as its content needs, and a saved layout keeps the widths a person set (#906, #912). The default
Address column fits a 15-character address (or a 5-digit port) with its link icon, so the icon is never cut. A saved
width is the person's choice with one exception: a column too narrow for its own content while others have room is not
what they chose. The fit step (`tables.js`, `donateRoom`) then moves the room: a column that scrolls with the table and
whose cells run past their boxes takes what it lacks from the columns that have more than their content needs on one
line (the measure of the double-click fit), the widest first, so no donor wraps a line or loses content and the table
keeps its width. A column is helped all or nothing, the smallest shortfall first: a cell that is cut on purpose (a long
URL, hundreds of pixels short) finds no donor and stays as saved. The selection box, the pinned columns and the row menu
neither give nor ask, and a column the person resized in this page (drag, arrow keys, double-click fit, Home) is left as
they set it until the page is left. The donated widths are drawn only: a save stores the widths the person set (`data-give` on each `<col>` says what a fit moved), so hiding and showing a column takes nothing more from the donors each time.

A screen reader needs two more things from a table (#1094). Every header cell is `scope="col"` (`ui.Table` writes
it), and a table with no visible heading of its own has a caption: `TableData.Caption` is the first child of the
`<table>`, drawn only with `CaptionVisible` and otherwise `sr-only` (a page whose h1 or card title names the table
does not draw it twice). The first cell of a row that names the row is `ui.RowHead(RowHeadData{Class, Label})`, a
`<th scope="row">` with the name as its children, so a reader says "Keep SaveData off, Setting: SaveData 0". The
server keeps the caption first when it writes the user's own column layout (`rewriteTable` puts the `<colgroup>`
after it). A table with no `Key` is no registry table: `ui.Table` writes no `data-table`, so it has no Columns
chooser and no column resizing (the policy rules are an ordered list the person drags). A script that needs a
hook on the rows gets data attributes on the body through `BodyAttrs` (`data-rule-list`), under the rules of a
button's `Attrs`. Guard t of the layout guards (`e2e/support/layout.ts`, `headerStyleProblems`) compares the
header cells of every table page with the base style.

The job history is such a table (`.upd-htab`, no `Key`, a `sr-only` caption, fixed column widths, the
job id a `ui.RowHead` that holds the row's one link; on a phone each row is a card and a tap anywhere on it
follows that link). A list of events that is a log, not data to compare (the activity of a device and of a user), is
no table but keeps one column for the state: time | what, which wraps in its own column | the state badge, at the
row's end. Where the card is a half column or narrower (below `75rem`) the device activity row has two lines: time
and badge, then the words below them. A state change is worded by what caused it: a change seen on the device's
LWT topic (Offline from the broker's last will, Online from the device itself) reads "MQTT LWT topic".

The lists of firmware files (the Firmware page and the prefetch run) are no table either, but they
keep their columns: each row is a grid, and the state of a file (Cached, Prefetch, Download failed with Retry, Not
cached) has a column of its own with a fixed width, so the other cells start at one x in every row whatever the state
says. The reason a download failed is a line that spans the row under it, never a longer badge. Where the card is a
phone or a half column (below `75rem`) a file is three lines (name and chip, devices and size, the state). On every
page the reason spans the row under the state. The files are listed on the Firmware page only: the release page does not
repeat them (#1136).

Under the table: the pager (`ui.Pager(PagerData)`; `newPager` in `pager.go` builds the model and keeps the filters in
every link): Previous, "Page 1 of 6, 139 events", Next, then the page sizes; all small buttons (`ui.Button`,
`Small`). A page that cannot be reached (Previous on the first page, Next on the last) is a disabled button. The
current page size is a link to the page you are on with `Current`: it uses the selected state (`.btn-current`).

Component: `ui.Table(TableData{Key, Class, Caption, CaptionVisible, BodyAttrs, Select, Cols, SortBase, Sort, Dir})`,
`ui.RowHead(RowHeadData{Class, Label})`, `ui.Pager(PagerData)`, `ui.DeviceCards` (#1094).

![Data tables, desktop, light](../design/styleguide/tables-desktop-light.png)

Also: [desktop, dark](../design/styleguide/tables-desktop-dark.png) · [phone, light](../design/styleguide/tables-phone-light.png) · [phone, dark](../design/styleguide/tables-phone-dark.png)

### Chips and tags

A chip is a filter or a choice you can toggle: a pill (`--r-pill`), 28 px high (44 px on phones, `--ctl`),
`500 12.5px`, the control border; a count after the label in text-2. It comes in three shapes that draw alike:
a `label > input[type=checkbox|radio]` (works without JavaScript; the checked chip is selected), a link
(`Href`: a filter that changes the address, so it works without JavaScript too; the one the page shows is
`aria-current="page"`) and a button (`aria-current="true"`; a filter of a draft that has no page to link to).
Selected is the accent tint of the Selected rule below, never inverted; the checked or current state is
`:has(input:checked)` or `[aria-current]`. A chip can have a second line (`Sub`, the update's quick picks), the
full word for a screen reader after an abbreviation (`Long`, "Mon" and "Monday"), and a cross that shows while
it is ticked instead of its count (`Remove`, the tags and exceptions of a policy rule). The strip that holds
the chips (`.dv-chips`, `.add-chips`, `.pol-pills`, `.cks`) keeps its own name: it scrolls or wraps, and a
strip that scrolls fades its edge (see Page header, crumbs and tabs). The Devices toolbar is one row where
it fits; where the chip names make it longer, search and Columns stay on the first line and the chips and
the Chip, Environment and Tag pickers wrap below them, and Columns never covers a filter. The `Columns button shares the
toolbar's vertical centre and height` spec holds this at 1280 px. Below 45rem (#1133) the toolbar is two lines before the
list: the search field, then the chips as one strip that scrolls sideways and fades the edge that has more
(`tabs.js`), with a "Filters" button at its end. Chip, Environment, Location, Tag and Sort are one fold behind that button
(`details.dv-filters`, inside the same GET form, so the filter works without JavaScript); the button reads
"Filters (N)" while N of Chip, Environment, Location and Tag are on, so a closed fold still says the list is narrowed (Sort is no filter and
is not counted). The open fold takes a line of its own under the strip. From 45rem the button is gone and the pickers
sit with the chips as before. "Select all N" is no row above the cards: it is a button of the bulk bar on a phone, there
once a card is ticked (the table's header box does it from 45rem), and every card keeps its own box. The first device
starts above 400 px with 60 devices (`devices-phone-toolbar.spec.ts`). The Devices list has one chip per state the
dashboard counts, after All: Online, Offline and Unknown (#1132). Each is a link on `?health=online`, `offline` or
`unknown`, the same address the tile of that name opens, so a tile and its chip count and list the same devices;
the other chips (Update available, Differs from policy, No backup) are `?chip=` filters. A device that never
answered is Unknown whatever else is stored about it (`neverAnswered`, one rule for badge, chip, filter and tile).
The search field's placeholder is an example of what it matches ("Name, address or MAC"); the Reachable via column
names the channels that carry the device now in words ("MQTT", "Web", "MQTT, Web"), and a problem is the "MQTT
down" badge of the Status column, not a mark in every row.

A tag is a read-only outlined label (`--color-border-strong`, radius 5, `500 11.5px`) for a kind or a source
(Proxy, System, CLI, MQTT discovery, Network scan, a device name). A tag never carries a state; a state is a
badge, and a tag has no tone. `TagOf` adds a hint, a link or the mono font. `Strong` is the one emphasized tag of a
group (`.tag-strong`: `--color-text` at weight 600 on `--color-surface-3`, border `--color-text-2`; text 14.6:1 light,
11.7:1 dark, the muted tag 8.0:1 and 8.3:1, all at or above 7:1). `Long` is the full word after a code, as an sr-only
span right after the visible text (as `ChipData.Long`); a title alone is not read by every screen reader, so a code
never stands with only a title.

The device environment (#1335) is such a tag: `PROD` (Strong), `DEV` and `LAB` (the muted tag), with the full word
(Production, Development, Lab) as `Long` and as the hover title (`envTag`, `internal/web/environment.go`; the words
come from `environmentLabel`, the one place for them). It is a kind, never a state, so it is a tag and not a badge,
and it stands right after the status badge it explains: in the Devices list's Environment column (on by default
after Status, sortable in the order production, development, lab), on the phone card after the status badge, and in
the device header after the status badge. A value outside the three draws nothing. The Environment select of the
shared filter bar (`?environment=`, between Chip and Tag, the full words with counts in that order, only the
environments the fleet has) narrows the device list and Device backups by the same matcher as Chip and Tag and
combines with the health and status filters; a value that is not one of the three reads as All and is not carried
into the page's links, as a stale `?chip=` is.

Component: `ui.Chip(ui.ChipData{Label, Count, Sub, Long, Title, Name, Value, Form, Radio, Checked, Href, Current,
Remove, AriaLabel, Attrs})` (`AriaLabel` is the input's name for a chip whose text is one or two letters; `Attrs` of a chip around an input go on its input, where a script finds the control),
`ui.Tag(label)`, `ui.TagOf(ui.TagData{Label, Title, Long, Href, Mono, Strong, Attrs})` (#1095; `Long` and `Strong` #1335). They replaced `label.chip`,
`.ucheck.chip`, `.dv-chip`, `.add-chip`, `.pol-pill` and `.tag`; `static/policy.js` builds the same classes
(`chip`, `chip-l`, `chip-n`, `chip-x`, `chip-on`, `tag`) for the pills it adds in the browser, and
`chip_classes_test.go` fails on the old names in `app.css`, the templates and the scripts. A policy exception is
the one chip with its own tone: it is tinted warn while ticked (a page rule, the field says what it is).

![Chips and tags, desktop, light](../design/styleguide/chips-desktop-light.png)

Also: [desktop, dark](../design/styleguide/chips-desktop-dark.png) · [phone, light](../design/styleguide/chips-phone-light.png) · [phone, dark](../design/styleguide/chips-phone-dark.png)

### Patterns without a style guide section yet

The sections below describe patterns the app uses every day that `/styleguide` does not show yet. Each gets
its style guide section, its screenshots and, where named, its component with the issue in brackets; until
then the rule here is the reference for new markup. Card stacks, Card widths and Sticky page heads are among them.

### Card stacks

Rule (maintainer, 2026-10-31, #391): in every card grid the cards stack directly under each other per column. A short card next to a tall one never leaves an empty gap below it, so a grid of cards is never laid out in aligned rows. A page lists its cards column by column; `ui.CardStacks(cols)` holds one `ui.CardStack(span)` per column (span 1 or 2 columns, or `ui.SpanAll` for a full-width stack). From 75 rem the stacks sit side by side, from 45 rem two balanced columns flow through the cards in document order, below that there is one column. A page whose cards do not balance in two half columns takes the full row for them (the Users list, the About components) or goes to one column between 45 and 75 rem (What's new, with the running version first), or keeps its stacks as two real columns between 45 and 75 rem because a self-refresh changes card heights and a card must not change sides (GPIO templates, #549; the device Settings form, #1120, which takes the same rule). The document order is therefore the phone reading order: list the cards in the order a person should read them, or give a card another phone place with `ui.StackRank(n)` (`.r1` to `.r8`). The gap between cards is the 16 px token. A page never copies the CSS (`.cstacks`, `.cstack` in `app.css`); a new card grid uses the component. `e2e/tests/card-stacks.spec.ts` checks that no card has more than the gap above it within its column (`cardStackGaps`), at 1280, 1000, 600 and 375 px.

Component: `ui.CardStacks(cols)`, `ui.CardStack(span)`, `ui.StackRank(n)`. Used by the System Settings tabs (Notifications included), About, the Dashboard, the device Overview, the device Settings tab, Replace device, Users and What's new.

The device Settings form (#1120) is two stacks from 45 rem and reads top to bottom: the first stack (Names, MQTT, Network), then the second (Time, Power, Advanced Tasmota options). The cards are listed in that reading order in `settingsCards` (`internal/web/settings.go`) and drawn in that order, with no phone ranks, so the markup order, the desktop order and the phone order are one order; `e2e/tests/device-settings-order.spec.ts` checks it at 1280, 1000, 720 and 375 px. Its stacks stay two real columns between 45 and 75 rem (the Policy expects line and the messages change a card's height when the form refreshes), as on the GPIO templates page.

### Card widths follow their content

Rule (maintainer, #419): a card is as wide as its content needs, and a page fills the width the app gives it.

- **Content use.** Measured at 1280 px, a card that takes the full content width must use at least 60 % of it: its max-content width divided by its actual width. A card that uses less sits in a narrower column stack next to other cards (`ui.CardStacks`), not alone across the page. Deliberate exceptions carry a reason: the Relays card, the Console terminal and one-line bars (the device Settings save bar, the "Reset all settings" strip). For a card that holds a list in several equal columns the rendered extent of its content counts too (the larger of the two figures), because the max-content width of such a list can be one column.
- **Page width.** A page uses the Dashboard's content width (1204 px at 1280, the app's capped content width on larger screens), never wider and never a fixed narrower card. The exceptions are the single-form and confirmation pages, which stay narrow on purpose: device edit, device delete, `ui.ConfirmPage` and add user. Replace device is not one of them: it uses the full content width. Its form is one card of three numbered steps (the new device's address, what to copy, Preview; the four copy options are disabled information inside the form, with a line that these always come along), the old-device rule is said once in bold above the button that acts on it, and a refusal is a banner above the card with at most one action ("Open Backups", or "Open the entry at this address" when exactly one other entry sits at that address and port: the button claims the address, not that the entry is the board that answered). Banners keep their 820 px reading width above the stacks.
- **Activity history** (61 % today) stays as it is; the guard lets it fall to 50 %, not further.

`e2e/tests/card-widths.spec.ts` (FULL tier) measures the pages it lists (the devenv fleet, `measureCards` in `e2e/support/card-widths.ts`) at 1280 px and fails for a full-width card under 60 %, for cards that do not span the content width, and, for a page that does span it at 1280, for cards that stop short of the capped content width at 1920 px (so a fixed `max-width` shows). A page breaks a rule only through an entry on the test's exemption list. The list is in blocks, one per reason: deliberate exceptions, narrow single-form pages, and one block per group of #419 pages not converted yet. A change that converts a group deletes its block; an entry whose page now passes fails the test, so the list cannot outlive the pages. Not measured: the narrow single-form and confirmation pages other than device edit (device delete, `ui.ConfirmPage`, add user), sign-in and first-run setup, error pages, states that need data the devenv fleet does not have (an empty fleet, the Replace preview, which needs a spare board of the same chip family and an old device that no longer answers: replace.spec.ts measures it), Drift (a table without a card), the phone and tablet widths (the card stacks have their own guard, `card-stacks.spec.ts`), and pages of other roles.

### Sticky page heads

A page head that holds the title and the page's own navigation sticks under the top bar once the page is scrolled, and shrinks to one line, so the person still sees where they are and can switch tab or act (#1305: the device head). Only the device head follows the rules below (marker, `data-stick`, compact one-line head). The Activity pages (#1243, #1487) use plain `position: sticky` from 45rem, no marker and no compact line: `.stick-head` on the Activity list, `.upd-top` (head and progress) on a job's page, see The page of one job. Both patterns keep focus clear (see Focus stays visible). The markup is a sentinel and the head: `<div class="…-sentinel" data-stick-sentinel aria-hidden="true">` followed by the head element with `data-stick`. The rules:

- **One implementation.** `tabs.js` watches every sentinel with one `IntersectionObserver` and sets `data-stuck` on the head that follows it while the sentinel is above the window. No scroll listener, no timer, no new script; without JavaScript or the observer the head stays in the flow. The state is derived again on every load, swap and resize and never stored; a boosted navigation watches the new page's sentinels from scratch, so no state outlives its node.
- **No pixel tops.** The head sticks at `top: var(--header-h)` with `z-index: var(--z-sticky)` and the page's background (`--color-bg`), a hairline under it, and the page's side padding so it spans the content. The sentinel is a 1 px element with `top: calc(-1 * var(--header-h))`, so it leaves the window at the moment the head would touch the bar; nothing in the script or the stylesheet writes a bar's height a second time (see the focus rule in Tokens). A page head with its own top (110 px, a literal) is not one of these.
- **The same elements, restyled.** The compact line is the head's own title, status, tabs and actions laid out in one row by CSS (`display: contents` on the wrappers, `order`), never a second copy: a copy would duplicate every control and id and could drift. The notes and the address line (`.devhd-meta`, the moved, why and ACL notes) are hidden while stuck and are back at the top. Below 45rem the line holds the name, the status and the tabs; the actions stay at the top of the page (the phone's "⋯" menu among them).
- **The strip follows its width.** The tab strip gets only what the name and the buttons leave, so its width changes when the head sticks. `tabs.js` watches every strip with a `ResizeObserver` (not a scroll listener) that centres the current tab and sets the fade flags again, so the line still says which tab is current and that more are cut off. Below 45rem the name keeps up to 55 % of the line (the actions are gone there); the strip needs room for its longest tab ("Replace device") at 17 px, and the stuck name is `--fs-h2`.
- **Known exception: focus order (WCAG 2.4.3).** On screen the line reads name, tabs, actions (flex `order`); in the DOM the actions sit in `#devhd`, before the tabs, so the Tab key reaches the actions first. `reading-flow: flex-visual` on the head was tried and has no effect in Chromium 159 because the wrappers are `display: contents`: it reorders only items that are direct children of the flex container (verified: with name and actions moved up to be direct children, the order follows the screen). Fixing it needs the actions and the tabs in one flat container, which the live swap of `#devhd` rules out; each control still exists once and is reachable. Revisit when a head's markup is built flat.
- **The content does not move.** The line is shorter than the head was; `tabs.js` measures the height it lost (`--stick-lost`, `getBoundingClientRect`, so a fraction survives) and the head gives it back as a bottom margin. Without it the page would jump up by that height, scroll anchoring would pull the sentinel back into view, and the head would unstick and stick again. The value is measured again when the head's content (a live swap) or the window changes.
- **Focus stays visible (WCAG 2.4.11).** `--stick-h` (`--ctl` plus `--sp-8` plus the hairline) is both the compact line's `block-size` and the addition to `scroll-padding-block-start` while a head is stuck (`:root:has([data-stuck])`): one token, so a taller button or a larger zoom cannot let a focused control slip under the line. `device-layout.spec.ts` walks the keyboard focus upward through the page and checks that each control is hit-testable. The Activity pages' blocks vary in height, so `tabs.js` measures it into `--stick-block-h` (a `ResizeObserver`) and `:root:has(.stick-head, .upd-top)` adds it to `scroll-padding-block-start` the same way; `activity-rows.spec.ts` walks the focus and checks that each row link lies below the block.
- **Where it sticks.** The head sticks within its parent, so the head and the page body are siblings in `<main>`. A page that wraps its head in a section of its own would unstick at that section's end.

### Folds

`details.fold` holds something secondary: the summary is a `600 13.5px` line with a chevron on the right and
a target of `--ctl-lg` (40 px, 44 px on phones); closed at every width unless it has `open`. Inside a card the fold takes the card's width
and ends it. A card that is only a fold has the summary as its title. A fold of settings inside a card (Sign-in provider, "Advanced mapping") keeps its rows in the card and is drawn closed on a normal load; the server opens it while a row in it holds an error or a stored secret to enter again, or is the setting a refused save asked to confirm, so a message is never hidden in a closed fold. After a confirmation (restore), `form.js` also opens it around the values it puts back. A fold the person opened stays open across a self-refresh that replaces the form around it (the device Settings form, #1120): `form.js` remembers the ids of the open folds at the swap and opens the same ids in the element that comes in, so a fold needs an `id`; nothing is stored, the state ends with that swap or with the page. The device Settings form has two folds in this pattern: "Add a name" at the end of the Names card (the friendly names beyond the relays the device reports) and the card that is only the "Advanced Tasmota options" fold; the server opens either while a row in it holds an error, shows a value the person changed from the device's (a refused save puts the posted values back, so a pending change is never hidden in a closed fold) or, outside Simple mode, a "Policy expects" deviation. New rule's "Other ways to start" (`#other-starts`, #1141) is a card that is only a fold: it holds Any command and Copy from a device, each with its own verb button and none primary (the template cards above it, a full-width card of links, are the main way). It is open only while the response carries a refusal of one of its two forms, and that form's command field then has `autofocus`, so the page scrolls to the field and its reason instead of reloading with nothing visible.

The New update page's Options card has one fold, "Advanced" (`details.fold.upd-adv`: which devices, how devices get the file, the build override, each with its explanation as visible lines); the server opens it while the posted options differ from the defaults, so a choice the person made is never hidden. The preview's Summary keeps the target, the start, the devices, the path (and, when the backup is switched off, that) and the estimate visible and folds the file names, the cache and the address the devices fetch from into a closed "Details" (#1134).

The New update flow has no scroll box inside the page (#1146): the device picker and the review list grow with the page, and no element of them takes `overflow: auto` with a `max-height`. The picker's head (`.upd-pick-head`: "N selected", Quick select and the filter) is a sticky head under the page header (`top: var(--header-h)`, `z-index: var(--z-sticky)`, the card's surface as its background); the card clips its corners with `overflow: clip`, because `hidden` would make the card the scroll container the head sticks to. The steps are 1 Devices, 2 Release, 3 Options, and on the preview 4 When, 5 Review, with one "Summary" card; the verbs are "Review update" and "Start update". On a phone `.upd-go` (the Review and Start row) is fixed above the status bar (`bottom: var(--sb-h)`), like the device list's bulk bar, and the page keeps room for it. A device row wraps: box, dot, name and version share the first line while they fit; a name too long for that takes the line and the version drops under it; the reason is indented under the name; "Never answered" is not repeated as "Unknown". The picker's head is one of the sticky blocks tabs.js measures into `--stick-block-h`, and on a phone `:root:has(.upd-go)` clears the fixed row with `scroll-padding-block-end`, so a focused row never lands under either (WCAG 2.4.11).

The filter contract of `select.js` (reused by every picker that wants a filter): an `input[data-select-filter]` inside the picker's form hides each picker row (`[data-family]`) whose text lacks one of the typed words by setting `hidden` on it. The input carries `hidden` in the markup and `select.js` shows it, so without the script it does nothing and every row is shown. Select all and the quick picks (`data-pick`) act on shown rows only; the count (`data-select-n`) adds "(M hidden by the filter)" for the selected rows the filter hides, and those still post. A `[data-select-empty]` note shows while the filter matches no row. Enter in the filter does not submit the form. The filter text is the browser's; a reload or a back navigation re-applies what the browser restored (`pageshow`).

The filter bar of a device list (`listFilterBar`, `internal/web/listfilter.templ`, #1198) is one component: the search, the Chip, Environment, Location and Tag selects (Location only while more than one location exists or the parameter is set, #1341; every location is an option, also an empty one, the default first), the Group by select of the device list (Nothing / Location, only with more than one location, #1732; it orders the list into one block per location under a foldable heading and is no filter), the Sort select when a page passes sort options, the Filters fold with its phone behaviour, and the noscript Filter button. The device list draws it inside its own GET form; Device backups, whose table sits in the schedule's form, draws it with `Form: "bk-filter"`, so every control belongs to the empty GET form `#bk-filter` by its `form` attribute. A page passes what is its own: its state chips as the children (the device list; Device backups keeps its status chips as a separate row below the bar) and the parameters the bar carries along (`Hidden`). What a bar narrows is `barFilter.match` over the stored device, one matcher for both pages, and the Chip, Environment, Location and Tag options are counted by one function (`facetCount`) over the same stored devices. On Device backups the bar is ANDed with the status chip, every chip count and the Needs attention default follow it, and every link of the card keeps `q`, `family`, `environment`, `location` and `tag`, except the empty list's "Show all devices", which is a reset and clears the bar too. A row of the backup overview that has no stored device fails closed while the bar narrows anything. The device list's optional Tags column (#1006) draws each tag as a `ui.TagOf` link whose address (`rowsData.tagHref`) is the page's filter and sort with `tag` replaced, so a tag in a row and the Tag select set the same `?tag=`; unlike a chip it keeps the health filter, because a tag is no status filter. The optional Location column (#1341, after Environment) links each name to the list narrowed to it in the same way (`rowsData.locationHref`); a name wider than the cell is cut off with the whole name as title. In the device header the location is the first entry of the meta line, a link in the sans font at weight 500 because it is a name, with "Location: " for a screen reader, and only while more than one location exists.

A `[data-select-keep="<form id>"]` scope of `select.js` keeps its selection across pages and filter changes (Device backups, admins only): the selection is a set of ids that the page's own boxes show and edit. It is mirrored in `sessionStorage` under `tf-select:<path>` (the path without the query, so a filter change keeps it; every access in try/catch: where storage is refused the set lives in memory and a navigation loses it, per page as before), and it ends with the tab, with Clear selection and with the submit of its form (a Cancel on the scope page after that submit does not bring it back; the key is the path, not the user, so a login as another admin in the same tab keeps the ids, which the server checks again). A `[data-select-ids]` element inside the scope carries `data-filtered` (every id of the filtered list, on every page: what "Select all N filtered" takes) and `data-fleet` (every device: an id that is not in it is dropped, so a deleted device is not counted). `data-select-n` reads "N selected" and "(M hidden by the filter)" for the selected ids outside the filtered list. At submit the ids that are not on the page post as hidden inputs (`data-keep-hidden`) and the set is emptied; the server checks every id as it always does (`bulkScope`). The header box stays per page.

### Bars fixed to the bottom

The status bar (`ui.StatusBarView`, with `ui.StatusBarOOB` for the out-of-band refresh, #307) is one `--sb-line` row at the bottom of every signed-in page: broker,
running jobs, backups, the Live pill and the version, each a 32 px item with a tone; on a phone one line that
opens a sheet. The phone line is a `<details>` summary: a dot, the one sentence, and the word "Status" with the caret,
which names the control (the caret alone is `aria-hidden`); the browser exposes its expanded state, no attribute
of the server's, because a refresh of the bar swaps the summary's inside while the sheet is open. A fleet with no device
says "No devices yet" where it would say "All good"; a failure, a down broker or a running job still comes first. The bulk bar (device list) and the save bar (settings, device
settings) sit one gap above it, the backups selection bar sits in the flow above the list it acts on; all three are surface bars (never inverted, a hairline border), use `--shadow-bar`, carry ordinary buttons and never clip their
last button at 375 px. The device Settings bar (#1120) says "Saved to the device when you press Save." and then "No changes" or "N settings changed"; Reset and Save are disabled while no field differs from the value the device reported (a value typed back is no change, the write-only MQTT password counts while it is not empty), `form.js` decides that once and the refresh guard reads the same state, and without JavaScript both stay enabled and the server answers "Nothing changed.". The save bar shows the unsaved dot inside the content edge to its left. "Unsaved" means a field
differs from the STORED value, never from what the page loaded with: the server draws the stored value on every field
(`data-sys-stored`, in the form the control posts it; the broker group has `data-sys-stored-host`, `-port` and `-tls`),
so a refused save, which draws the typed values, still reads as unsaved and still warns on leaving (#1358). A secret
carries none, because it is never rendered back.

A submit button with `data-needs-ticks` (a `ui.Btn` `Attrs` entry, `form.js`) stays disabled while a checkbox of its form
is not ticked, and is drawn enabled without JavaScript. It is a convenience, never the consent: the server refuses a post
without the ticks and the refused page keeps the boxes that were ticked, puts `autofocus` and `aria-invalid` on the first
box that is not and shows the refusal beside it. The state is read from the boxes on load, on every change, after an htmx
swap and when a page comes back from the back/forward cache; it is never stored and a form that is being sent keeps the
buttons the busy code set. The restore confirmation (#1128) uses it: the card "What happens" lists three consequences
(restarts the device, replaces its settings, brings back the Wi-Fi, MQTT and web passwords of that time), a line that says the
state is backed up first, and a closed fold "How it reaches the device" for the path and the transport details. Over MQTT the
one sentence about who else the broker hands the configuration to stays outside the fold, because it is a disclosure and
the reason the page carries no broker ACL notice (T18). One box,
"Replace the settings and restart", covers the firmware, MQTT lockout and MAC risks, which stay warn or danger banners and
hidden fields; the chip family, which the banners cannot make a person look at, has a second box of its own, above the first and
next to the banners that explain it, only when it could not be checked; a refused post puts the focus on the first box
that is missing, in that order. The disabled button deviates from the guideline "submit stays enabled until the request
starts" on purpose (the decision of #1128); the refusal without JavaScript is the fallback. A restore with neither a preview nor files gives that card the whole width and
says "No preview: this backup cannot be compared with the device." in it. The progress page of a restore (not a replace)
opens with an accent banner "Restoring <device>…" that holds the leave note, and leaves out the "Write the files" step
when the restored backup has no files row (judged from the stored rows; the step the job is at is never hidden); the steps
are numbered as shown.

The rule form (the rule page, #1140) is the third place that decides "unsaved", and it follows a different rule on purpose:
most of its fields are checkboxes and chips that `policy.js` adds, which have no stored twin to compare with, so
`form[data-warn-leave]` (`form.js`) compares the form's name/value pairs, sorted, with what the page loaded with (a value
typed back is no change; csrf, `show_all` and the two add-boxes that hold text not yet turned into a chip are left out). The
server adds `data-unsaved` to the form when it draws a refused or stale save: that page holds typed values that were never
stored, so it counts as edited until the person saves or leaves, even when the values are typed back to the stored ones.
Leaving a dirty form asks first (`beforeunload`); Save and the bar's Cancel are leaving on purpose; nothing is stored, a
reload starts clean. While the form is dirty, Delete is swapped for its blocked variant with the reason in words ("Save or
cancel your changes first."), and without JavaScript Delete stays because the version check of `/delete` guards it. The save
bar of this form is the shared `.savebar` (sticky above the status bar, `--z-sticky`) with Cancel, Save rule and one polite
status line (#1076, `role="status"`): "Applies to N devices", copied by `policy.js` from the devices card (`data-applies`) after a
preview swap, only when the text changed; the page title and the four tiles swap silently. Enabled is the form's switch
only: the page header has no Enable or Disable (the rules list keeps its own routes).

### Info button, copy button, file drop

The info button (ⓘ) sits after a label and opens a popover with one or two sentences; its hit box is 28 px
(`--ctl-xs`, 44 px on phones) even where the drawing is 16 px. It is never the only place a rule is stated, and it never repeats the
field's help line: a field has a help line or an info button. The copy button is a small default button
"Copy" after the value, hidden without JavaScript; it confirms with a toast. A file drop zone is a dashed
`--color-border-strong` frame, radius 9 (`--r-banner`), with "Drop a … here, or choose a file"; the file input is the link.

### Steps and progress

A multi-step flow (setup, new update) numbers its steps ("4 · When") in reading order; the current step is
accent, done steps carry ✓. Progress is `ui.SegBar` (done, failed, running; the segments differ by more than
hue and reach 3:1 against the track), a native `<progress>` (flat, full width, accent fill, radius 4 (`--r-xs`), a hairline `--color-border-strong` frame) or `ui.MiniBar`
(one value, with its percentage; a bar that stands alone is wrapped in an element with `role="progressbar"`, an
`aria-label`, `aria-valuemin`, `aria-valuemax`, `aria-valuenow` and the counts as `aria-valuetext`, like the prefetch
run's). In a
`ui.SegBar` done is one solid bar, running is vertical stripes with gaps and failed is a checker over two rows
(`segRects` in `ui/components.go`; each cell is 10 of the bar's 1000 units, 3 px at the narrowest), filled with the
tone's text colour (`--t-fg`), never dimmed. The fleet health bar and a rule's compliance bar fill with `--t-fg` too
(6.1 to 10.5:1 on their track, #1268) and divide their segments by a line in the track's colour, so neighbours do not
differ by hue only. The
stability sparkline is an SVG with sizes as attributes.

### Busy

A control that waits for a device (`aria-busy`, set by `form.js`) draws a ring (`--busy-ring`) after its
text; room for it is always kept, so nothing moves. A link to a page that reads a device first shows the
same ring until the page arrives.

## Usage rules (must not regress)

- **Simple mode only hides** (#1051). The installation-wide setting `UI_MODE` (Settings, General, card Mode) is
  Simple or Full. Simple leaves out menu entries (Policy, Templates, Locations, Builder, TasmoFleet backup, Audit log), the Sign-in and Advanced
  settings tabs, the Roles card of Users, policy words on the dashboard, the device list and the device page, and the
  links that lead to those places (a Make compliant or GPIO template run's page offers Back to activity in place of
  Back to policy and Check again; the refusal of a template retry names Check again in Full only). Nothing else changes: every route answers as in Full (a hidden page opened by its
  address works, with the same rights), and no permission, CSRF check, lock, guard or masking reads the mode. Only view
  builders read it (`simplemode_source_test.go` lists them); `TestSimpleModeKeepsEveryGuard` compares the safety gates
  in both modes. A hidden settings tab is still offered while it is open or holds a refused setting.
- **Make compliant** (#1139, #1239). The trigger "Make compliant…" opens the plan page, whose confirming button repeats
  the verb: "Make compliant" (never a count of commands; the subtitle says "TasmoFleet changes these settings on N
  devices now. Devices where it doesn't know the right value are skipped."). Every row, Required or Advisory, has a muted
  second line (`p.pol-fix-help`) built from the one help source of the rule editor: our own description
  (`tasmotacmd.Describe`) and the "Tasmota docs" link (`tasmotacmd.DocsURL`); no description shows the link only, neither
  shows no line. An Advisory row's help sits next to its label, never inside it, so a click on it does not tick the box
  (the checkbox points at it with `aria-describedby`). The footer is one centred line: the hint first (it shows only
  while the ticks differ from the drawn plan; below 45rem it takes its own line above the buttons), then Cancel, Update
  plan and the primary Make compliant. The job page of a Make compliant run (only that one: update and template jobs keep
  their look) says in a line what it is doing ("Changing 2 devices · 1 done", "Finished · 2 of 2 devices
  changed"); the one live region of every job page (`#txn-live`, `role=status`, outside what a refresh swaps, #1076)
  carries that sentence, and the line and the counts strip in the page are plain text. While it runs nothing is
  primary and "Cancel remaining" is a danger link; once it has finished "Back to policy" is primary. The page stays on
  the Activity entry of the menu (#1000: a job lives where the trail points), not on Policy; in Simple mode the way back
  is "Back to activity" as before.
  The Deviate view of a saved, enabled rule's page offers the same flow to admins (#1241): a box per device that was
  read live (Required rule ticked, Advisory rule unticked; a device known only from a backup has none), a Select all box
  and one "Make compliant… (N selected)" button beside the filter chips that posts the picks to the same plan. The card
  must show the rule as stored, so an edited form, a draft, a disabled rule and the other views have no boxes. Cancel on
  that plan returns to the rule page (marker `from=rule` with the rule's id, accepted only for a rule of the report).
  In the editor of an admin the default In scope view lists the first 5 devices and "Show all N" (the read-only page of
  an operator keeps 25); the Deviate and Not judged views keep 25 rows, because Make compliant can only post the rows
  the server draws (#1140).
- **Theme.** `ui.Shell` renders `<html data-theme-auto>` unless the user chose Light or Dark (stored
  per user, design plan D11). Dark tokens apply only under `:root[data-theme="dark"]` or, without JavaScript,
  under `prefers-color-scheme: dark` while `data-theme-auto` is present, so "Auto" follows the system
  live. The token blocks also select `[data-theme]`, so a part of a page can show the other theme.
- **CSRF.** A GET fallback never sits in a POST form that carries the `csrf` field. The
  fallback of a dialog trigger is a link (`a ... href=".../delete" data-dialog="..."`) or its
  own GET form without a token. No GET request of the app carries `csrf=` in its URL
  (`e2e/tests/design-port.spec.ts`, `deviceconfirm_test.go`).
- **Fixed bars stay inside the viewport.** The bulk bar never clips its last button at 375 px;
  layout guard (a) checks every fixed or sticky element.
  The bar's seventh action, Edit…, is alone in the third phone row and spans it (`grid-column: 1 / -1`, #1621); the
  clear space above the bar does not change, because the device list's bar is sticky in the flow and the page grows by its
  height (`mobile-density.spec.ts` keeps the last card above the bar at 375x812). Its dialog (`dialog.udlg.bedit`, 760 px)
  has three steps in one element: the form (`.bedit-fields`), the preview table (a changed value is "before → after", the
  reason a device is refused is `.bedit-why` under its name) and the result in `.udlg-changes`, problems first.
- **Breakpoints** are rem, never px: phone up to `44.99rem` (720 px, the prototype's `S.w < 720`; the
  Columns chooser and `tables.js` use the same 45rem), tablet `45rem`-`74.99rem` (two balanced card
  columns), desktop from `75rem` (card stacks side by side). Component breakpoints, each with its reason:
  `60rem` (the bulk bar folds into one Actions menu); `72rem` (`71.99rem` and below: the audit table drops
  its fixed layout); `50.99rem` (a half-width card of the tablet range: the TLS row of the MQTT card drops
  under the host, and the files of a release put the state under the name; above it the card is wide enough
  and a fold into the tablet width would stack both for no reason, and a file name such as
  `tasmota-minimal.bin.gz` wraps in the two-column row at 720 to 799 px); `64.99rem` (six dashboard tiles
  show as 3 + 3 below it; six fit one row from about 1040 px, and the tablet width would keep 3 + 3 up to
  1199 px). Any other width needs a line here with its reason.
  `TestMediaQueriesUseTheBreakpointList` (`internal/web/tokens_test.go`) fails on a px query and on a width
  that is not in this list, and `shell-css.spec.ts` ("every media query width is rem and on the breakpoint
  list") judges the same list on what the browser parsed; a new width is added here and in both places.
  The widths that were on none of these (68.75, 96, 36, 30, 70, 84, 63.99, 52 and 49.99 rem, and 719 and
  640 px) folded into the list in #1102.
- **Tones.** There are five: ok, warn, danger, neutral, accent. The classes are `.t-ok` ... `.t-accent`
  (the `Tone` of `ui`, `Tone.class()`); each sets `--t` (fill: dots, borders), `--t-bg` and `--t-fg`
  (text). Badges, dots, avatars, banners, toasts, notes and the status bar read these three variables
  and no other: there is no `--banner-*`, `--note-*` or `--tone`. The names "bad", "info", "success" and
  "error" are not tone names: not in a `.t-*` class, a `ui.Tone`, a toast tone (`tfToast`, `data-toast-tone`, the
  `HX-Trigger` toast) or a script (`toast.js` draws a name outside the five as neutral, as `Tone.class()` does); a state that is
  in progress is accent, a failure danger. The status bar's dot, edge and tinted item take `t-warn` and
  `t-danger` like everything else (the old `sb-warn`, `sb-bad`, `.warn` and `.bad` are gone). Two
  exceptions, both named: the bars (`ui.SegBar`, `ui.HealthBar`, `ui.ComplianceBar`) fill with `--t-fg`, because `--t` on
  their tracks measures 2.1 to 2.9:1 for some tones in the light theme and a graphic needs 3:1 (#1073, #1268); and a neutral banner (`.banner.t-neutral`, a state
  that is neither good nor bad, such as a deactivated user) keeps its grey surface (`--color-surface-3`
  with `--color-text-2`) instead of the neutral badge's pair. How the fills measure against their grounds is
  in [design-references.md](design-references.md) (rows 50 to 52).
- **A title is an addition, colour is never the whole message.** A `title` attribute may repeat visible text,
  never be the only place that says something: a phone has no hover, a keyboard and most screen readers
  never show it. A state, a count's meaning or a failure's reason is text on the page (a word, a short
  line under the element); a state that is told only by a colour or a tint also carries a word, a glyph or a
  shape (#1073; `e2e/tests/title-only.spec.ts` checks the elements the issue names, not every title).
- **Selected.** A selected item that is not a tab (a toggled filter chip, the current page of a pager, the
  chosen release, a checked radio card) uses the accent tint: `--color-accent-bg` background,
  `--color-accent` border, `--color-accent-fg` text. A segmented control's checked segment is
  `--color-surface-3`. Tabs use the underline. A pressed toggle button (`aria-pressed="true"`, a kept backup) is the same tint. The open row menu's trigger is the hover look (`--color-surface-2`). Nothing is drawn inverted (text colour as fill)
  (#1096; `selected_look_test.go` fails on a rule that fills with `var(--color-text)`).
- **No opacity on content.** Stale, not judged, disabled rules and switched-off settings keep their text
  colours (AA in both themes) and say their state in words; only a control that cannot act takes the
  disabled look (#1071).
- **Components only through `ui`.** A page renders a button, badge, banner or card with its `ui.*`
  component, not with the component's classes. `ui_markup_test.go` (#1092) fails on `class="btn`,
  `"bdg`, `"banner` or `"ucard` outside `internal/web/ui`; its exemption list is in blocks per page group
  and only shrinks, like the card-widths list. Cards are all through `ui.CardOf` (#1092); the buttons of the
  shell, the device pages, the backups pages and the policy pages are through `ui.Button` and the system
  settings badge through `ui.BadgeOf`. The blocks left are the other button groups (updates, firmware,
  accounts, system, add devices and the style guide's toast demo). The device status badges are through
  `ui.StatusBadge` and the MQTT-down badge through `ui.BadgeOf` (#1097). No banner of any page is hand-written (#1091), and no form summary (#1098).
- **Folds.** `details.fold` holds something secondary and is closed at every width unless it has
  `open` (account and user editing, a rule's Unjudged devices).
  The system container settings are no fold any more (#350). The phone-only `details.m-fold` of the
  first design port is gone (#329).
- **Form errors sit at the input.** A handler that rejects a value sets the input's name
  (`ErrField`) next to a human sentence (`Error`). `ui.Field` (and a page's own inputs) mark that
  input (`aria-invalid`, `aria-describedby` to the sentence right after it), the focus goes there
  (on a form of many settings, the first refused input in page order), and the page leaves its banner out, so the message appears once. One refused input shows only its own
  message; two or more also show `ui.ErrorSummary(n)` ("Fix 2 fields. Nothing was saved yet."), which draws
  nothing below 2, so no page words a summary itself (`TestNoPageWordsAFormSummaryItself`). The sign-in
  of a wrong password that may be tried again is one such input: the message and the attempts line sit under
  Password, with no banner. Errors that belong to no input (rate limit, lockout, stale page, a failed device
  call, a setting the page has no input for) stay in the banner with no `ErrField`. Go error chains
  (`auth: ...`, `tasmota: ... HTTP 404`) never reach the browser: a small mapping per area turns
  them into copy (`auth.inputProblem`, `formProblem`, `ruleProblem`, `deviceProblem`), the details
  go to the log. The same holds for a setting that does not parse: `config` words it as a sentence that says what to
  enter ("Enter a whole number, such as 5."), never as the parser's text, so the field and the startup log read alike
  (#1357). Row forms that repeat per row keep their errors in the banner. `fielderror_test.go`
  guards the pattern on the pages.
- **One action, one component.** Actions are buttons; links only navigate. Destructive actions
  confirm exactly once, in the dialog (or its page without JavaScript), and the confirming
  button repeats the trigger's verb and tone.
- **No inline styles or scripts** (strict CSP). Colours, spacing, radii and type come from tokens.
- **A dialog shared by many rows** (the device list) is one `dialog#dlg-row` that `dialog.js`
  fills from the `data-dlg-*` attributes of the link that opened it, so the list does not carry
  a dialog per device. The device list does not reload while a menu or dialog is open or rows
  are selected (`select.js`).
- **The page of one job (Activity).** Its head and progress card (`#txn-top`), the device rows and the log are parts
  that the live refresh swaps one by one when their `data-v` hash changed (`batch.js`; `hx-select-oob` on `#txn`), so
  focus, a text selection and the log's scroll stay. The one live region is `#txn-live` (`role=status`, screen readers
  only), outside the swapped body, with the counts in words ("4 of 18 done, 1 failed"); nothing else is live. A row
  is a container (`.upd-row`) with a stretched selection link (`.upd-row-pick`, the log opens without a page load and the
  address follows with `?job=`) and the device's name as the one other link; a failed row shows its error under the
  version. The rows are split at the selected one so the log stands under its row in the document on a phone; from
  45rem the rows are the left column and the log the right one. From 45rem the head with the progress and the log stay
  under the sticky header at `top: var(--header-h)`, `z-index: var(--z-sticky)`, with no pixel offset; the Activity
  list's head (`.stick-head`) does the same.
- **Dialog openers.** Opening a dialog closes any open Actions menu (`dialog.js`). When the
  confirming verb is itself "Cancel ..." the opener sets `data-dlg-dismiss` ("Keep running") so
  the two buttons never read alike.
- **Fonts.** Geist and Geist Mono, self-hosted (`geist-*.woff2`, variable `wght`, SIL OFL 1.1,
  `geist-OFL.txt`). Kerning is the browser default, as in the prototype; the space after a capital
  keeps its width (`shell-css.spec.ts`).
- **Tokens are the prototype's.** Colours, shadows and the font stacks are copied value for value
  (`design/v2/prototype-tokens.css`); `tokens_test.go` fails when `app.css`, that file or the token
  table above differ. v1 names (`--color-success*`, `--color-divider`, `--space-*`, the generated ramps) do
  not exist and get no alias.

- **Navigation shows what the role may open** (#1106, replacing F4/S7's "the same for every role"). An
  entry whose page answers 403 to the role is not in its menu, and a group left without entries is not
  shown (an operator has no System group); each page still enforces its own permission (403), so hiding
  is not the check. A group button leads to its first page, so it never ends on a 403, and neither does
  the way back of an error page (`ShellData.WayBack`). Feature switches still decide: a missing service
  has no page and no entry. Each page has one entry: Add devices is the Devices list's primary button
  (with the waiting devices in words, "Add devices · 5 new"), not an entry; the style guide is linked
  from About. Pages are named by their object: Device backups, TasmoFleet backup.
  Devices holds List, Policy, Device backups, Templates and Locations, in that order (#1457, #1341): the GPIO templates are hardware
  setup that is used now and then, so they are a late tab and no Policy tab. Their page (`/devices/templates`) has
  its own h1 "GPIO templates" and no Policy header; the entry is named Templates, and the h1 keeps "GPIO templates"
  because Policy's New rule page already uses "templates" for rule templates. The old `/policy/templates` addresses
  answer 308 to the same path below `/devices/templates` (a removable shim, see [principles.md](../dev/principles.md)).

  Locations (`/devices/locations`, admins only, off in Simple mode, present only when the locations service is configured) is the
  last Devices tab: where devices are is setup too. Its page is the Users page's parts, no rule of its own: the list as `.ulist`
  rows, an Add card and a "Good to know" card; Edit is a page and Delete the destructive dialog, the blocked button
  with its reason while devices are in the location, and no Delete on the default one. Without JavaScript Delete leads to its
  confirmation page. A second line of each row says which values the location expects ("Expected: broker, IP range", "No expected values").

  Edit location (`?edit=<id>`, #1342) is the edit form's card (`.devform-edit`): the name, then under the heading "Expected values" one
  input per value, each with its rule as help; lists are comma separated. A refused save draws the page again with everything that was typed.

  The Location card of a device (`.locck`, #1342) stands before Identity, only where the device's location expects something. Its badge is
  "N differ" (warn), "As expected" (ok) or "Not all known" (neutral). Rows that differ come first, the device's own value with a "Differs"
  badge and the expected one below it; then what is not known yet, as a sentence; the rest is in a fold, open when nothing differs. A last
  line dates the values that come from a backup. The live refresh swaps the card only when what it shows changed.
- **Components take text, not markup.** No `templ.Raw`, no style attribute, no inline script; sizes
  from data are SVG attributes. `components_test.go` feeds a hostile string through every
  text-carrying component.

## Wording

The prototype's wording is the default (design plan D14); the product name is "TasmoFleet" in all UI and docs text
(design plan D15). The deliberate changes:

| Prototype term | Our term | Reason |
| --- | --- | --- |
| Enforce (policy severity) | Required | "Enforce" suggests TasmoFleet writes the value to devices. It never does: a deviation is counted and preselected for Make compliant. |
| Warn (policy severity) | Advisory | Our `warn` is the stronger level; reusing the word would invert its meaning. |
| (the policy severity itself) | Level | The column of the rule table, the group of the rule editor and the row of the read-only rule page are all called "Level"; its options are Advisory and Required, and what each means is help text under the control, never part of the option (#1137). |
| Chip families (the scope's chip field) | Device type | People pick a kind of device, not a "chip family": the field says "Leave empty for all types", ESP8266 and "ESP32 (any)" are the choices and the ESP32 variants hang under the group (#1140). The rules list and the summary line still print the policy package's "ESP32 (all variants)" (one wording to unify when `internal/policy` is next open). |
| `Status 0` (console quick command and placeholder) | `Status 5` | Safety rule 2: `Status 0` bursts corrupt ESP8266 heap and replies (design plan D9). |
| "tasmofleet" (product name in text) | TasmoFleet | Design plan D15. Identifiers stay lower case. |

Results, ids and dates (one word per thing; #1105 and #1104 bring the app in line):

| Thing | Write | Never |
| --- | --- | --- |
| A finished success | Succeeded | ok, OK, Completed, Success; "Done" only as in the next row |
| What a device answered, in the detail of a bulk result row (#1131) | Done (the answer has no values), Settings changed (it has the values that were set), Power is on / Power is off; the raw reply behind "Show reply". Badges and tiles keep Succeeded; a succeeded row carries no badge, the exceptions do | the raw reply as the row's text (`{}`, `POWER1 = OFF`) |
| A failure | Failed | failed, error, bad |
| Not done on purpose | Skipped / Cancelled | Canceled |
| In progress | Running; waiting: Waiting | in progress (as a badge) |
| A step of a job that is over | Done | |
| A job's id | `TX-0143` (mono); in a sentence "job TX-0143" (`model.BatchID.TxID()` is the one helper, in pages, messages and notifications) | Transaction #143, transaction #1, Update job #41, a bare #143 |
| The page and the dashboard card that list the jobs | Activity (URL `/transactions` stays) | Transactions |
| A date | through `<time data-ts>` and `time.js` (the browser's locale); keys `date`, `date-time`, `month-day`, `relative` | a Go layout in visible text |
| Times and dates | sans | mono |
| A file size | KiB, MiB | KB, MB |

Sentences (#1465): text shown to people is one whole sentence with placeholders, never joined from
fragments, in Go (`Sprintf("Moved %d devices to %s.", n, g)`, not `"Moved " + n + " devices"`) and in templ
alike. Messages live in one place per package. Details: [ground-rules](../dev/ground-rules.md#text-shown-to-people).

## Deviations from the prototype

The structure deviations S1-S7 (numbered in the design port plan, which is not in the repository) are, in short:

1. S1: `/styleguide` (the prototype's UI-states screen, open to every signed-in user) is linked from
   About and is no menu entry (#1106: a developer's page, not a task).
2. S2: the Columns chooser pins left or right (F5, P2).
3. S3: the policy live check can be paused (N3, N21).
4. S4: About is full width: the version band, the components as a 2x2 grid and the source line below. The effective configuration left About (#1114): Settings, Advanced lists it once, as one table of key, value and source (Container or Default), keys on one line; About links to it for admins.
5. S5: the phone drawer ends with a foot that stays in view while the list scrolls (the whole drawer scrolls on a screen too short for three rows): Account, What's new, the Light / Dark / Auto switch and Sign out; the avatar opens the account sheet, not the drawer (#1077).
6. S6: the live indicator and the connection banners only on pages that hold the event stream.
7. S7: the navigation shows each role the pages it may open (#1106); pages enforce their permission. The style guide
   continues below the prototype's screen with the component gallery (the screen itself is the
   prototype's to the pixel, the gallery starts where the prototype's page ends).
8. The device list's Restart and Delete use the shared `dlg-row` dialog; their triggers are links (`a`), not
   `formmethod="get"` buttons, because of the CSRF rule. The device's Delete is a dialog like Restart (#1123): the
   header's own dialog `dlg-device-delete` (written out in `devdelete.templ`, because `ui.Dialog` has no field for a
   checkbox) and the list's shared one carry one choice, "Also delete its backups" (off), and no acknowledgement; the
   link's target, the delete page, is the same dialog without JavaScript.
9. `font-variant-numeric: tabular-nums` is set where the prototype sets it (stat values, progress
   percentages), not on `body`.
10. Geist Mono ships without the box-drawing subset of the prototype bundle; the app draws no box
    characters.
11. Pages without a prototype screen (design plan 3.3: notices such as "Nothing to retry", the retry
    confirmation, backup view, prune, restore progress and others) are built from the
    components above (page header, card, confirmation card, banner, buttons); they have no
    pixel reference and are checked by their handler tests, e2e specs and the layout guards.
12. `main` has no 120 px bottom padding (the prototype's, from before the status bar). The body
    reserves the status bar plus one `--sp-16` gap, so a page ends one gap above the bar (#773).
13. `--color-control-border` is not in the prototype. Text inputs, selects, the file picker button, the default
    (outlined) buttons, the chips (`.chip`, #1095), the filled switch tracks in their off state (`.pwr .sw`, `.utoggle .sw`, `.uswitch .sw`: the fill marks the
    control, the knob keeps 3.5:1 or more on it) and the segment controls (`.seg`, `.useg`, frame and
    inner dividers) use it instead of `--color-border-strong`, because the prototype's border is 1.67:1
    (light) and 1.75:1 (dark) against the card surface, below the 3:1 that WCAG 2.2 SC 1.4.11 (Non-text
    Contrast) asks for the boundary of a UI component. The new values give 3.51:1 / 3.69:1 on the card surface
    and stay at 3.1:1 or more on the page and inset surfaces (light 3.22 on `--color-bg`, 3.13 on
    `--color-surface-2`; dark 3.95 on `--color-bg`, 3.44 on `--color-surface-2`). `--color-border-strong` is
    unchanged and still draws menu and dialog panels, tags, dashed drop zones and other
    decoration; card edges and dividers use the hairline `--color-border`. `design/v2` is not edited, so `make visual` reports these controls as a known difference
    (#829, #860). The radio cards `.rcard` keep `--color-border` (1.29:1) outside the update flow; inside it the release
    choice, the When card and the build choice use the control border (#1135). Open: the other `.rcard` (sign-in method) is below 3:1 still.
14. `--color-knob` and `--color-danger-solid-hover` are not in the prototype, and `--color-knob` is a theme token. The prototype's white knob is 2.66:1 on the dark accent track and 1.89:1 on the dark warn track, below the 3:1 of WCAG 1.4.11 (#1267): the dark knob is `#0b1015` (7.18:1 on the accent, 3.96:1 on the off track, 12.06:1 on the warn track), the light knob stays `#fff`. The prototype fills a hovered or pressed danger-solid button with `--color-danger`, which gives its white label 3.13:1 in dark, below the 4.5:1 of WCAG 1.4.3 (#1266): the fill is the darker `--color-danger-solid-hover` (7.57:1 light, 7.47:1 dark). `TestTokensEqualThePrototype` lists both in its `extra` map; `TestDesignSystemTokenTableEqualsStylesheet` checks both theme values against the Tokens table, which is what covers `--color-knob` now that it is not on the base `:root` block.
15. The text, link and fill pairs of design-references.md rows 29 to 43 are raised from AA to the 7:1 of WCAG 1.4.6 (#1269), so these tokens differ from the prototype: light `--color-text-2`, `--color-text-3`, `--color-accent`, `--color-accent-hover`, `--color-accent-fg`, `--color-ok-fg`, `--color-warn-fg`, `--color-danger-fg`, `--color-danger-solid`, `--color-neutral-fg`, `--color-term-dim`; dark `--color-text-3`, `--color-accent`, `--color-accent-hover`, `--color-danger-solid`; `--color-danger-solid-hover` (deviation 14) moves with its base, and the console placeholder is a 75 % mix of `--color-term-fg` (was 62 %). The hover fills keep today's step from their base (accent 0.06 light and 0.07 dark, danger-solid 0.05) and the label on them stays above 7:1. `TestTokensEqualThePrototype` lists the token names per theme in its `wcagAAA` maps and compares nothing else of them; their values are pinned by `TestDesignSystemTokenTableEqualsStylesheet` (the Tokens table above) and the pairs by `e2e/tests/wcag-aaa.spec.ts`. The ring inside a clipping container is 3 px wide, `--focus-inside-width` and `--focus-inside-offset` (row 56), for the same criterion family (2.4.13); `design/v2` is not edited.
