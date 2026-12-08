// Package patch decodes the gen-3 preset container:
//
//	chunk payload (3074 B) = 2-byte chunk discriminator + 3072 packed bytes
//	packed bytes           = 1024 words, 3 septets each (lo, mid, hi)
//	raw_patch              = concatenation of all chunks' packed bytes, unpacked
//	                         3 -> 2 bytes per word, little-endian
//
// The raw_patch header carries a CRC-16/CCITT (seeded 0xAA55) over the whole
// image with the CRC field zeroed, the decompressed body size, the compressed
// body size, and a dynamic-Huffman bitstream.
//
// Layout constants and algorithms follow the Apache-2.0 `fractal-midi`
// container codec (packages/fractal-midi/src/shared/presetContainer.ts), which
// is byte-verified against Fractal factory banks.
package patch

import (
	"errors"
	"fmt"
)

const (
	RawPatchCRCOffset       = 0x04
	RawPatchDecompSize      = 0x48
	RawPatchCompSize        = 0x4A
	RawPatchBodyOffset      = 0x4C
	ChunkDiscriminatorBytes = 2
	ChunkBodyBytes          = 3072

	PresetNameMagic     = 0xAA55
	PresetNameMagicWord = 1
	PresetNameFirstWord = 4
	PresetNameMaxWords  = 16
	CRCInit             = 0xAA55
	maxHuffmanTreeDepth = 256
)

// ErrNotPatch means the image does not start with the expected magic.
var ErrNotPatch = errors.New("PATCH_BAD_MAGIC: name magic 0xAA55 not found")

// Decode3to16 unpacks the 3-septet stream into the little-endian byte image.
func Decode3to16(payload []byte) []byte {
	words := len(payload) / 3
	out := make([]byte, words*2)
	for i := 0; i < words; i++ {
		o := i * 3
		v := (uint16(payload[o]) | uint16(payload[o+1])<<7 | uint16(payload[o+2])<<14) & 0xFFFF
		out[i*2] = byte(v)
		out[i*2+1] = byte(v >> 8)
	}
	return out
}

// Encode16to3 is the inverse of Decode3to16.
func Encode16to3(raw []byte) []byte {
	words := len(raw) / 2
	out := make([]byte, words*3)
	for i := 0; i < words; i++ {
		v := uint16(raw[i*2]) | uint16(raw[i*2+1])<<8
		out[i*3] = byte(v & 0x7F)
		out[i*3+1] = byte((v >> 7) & 0x7F)
		out[i*3+2] = byte((v >> 14) & 0x7F)
	}
	return out
}

