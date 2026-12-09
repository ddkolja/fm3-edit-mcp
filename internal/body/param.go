package body

import (
	"errors"
	"fmt"
)

// ParamArrayWord is the word offset from a block's position at which channel
// 0's parameter array starts; parameter id i is word i of that array.
const ParamArrayWord = 17

// ChainBlock locates one block of the signal chain inside a decoded body.
type ChainBlock struct{ Pos, Cols, Rows int }

// FindBlocks returns the chain entries whose column count is in cols, in
// chain order. A body without a chain yields nil.
func FindBlocks(d []byte, cols []int) []ChainBlock {
	start := findChainStart(d)
	if start < 0 {
		return nil
	}
	want := make(map[int]bool, len(cols))
	for _, c := range cols {
		want[c] = true
	}
	var out []ChainBlock
	for _, en := range chainEntries(d, start) {
		if want[en.cols] {
			out = append(out, ChainBlock{Pos: en.pos, Cols: en.cols, Rows: en.rows})
		}
	}
	return out
}

// ParamOffset returns the byte offset of the 16-bit word holding paramID of the
// given channel: Pos + 17*2 + channel*Cols*2 + paramID*2. Blocks with fewer than
// four rows have a single channel (0).
func ParamOffset(b ChainBlock, channel, paramID int) (int, error) {
	if channel < 0 || channel > 3 || (b.Rows < 4 && channel != 0) {
		return 0, errors.New("channel must be 0..3")
	}
	if paramID < 0 || paramID >= b.Cols {
		return 0, fmt.Errorf("PARAM_OUT_OF_RANGE: param id %d outside 0..%d", paramID, b.Cols-1)
	}
	return b.Pos + ParamArrayWord*2 + channel*b.Cols*2 + paramID*2, nil
}

// wordOffset resolves the offset and checks that the whole word lies inside d.
func wordOffset(d []byte, b ChainBlock, channel, paramID int) (int, error) {
	off, err := ParamOffset(b, channel, paramID)
	if err != nil {
		return 0, err
	}
	if off < 0 || off+1 >= len(d) {
		return 0, fmt.Errorf("BODY_TOO_SHORT: word at offset %d needs a body of at least %d bytes, have %d", off, off+2, len(d))
	}
	return off, nil
}

// GetParamRaw reads the raw little-endian u16 word of one parameter.
func GetParamRaw(d []byte, b ChainBlock, channel, paramID int) (uint16, error) {
	off, err := wordOffset(d, b, channel, paramID)
	if err != nil {
		return 0, err
	}
	return uint16(d[off]) | uint16(d[off+1])<<8, nil
}

// SetParamRaw writes the raw little-endian u16 word of one parameter. On error
// the body is left untouched.
func SetParamRaw(d []byte, b ChainBlock, channel, paramID int, raw uint16) error {
	off, err := wordOffset(d, b, channel, paramID)
	if err != nil {
		return err
	}
	d[off] = byte(raw)
	d[off+1] = byte(raw >> 8)
	return nil
}
