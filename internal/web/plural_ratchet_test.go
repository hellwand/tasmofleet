package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pluralCallCeiling is the number of plural( calls in the sources of this package. It only goes down (a change that converts calls lowers it; the test fails only when the number grows): a count
// text is written as one whole sentence per count form (msg.go), never as a noun with an "s" glued on (#1513,
// docs/dev/ground-rules.md, "Text shown to people"). When a call is converted, lower the number; the remaining
// ones (the count strips and cells, #1525) are converted by their own changes.
const pluralCallCeiling = 158

var pluralCall = regexp.MustCompile(`\bplural\(`)

// pluralCalls counts the calls in a source: the definition and comment lines are not calls.
func pluralCalls(src string) int {
	n := 0
	for _, line := range strings.Split(src, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "//") || strings.HasPrefix(t, "func plural(") {
			continue
		}
		n += len(pluralCall.FindAllString(line, -1))
	}
	return n
}

// Why (#1513): plural() adds an "s" to a noun, so a translation cannot reach the whole sentence and a noun with
// a different plural form comes out wrong. It stays for the texts that have not been converted yet, and this
// test stops it from growing: a new text takes one sentence per count form from msg.go.
func TestPluralDoesNotGrow(t *testing.T) {
	var files []string
	for _, pat := range []string{"*.go", "*.templ"} {
		m, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 50 {
		t.Fatalf("only %d files found: the glob does not see the sources", len(files))
	}
	total := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "_templ.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		total += pluralCalls(string(b))
	}
	if total > pluralCallCeiling {
		t.Errorf("internal/web has %d plural( calls, the ceiling is %d: write the new text as one sentence per count form in msg.go", total, pluralCallCeiling)
	}
}

// Why: the count above is a regular expression over source lines; one that matches nothing would pass for ever.
func TestPluralCallsAreCounted(t *testing.T) {
	src := "func plural(n any, noun string) string {\n// plural() is what the comment names\n\tx := plural(1, \"a\") + plural(2, \"b\")\n\t{ plural(len(c), \"file\") }\n\ty := pluralize(3)\n"
	if got := pluralCalls(src); got != 3 {
		t.Errorf("counted %d, want 3 (two calls on a line, one in a template, no definition, comment or longer name)", got)
	}
}
