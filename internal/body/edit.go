package body

import (
	"errors"
	"fmt"
	"strings"
)

// Scene name table: eight fixed cells at the very head of the decompressed body.
const (
	SceneNamesBase = 0x04
	SceneNameCell  = 32
)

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

// SetSceneName writes the display name of scene index (0..7). The name table
// lives at the head of the body: eight fixed 32-byte cells from SceneNamesBase,
// ASCII, padded with spaces and closed by a NUL terminator. Long names are an
// error rather than a silent truncation, because the device keeps 31 visible
// characters and a shortened name would no longer match the recipe.
func SetSceneName(d []byte, scene int, name string) error {
	if scene < 0 || scene > 7 {
		return errors.New("scene must be 0..7")
	}
	if len(name) > 31 {
		return fmt.Errorf("scene name %q too long (max 31 characters)", name)
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] > 0x7e {
			return fmt.Errorf("scene name %q is not printable ASCII", name)
		}
	}
	off := SceneNamesBase + scene*SceneNameCell
	if off+SceneNameCell > len(d) {
		return errors.New("BODY_TOO_SHORT: no room for the scene name table")
	}
	cell := d[off : off+SceneNameCell]
	for i := range cell {
		cell[i] = ' '
	}
	copy(cell, name)
	cell[len(name)] = 0
	return nil
}

// SceneName reads back the display name of scene index (0..7) from the same
// fixed cells SetSceneName writes.
func SceneName(d []byte, scene int) (string, error) {
	if scene < 0 || scene > 7 {
		return "", errors.New("scene must be 0..7")
	}
	off := SceneNamesBase + scene*SceneNameCell
	if off+SceneNameCell > len(d) {
		return "", errors.New("BODY_TOO_SHORT: no room for the scene name table")
	}
	cell := d[off : off+SceneNameCell]
	end := len(cell)
	for i, b := range cell {
		if b == 0 {
			end = i
			break
		}
	}
	return strings.TrimRight(string(cell[:end]), " "), nil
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
