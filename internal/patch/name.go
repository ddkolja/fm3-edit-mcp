package patch

import (
	"errors"
	"fmt"
)

// The name lives in the raw_patch header as 16 little-endian words, two ASCII
// bytes each, starting at word 4. One byte is reserved for the NUL terminator.
const (
	presetNameOffset   = 2 * PresetNameFirstWord
	presetNameRegion   = 2 * PresetNameMaxWords
	presetNameMaxBytes = presetNameRegion - 1
)

var (
	// ErrNameTooLong means the name does not fit in the 31 writable bytes.
	ErrNameTooLong = errors.New("NAME_TOO_LONG: preset name must be at most 31 ASCII bytes")
	// ErrNameNotASCII means the name carries a byte outside printable ASCII.
	ErrNameNotASCII = errors.New("NAME_NOT_ASCII: preset name must be printable ASCII")
)

// SetPresetName writes name into the magic-name region of an unpacked
// raw_patch, NUL-terminates the region, and recomputes the stored CRC.
// The name is rejected rather than truncated when too long or not ASCII.
func SetPresetName(raw []byte, name string) error {
	end := presetNameOffset + presetNameRegion
	if len(raw) < end || len(raw) < RawPatchCRCOffset+2 {
		return fmt.Errorf("raw_patch too short for a name: %d bytes", len(raw))
	}
	if len(name) > presetNameMaxBytes {
		return ErrNameTooLong
	}
	for i := 0; i < len(name); i++ {
		if b := name[i]; b < 0x20 || b > 0x7E {
			return ErrNameNotASCII
		}
	}

	for i := presetNameOffset; i < end; i++ {
		raw[i] = 0
	}
	copy(raw[presetNameOffset:end], name)

	crc := ComputeRawPatchCRC(raw)
	raw[RawPatchCRCOffset] = byte(crc & 0xFF)
	raw[RawPatchCRCOffset+1] = byte(crc >> 8)
	return nil
}
