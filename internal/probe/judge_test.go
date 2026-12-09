package probe

import (
	"os"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// loadFixtureBody decompresses the Amp-bearing test preset into a raw body.
// The probe package never talks to a device, so every test drives the real
// decode seam instead of hand-crafted byte slices.
func loadFixtureBody(t *testing.T) []byte {
	t.Helper()
	const path = "../mcpserver/testdata/slot200-metallica-mop.syx"
	if _, err := os.Stat(path); err != nil {
		t.Skipf("fixture missing: %v", err)
	}
	f, err := preset.Parse(path)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	d, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(d.Body) == 0 {
		t.Fatal("decoded body is empty")
	}
	return d.Body
}

// fixtureBlock returns the first chain block with the given column count.
func fixtureBlock(t *testing.T, cols int) body.ChainBlock {
	t.Helper()
	bs := body.FindBlocks(loadFixtureBody(t), []int{cols})
	if len(bs) == 0 {
		t.Fatalf("fixture has no block with cols=%d", cols)
	}
	return bs[0]
}

// copySet returns before and a copy with one parameter word overwritten.
func copySet(t *testing.T, before []byte, b body.ChainBlock, channel, paramID int, raw uint16) []byte {
	t.Helper()
	after := append([]byte(nil), before...)
	if err := body.SetParamRaw(after, b, channel, paramID, raw); err != nil {
		t.Fatalf("SetParamRaw(%d/%d): %v", channel, paramID, err)
	}
	return after
}

func TestJudgePass(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89) // Delay: 4 rows, so all four channels exist
	const (
		channel = 0
		paramID = 8
		want    = uint16(9999)
	)
	after := copySet(t, before, blk, channel, paramID, want)

	v := Judge(before, after, blk, channel, paramID, want, 1)
	if v.Status != StatusPass {
		t.Fatalf("status = %q, want PASS (detail %q)", v.Status, v.Detail)
	}
	if v.Want != want {
		t.Errorf("want = %d, want %d", v.Want, want)
	}
	if len(v.InBlock) != 1 {
		t.Fatalf("in_block = %d entries, want 1: %+v", len(v.InBlock), v.InBlock)
	}
	d := v.InBlock[0]
	if d.Channel != channel || d.ParamID != paramID {
		t.Errorf("diff at channel %d param %d, want %d/%d", d.Channel, d.ParamID, channel, paramID)
	}
	off, err := body.ParamOffset(blk, channel, paramID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Offset != off {
		t.Errorf("diff offset = %d, want %d", d.Offset, off)
	}
	if d.Before != 680 || d.After != want {
		t.Errorf("diff %d -> %d, want 680 -> %d", d.Before, d.After, want)
	}
	if v.OutsideCount != 0 {
		t.Errorf("outside_count = %d, want 0", v.OutsideCount)
	}
}

// A write that lands one raw unit off the request is still a PASS: the device
// rounds values, so the tolerance is inclusive.
func TestJudgePassWithinTolerance(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	const (
		channel = 2
		paramID = 4
		want    = uint16(20000)
		tol     = uint16(1)
	)
	after := copySet(t, before, blk, channel, paramID, want+1)

	if v := Judge(before, after, blk, channel, paramID, want, tol); v.Status != StatusPass {
		t.Fatalf("status = %q, want PASS (detail %q)", v.Status, v.Detail)
	}
}

func TestJudgeFailSize(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	after := before[:len(before)-2]

	v := Judge(before, after, blk, 0, 8, 9999, 1)
	if v.Status != StatusFailSize {
		t.Fatalf("status = %q, want FAIL_SIZE", v.Status)
	}
	if v.Want != 9999 {
		t.Errorf("want = %d, want 9999", v.Want)
	}
}

// The probe is useless when the target already holds the wanted value: the
// device cannot be told apart from an amplifier that ignored the write.
func TestJudgeInconclusive(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	cur, err := body.GetParamRaw(before, blk, 0, 8)
	if err != nil {
		t.Fatal(err)
	}

	v := Judge(before, append([]byte(nil), before...), blk, 0, 8, cur, 1)
	if v.Status != StatusInconclusive {
		t.Fatalf("status = %q, want INCONCLUSIVE", v.Status)
	}
	if v.Detail == "" {
		t.Error("INCONCLUSIVE with an empty detail")
	}
}

func TestJudgeFailNoChange(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)

	v := Judge(before, append([]byte(nil), before...), blk, 0, 8, 9999, 1)
	if v.Status != StatusFailNoChange {
		t.Fatalf("status = %q, want FAIL_NO_CHANGE (detail %q)", v.Status, v.Detail)
	}
	if len(v.InBlock) != 0 || v.OutsideCount != 0 {
		t.Errorf("diffs reported for an unchanged body: %+v outside %d", v.InBlock, v.OutsideCount)
	}
}

