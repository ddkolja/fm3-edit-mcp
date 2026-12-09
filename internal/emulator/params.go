package emulator

import (
	"math"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// subContinuous and subTyped are the fn=0x01 sub-actions that write one
// parameter of the block owning the effect id.
const (
	subContinuous = 0x52 // knob: raw = round(float32 * 65534)
	subTyped      = 0x09 // discrete field: raw = uint16(float32)
)

// SetParamWriteOffset makes the emulator write param id + n instead of param id,
// so a probe that trusts a stale address can be caught offline. Default 0.
func (l *Link) SetParamWriteOffset(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paramOffset = n
}

// ParamWrites reports how many parameter writes the emulator applied to its
// edit buffer. Frames it could not place (unknown effect id, absent block) are
// not counted: the device ignores them silently too.
func (l *Link) ParamWrites() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.paramWrites
}

// selectChannelLocked records the active channel of an effect id, as fn=0x0B
// does on the unit. Later writes to that eid land in this channel.
func (l *Link) selectChannelLocked(eid, ch int) {
	if ch < 0 || ch > 3 {
		return
	}
	if l.channels == nil {
		l.channels = map[int]int{}
	}
	l.channels[eid] = ch
}

// applyParamLocked applies one fn=0x01 sub 0x52/0x09 payload to the edit buffer.
// It reports whether the write landed; a frame the unit could not address
// leaves the buffer untouched, just like the real device.
func (l *Link) applyParamLocked(payload []byte) bool {
	if len(payload) < 11 {
		return false
	}
	sub := payload[0]
	if sub != subContinuous && sub != subTyped {
		return false
	}
	eid := int(sysex.Decode14(payload[2], payload[3]))
	pid := int(sysex.Decode14(payload[4], payload[5]))
	f := septetsToFloat(payload[6:11])

	if len(l.bufferChunks) == 0 {
		return false
	}
	cat, err := catalog.Default()
	if err != nil {
		return false
	}
	blk, inst, ok := cat.BlockByEffectID(eid)
	if !ok || inst != 1 {
		return false
	}
	dec, err := patch.DecodeRawPatch(l.bufferChunks)
	if err != nil || dec.Empty {
		return false
	}
	blocks := body.FindBlocks(dec.Body, blk.Cols)
	if len(blocks) == 0 {
		return false
	}
	ch := l.channels[eid]
	if err := body.SetParamRaw(dec.Body, blocks[0], ch, pid+l.paramOffset, rawFor(sub, f)); err != nil {
		return false
	}
	raw := patch.ReencodeRawPatch(dec.RawPatch, dec.Body)
	dump, err := patch.BuildEditBufferDump(raw)
	if err != nil {
		return false
	}
	chunks := chunkPayloadsOf(dump)
	if len(chunks) == 0 {
		return false
	}
	l.bufferChunks = chunks
	l.paramWrites++
	return true
}

// septetsToFloat rebuilds the float32 from the five septets the editor sends.
func septetsToFloat(s []byte) float32 {
	bits := uint32(s[0]) | uint32(s[1])<<7 | uint32(s[2])<<14 | uint32(s[3])<<21 | uint32(s[4]&0x0F)<<28
	return math.Float32frombits(bits)
}

// rawFor maps a parameter write onto the device's 16-bit word: the continuous
// sub-action is a 0..1 knob position over the 65534 scale, the typed one an
// ordinal truncated toward zero. Out-of-scale values are clamped rather than
// wrapped, so a bad float cannot land on a random word.
func rawFor(sub byte, f float32) uint16 {
	v := float64(f)
	if sub == subTyped {
		if !(v > 0) { // also catches NaN
			return 0
		}
		if v >= 65535 {
			return 65535
		}
		return uint16(v)
	}
	v = math.Floor(v*65534 + 0.5)
	if !(v > 0) {
		return 0
	}
	if v >= 65535 {
		return 65535
	}
	return uint16(v)
}

// chunkPayloadsOf keeps the 0x78 payloads of a dump; those are what the edit
// buffer stores and what a later fn=0x03 0x3FFF reply replays.
func chunkPayloadsOf(dump []byte) [][]byte {
	frames, _ := sysex.SplitStream(dump)
	out := make([][]byte, 0, len(frames))
	for _, raw := range frames {
		f, err := sysex.Parse(raw)
		if err != nil || f.Fn != 0x78 {
			continue
		}
		out = append(out, append([]byte(nil), f.Payload...))
	}
	return out
}
