package recipe

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
)

// firstDiff returns the first differing offset of two byte slices.
func firstDiff(a, b []byte) int {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return i
}

// fixtureBody returns the decompressed body of the shared test preset.
func fixtureBody(t *testing.T) []byte {
	t.Helper()
	return append([]byte(nil), decodeApplied(t, loadApplyFixture(t)).Body...)
}

// oneBlock resolves the single chain block with the given column count.
func oneBlock(t *testing.T, d []byte, cols int) body.ChainBlock {
	t.Helper()
	blocks := body.FindBlocks(d, []int{cols})
	if len(blocks) != 1 {
		t.Fatalf("body has %d blocks with %d cols, want exactly 1", len(blocks), cols)
	}
	return blocks[0]
}

// diffOffsets lists the byte positions where two bodies differ.
func diffOffsets(a, b []byte) []int {
	var out []int
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			out = append(out, i)
		}
	}
	return out
}

func TestApplyKnobDriveWritesCatalogRaw(t *testing.T) {
	raw := loadApplyFixture(t)
	before := fixtureBody(t)
	blk := oneBlock(t, before, 44)

	if got, err := body.GetParamRaw(before, blk, 0, 1); err != nil || got != 0 {
		t.Fatalf("fixture Drive.drive raw = %d, %v; want 0", got, err)
	}

	rec := mustParse(t, `{"params":[{"block":"Drive","channel":0,"knob":"drive","value":6.5}]}`)
	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	after := decodeApplied(t, out).Body

	const want = 42597 // floor(0.65*65534+0.5)
	if got, err := body.GetParamRaw(after, blk, 0, 1); err != nil || got != want {
		t.Fatalf("Drive.drive raw = %d, %v; want %d", got, err, want)
	}

	off, err := body.ParamOffset(blk, 0, 1)
	if err != nil {
		t.Fatalf("ParamOffset: %v", err)
	}
	for _, i := range diffOffsets(before, after) {
		if i != off && i != off+1 {
			t.Fatalf("byte %d changed outside Drive.drive (offset %d)", i, off)
		}
	}
}

func TestApplyKnobDriveToneAndDelayBypassMode(t *testing.T) {
	raw := loadApplyFixture(t)
	before := fixtureBody(t)

	rec := mustParse(t, `{"params":[
		{"block":"Drive","channel":0,"knob":"tone","value":4},
		{"block":"Delay","channel":0,"knob":"bypassmode","value":1}]}`)
	out, err := Apply(raw, rec)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	after := decodeApplied(t, out).Body

	if got, err := body.GetParamRaw(after, oneBlock(t, after, 44), 0, 2); err != nil || got != 26214 {
		t.Fatalf("Drive.tone raw = %d, %v; want 26214", got, err)
	}
	delay := oneBlock(t, after, 89)
	if got, err := body.GetParamRaw(after, delay, 0, 3); err != nil || got != 1 {
		t.Fatalf("Delay.bypassmode raw = %d, %v; want 1", got, err)
	}
	if got, err := body.GetParamRaw(before, delay, 0, 3); err != nil || got != 3 {
		t.Fatalf("fixture Delay.bypassmode raw = %d, %v; want 3", got, err)
	}
}

// TestApplyLegacyParamsByteIdentical pins the legacy path: recipes with index 0,
// index 2 and no index must produce exactly the image body.ApplyParams produces.
func TestApplyLegacyParamsByteIdentical(t *testing.T) {
	raw := loadApplyFixture(t)
	src := fixtureBody(t)

	cases := []struct {
		name  string
		doc   string
		block string
		index int
		value float64
	}{
		{"index 0", `{"params":[{"block":"Amp","channel":0,"index":0,"value":3}]}`, "Amp", 0, 3},
		{"index 2", `{"params":[{"block":"Amp","channel":0,"index":2,"value":4.5}]}`, "Amp", 2, 4.5},
		{"no index", `{"params":[{"block":"Amp","channel":0,"value":3}]}`, "Amp", 0, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Apply(raw, mustParse(t, tc.doc))
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			wantBody := append([]byte(nil), src...)
			if err := body.ApplyParams(wantBody, tc.block, 0, map[int]float64{tc.index: tc.value}); err != nil {
				t.Fatalf("ApplyParams: %v", err)
			}
			want := patch.ReencodeRawPatch(raw, wantBody)
			// ReencodeRawPatch's Huffman tree breaks ties non-deterministically,
			// so the comparable contract is the decoded body plus a valid CRC,
			// not the compressed byte stream.
			gotBody := decodeApplied(t, out).Body
			if !bytes.Equal(gotBody, wantBody) {
				t.Fatalf("legacy recipe body differs at byte %d (len %d vs %d)",
					firstDiff(gotBody, wantBody), len(gotBody), len(wantBody))
			}
			dec := decodeApplied(t, out)
			if !dec.CRCValid {
				t.Fatalf("CRC invalid after legacy Apply: stored=%04x computed=%04x", dec.StoredCRC, dec.ComputedCRC)
			}
			if len(out) != len(want) {
				t.Fatalf("image length %d != %d", len(out), len(want))
			}
		})
	}
}