// A write that lands on channel 1 while channel 0 was requested must not be
// mistaken for success: the same param id of another channel is a wrong word.
func TestJudgeFailWrongWord(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	const want = uint16(9999)
	after := copySet(t, before, blk, 1, 8, want)

	v := Judge(before, after, blk, 0, 8, want, 1)
	if v.Status != StatusFailWrongWord {
		t.Fatalf("status = %q, want FAIL_WRONG_WORD (detail %q)", v.Status, v.Detail)
	}
	if len(v.InBlock) != 1 {
		t.Fatalf("in_block = %+v, want one entry", v.InBlock)
	}
	if got := v.InBlock[0]; got.Channel != 1 || got.ParamID != 8 {
		t.Errorf("diff at channel %d param %d, want 1/8", got.Channel, got.ParamID)
	}
}

func TestJudgeFailValue(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	const want = uint16(20000)
	after := copySet(t, before, blk, 0, 8, want+2)

	v := Judge(before, after, blk, 0, 8, want, 1)
	if v.Status != StatusFailValue {
		t.Fatalf("status = %q, want FAIL_VALUE (detail %q)", v.Status, v.Detail)
	}
}

// The right word changed, but a neighbouring word in the same block moved too:
// the address arithmetic is suspect even though the value looks correct.
func TestJudgeFailExtraWords(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	const want = uint16(9999)
	after := copySet(t, before, blk, 0, 8, want)
	if err := body.SetParamRaw(after, blk, 0, 19, 12345); err != nil {
		t.Fatal(err)
	}

	v := Judge(before, after, blk, 0, 8, want, 1)
	if v.Status != StatusFailExtraWords {
		t.Fatalf("status = %q, want FAIL_EXTRA_WORDS (detail %q)", v.Status, v.Detail)
	}
	if len(v.InBlock) != 2 {
		t.Errorf("in_block = %+v, want two entries", v.InBlock)
	}
}

// Changes outside the probed block (preset name, other effects, chain flags)
// are counted, never fatal.
func TestJudgeOutsideBlockStaysPass(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)
	amp := fixtureBlock(t, 144)
	const want = uint16(9999)
	after := copySet(t, before, blk, 0, 8, want)
	if err := body.SetParamRaw(after, amp, 0, 6, 4321); err != nil {
		t.Fatal(err)
	}

	v := Judge(before, after, blk, 0, 8, want, 1)
	if v.Status != StatusPass {
		t.Fatalf("status = %q, want PASS (detail %q)", v.Status, v.Detail)
	}
	if v.OutsideCount != 1 {
		t.Errorf("outside_count = %d, want 1", v.OutsideCount)
	}
	if len(v.InBlock) != 1 {
		t.Errorf("in_block = %+v, want one entry", v.InBlock)
	}
}

func TestJudgeBadTargetIsInconclusive(t *testing.T) {
	before := loadFixtureBody(t)
	blk := fixtureBlock(t, 89)

	v := Judge(before, append([]byte(nil), before...), blk, 9, 8, 9999, 1)
	if v.Status != StatusInconclusive {
		t.Fatalf("status = %q, want INCONCLUSIVE for a bad channel", v.Status)
	}
}