// CRC16CCITT computes CRC-16/CCITT (poly 0x1021, MSB-first) with the device seed.
func CRC16CCITT(data []byte, init uint16) uint16 {
	crc := init
	for _, b := range data {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// ComputeRawPatchCRC is the CRC the device validates: over the whole image with
// the stored CRC field zeroed.
func ComputeRawPatchCRC(raw []byte) uint16 {
	tmp := append([]byte(nil), raw...)
	if len(tmp) > RawPatchCRCOffset+1 {
		tmp[RawPatchCRCOffset] = 0
		tmp[RawPatchCRCOffset+1] = 0
	}
	return CRC16CCITT(tmp, CRCInit)
}

// ComputeRawPatchXOR is the value carried by the 0x79 footer.
func ComputeRawPatchXOR(raw []byte) uint16 {
	var x uint16
	for i := 0; i+1 < len(raw); i += 2 {
		x ^= uint16(raw[i]) | uint16(raw[i+1])<<8
	}
	return x
}

type bitReader struct {
	data []byte
	pos  int
	bit  int
}

func (r *bitReader) exhausted() bool { return r.pos >= len(r.data) }

func (r *bitReader) readBit() int {
	if r.pos >= len(r.data) {
		return 0
	}
	b := r.data[r.pos]
	out := (b >> (7 - r.bit)) & 1
	r.bit++
	if r.bit == 8 {
		r.bit = 0
		r.pos++
	}
	return int(out)
}

func (r *bitReader) readByte() int {
	v := 0
	for i := 0; i < 8; i++ {
		v = (v << 1) | r.readBit()
	}
	return v
}

type huffNode struct {
	value int // >= 0 leaf, -1 internal
	left  *huffNode
	right *huffNode
}

func buildTree(r *bitReader, depth int) (*huffNode, error) {
	if r.exhausted() {
		return nil, errors.New("huffman tree runs past end of data")
	}
	if depth > maxHuffmanTreeDepth {
		return nil, errors.New("data does not start with a huffman tree")
	}
	if r.readBit() == 1 {
		return &huffNode{value: r.readByte(), left: nil, right: nil}, nil
	}
	left, err := buildTree(r, depth+1)
	if err != nil {
		return nil, err
	}
	right, err := buildTree(r, depth+1)
	if err != nil {
		return nil, err
	}
	return &huffNode{value: -1, left: left, right: right}, nil
}

// HuffmanUncompress expands the dynamic-Huffman body to outSize bytes.
func HuffmanUncompress(data []byte, outSize int) ([]byte, error) {
	r := &bitReader{data: data}
	root, err := buildTree(r, 0)
	if err != nil {
		return nil, err
	}
	out := make([]byte, outSize)
	i := 0
	for ; i < outSize; i++ {
		if r.exhausted() {
			break
		}
		node := root
		for node.value < 0 {
			if r.readBit() == 1 {
				node = node.right
			} else {
				node = node.left
			}
			if node == nil {
				return nil, errors.New("huffman walk left the tree")
			}
		}
		out[i] = byte(node.value)
	}
	return out[:i], nil
}

// Decoded is the container view of a preset.
type Decoded struct {
	RawPatch    []byte
	Body        []byte
	StoredCRC   uint16
	ComputedCRC uint16
	CRCValid    bool
	DecompSize  int
	CompSize    int
	Empty       bool
}

// DecodeRawPatch assembles chunk payloads and decodes the container.
func DecodeRawPatch(chunks [][]byte) (*Decoded, error) {
	total := 0
	for _, c := range chunks {
		if len(c) < ChunkDiscriminatorBytes {
			return nil, fmt.Errorf("chunk too short: %d bytes", len(c))
		}
		total += len(c) - ChunkDiscriminatorBytes
	}
	packed := make([]byte, 0, total)
	for _, c := range chunks {
		packed = append(packed, c[ChunkDiscriminatorBytes:]...)
	}
	raw := Decode3to16(packed)
	if len(raw) < RawPatchBodyOffset {
		return nil, ErrNotPatch
	}
	d := &Decoded{RawPatch: raw}
	d.StoredCRC = uint16(raw[RawPatchCRCOffset]) | uint16(raw[RawPatchCRCOffset+1])<<8
	d.ComputedCRC = ComputeRawPatchCRC(raw)
	d.CRCValid = d.StoredCRC == d.ComputedCRC
	d.DecompSize = int(uint16(raw[RawPatchDecompSize]) | uint16(raw[RawPatchDecompSize+1])<<8)
	d.CompSize = int(uint16(raw[RawPatchCompSize]) | uint16(raw[RawPatchCompSize+1])<<8)
	d.Empty = d.CompSize == 0
	if d.Empty {
		return d, nil
	}
	if RawPatchBodyOffset+d.CompSize > len(raw) {
		return nil, fmt.Errorf("%w: compressed body overruns image", ErrNotPatch)
	}
	body, err := HuffmanUncompress(raw[RawPatchBodyOffset:RawPatchBodyOffset+d.CompSize], d.DecompSize)
	if err != nil {
		return nil, err
	}
	d.Body = body
	return d, nil
}

// ChunkWord reads word n of a chunk payload.
func ChunkWord(chunk []byte, n int) uint16 {
	off := ChunkDiscriminatorBytes + n*3
	if off+2 >= len(chunk) {
		return 0
	}
	return uint16(chunk[off]) | uint16(chunk[off+1])<<7 | uint16(chunk[off+2])<<14
}

// PresetName decodes the ASCII name carried by chunk 0.
func PresetName(chunk0 []byte) (string, error) {
	if len(chunk0) < ChunkDiscriminatorBytes+3*(PresetNameFirstWord+PresetNameMaxWords) {
		return "", fmt.Errorf("%w: chunk 0 too short", ErrNotPatch)
	}
	if ChunkWord(chunk0, PresetNameMagicWord) != PresetNameMagic {
		return "", ErrNotPatch
	}
	var out []byte
	for i := 0; i < PresetNameMaxWords; i++ {
		w := ChunkWord(chunk0, PresetNameFirstWord+i)
		lo := byte(w & 0xFF)
		if lo == 0 {
			break
		}
		out = append(out, lo)
		hi := byte((w >> 8) & 0xFF)
		if hi == 0 {
			break
		}
		out = append(out, hi)
	}
	s := string(out)
	for len(s) > 0 && (s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s, nil
}
