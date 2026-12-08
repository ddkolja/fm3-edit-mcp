package device

import (
	"math"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// Sub-actions of fn=0x01 for parameter writes (gen-3, captured from the
// official editor): 0x09 discrete/type select, 0x52 continuous knob.
var (
	SubActionSetTyped      = [2]byte{0x09, 0x00}
	SubActionSetContinuous = [2]byte{0x52, 0x00}
	SubActionStorePreset   = byte(0x26)
)

func float32Septets(v float32) [5]byte {
	bits := math.Float32bits(v)
	var out [5]byte
	for i := 0; i < 4; i++ {
		out[i] = byte((bits >> (7 * uint(i))) & 0x7F)
	}
	out[4] = byte((bits >> 28) & 0x0F)
	return out
}

// BuildSetParamContinuous frames a knob write for one effect parameter.
// normalized is the display value divided by the knob's maximum (0..1 for a
// 0..10 knob).
func BuildSetParamContinuous(effectID, paramID uint16, normalized float32) []byte {
	e := sysex.Encode14(effectID)
	p := sysex.Encode14(paramID)
	f := float32Septets(normalized)
	payload := []byte{SubActionSetContinuous[0], SubActionSetContinuous[1], e[0], e[1], p[0], p[1],
		f[0], f[1], f[2], f[3], f[4], 0x00, 0x00, 0x00, 0x00}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}

// BuildSetParamTyped frames a discrete/type selection write.
func BuildSetParamTyped(effectID, paramID uint16, ordinal float32) []byte {
	e := sysex.Encode14(effectID)
	p := sysex.Encode14(paramID)
	f := float32Septets(ordinal)
	payload := []byte{SubActionSetTyped[0], SubActionSetTyped[1], e[0], e[1], p[0], p[1],
		f[0], f[1], f[2], f[3], f[4], 0x00, 0x00, 0x00, 0x00}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}

// BuildSwitchPreset frames the undocumented gen-3 preset switch
// (fn=0x01 sub=0x27, preset number as 14-bit LE septet at payload 6-7).
func BuildSwitchPreset(slot int) []byte {
	payload := []byte{0x27, 0, 0, 0, 0, 0,
		byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}

// BuildStorePreset frames the editor's STORE op for a preset slot.
func BuildStorePreset(slot int) []byte {
	payload := []byte{SubActionStorePreset, 0, 0, 0, 0, 0,
		byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}
