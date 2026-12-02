package web

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hellwand/tasmofleet/internal/policy"
	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// importedNote is the note sysconfig stores on the version it imports from the old configuration variable
// (sysconfig.importNote). The page shows words, never that text; TestPolicyHistoryShowsNoInternalNames imports through
// the real ImportLegacy, so it fails when the two drift apart.
const importedNote = "imported from POLICY_RULES"

// noteText is a version's stored note as people read it.
func noteText(note string) string {
	if note == importedNote {
		return "Imported from the configuration file"
	}
	return note
}

// changeText is one difference between two versions as a sentence for people.
//
// sysconfig.RuleChange.Detail is written for the audit log: Go-quoted values, "->" and the names the code uses. It is
// stored, so it is never changed; the words are made here, at display time. When Detail is not what this function
// reads (a new field in sysconfig), the row shows the stored text instead of nothing.
func changeText(c sysconfig.RuleChange) string {
	switch c.Kind {
	case "added":
		if want, ok := strings.CutPrefix(c.Detail, "expected "); ok && want != "" {
			return "Expected value set to " + want
		}
		return "Added"
	case "removed":
		if want, ok := strings.CutPrefix(c.Detail, "expected "); ok && want != "" {
			return "Removed (expected value " + want + ")"
		}
		return "Removed"
	}
	if words, ok := changedWords(c.Detail); ok {
		return words
	}
	kind := map[string]string{"changed": "Changed"}[c.Kind]
	if kind == "" {
		kind = c.Kind
	}
	if c.Detail != "" {
		return kind + ": " + c.Detail
	}
	return kind
}

// delta is one field of a changed rule: what it was and what it is now.
type delta struct {
	label    string // the label specDelta writes: "expected", "state", "families" ...
	from, to string
	list     bool // from and to are the inside of "[a,b]"
}

// scopeLabels are the lists of a rule's scope, in the order the page shows them.
var scopeLabels = []string{"families", "tags", "devices", "except"}

// wordOrder is the order of the sentence parts: what the rule is, what it expects, where it applies, how it is
// rated, whether it runs, and the note. specDelta sorts its parts alphabetically, which reads like a dictionary.
var wordOrder = []string{"name", "command", "expected", "families", "tags", "devices", "except", "severity", "state", "note"}

// changedWords turns the Detail of a changed rule into one line; ok is false when the text is not one that
// sysconfig.specDelta writes.
func changedWords(detail string) (string, bool) {
	ds, ok := parseDeltas(detail)
	if !ok || len(ds) == 0 {
		return "", false
	}
	slices.SortStableFunc(ds, func(a, b delta) int { return slices.Index(wordOrder, a.label) - slices.Index(wordOrder, b.label) })
	parts := make([]string, 0, len(ds))
	for _, d := range ds {
		parts = append(parts, deltaWords(d))
	}
	return strings.Join(parts, " · "), true
}

func deltaWords(d delta) string {
	none := func(s string) string {
		if s == "" {
			return "(none)"
		}
		return s
	}
	quoted := func(s string) string {
		if s == "" {
			return "(none)"
		}
		return "“" + s + "”"
	}
	switch d.label {
	case "expected":
		return "Expected value " + none(d.from) + " → " + none(d.to)
	case "state":
		if d.to == "disabled" {
			return "Disabled"
		}
		return "Enabled"
	case "severity":
		return "Level " + policy.SeverityLabel(d.from) + " → " + policy.SeverityLabel(d.to)
	case "command":
		return "Command " + quoted(d.from) + " → " + quoted(d.to)
	case "name":
		return "Name " + quoted(d.from) + " → " + quoted(d.to)
	case "note":
		return "Note " + quoted(d.from) + " → " + quoted(d.to)
	}
	// A scope list: families, tags, devices, except.
	label := strings.ToUpper(d.label[:1]) + d.label[1:]
	return label + " " + none(strings.ReplaceAll(d.from, ",", ", ")) + " → " + none(strings.ReplaceAll(d.to, ",", ", "))
}

// parseDeltas reads the parts of a specDelta text: `label "from" -> "to"` for a value and `label [a,b] -> [c]` for a
// list, joined by "; ". A value is Go-quoted, so a "; " or "->" inside it cannot be mistaken for a separator.
func parseDeltas(s string) ([]delta, bool) {
	var out []delta
	for s != "" {
		sp := strings.IndexByte(s, ' ')
		if sp < 0 {
			return nil, false
		}
		label, rest := s[:sp], s[sp+1:]
		if !slices.Contains(wordOrder, label) {
			return nil, false
		}
		d := delta{label: label}
		var ok bool
		if slices.Contains(scopeLabels, label) {
			d.list = true
			d.from, d.to, rest, ok = cutLists(rest)
		} else {
			d.from, d.to, rest, ok = cutQuoted(rest)
		}
		if !ok {
			return nil, false
		}
		out = append(out, d)
		if rest == "" {
			break
		}
		var found bool
		if s, found = strings.CutPrefix(rest, "; "); !found {
			return nil, false
		}
	}
	return out, true
}

// cutQuoted reads `"from" -> "to"` off the front of s.
func cutQuoted(s string) (from, to, rest string, ok bool) {
	q, err := strconv.QuotedPrefix(s)
	if err != nil {
		return "", "", "", false
	}
	if from, err = strconv.Unquote(q); err != nil {
		return "", "", "", false
	}
	s, found := strings.CutPrefix(s[len(q):], " -> ")
	if !found {
		return "", "", "", false
	}
	if q, err = strconv.QuotedPrefix(s); err != nil {
		return "", "", "", false
	}
	if to, err = strconv.Unquote(q); err != nil {
		return "", "", "", false
	}
	return from, to, s[len(q):], true
}

// cutLists reads `[a,b] -> [c]` off the front of s. The second list ends at the first "]" followed by "; " and the label
// of the next part, or at the last "]" of the text.
func cutLists(s string) (from, to, rest string, ok bool) {
	s, found := strings.CutPrefix(s, "[")
	if !found {
		return "", "", "", false
	}
	from, s, found = strings.Cut(s, "] -> [")
	if !found {
		return "", "", "", false
	}
	end := -1
	for _, l := range wordOrder {
		if i := strings.Index(s, "]; "+l+" "); i >= 0 && (end < 0 || i < end) {
			end = i
		}
	}
	if end < 0 {
		if !strings.HasSuffix(s, "]") {
			return "", "", "", false
		}
		end = len(s) - 1
	}
	return from, s[:end], s[end+1:], true
}
