// Package probe holds the device-free half of the hardware probes: it decides
// whether one parameter write landed where the catalog says it should (Judge)
// and it plans the fingerprint writes that let a user read knob names back off
// the hardware (FingerprintPlan/ApplyFingerprint).
//
// Nothing here touches a serial port or a global; callers pass decoded bodies.
package probe

import (
	"fmt"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
)

// Verdict statuses. PASS is the only success.
const (
	StatusPass           = "PASS"
	StatusFailNoChange   = "FAIL_NO_CHANGE"
	StatusFailWrongWord  = "FAIL_WRONG_WORD"
	StatusFailValue      = "FAIL_VALUE"
	StatusFailExtraWords = "FAIL_EXTRA_WORDS"
	StatusFailSize       = "FAIL_SIZE"
	StatusInconclusive   = "INCONCLUSIVE"
)

// WordDiff is one 16-bit word that differs between two bodies.
type WordDiff struct {
	Offset  int    `json:"offset"`
	Channel int    `json:"channel"`  // -1 outside the block arrays
	ParamID int    `json:"param_id"` // -1 outside the block arrays
	Before  uint16 `json:"before"`
	After   uint16 `json:"after"`
}

// Verdict is the outcome of one address probe.
type Verdict struct {
	Status       string     `json:"status"`
	Want         uint16     `json:"want"`
	InBlock      []WordDiff `json:"in_block"`
	OutsideCount int        `json:"outside_count"`
	Detail       string     `json:"detail"`
}

// word reads the little-endian u16 at an in-range offset.
func word(d []byte, off int) uint16 {
	return uint16(d[off]) | uint16(d[off+1])<<8
}

// Judge compares the bodies captured before and after one parameter write and
// decides whether exactly the addressed word of the block changed to want.
//
// The check order is part of the contract: a size mismatch beats everything, an
// already-satisfied target makes the probe inconclusive, and only then are the
// differing words enumerated. Changes outside the block are counted, not
// failed: the device rewrites unrelated words (preset header, chain) freely.
func Judge(before, after []byte, blk body.ChainBlock, channel, paramID int, want, tol uint16) Verdict {
	v := Verdict{Status: StatusPass, Want: want}
	if len(before) != len(after) {
		v.Status = StatusFailSize
		v.Detail = fmt.Sprintf("size mismatch: before %d bytes, after %d bytes", len(before), len(after))
		return v
	}

	target, err := body.ParamOffset(blk, channel, paramID)
	if err != nil {
		v.Status = StatusInconclusive
		v.Detail = fmt.Sprintf("cannot address channel %d param %d: %v", channel, paramID, err)
		return v
	}
	if target < 0 || target+1 >= len(before) {
		v.Status = StatusInconclusive
		v.Detail = fmt.Sprintf("address %d is outside the %d-byte body", target, len(before))
		return v
	}

	was := word(before, target)
	if was == want {
		v.Status = StatusInconclusive
		v.Detail = fmt.Sprintf("channel %d param %d already reads %d = want; the write cannot be told apart from a no-op", channel, paramID, was)
		return v
	}

	// Every body word shares the target's parity, so scanning from the target
	// alignment covers the target itself and every other word of the body.
	inBlockStart := blk.Pos + body.ParamArrayWord*2
	inBlockEnd := inBlockStart + blk.Cols*blk.Rows*2
	channelWords := blk.Cols * 2
	for off := target & 1; off+1 < len(before); off += 2 {
		b, a := word(before, off), word(after, off)
		if b == a {
			continue
		}
		d := WordDiff{Offset: off, Channel: -1, ParamID: -1, Before: b, After: a}
		if off >= inBlockStart && off < inBlockEnd {
			rel := off - inBlockStart
			d.Channel = rel / channelWords
			d.ParamID = (rel % channelWords) / 2
			v.InBlock = append(v.InBlock, d)
		} else {
			v.OutsideCount++
		}
	}

	now := word(after, target)
	switch {
	case now == was && len(v.InBlock) == 0:
		v.Status = StatusFailNoChange
		v.Detail = fmt.Sprintf("channel %d param %d unchanged at %d; no other word of the block moved either", channel, paramID, was)
	case now == was:
		v.Status = StatusFailWrongWord
		v.Detail = fmt.Sprintf("channel %d param %d unchanged at %d, but %s moved instead", channel, paramID, was, describe(v.InBlock))
	case absDiff(now, want) > int(tol):
		v.Status = StatusFailValue
		v.Detail = fmt.Sprintf("channel %d param %d reads %d, want %d (±%d)", channel, paramID, now, want, tol)
	case len(v.InBlock) > 1:
		v.Status = StatusFailExtraWords
		v.Detail = fmt.Sprintf("channel %d param %d reads %d as wanted, but %s moved too", channel, paramID, now, describe(v.InBlock))
	default:
		v.Detail = fmt.Sprintf("channel %d param %d reads %d, want %d (±%d)", channel, paramID, now, want, tol)
	}
	return v
}

// describe renders the in-block diffs compactly for Verdict.Detail.
func describe(diffs []WordDiff) string {
	s := ""
	for i, d := range diffs {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("channel %d param %d (%d -> %d)", d.Channel, d.ParamID, d.Before, d.After)
	}
	return s
}

// absDiff returns |a-b| as an int so the comparison cannot wrap.
func absDiff(a, b uint16) int {
	if a > b {
		return int(a) - int(b)
	}
	return int(b) - int(a)
}
