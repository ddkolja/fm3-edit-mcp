package recipe

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

const applyFixture = "../mcpserver/testdata/slot200-metallica-mop.syx"

// loadApplyFixture returns the raw_patch of the Amp-bearing test preset.
func loadApplyFixture(t *testing.T) []byte {
	t.Helper()
	if _, err := os.Stat(applyFixture); err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	f, err := preset.Parse(filepath.Clean(applyFixture))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return append([]byte(nil), dec.RawPatch...)
}

// decodeApplied re-splits an applied raw_patch into chunk payloads and decodes
// it the way the CLI/MCP side will read the result back.
func decodeApplied(t *testing.T, raw []byte) *patch.Decoded {
	t.Helper()
	packed := patch.Encode16to3(raw)
	if len(packed)%patch.ChunkBodyBytes != 0 {
		t.Fatalf("packed size %d is not a multiple of %d", len(packed), patch.ChunkBodyBytes)
	}
	var chunks [][]byte
	for i := 0; i < len(packed); i += patch.ChunkBodyBytes {
		chunks = append(chunks, append([]byte{0x00, 0x08}, packed[i:i+patch.ChunkBodyBytes]...))
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("re-decode applied patch: %v", err)
	}
	return dec
}

func mustParse(t *testing.T, doc string) Recipe {
	t.Helper()
	r, err := Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("Parse(%s): %v", doc, err)
	}
	return r
}

func ampChannel(t *testing.T, b body.Body, ch string) body.ChannelData {
	t.Helper()
	for _, blk := range b.Blocks {
		if blk.Block != "Amp" {
			continue
		}
		c, ok := blk.Channels[ch]
		if !ok {
			t.Fatalf("Amp has no channel %s", ch)
		}
		return c
	}
	t.Fatal("Amp block missing from decoded body")
	return body.ChannelData{}
}

func near(got, want float64) bool { return math.Abs(got-want) < 0.01 }

func TestApplyWritesNameAmpTypeAndCRC(t *testing.T) {
	raw := loadApplyFixture(t)
	rec := mustParse(t, `{"name":"Lead Test","amp":{"channel":0,"type":"USA MK IIC+ Bright","drive":6}}`)

	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	dec := decodeApplied(t, out)
	if !dec.CRCValid {
		t.Fatalf("CRC invalid after Apply: stored=%04x computed=%04x", dec.StoredCRC, dec.ComputedCRC)
	}
	name, err := patch.PresetName(append([]byte{0x00, 0x08}, patch.Encode16to3(out)[:patch.ChunkBodyBytes]...))
	if err != nil {
		t.Fatalf("PresetName: %v", err)
	}
	if name != "Lead Test" {
		t.Fatalf("name = %q, want %q", name, "Lead Test")
	}
	ch := ampChannel(t, body.Decode(dec.Body), "A")
	if ch.TypeID != 22 {
		t.Fatalf("amp channel A type_id = %d, want 22 (%q)", ch.TypeID, "USA MK IIC+ Bright")
	}
	if !near(ch.Drive, 6) {
		t.Fatalf("amp channel A drive = %v, want ~6", ch.Drive)
	}
}

func TestApplyKeepsUntouchedBlocksAndChannels(t *testing.T) {
	raw := loadApplyFixture(t)
	before := body.Decode(decodeApplied(t, raw).Body)
	rec := mustParse(t, `{"name":"Lead Test","amp":{"channel":0,"type":"USA MK IIC+ Bright","drive":6}}`)

	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	after := body.Decode(decodeApplied(t, out).Body)
	if len(before.Blocks) != len(after.Blocks) {
		t.Fatalf("block count changed: %d -> %d", len(before.Blocks), len(after.Blocks))
	}
	for i := range before.Blocks {
		b, a := before.Blocks[i], after.Blocks[i]
		if b.Block != "Amp" {
			if !reflect.DeepEqual(b, a) {
				t.Fatalf("block %d (%s) changed:\nbefore %+v\nafter  %+v", i, b.Block, b, a)
			}
			continue
		}
		for _, ch := range []string{"B", "C", "D"} {
			if !reflect.DeepEqual(b.Channels[ch], a.Channels[ch]) {
				t.Fatalf("Amp channel %s changed: before %+v after %+v", ch, b.Channels[ch], a.Channels[ch])
			}
		}
	}
}

