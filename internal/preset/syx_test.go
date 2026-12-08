package preset

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

const vendorPreset = "/Users/nikolai/Documents/My music/Presets/Fractal FM3/Metal_Legends_Pack_II_for_Fractal_FM3/FM3_FM9 Presets/419_TC Metal Legends II - 1.syx"

func TestParseVendorPresetByteIdentical(t *testing.T) {
	if _, err := os.Stat(vendorPreset); err != nil {
		t.Skip("vendor preset not present:", err)
	}
	raw, err := os.ReadFile(vendorPreset)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ParseBytes(filepath.Base(vendorPreset), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Bytes(); !bytes.Equal(got, raw) {
		t.Fatalf("rebuild mismatch: got %d bytes, want %d", len(got), len(raw))
	}
	if len(f.Chunks) != 8 {
		t.Fatalf("expected 8 chunks, got %d", len(f.Chunks))
	}
	if f.BodyLength() != 8*3064 {
		t.Logf("body=%d chunk=%d", f.BodyLength(), len(f.Chunks[0].Payload))
	}
}

func TestRejectsFirmwareFile(t *testing.T) {
	fw := "/Users/nikolai/Downloads/FM3/fm3_dsp_rel_13p0/fm3_dsp_rel_13p00.syx"
	if _, err := os.Stat(fw); err != nil {
		t.Skip("firmware file not present")
	}
	if _, err := Parse(fw); err == nil {
		t.Fatal("firmware file must not parse as a preset")
	}
}

func TestRejectsTruncated(t *testing.T) {
	raw := []byte{0xF0, 0x00, 0x01, 0x74, 0x11, 0x77, 0x03}
	if _, err := ParseBytes("trunc", raw); err == nil {
		t.Fatal("expected error for truncated stream")
	}
}
