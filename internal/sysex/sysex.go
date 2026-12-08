// Package sysex implements the Fractal Audio gen-3 SysEx framing used by the
// FM3 (model byte 0x11) on its USB-CDC control channel.
//
// Wire format (verified against captured frames from FM3 firmware 13.00):
//
//	F0 00 01 74 <model> <fn> <payload...> <xor7> F7
//
// The checksum is the XOR of every byte from F0 up to the last payload byte,
// masked to 7 bits. Example captured frame:
//
//	F0 00 01 74 11 0B 3A 00 00 25 F7   (set channel of block 0x3A to A)
//	XOR(F0..00) = 0xA5 -> 0x25
package sysex

import (
	"errors"
	"fmt"
	"math"
)

// Fractal Audio System Exclusive ID.
const (
	StartByte = 0xF0
	EndByte   = 0xF7
	VendorID  = 0x01 // followed by 0x74 in the full ID triple 00 01 74
)

// Model bytes for Fractal gen-3 devices.
const (
	ModelAxeFxIII = 0x10
	ModelFM3      = 0x11
	ModelFM9      = 0x12
)

// Frame is one decoded SysEx message.
type Frame struct {
	Model   byte
	Fn      byte
	Payload []byte
}

// ErrMalformed is returned when a byte slice is not a valid frame.
var ErrMalformed = errors.New("sysex: malformed frame")

// Checksum returns the XOR-7 checksum over all bytes of a complete frame
// except the checksum byte itself and the trailing F7.
func Checksum(frameWithoutChecksum []byte) byte {
	var x byte
	for _, b := range frameWithoutChecksum {
		x ^= b
	}
	return x & 0x7F
}

// Build assembles a complete frame including checksum and F7.
func Build(model, fn byte, payload []byte) []byte {
	out := make([]byte, 0, 7+len(payload))
	out = append(out, StartByte, 0x00, VendorID, 0x74, model, fn)
	out = append(out, payload...)
	out = append(out, Checksum(out), EndByte)
	return out
}

// Parse decodes one complete frame (F0 .. F7) and verifies its checksum.
func Parse(b []byte) (Frame, error) {
	if len(b) < 8 || b[0] != StartByte || b[len(b)-1] != EndByte {
		return Frame{}, ErrMalformed
	}
	body := b[:len(b)-1] // drop F7
	got := body[len(body)-1]
	if Checksum(body[:len(body)-1]) != got {
		return Frame{}, fmt.Errorf("%w: checksum mismatch", ErrMalformed)
	}
	if body[1] != 0x00 || body[2] != VendorID || body[3] != 0x74 {
		return Frame{}, fmt.Errorf("%w: not a Fractal frame", ErrMalformed)
	}
	if len(body) < 7 {
		return Frame{}, ErrMalformed
	}
	return Frame{
		Model:   body[4],
		Fn:      body[5],
		Payload: append([]byte(nil), body[6:len(body)-1]...),
	}, nil
}

// SplitStream pulls complete frames out of a byte stream that may contain
// partial data at either end. It returns the frames found and the unconsumed
// tail to be prepended to the next read.
func SplitStream(buf []byte) (frames [][]byte, rest []byte) {
	for {
		start := -1
		for i, b := range buf {
			if b == StartByte {
				start = i
				break
			}
		}
		if start < 0 {
			return frames, nil
		}
		end := -1
		for i := start + 1; i < len(buf); i++ {
			if buf[i] == EndByte {
				end = i
				break
			}
		}
		if end < 0 {
			return frames, buf[start:]
		}
		frames = append(frames, append([]byte(nil), buf[start:end+1]...))
		buf = buf[end+1:]
	}
}

// Encode14 packs a 14-bit value into two 7-bit bytes (LSB first), the encoding
// used for block and parameter identifiers.
func Encode14(v uint16) [2]byte {
	return [2]byte{byte(v & 0x7F), byte((v >> 7) & 0x7F)}
}

// Decode14 unpacks two 7-bit bytes into a 14-bit value.
func Decode14(lo, hi byte) uint16 {
	return uint16(lo&0x7F) | uint16(hi&0x7F)<<7
}

// Float32 harness: gen-3 parameter values travel as float32 spread over
// five 7-bit bytes. The exact packing is device-side "wire value"; callers
// must not assume linear scaling.
func EncodeFloat32(f float32) [5]byte {
	bits := math.Float32bits(f)
	var out [5]byte
	for i := 0; i < 4; i++ {
		out[i] = byte((bits >> (7 * uint(i))) & 0x7F)
	}
	out[4] = byte((bits >> 28) & 0x0F)
	return out
}
