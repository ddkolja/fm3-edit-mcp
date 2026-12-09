package catalog

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed params.json
var paramsJSON []byte

var (
	defaultOnce sync.Once
	defaultCat  *Catalog
	defaultErr  error
)

var knobPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// Load decodes one catalog strictly: unknown fields and trailing data are
// errors, and the result must satisfy Validate.
func Load(r io.Reader) (*Catalog, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var c Catalog
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("INVALID_CATALOG: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("INVALID_CATALOG: trailing data after the catalog object")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Default returns the embedded catalog, parsed once. Every call after the
// first returns the same pointer and the same error.
func Default() (*Catalog, error) {
	defaultOnce.Do(func() {
		defaultCat, defaultErr = Load(bytes.NewReader(paramsJSON))
	})
	return defaultCat, defaultErr
}

var (
	validEncodings = map[Encoding]bool{
		EncEnum: true, EncKnob10: true, EncLinear: true, EncLog: true, EncUnknown: true,
	}
	validStatuses = map[Status]bool{
		StatusVerified: true, StatusAddress: true, StatusUnverified: true,
	}
)

// Validate checks every structural invariant of the tabular data. The literal
// JSON key sets are checked in the test, not here.
func (c *Catalog) Validate() error {
	if c.Schema != 1 {
		return fmt.Errorf("INVALID_CATALOG: schema %d, want 1", c.Schema)
	}
	if len(c.Blocks) == 0 {
		return errors.New("INVALID_CATALOG: no blocks")
	}
	if len(c.Params) == 0 {
		return errors.New("INVALID_CATALOG: no params")
	}

	blocks := make(map[string]Block, len(c.Blocks))
	for i, b := range c.Blocks {
		if strings.TrimSpace(b.Block) == "" {
			return fmt.Errorf("INVALID_CATALOG: block %d has an empty name", i)
		}
		if _, dup := blocks[b.Block]; dup {
			return fmt.Errorf("DUPLICATE_BLOCK: %q", b.Block)
		}
		if len(b.Cols) == 0 {
			return fmt.Errorf("INVALID_CATALOG: block %q has no cols", b.Block)
		}
		for _, cols := range b.Cols {
			if cols <= 0 {
				return fmt.Errorf("INVALID_CATALOG: block %q has cols %d", b.Block, cols)
			}
		}
		if b.RefStride <= 0 {
			return fmt.Errorf("INVALID_CATALOG: block %q has ref_stride %d", b.Block, b.RefStride)
		}
		maxCols := b.Cols[0]
		for _, cols := range b.Cols[1:] {
			if cols > maxCols {
				maxCols = cols
			}
		}
		if b.RefStride > maxCols {
			return fmt.Errorf("REF_STRIDE_EXCEEDS_COLS: block %q has ref_stride %d > max cols %d",
				b.Block, b.RefStride, maxCols)
		}
		blocks[b.Block] = b
	}

	// Effect ids are the block header's identity: instance n of a block owns
	// EffectBase+n-1, so two families sharing an id would address each other.
	spans := make([]Block, 0, len(c.Blocks))
	for _, b := range c.Blocks {
		spans = append(spans, b)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].EffectBase < spans[j].EffectBase })
	for i := 1; i < len(spans); i++ {
		prev, cur := spans[i-1], spans[i]
		if cur.EffectBase <= prev.EffectBase+3 {
			return fmt.Errorf("EFFECT_BASE_OVERLAP: %s %d..%d overlaps %s %d..%d",
				prev.Block, prev.EffectBase, prev.EffectBase+3,
				cur.Block, cur.EffectBase, cur.EffectBase+3)
		}
	}

	knobs := make(map[string]string, len(c.Params)) // "block\x00knob" -> symbol
	ids := make(map[string]int, len(c.Params))      // "block\x00id"  -> row index
	symbols := make(map[string]string, len(c.Params))

	for i, p := range c.Params {
		where := fmt.Sprintf("param %d (%s.%s)", i, p.Block, p.Knob)
		blk, ok := blocks[p.Block]
		if !ok {
			return fmt.Errorf("INVALID_CATALOG: %s references unknown block %q", where, p.Block)
		}
		if !knobPattern.MatchString(p.Knob) {
			return fmt.Errorf("INVALID_KNOB_NAME: %s", where)
		}
		if p.ParamID < 0 || p.ParamID >= blk.RefStride {
			return fmt.Errorf("PARAM_ID_OUT_OF_RANGE: %s id %d, ref_stride %d", where, p.ParamID, blk.RefStride)
		}
		if prev, dup := knobs[p.Block+"\x00"+p.Knob]; dup {
			return fmt.Errorf("DUPLICATE_KNOB: %s.%s (%s)", p.Block, p.Knob, prev)
		}
		knobs[p.Block+"\x00"+p.Knob] = p.Symbol
		if prev, dup := ids[p.Block+"\x00"+fmt.Sprint(p.ParamID)]; dup {
			return fmt.Errorf("DUPLICATE_PARAM_ID: %s id %d (param rows %d and %d)", p.Block, p.ParamID, prev, i)
		}
		ids[p.Block+"\x00"+fmt.Sprint(p.ParamID)] = i
		if p.Symbol == "" {
			return fmt.Errorf("INVALID_CATALOG: %s has an empty symbol", where)
		}
		if prev, dup := symbols[p.Symbol]; dup {
			return fmt.Errorf("DUPLICATE_SYMBOL: %s (%s and %s)", p.Symbol, prev, where)
		}
		symbols[p.Symbol] = where

		if !validEncodings[p.Encoding] {
			return fmt.Errorf("INVALID_ENCODING: %s = %q", where, p.Encoding)
		}
		if !validStatuses[p.Status] {
			return fmt.Errorf("INVALID_STATUS: %s = %q", where, p.Status)
		}
		if p.DisplayMin > p.DisplayMax {
			return fmt.Errorf("INVALID_RANGE: %s min %v > max %v", where, p.DisplayMin, p.DisplayMax)
		}
		if p.Encoding == EncEnum && p.EnumCount < 1 {
			return fmt.Errorf("INVALID_ENUM_COUNT: %s has enum_count %d", where, p.EnumCount)
		}
		if p.Encoding == EncLog && p.DisplayMin <= 0 {
			return fmt.Errorf("INVALID_LOG_RANGE: %s has display_min %v, must be > 0", where, p.DisplayMin)
		}
		if p.Status == StatusAddress {
			if p.Encoding != EncEnum && p.Encoding != EncKnob10 {
				return fmt.Errorf("INVALID_ADDRESS_STATUS: %s is address with encoding %q", where, p.Encoding)
			}
			if p.Block == "Amp" || p.Knob == "type" || p.Knob == "model" {
				return fmt.Errorf("INVALID_ADDRESS_STATUS: %s must never be address", where)
			}
		}
	}

	for _, b := range c.Blocks {
		for _, knob := range b.Headline {
			if _, ok := knobs[b.Block+"\x00"+knob]; !ok {
				return fmt.Errorf("UNKNOWN_HEADLINE: %s.%s is not a catalog knob", b.Block, knob)
			}
		}
	}
	return nil
}

