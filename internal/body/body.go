// Package body decodes the decompressed gen-3 preset body into a structured
// view: the 4x12 routing grid, the placed block chain with per-scene channel
// and bypass state, and per-channel amp/cab data.
//
// Offsets follow the Apache-2.0 fractal-gen3 `presetBody.ts` decoder
// (BLOCK_HEADER_WORDS=23, grid base 0x104, scene words at header -1..+14),
// which is byte-verified against Fractal factory banks.
package body

import (
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
)

//go:embed catalog/types.json
var catalogFS embed.FS

const (
	BlockHeaderWords = 23
	GridBase         = 0x104
	GridRows         = 4
	GridCols         = 12
	chainScanStart   = 0x200
	channelLetters   = "ABCD"
)

var typeIDs map[string]map[string]string

func init() {
	raw, err := catalogFS.ReadFile("catalog/types.json")
	if err != nil {
		return
	}
	_ = json.Unmarshal(raw, &typeIDs)
}

// TypeName returns the display name of a block's type id, when the catalog has it.
func TypeName(block string, id int) string {
	if typeIDs == nil {
		return ""
	}
	fam, ok := typeIDs[block]
	if !ok {
		return ""
	}
	return fam[fmt.Sprint(id)]
}

// TypeID is the inverse of TypeName: it returns the catalog id of a block's type
// name. The second result is false when the block family or the name is unknown,
// so callers can reject a typo instead of writing id 0.
func TypeID(block, name string) (int, bool) {
	if typeIDs == nil || name == "" {
		return 0, false
	}
	fam, ok := typeIDs[block]
	if !ok {
		return 0, false
	}
	for id, n := range fam {
		if n != name {
			continue
		}
		v, err := strconv.Atoi(id)
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

// GridCell is one placed effect on the routing grid.
type GridCell struct {
	EffectID  int    `json:"effect_id"`
	Name      string `json:"name"`
	Row       int    `json:"row"`
	Col       int    `json:"col"`
	RouteFlag int    `json:"route_flag"`
	IsShunt   bool   `json:"is_shunt,omitempty"`
}

// ChannelData holds per-channel amp/cab parameters (amp knobs are 0..10).
type ChannelData struct {
	TypeID   int     `json:"type_id"`
	Type     string  `json:"type,omitempty"`
	Drive    float64 `json:"drive,omitempty"`
	Bass     float64 `json:"bass,omitempty"`
	Mid      float64 `json:"mid,omitempty"`
	Treble   float64 `json:"treble,omitempty"`
	Master   float64 `json:"master,omitempty"`
	Depth    float64 `json:"depth,omitempty"`
	Sag      float64 `json:"sag,omitempty"`
	Presence float64 `json:"presence,omitempty"`
	NegFB    float64 `json:"negative_feedback,omitempty"`
	// Cab-specific fields.
	Mode    int `json:"mode"`
	DynaCab int `json:"dynacab"`
	Mic     int `json:"mic"`
}

// Block is one placed block in the preset chain.
type Block struct {
	Block         string                 `json:"block"`
	Cols          int                    `json:"cols"`
	Rows          int                    `json:"rows"`
	Offset        int                    `json:"offset"`
	ParamsOffset  int                    `json:"params_offset"`
	TypeID        int                    `json:"type_id,omitempty"`
	Type          string                 `json:"type,omitempty"`
	SceneChannels []string               `json:"scene_channels,omitempty"`
	SceneBypass   []bool                 `json:"scene_bypass,omitempty"`
	Channels      map[string]ChannelData `json:"channels,omitempty"`
	Bank1         int                    `json:"bank1,omitempty"`
	Cab1          int                    `json:"cab1,omitempty"`
	Cab2          int                    `json:"cab2,omitempty"`
}

// Body is the decoded preset.
type Body struct {
	Grid   []GridCell `json:"grid"`
	Blocks []Block    `json:"blocks"`
	Size   int        `json:"size"`
}

// Block column-count table (FM3 firmware 13.00).
var blockCols = map[int]string{
	96: "Plex Delay", 48: "Ten-Tap", 40: "Resonator", 37: "Comp", 35: "Phaser",
	33: "Flanger", 29: "Chorus", 26: "PEQ", 25: "Wah", 24: "Looper", 22: "Tremolo",
	21: "Rotary", 20: "GEQ", 19: "Gate", 17: "Mixer", 13: "RingMod", 12: "Enhancer",
	11: "Enhancer", 10: "Vol/Pan", 7: "Multiplexer", 6: "Return", 2: "Send",
	144: "Amp", 121: "MultiTap", 114: "Pitch", 113: "Pitch", 106: "Cab", 101: "Cab",
	88: "Delay", 71: "Reverb", 43: "Drive", 42: "Drive",
}

// Effect id -> family, instances are base..base+3.
var effectBases = map[int]string{
	37: "Input", 42: "Output", 46: "Comp", 50: "GEQ", 54: "PEQ", 58: "Amp",
	62: "Cab", 66: "Reverb", 70: "Delay", 74: "MultiTap", 78: "Chorus",
	82: "Flanger", 86: "Rotary", 90: "Phaser", 94: "Wah", 98: "Formant",
	102: "Vol/Pan", 106: "Tremolo", 110: "Pitch", 114: "Filter", 118: "Drive",
	122: "Enhancer", 126: "Mixer", 130: "Synth", 138: "Megatap", 142: "Crossover",
	146: "Gate", 150: "RingMod", 154: "MultiComp", 158: "Ten-Tap", 162: "Resonator",
	166: "Looper", 170: "Tone Match", 174: "RTA", 178: "Plex Delay", 182: "Send",
	186: "Return", 191: "Multiplexer", 195: "IR Player",
}

func u16(d []byte, off int) int {
	if off < 0 || off+1 >= len(d) {
		return 0
	}
	return int(d[off]) | int(d[off+1])<<8
}

func scale10(raw int) float64 { return float64(raw) / 65535.0 * 10.0 }

func gridName(eid int) (string, bool) {
	if eid > 1000 {
		return fmt.Sprintf("Shunt %d", eid-1023), true
	}
	// Exact family match first, then instance offset 0..3.
	if n, ok := effectBases[eid]; ok {
		return n, false
	}
	for base, name := range effectBases {
		if eid > base && eid <= base+3 {
			return fmt.Sprintf("%s %d", name, eid-base+1), false
		}
	}
	return fmt.Sprintf("eid_%d", eid), false
}

func parseGrid(d []byte) []GridCell {
	wordsPerCol := GridRows * 2
	out := []GridCell{}
	for col := 0; col < GridCols; col++ {
		for row := 0; row < GridRows; row++ {
			idx := col*wordsPerCol + row*2
			eid := u16(d, GridBase+idx*2)
			flag := u16(d, GridBase+(idx+1)*2)
			if eid == 0 {
				continue
			}
			name, shunt := gridName(eid)
			out = append(out, GridCell{EffectID: eid, Name: name, Row: row, Col: col, RouteFlag: flag, IsShunt: shunt})
		}
	}
	return out
}

func findChainStart(d []byte) int {
	size := (BlockHeaderWords + 25) * 2
	for off := chainScanStart; off < len(d)-70; off += 2 {
		if u16(d, off+30) != 25 || u16(d, off+32) != 1 {
			continue
		}
		next := off + size
		if next+34 <= len(d) && u16(d, next+30) == 25 && u16(d, next+32) == 1 {
			return off
		}
	}
	return -1
}

type entry struct{ pos, cols, rows int }

func chainEntries(d []byte, start int) []entry {
	var out []entry
	pos := start
	for pos+BlockHeaderWords*2+2 <= len(d) {
		cols := u16(d, pos+30)
		rows := u16(d, pos+32)
		if cols == 0 || rows == 0 || cols > 500 || rows > 8 {
			break
		}
		if !(cols == 25 && rows == 1) {
			out = append(out, entry{pos: pos, cols: cols, rows: rows})
		}
		pos += (BlockHeaderWords + cols*rows) * 2
	}
	return out
}

// Decode parses the decompressed body.
func Decode(d []byte) Body {
	b := Body{Grid: parseGrid(d), Size: len(d)}
	start := findChainStart(d)
	if start < 0 {
		return b
	}
	for _, e := range chainEntries(d, start) {
		name, ok := blockCols[e.cols]
		if !ok {
			continue
		}
		params := e.pos + BlockHeaderWords*2
		blk := Block{Block: name, Cols: e.cols, Rows: e.rows, Offset: e.pos, ParamsOffset: params}

		if e.pos >= 2 {
			chans := []string{}
			chans = append(chans, chanLetter(u16(d, e.pos-2)))
			for i := 0; i < 7; i++ {
				chans = append(chans, chanLetter(u16(d, e.pos+i*2)))
			}
			blk.SceneChannels = chans
			for i := 0; i < 8; i++ {
				blk.SceneBypass = append(blk.SceneBypass, u16(d, e.pos+(7+i)*2) != 0)
			}
		}

		if name == "Amp" && e.rows >= 4 {
			blk.Channels = map[string]ChannelData{}
			for ch := 0; ch < 4; ch++ {
				base := params + ch*e.cols*2
				tid := u16(d, base)
				c := ChannelData{
					TypeID:   tid,
					Type:     TypeName("Amp", tid),
					Drive:    scale10(u16(d, base+2*2)),
					Bass:     scale10(u16(d, base+4*2)),
					Mid:      scale10(u16(d, base+6*2)),
					Treble:   scale10(u16(d, base+8*2)),
					Master:   scale10(u16(d, base+10*2)),
					Depth:    scale10(u16(d, base+32*2)),
					Sag:      scale10(u16(d, base+38*2)),
					Presence: scale10(u16(d, base+40*2)),
					NegFB:    scale10(u16(d, base+42*2)),
				}
				blk.Channels[string(channelLetters[ch])] = c
			}
		} else if name == "Cab" && e.rows >= 4 {
			blk.Bank1 = u16(d, e.pos+17*2)
			blk.Cab1 = u16(d, e.pos+21*2)
			blk.Cab2 = u16(d, e.pos+22*2)
			blk.Channels = map[string]ChannelData{}
			for ch := 0; ch < 4; ch++ {
				base := params + ch*e.cols*2
				blk.Channels[string(channelLetters[ch])] = ChannelData{
					TypeID:  u16(d, base+25*2),
					Mode:    u16(d, base+25*2),
					DynaCab: u16(d, base+79*2),
					Mic:     u16(d, base+83*2),
				}
			}
		} else if e.rows >= 4 {
			blk.Channels = map[string]ChannelData{}
			for ch := 0; ch < 4; ch++ {
				base := params + ch*e.cols*2
				tid := u16(d, base)
				blk.Channels[string(channelLetters[ch])] = ChannelData{TypeID: tid, Type: TypeName(name, tid)}
			}
		}
		b.Blocks = append(b.Blocks, blk)
	}
	return b
}

func chanLetter(v int) string {
	if v >= 0 && v < 4 {
		return string(channelLetters[v])
	}
	return fmt.Sprintf("ch_%d", v)
}
