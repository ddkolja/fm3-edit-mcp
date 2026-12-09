package body

import (
	"errors"
	"os"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// loadFixtureBody decompresses the Amp-bearing test preset into a raw body.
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

// paramBase mirrors the offset arithmetic ApplyParams must use.
func paramBase(t *testing.T, d []byte, blockName string, ch int) int {
	t.Helper()
	start := findChainStart(d)
	if start < 0 {
		t.Fatalf("no chain start in body of %d bytes", len(d))
	}
	for _, en := range chainEntries(d, start) {
		if blockCols[en.cols] == blockName {
			return en.pos + BlockHeaderWords*2 + ch*en.cols*2
		}
	}
	t.Fatalf("block %q not in chain", blockName)
	return 0
}

func TestApplyParamsWritesTwoIndices(t *testing.T) {
	const block = "Amp"
	ch := 0
	d := loadFixtureBody(t)
	base := paramBase(t, d, block, ch)

	if err := ApplyParams(d, block, ch, map[int]float64{2: 7.5, 4: 3}); err != nil {
		t.Fatalf("ApplyParams: %v", err)
	}
	if got, want := u16(d, base+2*2), toRaw(7.5); got != want {
		t.Errorf("param 2 = %d, want %d", got, want)
	}
	if got, want := u16(d, base+4*2), toRaw(3); got != want {
		t.Errorf("param 4 = %d, want %d", got, want)
	}
}

func TestApplyParamsMatchesApplyAmpEdit(t *testing.T) {
	d := loadFixtureBody(t)
	ch := 1
	base := paramBase(t, d, "Amp", ch)

	// Amp knob 4 is Bass in ApplyAmpEdit's table.
	if err := ApplyParams(d, "Amp", ch, map[int]float64{4: 6.25}); err != nil {
		t.Fatalf("ApplyParams: %v", err)
	}
	bass := 6.25
	if err := ApplyAmpEdit(d, AmpEdit{Channel: ch, Bass: &bass}); err != nil {
		t.Fatalf("ApplyAmpEdit: %v", err)
	}
	if got, want := u16(d, base+4*2), toRaw(bass); got != want {
		t.Errorf("bass word = %d, want %d", got, want)
	}
}

func TestApplyParamsUnknownBlock(t *testing.T) {
	d := loadFixtureBody(t)
	err := ApplyParams(d, "No Such Block", 0, map[int]float64{2: 7.5})
	if !errors.Is(err, ErrBlockNotFound) {
		t.Fatalf("err = %v, want ErrBlockNotFound", err)
	}
}

func TestApplyParamsRejectsBadChannel(t *testing.T) {
	d := loadFixtureBody(t)
	before := append([]byte(nil), d...)
	for _, ch := range []int{-1, 4, 99} {
		if err := ApplyParams(d, "Amp", ch, map[int]float64{2: 7.5}); err == nil {
			t.Errorf("channel %d: expected error, got nil", ch)
		} else if errors.Is(err, ErrBlockNotFound) {
			t.Errorf("channel %d: got ErrBlockNotFound, want channel error", ch)
		}
	}
	for i := range before {
		if before[i] != d[i] {
			t.Fatalf("body modified at offset %d on rejected channel", i)
		}
	}
}

func TestApplyParamsRejectsNegativeIndex(t *testing.T) {
	d := loadFixtureBody(t)
	before := append([]byte(nil), d...)
	err := ApplyParams(d, "Amp", 0, map[int]float64{-1: 5})
	if err == nil {
		t.Fatal("expected error for negative parameter index")
	}
	for i := range before {
		if before[i] != d[i] {
			t.Fatalf("body modified at offset %d on negative index", i)
		}
	}
}

// A chain whose Amp parameter words would land past the end of the buffer must
// not panic: putU16's bounds check has to swallow the write.
func TestApplyParamsShortBodyDoesNotPanic(t *testing.T) {
	const (
		start = 0x200
		ampAt = 0x2c0
	)
	d := make([]byte, ampAt+100) // long enough to decode the entry, short of the write
	for _, pos := range []int{start, start + 96} {
		putU16(d, pos+30, 25) // cols
		putU16(d, pos+32, 1)  // rows: shunt entry, skipped by chainEntries
	}
	putU16(d, ampAt+30, 144) // Amp: 144 cols
	putU16(d, ampAt+32, 4)   // 4 rows

	before := append([]byte(nil), d...)
	if err := ApplyParams(d, "Amp", 1, map[int]float64{0: 5}); err != nil {
		t.Fatalf("short body: unexpected error: %v", err)
	}
	for i := range before {
		if before[i] != d[i] {
			t.Fatalf("short body modified at offset %d (out of range write)", i)
		}
	}
}

func TestTypeIDInvertsTypeName(t *testing.T) {
	id, ok := TypeID("Amp", "USA MK IIC+ Bright")
	if !ok || id != 22 {
		t.Fatalf("TypeID(%q) = (%d, %v), want (22, true)", "USA MK IIC+ Bright", id, ok)
	}
	if got := TypeName("Amp", id); got != "USA MK IIC+ Bright" {
		t.Fatalf("TypeName(%d) = %q, want %q", id, got, "USA MK IIC+ Bright")
	}
}

func TestTypeIDMisses(t *testing.T) {
	cases := []struct{ block, name string }{
		{"Amp", "No Such Amp"},
		{"No Such Block", "USA MK IIC+ Bright"},
		{"Amp", ""},
	}
	for _, tc := range cases {
		if id, ok := TypeID(tc.block, tc.name); ok || id != 0 {
			t.Errorf("TypeID(%q, %q) = (%d, %v), want (0, false)", tc.block, tc.name, id, ok)
		}
	}
}

func TestSetSceneNameWritesPaddedCell(t *testing.T) {
	d := loadFixtureBody(t)
	if err := SetSceneName(d, 2, "Battery (Rhy)"); err != nil {
		t.Fatalf("SetSceneName: %v", err)
	}
	cell := d[SceneNamesBase+2*SceneNameCell : SceneNamesBase+3*SceneNameCell]
	if got := string(cell[:13]); got != "Battery (Rhy)" {
		t.Fatalf("cell starts with %q, want %q", got, "Battery (Rhy)")
	}
	if cell[13] != 0 {
		t.Fatalf("byte 13 = %#x, want NUL terminator", cell[13])
	}
	for i := 14; i < SceneNameCell; i++ {
		if cell[i] != ' ' {
			t.Fatalf("byte %d = %#x, want space padding", i, cell[i])
		}
	}
	// Neighbouring cells stay intact.
	if string(d[SceneNamesBase:SceneNamesBase+3]) != "Rhy" {
		t.Fatalf("scene 1 name changed: %q", string(d[SceneNamesBase:SceneNamesBase+3]))
	}
}

func TestSetSceneNameRejectsLongAndNonASCII(t *testing.T) {
	d := loadFixtureBody(t)
	long := "Master of Puppets (Clean) Extended"
	if err := SetSceneName(d, 0, long); err == nil {
		t.Fatal("expected error for a name longer than 31 characters")
	}
	if err := SetSceneName(d, 0, "Кириллица"); err == nil {
		t.Fatal("expected error for non-ASCII name")
	}
	if err := SetSceneName(d, 8, "x"); err == nil {
		t.Fatal("expected error for scene out of range")
	}
}
