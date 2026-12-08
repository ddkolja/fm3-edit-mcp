package patch

import (
	"errors"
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
	packed := Encode16to3(rawPatch)
	const payloadPerChunk = ChunkBodyBytes
	if len(packed)%payloadPerChunk != 0 {
		return nil, errors.New("raw patch is not a whole number of chunks")
	}
	nchunks := len(packed) / payloadPerChunk
	if nchunks != 8 {
		return nil, errors.New("FM3 expects 8 chunks")
	}
	head := []byte{byte((slot >> 7) & 0x7F), byte(slot & 0x7F), 0x00, 0x40, 0x00}
	var out []byte
	out = append(out, sysex.Build(sysex.ModelFM3, 0x77, head)...)
	for i := 0; i < nchunks; i++ {
		payload := make([]byte, 0, ChunkDiscriminatorBytes+payloadPerChunk)
		payload = append(payload, byte(i&0xFF), byte((i>>8)&0xFF))
		payload = append(payload, packed[i*payloadPerChunk:(i+1)*payloadPerChunk]...)
		out = append(out, sysex.Build(sysex.ModelFM3, 0x78, payload)...)
	}
	xor := ComputeRawPatchXOR(rawPatch)
	footer := []byte{byte(xor & 0x7F), byte((xor >> 7) & 0x7F), byte((xor >> 14) & 0x7F)}
	out = append(out, sysex.Build(sysex.ModelFM3, 0x79, footer)...)
	return out, nil
}
