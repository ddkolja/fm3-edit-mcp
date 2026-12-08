package patch

import (
	"bytes"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

func splitFrames(t *testing.T, dump []byte) [][]byte {
	t.Helper()
	frames, rest := sysex.SplitStream(dump)
	if len(rest) != 0 {
		t.Fatalf("trailing bytes: %d", len(rest))
	}
	return frames
}

// RetargetDump must touch only the 0x77 header: the chunk frames carry the
// device's own prefixes and the footer covers the raw patch, so both are copied.
func TestRetargetDumpChangesOnlyHeader(t *testing.T) {
	raw := make([]byte, 16384)
	for i := range raw {
		raw[i] = byte(i % 251)
	}
	raw[0], raw[1] = 0x55, 0xAA // PresetNameMagic, so the name lookup is meaningful
	dump, err := BuildDump(raw, 200)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := RetargetDumpToEditBuffer(dump)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != len(dump) {
		t.Fatalf("length changed: %d -> %d", len(dump), len(moved))
	}
	a := splitFrames(t, dump)
	b := splitFrames(t, moved)
	if len(a) != len(b) {
		t.Fatalf("frame count changed: %d -> %d", len(a), len(b))
	}
	for i := range a {
		if i == 0 {
			if bytes.Equal(a[i], b[i]) {
				t.Fatal("header frame should change")
			}
			continue
		}
		if !bytes.Equal(a[i], b[i]) {
			t.Fatalf("frame %d changed but must be copied verbatim", i)
		}
	}
	// The rewritten header must address the edit buffer.
	if b[0][6] != 0x7F || b[0][7] != 0x7F {
		t.Fatalf("header not retargeted: % x", b[0])
	}
}