// Block looks a block up by its recipe-facing name.
func (c *Catalog) Block(name string) (Block, bool) {
	for _, b := range c.Blocks {
		if b.Block == name {
			return b, true
		}
	}
	return Block{}, false
}

// BlockByEffectID resolves a grid effect id to its block and instance
// (1..4). Instance 1 is EffectBase.
func (c *Catalog) BlockByEffectID(eid int) (Block, int, bool) {
	for _, b := range c.Blocks {
		inst := eid - b.EffectBase + 1
		if inst >= 1 && inst <= 4 {
			return b, inst, true
		}
	}
	return Block{}, 0, false
}

// Lookup returns the row for a (block, knob) pair.
func (c *Catalog) Lookup(block, knob string) (Param, error) {
	if _, ok := c.Block(block); !ok {
		names := make([]string, 0, len(c.Blocks))
		for _, b := range c.Blocks {
			names = append(names, b.Block)
		}
		sort.Strings(names)
		return Param{}, fmt.Errorf("UNKNOWN_BLOCK: %q (valid: %s)", block, strings.Join(names, ", "))
	}
	for _, p := range c.Params {
		if p.Block == block && p.Knob == knob {
			return p, nil
		}
	}
	names := make([]string, 0)
	for _, p := range c.Params {
		if p.Block == block {
			names = append(names, p.Knob)
		}
	}
	sort.Strings(names)
	return Param{}, fmt.Errorf("UNKNOWN_KNOB: %s.%s (valid: %s)", block, knob, strings.Join(names, ", "))
}

// ParamsOf returns a copy of a block's rows sorted by ParamID, or nil for an
// unknown block.
//
// The contract named this method Params, which cannot coexist with the field
// Catalog.Params declared in types.go (same selector in one method set). The
// reviewer records the rename as amendment A1.
func (c *Catalog) ParamsOf(block string) []Param {
	if _, ok := c.Block(block); !ok {
		return nil
	}
	out := make([]Param, 0, len(c.Params))
	for _, p := range c.Params {
		if p.Block == block {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ParamID < out[j].ParamID })
	if len(out) == 0 {
		return []Param{}
	}
	return out
}

// Usable reports whether a row can be written by name: its body address is
// proven and its encoding is known.
func (p Param) Usable() bool {
	if p.Encoding == EncUnknown {
		return false
	}
	return p.Status == StatusVerified || p.Status == StatusAddress
}
