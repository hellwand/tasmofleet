package inventory

import "github.com/hellwand/tasmofleet/internal/model"

// MaxTags and MaxTagLen are the limits of a device's tags, for callers that name them in a message. The rule
// itself stays in one place (normaliseTags); these are its numbers.
const (
	MaxTags   = maxTags
	MaxTagLen = maxTagLen
)

// NormaliseTags is the tag rule of every stored device: trimmed, empty and repeated tags dropped (the first
// stays), at most MaxTags tags of at most MaxTagLen characters, no control characters. A violation wraps
// ErrInvalid. A caller that builds a tag list (the bulk edit) uses it to say what it would store.
func NormaliseTags(tags []string) ([]string, error) { return normaliseTags(tags) }

// Check reports what Create, Update and UpdateIf would store for d: the device as validate normalises it, or
// the error that refuses it (wrapping ErrInvalid). It stores, audits, publishes and contacts nothing, so a
// preview and the save that follows judge a device by the same rule. d is a copy: the caller's slices are
// not touched.
func (m *Manager) Check(d model.Device) (model.Device, error) {
	err := m.validate(&d)
	return d, err
}
