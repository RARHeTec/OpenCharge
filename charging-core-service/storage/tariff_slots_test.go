package storage

import (
	"fmt"
	"strings"
	"testing"
)

// TestSplitObjectsKeepsSlotNumbers guards the tariff JSON reader: a past bug
// included the leading comma in every object after the first, so parseSlot
// could not match the "slot" key and silentlydefaulted every slot to 0. That
// made every bill hit tariff_version_missing even with valid snapshots.
func TestSplitObjectsKeepsSlotNumbers(t *testing.T) {
	var parts []string
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < 48; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, `{"slot": %d, "price": "0.60000"}`, i)
	}
	b.WriteByte(']')
	parts = splitObjects(b.String())

	if len(parts) != 48 {
		t.Fatalf("split into %d objects, want 48", len(parts))
	}
	for i, part := range parts {
		slot := parseSlot(part)
		if slot.Slot != i {
			t.Fatalf("object %d parsed as slot %d (raw %q)", i, slot.Slot, part)
		}
		if got := slot.Price.String(); got != "0.60000" {
			t.Fatalf("object %d price = %s", i, got)
		}
	}
}
