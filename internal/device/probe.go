package device

import "github.com/nikolai/fm3-edit-mcp/internal/sysex"

// BuildParamFrameRaw builds a fn=0x01 parameter frame with an arbitrary
// sub-action and value encoding, for protocol probing. Called only by
// diagnostics; not part of the supported API.
func BuildParamFrameRaw(sub byte, effectID, paramID uint16, value [5]byte) []byte {
	e := sysex.Encode14(effectID)
	p := sysex.Encode14(paramID)
	payload := []byte{sub, 0x00, e[0], e[1], p[0], p[1],
		value[0], value[1], value[2], value[3], value[4], 0x00, 0x00, 0x00, 0x00}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}

// BuildParamFrame16 builds a frame carrying a 16-bit value as two septets
// (an alternative encoding some gen-3 sub-actions use).
func BuildParamFrame16(sub byte, effectID, paramID uint16, v uint16) []byte {
	e := sysex.Encode14(effectID)
	p := sysex.Encode14(paramID)
	payload := []byte{sub, 0x00, e[0], e[1], p[0], p[1],
		byte(v & 0x7F), byte((v >> 7) & 0x7F), 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
	return sysex.Build(sysex.ModelFM3, 0x01, payload)
}
