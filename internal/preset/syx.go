// Package preset implements offline handling of Fractal .syx preset files.
//
// A preset .syx (as exported by FM3-Edit or shipped by preset vendors) is a
// literal SysEx byte stream built from three message classes:
//
//	0x77  head    — preset envelope (slot, name-ish metadata), 13 bytes
//	0x78  chunk   — body payload, 3082 bytes each on FM3 fw 13.00
//	0x79  footer  — end of preset, 13 bytes
//
// Every message carries its own XOR-7 checksum (see package sysex).
package preset

import (
	"errors"
	"fmt"
	"os"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// Fn values for the stored-preset envelope.
const (
	FnHead   = 0x77
	FnChunk  = 0x78
	FnFooter = 0x79
)

// File is a parsed preset .syx.
type File struct {
	Path   string
	Head   sysex.Frame
	Chunks []sysex.Frame
	Footer sysex.Frame
}

// ErrNotPresetFile means the stream is not a preset dump (could be firmware,
// system settings, IR, etc.) and must not be sent to the device as a preset.
var ErrNotPresetFile = errors.New("SYX_NOT_A_PRESET: stream is not a 0x77/0x78/0x79 preset dump")

// ErrEmpty means the file contained no frames.
var ErrEmpty = errors.New("SYX_EMPTY: no SysEx frames found")

// Parse reads and validates a .syx preset file.
func Parse(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseBytes(path, raw)
}

// ParseBytes parses a byte stream already in memory.
func ParseBytes(path string, raw []byte) (*File, error) {
	rawFrames, rest := sysex.SplitStream(raw)
	if len(rest) > 0 {
		return nil, fmt.Errorf("%w: truncated frame at end (%d bytes)", ErrNotPresetFile, len(rest))
	}
	if len(rawFrames) == 0 {
		return nil, ErrEmpty
	}
	f := &File{Path: path}
	seenHead := false
	for i, rf := range rawFrames {
		frame, err := sysex.Parse(rf)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", i, err)
		}
		if frame.Model != sysex.ModelFM3 && frame.Model != sysex.ModelFM9 && frame.Model != sysex.ModelAxeFxIII {
			return nil, fmt.Errorf("%w: unexpected model byte 0x%02X", ErrNotPresetFile, frame.Model)
		}
		switch frame.Fn {
		case FnHead:
			if seenHead {
				return nil, fmt.Errorf("%w: second 0x77 head", ErrNotPresetFile)
			}
			f.Head = frame
			seenHead = true
		case FnChunk:
			if !seenHead {
				return nil, fmt.Errorf("%w: chunk before head", ErrNotPresetFile)
			}
			f.Chunks = append(f.Chunks, frame)
		case FnFooter:
			f.Footer = frame
		default:
			return nil, fmt.Errorf("%w: unsupported function 0x%02X", ErrNotPresetFile, frame.Fn)
		}
	}
	if !seenHead || len(f.Chunks) == 0 || f.Footer.Payload == nil {
		return nil, fmt.Errorf("%w: incomplete envelope (head=%v chunks=%d footer=%v)",
			ErrNotPresetFile, seenHead, len(f.Chunks), f.Footer.Payload != nil)
	}
	return f, nil
}

// Bytes rebuilds the .syx stream byte for byte.
func (f *File) Bytes() []byte {
	var out []byte
	out = append(out, sysex.Build(f.Head.Model, f.Head.Fn, f.Head.Payload)...)
	for _, c := range f.Chunks {
		out = append(out, sysex.Build(c.Model, c.Fn, c.Payload)...)
	}
	out = append(out, sysex.Build(f.Footer.Model, f.Footer.Fn, f.Footer.Payload)...)
	return out
}

// BodyLength reports the total payload bytes carried by the chunks.
func (f *File) BodyLength() int {
	n := 0
	for _, c := range f.Chunks {
		n += len(c.Payload)
	}
	return n
}

// Summary is the agent-facing description of a parsed preset file.
type Summary struct {
	Path        string `json:"path"`
	ModelByte   string `json:"model_byte"`
	HeadHex     string `json:"head_hex"`
	Chunks      int    `json:"chunks"`
	ChunkLength int    `json:"chunk_payload_bytes"`
	BodyBytes   int    `json:"body_bytes"`
	FooterHex   string `json:"footer_hex"`
	ByteLength  int    `json:"file_bytes"`
}

// Summarize builds a Summary.
func (f *File) Summarize() Summary {
	chunkLen := 0
	if len(f.Chunks) > 0 {
		chunkLen = len(f.Chunks[0].Payload)
	}
	return Summary{
		Path:        f.Path,
		ModelByte:   fmt.Sprintf("0x%02X", f.Head.Model),
		HeadHex:     fmt.Sprintf("% x", sysex.Build(f.Head.Model, f.Head.Fn, f.Head.Payload)),
		Chunks:      len(f.Chunks),
		ChunkLength: chunkLen,
		BodyBytes:   f.BodyLength(),
		FooterHex:   fmt.Sprintf("% x", sysex.Build(f.Footer.Model, f.Footer.Fn, f.Footer.Payload)),
		ByteLength:  len(f.Bytes()),
	}
}
