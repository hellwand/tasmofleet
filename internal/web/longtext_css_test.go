package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Why: a device name with no break opportunity once made pages 802 px wide at 375 and pushed a
// dialog's Close button out of its frame. The cure is one shared rule at the end of the
// stylesheet (the e2e test long-name-overflow measures the pages); this keeps that rule and the
// two things that undo it: a rule that is no longer zero-specificity (it would then beat the
// specific rules of a component), and a phone device name cut with an ellipsis instead of wrapped.
// The dialogs (ui.Dialog, dialog.udlg) are part of a page's content inside <main>, so their title
// and body text are among the headings and paragraphs the shared rule wraps.
func TestStylesheetWrapsLongUnbreakableText(t *testing.T) {
	raw, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_, shared, ok := strings.Cut(string(raw), "==== long unbreakable text")
	if !ok {
		t.Fatal("the shared long-text block is gone from app.css")
	}

	rule := regexp.MustCompile(`(?s):where\(main\b[^)]*\)\s*:where\(([^)]*)\)[^{}]*\{([^}]*)\}`).FindStringSubmatch(shared)
	if rule == nil {
		t.Fatal("the long-text block has no :where(main ...) :where(...) rule: a page's prose would widen it again")
	}
	targets := map[string]bool{}
	for _, s := range strings.Split(rule[1], ",") {
		targets[strings.TrimSpace(s)] = true
	}
	for _, el := range []string{"h1", "h2", "h3", "p", "li", "dd", "summary", "legend", "small"} {
		if !targets[el] {
			t.Errorf("%s is missing from the elements the long-text rule wraps", el)
		}
	}
	if !regexp.MustCompile(`overflow-wrap:\s*anywhere`).MatchString(rule[2]) {
		t.Error("the long-text rule does not set overflow-wrap: anywhere")
	}

	// the phone rule that cuts a name with an ellipsis (#67 #70) comes earlier; the block lifts it
	// for the name in a phone card, which is the row's identifier and must stay readable
	phone := regexp.MustCompile(`(?s)table\.dense td\.p1 > a\s*[,{][^{}]*\{([^}]*)\}`).FindStringSubmatch(shared)
	if phone == nil {
		t.Fatal("the long-text block no longer lets a phone card's device name (table.dense td.p1 > a) wrap")
	}
	for _, want := range []string{`text-overflow:\s*clip`, `white-space:\s*normal`, `overflow-wrap:\s*anywhere`} {
		if !regexp.MustCompile(want).MatchString(phone[1]) {
			t.Errorf("table.dense td.p1 > a in the long-text block lacks %s: a long device name would be cut", strings.ReplaceAll(want, `:\s*`, ": "))
		}
	}
}
