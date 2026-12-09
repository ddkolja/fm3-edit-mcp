package catalog

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// The chain walk is re-implemented here on purpose: package catalog must not
// depend on internal/body, and body's helpers are unexported.

type chainBlock struct{ pos, cols, rows int }

const (
	chainScanStart  = 0x200
	blockHeaderSize = (23 + 25) * 2
)

func u16(d []byte, off int) uint16 {
	if off < 0 || off+1 >= len(d) {
		return 0
	}
	return uint16(d[off]) | uint16(d[off+1])<<8
}

func findChainStart(d []byte) int {
	for off := chainScanStart; off < len(d)-70; off += 2 {
		if u16(d, off+30) != 25 || u16(d, off+32) != 1 {
			continue
		}
		next := off + blockHeaderSize
		if next+34 <= len(d) && u16(d, next+30) == 25 && u16(d, next+32) == 1 {
			return off
		}
	}
	return -1
}

func chainEntries(d []byte, start int) []chainBlock {
	var out []chainBlock
	pos := start
	for pos+23*2+2 <= len(d) {
		cols := int(u16(d, pos+30))
		rows := int(u16(d, pos+32))
		if cols == 0 || rows == 0 || cols > 500 || rows > 8 {
			break
		}
		if !(cols == 25 && rows == 1) {
			out = append(out, chainBlock{pos: pos, cols: cols, rows: rows})
		}
		pos += (23 + cols*rows) * 2
	}
	return out
}

func bodyOf(t *testing.T, path string) ([]byte, error) {
	pf, err := preset.Parse(path)
	if err != nil {
		return nil, err
	}
	chunks := make([][]byte, 0, len(pf.Chunks))
	for _, c := range pf.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		return nil, err
	}
	return dec.Body, nil
}

type ratio struct{ ok, total int }

func (r ratio) value() float64 {
	if r.total == 0 {
		return 0
	}
	return float64(r.ok) / float64(r.total)
}

// enumAgreement counts, over every declared enum row of every block instance
// found in the corpus, how often the raw word at that param id is a valid
// ordinal. shift moves the read one word left/right to prove the alignment.
func enumAgreement(c *Catalog, bodies [][]byte, shift int) map[string]ratio {
	out := map[string]ratio{}
	for _, blk := range c.Blocks {
		var enum []Param
		for _, p := range c.ParamsOf(blk.Block) {
			if p.Encoding == EncEnum {
				enum = append(enum, p)
			}
		}
		if len(enum) == 0 {
			continue
		}
		r := out[blk.Block]
		for _, d := range bodies {
			start := findChainStart(d)
			if start < 0 {
				continue
			}
			for _, cb := range chainEntries(d, start) {
				if !hasCols(blk.Cols, cb.cols) {
					continue
				}
				for ch := 0; ch < cb.rows; ch++ {
					base := cb.pos + 17*2 + ch*cb.cols*2
					for _, p := range enum {
						idx := p.ParamID + shift
						if idx < 0 || idx >= cb.cols {
							continue
						}
						v := int(u16(d, base+idx*2))
						r.total++
						if v <= p.EnumCount-1 {
							r.ok++
						}
					}
				}
			}
		}
		out[blk.Block] = r
	}
	return out
}

func hasCols(cols []int, n int) bool {
	for _, c := range cols {
		if c == n {
			return true
		}
	}
	return false
}

func TestCorpusEnumAgreement(t *testing.T) {
	dir := os.Getenv("FM3_CORPUS_DIR")
	if dir == "" {
		t.Skip("FM3_CORPUS_DIR not set")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.syx"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 100 {
		t.Fatalf("only %d presets in %s", len(files), dir)
	}
	cat, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	bodies := make([][]byte, 0, len(files))
	bad := 0
	for _, f := range files {
		d, err := bodyOf(t, f)
		if err != nil {
			bad++
			if bad <= 3 {
				t.Logf("%s: %v", filepath.Base(f), err)
			}
			continue
		}
		if findChainStart(d) < 0 {
			bad++
			continue
		}
		bodies = append(bodies, d)
	}
	t.Logf("%d/%d presets decoded", len(bodies), len(files))
	if len(bodies) < len(files)*9/10 {
		t.Fatalf("too many undecodable presets: %d bad", bad)
	}

	at0 := enumAgreement(cat, bodies, 0)
	if len(at0) != 9 {
		t.Errorf("blocks measured = %d, want 9", len(at0))
	}
	for block, r := range at0 {
		t.Logf("shift 0 %-8s %.4f (%d/%d)", block, r.value(), r.ok, r.total)
		if r.total < 100 {
			t.Errorf("%s: only %d samples", block, r.total)
			continue
		}
		want := 1.0
		if block == "PEQ" {
			want = 0.99
		}
		if r.value() < want-1e-9 {
			t.Errorf("%s: agreement at shift 0 = %.4f (%d/%d), want >= %.3f",
				block, r.value(), r.ok, r.total, want)
		}
	}

	for _, block := range []string{"Amp", "Delay", "Drive", "Reverb"} {
		for _, shift := range []int{-1, 1} {
			got := enumAgreement(cat, bodies, shift)[block]
			t.Logf("shift %+d %-8s %.4f (%d/%d)", shift, block, got.value(), got.ok, got.total)
			if got.total == 0 {
				t.Errorf("%s: no samples at shift %+d", block, shift)
				continue
			}
			if got.value() >= 0.99 {
				t.Errorf("%s: agreement at shift %+d = %.4f, want < 0.99 (alignment is not proven)",
					block, shift, got.value())
			}
		}
	}
}
