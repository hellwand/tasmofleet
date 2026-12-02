package web

import (
	"strings"
	"testing"

	"github.com/hellwand/tasmofleet/internal/sysconfig"
)

// Why (#1144): the diff of two rule lists is built for the audit log (straight quotes, "->", field names of the
// code). The page turns it into words at display time; this table builds every change through the real
// sysconfig.DiffSpecs, so a change of its format breaks here and not on a customer's history page. A value the
// parser cannot read must stay readable (the raw text), never vanish.
func TestChangeTextSaysEachChangeInWords(t *testing.T) {
	base := sysconfig.RuleSpec{ID: "9f3c2a10", Name: "Flash wear", Command: "SaveData", Want: "60", Severity: "warn", Families: []string{"esp32*"}}
	with := func(f func(*sysconfig.RuleSpec)) sysconfig.RuleSpec {
		s := base
		s.Families = append([]string(nil), base.Families...)
		f(&s)
		return s
	}
	tests := []struct {
		name string
		a, b []sysconfig.RuleSpec
		want string
	}{
		{"added", nil, []sysconfig.RuleSpec{base}, "Expected value set to 60"},
		{"removed", []sysconfig.RuleSpec{base}, nil, "Removed (expected value 60)"},
		{"expected value", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Want = "300" })}, "Expected value 60 → 300"},
		{"expected value cleared", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Want = "" })}, "Expected value 60 → (none)"},
		{"disabled", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Disabled = true })}, "Disabled"},
		{"enabled", []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Disabled = true })}, []sysconfig.RuleSpec{base}, "Enabled"},
		{"severity", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Severity = "info" })}, "Level Required → Advisory"},
		{"name", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Name = "Wear" })}, "Name “Flash wear” → “Wear”"},
		{"name set", []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Name = "" })}, []sysconfig.RuleSpec{base}, "Name (none) → “Flash wear”"},
		{"command", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Command = "TelePeriod" })}, "Command “SaveData” → “TelePeriod”"},
		{"note", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Note = "keep it" })}, "Note (none) → “keep it”"},
		{"note with quotes and a separator", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Note = `say "hi"; then -> go` })}, `Note (none) → “say "hi"; then -> go”`},
		{"scope", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Families = []string{"esp32*", "esp8266*"}; s.Tags = []string{"kitchen"} })}, "Families esp32* → esp32*, esp8266* · Tags (none) → kitchen"},
		{"scope emptied", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Families = nil })}, "Families esp32* → (none)"},
		{"several fields", []sysconfig.RuleSpec{base}, []sysconfig.RuleSpec{with(func(s *sysconfig.RuleSpec) { s.Want = "1"; s.Disabled = true; s.Note = "n" })}, "Expected value 60 → 1 · Disabled · Note (none) → “n”"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ch := sysconfig.DiffSpecs(tc.a, tc.b)
			if len(ch) != 1 {
				t.Fatalf("DiffSpecs: %d changes: %+v", len(ch), ch)
			}
			if got := changeText(ch[0]); got != tc.want {
				t.Errorf("changeText = %q, want %q (detail %q)", got, tc.want, ch[0].Detail)
			}
		})
	}
	// The words come from a text made for machines. When that text is not what the parser expects, the row must
	// still say what changed (the raw text), and must never be empty or half-translated.
	t.Run("an unreadable detail stays visible", func(t *testing.T) {
		got := changeText(sysconfig.RuleChange{Kind: "changed", Detail: "mood bright -> dark"})
		if !strings.Contains(got, "mood bright -> dark") {
			t.Errorf("an unknown detail got lost: %q", got)
		}
		if got := changeText(sysconfig.RuleChange{Kind: "added"}); got != "Added" {
			t.Errorf("an added rule without an expected value reads %q", got)
		}
	})
}
