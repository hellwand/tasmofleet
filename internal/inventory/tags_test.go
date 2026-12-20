package inventory

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Why: the bulk edit shows "before -> after" in a preview and saves in a second step. Both must judge a device
// by what the store would do, so Check returns the normalised device (what would be stored) or the refusal,
// and writes, audits and publishes nothing: a refused device must not leave a failed device.update row just
// because it was looked at.
func TestCheckIsAnUnrecordedDryRunOfTheStoreRule(t *testing.T) {
	m, st, al, h := newSvc(t)
	ctx := context.Background()
	id, err := m.Create(ctx, "t", dev("lamp", "172.31.13.10"))
	if err != nil {
		t.Fatal(err)
	}
	rows, events := len(al.events), len(h.got)
	stored, _ := m.Get(ctx, id)

	next := stored
	next.Tags = []string{" b ", "a", "b", ""}
	got, err := m.Check(next)
	if err != nil || !slices.Equal(got.Tags, []string{"b", "a"}) {
		t.Fatalf("Check = %v, %v; want the normalised tags [b a]", got.Tags, err)
	}
	if !slices.Equal(next.Tags, []string{" b ", "a", "b", ""}) {
		t.Fatalf("the caller's slice was changed: %q", next.Tags)
	}

	outside := stored
	outside.Address = "8.8.8.8"
	if _, err := m.Check(outside); !errors.Is(err, ErrOutsideNetwork) {
		t.Fatalf("an address outside the networks: %v", err)
	}
	many := stored
	for i := range MaxTags + 1 {
		many.Tags = append(many.Tags, "t"+string(rune('A'+i)))
	}
	if _, err := m.Check(many); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%d tags: %v", len(many.Tags), err)
	}

	after, err := st.GetDevice(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(after.Tags, stored.Tags) {
		t.Fatal("Check wrote a device")
	}
	if len(al.events) != rows || len(h.got) != events {
		t.Fatalf("Check audited or published: %d rows, %d events", len(al.events)-rows, len(h.got)-events)
	}
}