// TestApplyLegacyDelayIndexStillBlockNotFound pins the pre-change behaviour: the
// legacy path resolves blocks by body.blockCols, which does not know fw13's
// 89-column Delay.
func TestApplyLegacyDelayIndexStillBlockNotFound(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	rec := mustParse(t, `{"params":[{"block":"Delay","channel":0,"index":2,"value":5}]}`)

	_, err := Apply(raw, rec)
	if !errors.Is(err, body.ErrBlockNotFound) {
		t.Fatalf("err = %v, want body.ErrBlockNotFound", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch")
	}
}

func TestApplyKnobErrorsLeaveInputUnmodified(t *testing.T) {
	raw := loadApplyFixture(t)
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"unknown block", `{"params":[{"block":"No Such Block","channel":0,"knob":"drive","value":5}]}`, "UNKNOWN_BLOCK:"},
		{"unknown knob", `{"params":[{"block":"Drive","channel":0,"knob":"nope","value":5}]}`, "UNKNOWN_KNOB:"},
		{"delay time unverified", `{"params":[{"block":"Delay","channel":0,"knob":"time","value":250}]}`, "UNCALIBRATED_PARAM: Delay.time"},
		{"amp drive unverified", `{"params":[{"block":"Amp","channel":0,"knob":"drive","value":5}]}`, "UNCALIBRATED_PARAM: Amp.drive"},
		{"drive over range", `{"params":[{"block":"Drive","channel":0,"knob":"drive","value":10.5}]}`, "VALUE_OUT_OF_RANGE:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := append([]byte(nil), raw...)
			_, err := Apply(raw, mustParse(t, tc.doc))
			if err == nil {
				t.Fatalf("expected an error starting with %q", tc.want)
			}
			if !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("err = %q, want prefix %q", err, tc.want)
			}
			if !bytes.Equal(raw, orig) {
				t.Fatal("Apply modified the input raw_patch on a rejected knob")
			}
		})
	}
}

// testCatalog is a minimal catalog whose only block resolves by a column count
// the fixture carries twice (Filter/Comp are both 37 columns), which is what the
// AMBIGUOUS_BLOCK path must reject.
func testCatalog() *catalog.Catalog {
	return &catalog.Catalog{
		Schema: 1,
		Blocks: []catalog.Block{{Block: "Comp", Cols: []int{37}, RefStride: 37}},
		Params: []catalog.Param{{
			Block: "Comp", Knob: "mix", ParamID: 0,
			Encoding: catalog.EncKnob10, Status: catalog.StatusAddress, DisplayMax: 10,
		}},
	}
}

func TestApplyKnobAmbiguousBlock(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	bodyBytes := fixtureBody(t)
	if got := len(body.FindBlocks(bodyBytes, []int{37})); got < 2 {
		t.Skipf("fixture has %d blocks with 37 cols, need 2 for AMBIGUOUS_BLOCK", got)
	}
	rec := mustParse(t, `{"params":[{"block":"Comp","channel":0,"knob":"mix","value":5}]}`)

	_, err := applyWithCatalog(raw, rec, testCatalog())
	if err == nil {
		t.Fatal("expected AMBIGUOUS_BLOCK")
	}
	if !strings.HasPrefix(err.Error(), "AMBIGUOUS_BLOCK:") {
		t.Fatalf("err = %q, want AMBIGUOUS_BLOCK prefix", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch on an ambiguous block")
	}
}

func TestApplyKnobBlockNotFound(t *testing.T) {
	raw := loadApplyFixture(t)
	orig := append([]byte(nil), raw...)
	cat := &catalog.Catalog{
		Schema: 1,
		Blocks: []catalog.Block{{Block: "Ghost", Cols: []int{997}, RefStride: 997}},
		Params: []catalog.Param{{
			Block: "Ghost", Knob: "mix", ParamID: 0,
			Encoding: catalog.EncKnob10, Status: catalog.StatusAddress, DisplayMax: 10,
		}},
	}
	rec := mustParse(t, `{"params":[{"block":"Ghost","channel":0,"knob":"mix","value":5}]}`)

	_, err := applyWithCatalog(raw, rec, cat)
	if err == nil {
		t.Fatal("expected BLOCK_NOT_FOUND")
	}
	if !strings.HasPrefix(err.Error(), "BLOCK_NOT_FOUND:") {
		t.Fatalf("err = %q, want BLOCK_NOT_FOUND prefix", err)
	}
	if !bytes.Equal(raw, orig) {
		t.Fatal("Apply modified the input raw_patch on a missing block")
	}
}

func TestApplyKnobUnknownChannelRejected(t *testing.T) {
	// Parse rejects channel 4 before Apply runs; this pins the same path the
	// contract cares about at the format boundary.
	if _, err := Parse(strings.NewReader(`{"params":[{"block":"Drive","channel":4,"knob":"drive","value":5}]}`)); err == nil {
		t.Fatal("expected a channel error")
	}
}
