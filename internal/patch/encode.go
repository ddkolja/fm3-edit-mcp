package patch

import (
	"errors"
	"fmt"
	"sort"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

type bitWriter struct {
	bytes []byte
	cur   byte
	nbits int
}

func (w *bitWriter) writeBit(bit int) {
	w.cur = (w.cur << 1) | byte(bit&1)
	w.nbits++
	if w.nbits == 8 {
		w.bytes = append(w.bytes, w.cur)
		w.cur = 0
		w.nbits = 0
	}
}

func (w *bitWriter) writeByte(v byte) {
	for i := 7; i >= 0; i-- {
		w.writeBit(int((v >> uint(i)) & 1))
	}
}

func (w *bitWriter) flush() []byte {
	if w.nbits > 0 {
		w.bytes = append(w.bytes, (w.cur<<uint(8-w.nbits))&0xFF)
	}
	return w.bytes
}

func serializeTree(node *huffNode, w *bitWriter) {
	if node.value >= 0 {
		w.writeBit(1)
		w.writeByte(byte(node.value))
		return
	}
	w.writeBit(0)
	serializeTree(node.left, w)
	serializeTree(node.right, w)
}

func buildCodebook(node *huffNode, prefix []int, table map[byte][]int) {
	if node.value >= 0 {
		if len(prefix) == 0 {
			table[byte(node.value)] = []int{0}
			return
		}
		cp := make([]int, len(prefix))
		copy(cp, prefix)
		table[byte(node.value)] = cp
		return
	}
	buildCodebook(node.left, append(prefix, 0), table)
	buildCodebook(node.right, append(prefix, 1), table)
}

// HuffmanCompress builds a frequency tree, serializes it, then emits codes.
func HuffmanCompress(data []byte) []byte {
	if len(data) == 0 {
		return []byte{}
	}
	freq := map[byte]int{}
	for _, b := range data {
		freq[b]++
	}
	type entry struct {
		node  *huffNode
		count int
		order int
	}
	order := 0
	pool := make([]entry, 0, len(freq))
	for sym, count := range freq {
		pool = append(pool, entry{node: &huffNode{value: int(sym)}, count: count, order: order})
		order++
	}
	var root *huffNode
	if len(pool) == 1 {
		only := pool[0].node
		root = &huffNode{value: -1, left: only, right: &huffNode{value: (only.value + 1) & 0xFF}}
	} else {
		for len(pool) > 1 {
			sort.Slice(pool, func(i, j int) bool {
				if pool[i].count != pool[j].count {
					return pool[i].count < pool[j].count
				}
				return pool[i].order < pool[j].order
			})
			n1, n2 := pool[0], pool[1]
			pool = pool[2:]
			pool = append(pool, entry{
				node:  &huffNode{value: -1, left: n1.node, right: n2.node},
				count: n1.count + n2.count,
				order: order,
			})
			order++
		}
		root = pool[0].node
	}
	w := &bitWriter{}
	serializeTree(root, w)
	codebook := map[byte][]int{}
	buildCodebook(root, nil, codebook)
	for _, b := range data {
		code, ok := codebook[b]
		if !ok {
			continue
		}
		for _, bit := range code {
			w.writeBit(bit)
		}
	}
	return w.flush()
}

// ReencodeRawPatch rebuilds the container around a new decompressed body and
// recomputes the CRC. Header bytes (including the name) are preserved.
func ReencodeRawPatch(rawPatch, newBody []byte) []byte {
	out := append([]byte(nil), rawPatch...)
	comp := HuffmanCompress(newBody)
	out[RawPatchDecompSize] = byte(len(newBody) & 0xFF)
	out[RawPatchDecompSize+1] = byte((len(newBody) >> 8) & 0xFF)
	out[RawPatchCompSize] = byte(len(comp) & 0xFF)
	out[RawPatchCompSize+1] = byte((len(comp) >> 8) & 0xFF)
	for i := RawPatchBodyOffset; i < len(out); i++ {
		out[i] = 0
	}
	copy(out[RawPatchBodyOffset:], comp)
	out[RawPatchCRCOffset] = 0
	out[RawPatchCRCOffset+1] = 0
	crc := CRC16CCITT(out, CRCInit)
	out[RawPatchCRCOffset] = byte(crc & 0xFF)
	out[RawPatchCRCOffset+1] = byte(crc >> 8)
	return out
}

// BuildDump frames a raw_patch into the .syx envelope (0x77 head, 8 chunks,
// 0x79 footer) for the FM3. The head carries the slot number; the footer
// carries the XOR of the patch words.
func BuildDump(rawPatch []byte, slot int) ([]byte, error) {
	if slot < 0 || slot > 0x3FFF {
		return nil, errors.New("slot out of range")
	}
	return buildDump(rawPatch, slot)
}

// DeviceChunkPrefix is what every 0x78 frame of a real FM3 dump carries ahead of
// its 3072 packed bytes: the same two bytes `00 08` on all eight chunks, not a
// chunk index. A load whose chunks carry anything else is refused by the unit
// with `64 78 11` (MIDI_ERROR_IMAGE_SIZE_INCORRECT) — measured on fw 13.00.
var DeviceChunkPrefix = []byte{0x00, 0x08}

// EditBufferSlot is the 14-bit preset number that addresses the edit buffer
// (`7F 7F` in the header). A dump addressed this way loads the working buffer
// and never writes a stored preset.
const EditBufferSlot = 0x3FFF

// BuildEditBufferDump frames a raw_patch addressed to the edit buffer. This is
// the form the unit accepts for a host->device load: the same bytes addressed to
// a stored slot are ignored by FM3 fw 13.00 (measured: the edit buffer is
// unchanged after such a send).
func BuildEditBufferDump(rawPatch []byte) ([]byte, error) {
	return buildDump(rawPatch, EditBufferSlot)
}

func buildDump(rawPatch []byte, headSlot int) ([]byte, error) {
	if headSlot < 0 || headSlot > 0x3FFF {
		return nil, errors.New("slot out of range")
	}
	packed := Encode16to3(rawPatch)
	const payloadPerChunk = ChunkBodyBytes
	if len(packed)%payloadPerChunk != 0 {
		return nil, errors.New("raw patch is not a whole number of chunks")
	}
	nchunks := len(packed) / payloadPerChunk
	if nchunks != 8 {
		return nil, errors.New("FM3 expects 8 chunks")
	}
	head := []byte{byte((headSlot >> 7) & 0x7F), byte(headSlot & 0x7F), 0x00, 0x40, 0x00}
	var out []byte
	out = append(out, sysex.Build(sysex.ModelFM3, 0x77, head)...)
	for i := 0; i < nchunks; i++ {
		payload := make([]byte, 0, ChunkDiscriminatorBytes+payloadPerChunk)
		payload = append(payload, DeviceChunkPrefix...)
		payload = append(payload, packed[i*payloadPerChunk:(i+1)*payloadPerChunk]...)
		out = append(out, sysex.Build(sysex.ModelFM3, 0x78, payload)...)
	}
	xor := ComputeRawPatchXOR(rawPatch)
	footer := []byte{byte(xor & 0x7F), byte((xor >> 7) & 0x7F), byte((xor >> 14) & 0x7F)}
	out = append(out, sysex.Build(sysex.ModelFM3, 0x79, footer)...)
	return out, nil
}

// RetargetDump rewrites only the 0x77 header of an existing dump so it addresses
// headSlot, and recomputes that frame's checksum. Chunk and footer frames are
// copied byte for byte: the checksum of a frame covers only its own bytes, and
// the raw-patch CRC does not cover the header.
//
// This is the safe way to re-address a device-produced dump: rebuilding the
// frames from raw_patch loses the device's own chunk prefixes.
func RetargetDump(dump []byte, headSlot int) ([]byte, error) {
	frames, rest := sysex.SplitStream(dump)
	if len(frames) == 0 {
		return nil, errors.New("dump has no frames")
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("dump has %d trailing bytes", len(rest))
	}
	out := make([]byte, 0, len(dump))
	for i, raw := range frames {
		f, err := sysex.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", i, err)
		}
		if f.Fn != 0x77 {
			out = append(out, raw...)
			continue
		}
		if len(f.Payload) < 2 {
			return nil, errors.New("header payload too short")
		}
		payload := append([]byte(nil), f.Payload...)
		payload[0] = byte((headSlot >> 7) & 0x7F)
		payload[1] = byte(headSlot & 0x7F)
		out = append(out, sysex.Build(f.Model, f.Fn, payload)...)
	}
	return out, nil
}

// RetargetDumpToEditBuffer addresses a dump to the edit buffer (7F 7F).
func RetargetDumpToEditBuffer(dump []byte) ([]byte, error) {
	return RetargetDump(dump, EditBufferSlot)
}