func TestApplyAppliesParamsBeforeAmp(t *testing.T) {
	raw := loadApplyFixture(t)
	// Param index 2 of the Amp is Drive; the amp section must win because it is
	// applied after the indexed params.
	rec := mustParse(t, `{"params":[{"block":"Amp","channel":0,"index":2,"value":4.5}],"amp":{"channel":0,"drive":7}}`)

	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	ch := ampChannel(t, body.Decode(decodeApplied(t, out).Body), "A")
	if !near(ch.Drive, 7) {
		t.Fatalf("drive = %v, want ~7 (amp section applied after params)", ch.Drive)
	}
}

func TestApplyWritesSceneChannelAndBypass(t *testing.T) {
	raw := loadApplyFixture(t)
	before := body.Decode(decodeApplied(t, raw).Body)
	var target body.Block
	for _, blk := range before.Blocks {
		if len(blk.SceneChannels) == 8 && len(blk.SceneBypass) == 8 && blk.SceneChannels[2] != "B" {
			target = blk
			break
		}
	}
	if target.Block == "" {
		t.Skip("fixture has no block parked off channel B in scene 2")
	}
	wantBypass := !target.SceneBypass[2]
	rec := mustParse(t, fmt.Sprintf(
		`{"scenes":[{"scene":2,"channels":{%q:"B"},"bypass":{%q:%t}}]}`,
		target.Block, target.Block, wantBypass))

	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	after := body.Decode(decodeApplied(t, out).Body)
	found := false
	for _, blk := range after.Blocks {
		if blk.Block != target.Block {
			continue
		}
		found = true
		if got := blk.SceneChannels[2]; got != "B" {
			t.Fatalf("%s scene 2 channel = %q, want B", target.Block, got)
		}
		if got := blk.SceneBypass[2]; got != wantBypass {
			t.Fatalf("%s scene 2 bypass = %v, want %v", target.Block, got, wantBypass)
		}
	}
	if !found {
		t.Fatalf("block %s missing after Apply", target.Block)
	}
}

func TestApplyUnknownTypeLeavesInputUnmodified(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	rec := mustParse(t, `{"amp":{"channel":0,"type":"No Such Amp"}}`)

	_, err := Apply(raw, rec)
	if err == nil {
		t.Fatal("expected an error for an unknown catalog type")
	}
	if !strings.HasPrefix(err.Error(), "UNKNOWN_TYPE:") {
		t.Fatalf("error = %q, want UNKNOWN_TYPE: prefix", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch on an unknown type")
	}
}

func TestApplyUnknownBlockLeavesInputUnmodified(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	rec := mustParse(t, `{"params":[{"block":"No Such Block","channel":0,"index":2,"value":5}]}`)

	_, err := Apply(raw, rec)
	if !errors.Is(err, body.ErrBlockNotFound) {
		t.Fatalf("err = %v, want ErrBlockNotFound", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch on an unknown block")
	}
}

func TestApplyDoesNotMutateInputOnSuccess(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	rec := mustParse(t, `{"name":"Lead Test","amp":{"channel":0,"drive":6}}`)

	if _, err := Apply(raw, rec); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch")
	}
}

func TestApplyNameOnlyKeepsBody(t *testing.T) {
	raw := loadApplyFixture(t)
	before := decodeApplied(t, raw).Body
	rec := mustParse(t, `{"name":"Renamed"}`)

	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	dec := decodeApplied(t, out)
	if !dec.CRCValid {
		t.Fatalf("CRC invalid after a name-only Apply: stored=%04x computed=%04x", dec.StoredCRC, dec.ComputedCRC)
	}
	if !bytes.Equal(before, dec.Body) {
		t.Fatal("name-only recipe changed the decompressed body")
	}
}
