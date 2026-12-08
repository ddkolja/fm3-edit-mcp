package patch

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

const fogFixture = "../mcpserver/testdata/slot200-metallica-mop.syx"

// loadFixtureRaw decodes the real fw 13.00 dump into a raw_patch plus its
// original chunk payloads.
func loadFixtureRaw(t *testing.T) (*Decoded, [][]byte) {
	t.Helper()
	f, err := preset.Parse(filepath.Clean(fogFixture))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if !dec.CRCValid {
		t.Fatalf("fixture CRC invalid: stored=%04x computed=%04x", dec.StoredCRC, dec.ComputedCRC)
	}
	return dec, chunks
}

// chunkify splits a raw_patch back into device-shaped chunk payloads.
func chunkify(t *testing.T, raw []byte) [][]byte {
	t.Helper()
	packed := Encode16to3(raw)
	if len(packed)%ChunkBodyBytes != 0 {
		t.Fatalf("packed size %d is not a multiple of %d", len(packed), ChunkBodyBytes)
	}
	var out [][]byte
	for i := 0; i < len(packed); i += ChunkBodyBytes {
		out = append(out, append([]byte{0x00, 0x08}, packed[i:i+ChunkBodyBytes]...))
	}
	return out
}

func nameRegion() (int, int) {
	return 2 * PresetNameFirstWord, 2 * (PresetNameFirstWord + PresetNameMaxWords)
}

func TestSetPresetNameIsolation(t *testing.T) {
	dec, _ := loadFixtureRaw(t)
	raw := append([]byte(nil), dec.RawPatch...)
	orig := append([]byte(nil), raw...)

	if err := SetPresetName(raw, "Lead Test"); err != nil {
		t.Fatalf("SetPresetName: %v", err)
	}

	start, end := nameRegion()
	diffs := 0
	for i := range raw {
		if raw[i] == orig[i] {
			continue
		}
		diffs++
		inName := i >= start && i < end
		inCRC := i >= RawPatchCRCOffset && i < RawPatchCRCOffset+2
		if !inName && !inCRC {
			t.Fatalf("byte %d changed outside the name/CRC region: %02x -> %02x", i, orig[i], raw[i])
		}
	}
	if diffs > (end-start)+2 {
		t.Fatalf("too many diffs: %d > %d", diffs, (end-start)+2)
	}

	// The region is name bytes followed by at least one NUL, then zeros.
	for i := 0; i < len("Lead Test"); i++ {
		if raw[start+i] != "Lead Test"[i] {
			t.Fatalf("name byte %d = %q, want %q", i, raw[start+i], "Lead Test"[i])
		}
	}
	for i := start + len("Lead Test"); i < end; i++ {
		if raw[i] != 0 {
			t.Fatalf("byte %d = %02x, want 0x00 terminator", i, raw[i])
		}
	}
}

func TestSetPresetNameSurvivesReencode(t *testing.T) {
	dec, _ := loadFixtureRaw(t)
	raw := append([]byte(nil), dec.RawPatch...)

	if err := SetPresetName(raw, "Lead Test"); err != nil {
		t.Fatalf("SetPresetName: %v", err)
	}

	out := ReencodeRawPatch(raw, dec.Body)
	outDec, err := DecodeRawPatch(chunkify(t, out))
	if err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	if !outDec.CRCValid {
		t.Fatalf("CRC invalid after re-encode: stored=%04x computed=%04x", outDec.StoredCRC, outDec.ComputedCRC)
	}
	if got := outDec.StoredCRC; got != ComputeRawPatchCRC(outDec.RawPatch) {
		t.Fatalf("stored CRC %04x not the computed one", got)
	}
	name, err := PresetName(chunkify(t, out)[0])
	if err != nil {
		t.Fatalf("PresetName: %v", err)
	}
	if name != "Lead Test" {
		t.Fatalf("name = %q, want %q", name, "Lead Test")
	}
}

func TestSetPresetNameRejects(t *testing.T) {
	dec, _ := loadFixtureRaw(t)
	base := append([]byte(nil), dec.RawPatch...)

	raw := append([]byte(nil), base...)
	err := SetPresetName(raw, strings.Repeat("A", 32))
	if !errors.Is(err, ErrNameTooLong) {
		t.Fatalf("32-byte name: err = %v, want ErrNameTooLong", err)
	}
	if !bytes.Equal(raw, base) {
		t.Fatal("rejected name mutated the buffer")
	}

	raw = append([]byte(nil), base...)
	err = SetPresetName(raw, "Café")
	if !errors.Is(err, ErrNameNotASCII) {
		t.Fatalf("non-ASCII name: err = %v, want ErrNameNotASCII", err)
	}
	if !bytes.Equal(raw, base) {
		t.Fatal("rejected name mutated the buffer")
	}
}

func TestSetPresetName31Bytes(t *testing.T) {
	dec, _ := loadFixtureRaw(t)
	raw := append([]byte(nil), dec.RawPatch...)
	name := strings.Repeat("X", 31)

	if err := SetPresetName(raw, name); err != nil {
		t.Fatalf("31-byte name: %v", err)
	}
	start, _ := nameRegion()
	if string(raw[start:start+31]) != name {
		t.Fatalf("name bytes = %q", raw[start:start+31])
	}
	if raw[start+31] != 0 {
		t.Fatalf("byte 31 = %02x, want NUL terminator", raw[start+31])
	}
	if got := ComputeRawPatchCRC(raw); got != uint16(raw[RawPatchCRCOffset])|uint16(raw[RawPatchCRCOffset+1])<<8 {
		t.Fatalf("CRC field not recomputed: computed=%04x", got)
	}
}
