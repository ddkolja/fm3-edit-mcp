package device

import (
	"errors"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// Protocol functions used by this package.
const (
	FnRequestPresetDump     = 0x03 // stored preset -> 0x77/0x78/0x79 reply
	FnRequestEditBuffer     = 0x43 // active buffer -> 0x51 head + 0x52 bodies
	FnPresetDumpHead        = 0x77
	FnPresetDumpChunk       = 0x78
	FnPresetDumpFooter      = 0x79
	FnEditBufferHead        = 0x51
	FnEditBufferBody        = 0x52
	FnSetParam              = 0x01
	FnSetScene              = 0x0A
	FnSetChannel            = 0x0B
	FnSwitchPreset          = 0x01 // sub 0x27 inside fn 0x01 envelope
	PresetSwitchSubFunction = 0x27
)

// PresetDumpChunks is the chunk count (0x78 frames) of a complete stored-preset
// dump. Anything else is a truncated reply.
const PresetDumpChunks = 8

// PresetDump is a raw stored-preset dump received from the device.
type PresetDump struct {
	Preset int
	Head   sysex.Frame
	Chunks []sysex.Frame
	Footer sysex.Frame
}

// ErrIncompleteDump means the reply chain was not whole: no footer 0x79, or a
// chunk count other than PresetDumpChunks (the unit answers 0x03 with a short
// chain for up to ~2.5 s after STORE).
var ErrIncompleteDump = errors.New("DEVICE_INCOMPLETE_DUMP: incomplete 0x77/0x78/0x79 chain")

// RequestStoredDump asks the device for stored preset slot and collects the
// 0x77/0x78/0x79 chain. Read-only: mutates nothing on the device.
//
// A dump is only returned whole (PresetDumpChunks chunks plus the footer);
// anything shorter is ErrIncompleteDump and a nil dump, so a caller that
// verifies right after STORE cannot mistake a truncated chain for a preset.
//
// Status: Protocol verified (FM9 hardware); Experimental on FM3 fw 13.00 —
// the request shape is byte-confirmed, the FM3 reply has not yet been captured.
func (s *Session) RequestStoredDump(slot int, timeout time.Duration) (*PresetDump, error) {
	if slot < 0 || slot > 0x3FFF {
		return nil, errors.New("slot out of range 0..16383")
	}
	payload := []byte{byte((slot >> 7) & 0x7F), byte(slot & 0x7F), 0x00}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sendLocked(payload, FnRequestPresetDump); err != nil {
		return nil, err
	}

	out := &PresetDump{Preset: slot}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, ok := s.nextLocked(time.Until(deadline))
		if !ok {
			break
		}
		f, err := sysex.Parse(raw)
		if err != nil {
			continue
		}
		switch f.Fn {
		case FnPresetDumpHead:
			out.Head = f
		case FnPresetDumpChunk:
			out.Chunks = append(out.Chunks, f)
		case FnPresetDumpFooter:
			out.Footer = f
			if out.Head.Payload == nil {
				// A footer that precedes any head is a leftover from an
				// earlier exchange, not the answer to this request.
				continue
			}
			if len(out.Chunks) != PresetDumpChunks {
				return nil, ErrIncompleteDump
			}
			return out, nil
		}
	}
	if out.Head.Payload == nil || len(out.Chunks) == 0 {
		return nil, errors.New("DEVICE_NO_DUMP: no 0x77/0x78 frames received")
	}
	return out, ErrIncompleteDump
}

// EditBufferDump is the active working buffer as received.
type EditBufferDump struct {
	Head   sysex.Frame
	Bodies []sysex.Frame
}

// RequestEditBuffer asks the device for its active working buffer
// (fn=0x43 -> 0x51 head + run of 0x52 bodies, no tail). Read-only.
//
// Status: Protocol verified (FM9 hardware); Experimental on FM3.
func (s *Session) RequestEditBuffer(quiet time.Duration, timeout time.Duration) (*EditBufferDump, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sendLocked(nil, FnRequestEditBuffer); err != nil {
		return nil, err
	}
	out := &EditBufferDump{}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		wait := time.Until(deadline)
		if wait > quiet {
			wait = quiet
		}
		raw, ok := s.nextLocked(wait)
		if !ok {
			if out.Head.Payload != nil {
				break
			}
			continue
		}
		f, err := sysex.Parse(raw)
		if err != nil {
			continue
		}
		switch f.Fn {
		case FnEditBufferHead:
			out.Head = f
		case FnEditBufferBody:
			out.Bodies = append(out.Bodies, f)
		}
	}
	if out.Head.Payload == nil {
		return nil, errors.New("DEVICE_NO_DUMP: no 0x51 edit-buffer head received")
	}
	return out, nil
}

func (s *Session) sendLocked(payload []byte, fn byte) error {
	frame := sysex.Build(sysex.ModelFM3, fn, payload)
	_, err := s.link.Write(frame)
	return err
}

func (s *Session) nextLocked(d time.Duration) ([]byte, bool) {
	select {
	case raw := <-s.inbox:
		return raw, true
	case <-time.After(d):
		return nil, false
	}
}
