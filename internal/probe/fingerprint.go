package probe

import (
	"fmt"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
)

// Fingerprint write points: 0.25 and 0.5 of full scale. The device stores
// 0..1 knob values as floor(x*65534+0.5), so 0.25 -> 16384 and 0.5 -> 32767.
const (
	FingerprintRawA uint16 = 16384
	FingerprintRawB uint16 = 32767
)

// FingerprintRow is one word to write plus what the user should read back.
type FingerprintRow struct {
	Block    string `json:"block"`
	Knob     string `json:"knob"`
	Label    string `json:"label"`
	ParamID  int    `json:"param_id"`
	Channel  int    `json:"channel"`  // 0 (A) or 1 (B)
	Raw      uint16 `json:"raw"`      // A: 16384 (0.25 FS), B: 32767 (0.5 FS)
	Expected string `json:"expected"` // catalog.Decode result with unit when encoding known, else "read on FM3-Edit"
}

// placeholderUnit is the reference's way of saying "this unit has no name"; it
// is not printed next to a decoded value.
const placeholderUnit = "numeric"

// FingerprintPlan builds the writes for one block. An empty knobs slice means
// the block's Headline list, with enum knobs silently skipped (a fractional
// raw is meaningless for an ordinal); an explicitly named enum knob is an error
// because the caller asked for something the probe cannot verify.
func FingerprintPlan(c *catalog.Catalog, block string, knobs []string) ([]FingerprintRow, error) {
	blk, ok := c.Block(block)
	if !ok {
		// Lookup already words the UNKNOWN_BLOCK error and lists the blocks.
		_, err := c.Lookup(block, "")
		if err == nil { // unreachable: a missing block always errors
			err = fmt.Errorf("UNKNOWN_BLOCK: %q", block)
		}
		return nil, err
	}
	names := knobs
	if len(names) == 0 {
		names = blk.Headline
	}

	rows := make([]FingerprintRow, 0, 2*len(names))
	for _, knob := range names {
		p, err := c.Lookup(block, knob)
		if err != nil {
			return nil, err
		}
		if p.Encoding == catalog.EncEnum {
			if len(knobs) == 0 {
				continue
			}
			return nil, fmt.Errorf("ENUM_KNOB: %s.%s is an enum of %d ordinals; a fingerprint point needs a continuous knob",
				block, knob, p.EnumCount)
		}
		for ch, raw := range []uint16{FingerprintRawA, FingerprintRawB} {
			rows = append(rows, FingerprintRow{
				Block:    block,
				Knob:     knob,
				Label:    p.Label,
				ParamID:  p.ParamID,
				Channel:  ch,
				Raw:      raw,
				Expected: expectedText(p, raw),
			})
		}
	}
	return rows, nil
}

// expectedText renders what the user should see for a raw value, or asks for a
// manual read when the catalog has no encoding for the knob.
func expectedText(p catalog.Param, raw uint16) string {
	if p.Encoding == catalog.EncUnknown {
		return "read on FM3-Edit"
	}
	v, err := catalog.Decode(p, raw)
	if err != nil {
		return "read on FM3-Edit"
	}
	s := fmt.Sprintf("%.2f", v)
	if unit := displayUnit(p.Unit); unit != "" {
		s += " " + unit
	}
	return s
}

// displayUnit drops the reference's unit placeholders.
func displayUnit(unit string) string {
	switch unit {
	case "", placeholderUnit:
		return ""
	}
	return unit
}

// ApplyFingerprint writes every planned word into d. The whole plan is checked
// against the body first so a bad row cannot leave a half-written image.
func ApplyFingerprint(d []byte, blk body.ChainBlock, rows []FingerprintRow) error {
	for _, r := range rows {
		if _, err := body.GetParamRaw(d, blk, r.Channel, r.ParamID); err != nil {
			return fmt.Errorf("fingerprint %s.%s (channel %d param %d): %w", r.Block, r.Knob, r.Channel, r.ParamID, err)
		}
	}
	for _, r := range rows {
		if err := body.SetParamRaw(d, blk, r.Channel, r.ParamID, r.Raw); err != nil {
			return fmt.Errorf("fingerprint %s.%s (channel %d param %d): %w", r.Block, r.Knob, r.Channel, r.ParamID, err)
		}
	}
	return nil
}
