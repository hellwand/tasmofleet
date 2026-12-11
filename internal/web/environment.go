package web

import (
	"slices"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// environmentLabel is the word the pages show for an environment (#1335): the options of the Edit page's select,
// and the one place every other page takes the full word from.
func environmentLabel(e model.Environment) string {
	switch e {
	case model.EnvProduction:
		return "Production"
	case model.EnvDevelopment:
		return "Development"
	case model.EnvLab:
		return "Lab"
	}
	return string(e)
}

// envCode is the short code a tag shows for an environment (#1335); the full word is environmentLabel.
func envCode(e model.Environment) string {
	switch e {
	case model.EnvProduction:
		return "PROD"
	case model.EnvDevelopment:
		return "DEV"
	case model.EnvLab:
		return "LAB"
	}
	return ""
}

// envTag is the environment of a device as a tag (#1335): in the list row, on the phone card and in the device header.
// The code is the visible text, the full word follows for a screen reader (Long) and as the hover hint; production is the
// emphasized one, development and lab the muted tag. A value outside the three (none in a real store, the schema refuses
// it) draws nothing.
func envTag(e model.Environment) templ.Component {
	if !e.Valid() {
		return templ.NopComponent
	}
	return ui.TagOf(ui.TagData{Label: envCode(e), Long: environmentLabel(e), Title: environmentLabel(e), Strong: e == model.EnvProduction})
}

// envOf reads an environment parameter: one of the three, or "" (All) for anything else, so a typo or an old link does
// not hide the whole fleet and does not travel with the page's links (as a stale ?chip= does).
func envOf(v string) model.Environment {
	if e := model.Environment(v); e.Valid() {
		return e
	}
	return ""
}

// envRank is the place of an environment in the display order (production, development, lab), -1 for any other value.
func envRank(e model.Environment) int { return slices.Index(model.Environments(), e) }
