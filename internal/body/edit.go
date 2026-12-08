package body

import "errors"

// ErrBlockNotFound is returned when the requested block is absent from the body.
var ErrBlockNotFound = errors.New("BLOCK_NOT_FOUND: no such block in this preset")

// AmpEdit describes a per-channel amp change.
type AmpEdit struct {
	Channel  int // 0..3
	TypeID   *int
	Drive    *float64
	Bass     *float64
	Mid      *float64
	Treble   *float64
	Master   *float64
	Presence *float64
	Depth    *float64
	Sag      *float64
	NegFB    *float64
}

func putU16(d []byte, off, v int) {
	if off < 0 || off+1 >= len(d) {
		return
	}
	d[off] = byte(v & 0xFF)
	d[off+1] = byte((v >> 8) & 0xFF)
}

func toRaw(v float64) int {
	if v < 0 {
		v = 0
	}
	if v > 10 {
		v = 10
	}
	return int(v/10.0*65535.0 + 0.5)
}

// ApplyAmpEdit rewrites amp/channel fields in place. The body length never
// changes, so the container can be re-encoded around the same buffer.
func ApplyAmpEdit(d []byte, e AmpEdit) error {
	if e.Channel < 0 || e.Channel > 3 {
		return errors.New("channel must be 0..3")
	}
	start := findChainStart(d)
	if start < 0 {
		return ErrBlockNotFound
	}
	for _, en := range chainEntries(d, start) {
		if blockCols[en.cols] != "Amp" {
			continue
		}
		base := en.pos + BlockHeaderWords*2 + e.Channel*en.cols*2
		if e.TypeID != nil {
			putU16(d, base, *e.TypeID)
		}
		set := func(off int, v *float64) {
			if v != nil {
				putU16(d, base+off*2, toRaw(*v))
			}
		}
		set(2, e.Drive)
		set(4, e.Bass)
		set(6, e.Mid)
		set(8, e.Treble)
		set(10, e.Master)
		set(32, e.Depth)
		set(38, e.Sag)
		set(40, e.Presence)
		set(42, e.NegFB)
		return nil
	}
	return ErrBlockNotFound
}

// ApplyParams rewrites per-channel parameter words of the named block. Index p
// addresses the p-th 16-bit word of the channel's parameter group, using the
// same offset arithmetic as ApplyAmpEdit, so any block can be addressed without
// a dedicated knob table. Values are display units 0..10.
func ApplyParams(d []byte, blockName string, channel int, params map[int]float64) error {
	if channel < 0 || channel > 3 {
		return errors.New("channel must be 0..3")
	}
	for p := range params {
		if p < 0 {
			return errors.New("parameter index must be >= 0")
		}
	}
	start := findChainStart(d)
	if start < 0 {
		return ErrBlockNotFound
	}
	for _, en := range chainEntries(d, start) {
		if blockCols[en.cols] != blockName {
			continue
		}
		base := en.pos + BlockHeaderWords*2 + channel*en.cols*2
		for p, v := range params {
			putU16(d, base+p*2, toRaw(v))
		}
		return nil
	}
	return ErrBlockNotFound
}

// SetSceneChannel points scene index (0..7) at channel letter A..D for the
// named block. Scene words live at header -1 .. +6.
func SetSceneChannel(d []byte, blockName string, scene int, channel int) error {
	if scene < 0 || scene > 7 {
		return errors.New("scene must be 0..7")
	}
	if channel < 0 || channel > 3 {
		return errors.New("channel must be 0..3")
	}
	start := findChainStart(d)
	if start < 0 {
		return ErrBlockNotFound
	}
	for _, en := range chainEntries(d, start) {
		if blockCols[en.cols] != blockName {
			continue
		}
		if scene == 0 {
			putU16(d, en.pos-2, channel)
		} else {
			putU16(d, en.pos+(scene-1)*2, channel)
		}
		return nil
	}
	return ErrBlockNotFound
}

// SetSceneBypass sets the bypass flag of scene index (0..7) for a block.
func SetSceneBypass(d []byte, blockName string, scene int, bypass bool) error {
	if scene < 0 || scene > 7 {
		return errors.New("scene must be 0..7")
	}
	start := findChainStart(d)
	if start < 0 {
		return ErrBlockNotFound
	}
	v := 0
	if bypass {
		v = 1
	}
	for _, en := range chainEntries(d, start) {
		if blockCols[en.cols] != blockName {
			continue
		}
		putU16(d, en.pos+(7+scene)*2, v)
		return nil
	}
	return ErrBlockNotFound
}
