package web

import "github.com/hellwand/tasmofleet/internal/model"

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
