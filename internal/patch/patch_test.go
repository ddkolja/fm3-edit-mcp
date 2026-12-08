package patch

import (
	"os"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

const dump200 = "/tmp/fm3-200.syx"

func TestDecodeRealDump(t *testing.T) {
	if _, err := os.Stat(dump200); err != nil {
		t.Skip("no hardware dump at", dump200)
	}
	f, err := preset.Parse(dump200)
	if err != nil {
		t.Fatal(err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	d, err := DecodeRawPatch(chunks)
	if err != nil {
		t.Fatal(err)
	}
	if !d.CRCValid {
		t.Fatalf("CRC mismatch: stored=%04x computed=%04x", d.StoredCRC, d.ComputedCRC)
	}
	if d.Empty {
		t.Fatal("preset container reports empty")
	}
	t.Logf("raw=%d decomp=%d comp=%d body=%d", len(d.RawPatch), d.DecompSize, d.CompSize, len(d.Body))
	name, err := PresetName(f.Chunks[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("name=%q", name)
	if name == "" {
		t.Fatal("empty preset name")
	}
}

func TestDecode3to16RoundTrip(t *testing.T) {
	raw := make([]byte, 2048)
	for i := range raw {
		raw[i] = byte(i * 7)
	}
	packed := Encode16to3(raw)
	back := Decode3to16(packed)
	for i := range raw {
		if back[i] != raw[i] {
			t.Fatalf("byte %d: %02x != %02x", i, back[i], raw[i])
		}
	}
}

func TestRoundTripReencode(t *testing.T) {
	if _, err := os.Stat(dump200); err != nil {
		t.Skip("no hardware dump")
	}
	f, err := preset.Parse(dump200)
	if err != nil {
		t.Fatal(err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	d, err := DecodeRawPatch(chunks)
	if err != nil {
		t.Fatal(err)
	}
	raw2 := ReencodeRawPatch(d.RawPatch, d.Body)
	d2, err := DecodeRawPatch([][]byte{append([]byte{0, 0}, Encode16to3(raw2)[:3072]...)})
	if err == nil && d2 != nil {
		t.Log("partial decode unexpectedly ok")
	}
	full := Encode16to3(raw2)
	frames := [][]byte{}
	for i := 0; i < 8; i++ {
		p := append([]byte{byte(i), 0}, full[i*3072:(i+1)*3072]...)
		frames = append(frames, p)
	}
	d3, err := DecodeRawPatch(frames)
	if err != nil {
		t.Fatal(err)
	}
	if !d3.CRCValid {
		t.Fatalf("reencoded CRC invalid: %04x vs %04x", d3.StoredCRC, d3.ComputedCRC)
	}
	if len(d3.Body) != len(d.Body) {
		t.Fatalf("body length %d != %d", len(d3.Body), len(d.Body))
	}
	for i := range d.Body {
		if d3.Body[i] != d.Body[i] {
			t.Fatalf("body byte %d differs", i)
		}
	}
	out, err := BuildDump(raw2, 200)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rebuilt .syx: %d bytes (original %d)", len(out), len(f.Bytes()))
}
