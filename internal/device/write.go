package device

import (
	"fmt"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// WritePresetDump sends a complete .syx preset stream to the device.
//
// STATUS: not hardware-verified. The device does not acknowledge individual
// 0x77/0x78/0x79 frames in the reply stream, so the only proof of a successful
// write is reading the slot back and comparing the decoded patch. Callers must
// verify; this function deliberately returns no success claim beyond the bytes
// actually written.
func (s *Session) WritePresetDump(frames [][]byte, gap time.Duration) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	written := 0
	for i, raw := range frames {
		if _, err := sysex.Parse(raw); err != nil {
			return written, fmt.Errorf("frame %d: %w", i, err)
		}
		n, err := s.link.Write(raw)
		if err != nil {
			return written, fmt.Errorf("frame %d write: %w", i, err)
		}
		written += n
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	return written, nil
}

// SplitFrames splits a .syx byte stream into raw frames.
func SplitFrames(b []byte) [][]byte {
	frames, _ := sysex.SplitStream(b)
	return frames
}
