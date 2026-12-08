package device

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// FnMultipurposeResponse is the function byte of the device's per-frame reply to
// a dump frame: `64 [fn] 00` acknowledges frame kind fn, any other result code
// refuses it.
const FnMultipurposeResponse = 0x64

// Load result modes.
const (
	LoadModeAcked   = "acked"
	LoadModeUnacked = "unacked"
)

// LoadOptions tunes the edit-buffer transfer. Zero values fall back to the
// defaults below, which mirror the FM3-relevant numbers of the two independent
// open implementations (fractone, forgefx-midi): 64-byte writes with a short
// pause every 4 slices (the FM3 CDC drops a flooded write), a 400 ms header
// probe for per-frame acks, and 150 ms gaps when the unit stays silent.
type LoadOptions struct {
	ChunkBytes    int
	ChunkGap      time.Duration
	BurstSlices   int
	HeaderProbe   time.Duration
	AckTimeout    time.Duration
	UnackedGap    time.Duration
	Settle        time.Duration
	ProbeAcksOnly bool
}

func (o LoadOptions) withDefaults() LoadOptions {
	if o.ChunkBytes <= 0 {
		o.ChunkBytes = 64
	}
	if o.ChunkGap <= 0 {
		o.ChunkGap = 12 * time.Millisecond
	}
	if o.BurstSlices <= 0 {
		o.BurstSlices = 4
	}
	if o.HeaderProbe <= 0 {
		o.HeaderProbe = 400 * time.Millisecond
	}
	if o.AckTimeout <= 0 {
		o.AckTimeout = 2 * time.Second
	}
	if o.UnackedGap <= 0 {
		o.UnackedGap = 150 * time.Millisecond
	}
	if o.Settle <= 0 {
		o.Settle = 300 * time.Millisecond
	}
	return o
}

// LoadResult describes what actually happened on the wire.
type LoadResult struct {
	Frames  int           `json:"frames"`
	Mode    string        `json:"mode"`
	Acked   bool          `json:"acked"`
	Paced   bool          `json:"paced"`
	Refusal string        `json:"refusal,omitempty"`
	Elapsed time.Duration `json:"-"`
}

// ErrFrameRefused means the unit answered a dump frame with a non-zero result.
var ErrFrameRefused = errors.New("DEVICE_FRAME_REFUSED")

// LoadEditBuffer sends a 0x77/0x78/0x79 dump addressed to the edit buffer
// (`7F 7F`). The unit acknowledges every frame with `64 [fn] 00`; the FM3 is not
// known to ack, so the header is probed first and the rest is sent un-acked,
// 150 ms apart. Returns an error only for a send failure or an explicit refusal:
// whether the buffer really changed must be judged by the caller from a read-back.
func (s *Session) LoadEditBuffer(frames [][]byte, opts LoadOptions) (LoadResult, error) {
	opts = opts.withDefaults()
	started := time.Now()
	res := LoadResult{Frames: len(frames), Mode: LoadModeAcked, Paced: true}
	if len(frames) == 0 {
		return res, errors.New("no frames to send")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	send := func(frame []byte) error {
		slice := 0
		for i := 0; i < len(frame); i += opts.ChunkBytes {
			end := i + opts.ChunkBytes
			if end > len(frame) {
				end = len(frame)
			}
			if _, err := s.link.Write(frame[i:end]); err != nil {
				return err
			}
			slice++
			if end < len(frame) && slice%opts.BurstSlices == 0 {
				time.Sleep(opts.ChunkGap)
			}
		}
		return nil
	}

	// waitAck blocks until the unit answers frame kind fn (ack or refusal).
	// Returns (acked, refusalDetail, answered).
	waitAck := func(fn byte, timeout time.Duration) (bool, string, bool) {
		deadline := time.After(timeout)
		for {
			select {
			case raw := <-s.inbox:
				f, perr := sysex.Parse(raw)
				if perr != nil {
					continue
				}
				if f.Fn != FnMultipurposeResponse || len(f.Payload) < 2 {
					continue
				}
				if f.Payload[0] != fn {
					continue
				}
				if f.Payload[1] == 0x00 {
					return true, "", true
				}
				return false, fmt.Sprintf("fn=0x%02X result=0x%02X", fn, f.Payload[1]), true
			case <-deadline:
				return false, "", false
			case <-s.closed:
				return false, "", false
			}
		}
	}

	if err := send(frames[0]); err != nil {
		return res, fmt.Errorf("header write: %w", err)
	}
	acked, refusal, answered := waitAck(0x77, opts.HeaderProbe)
	if answered && !acked {
		res.Refusal = refusal
		res.Elapsed = time.Since(started)
		return res, fmt.Errorf("%w: header %s", ErrFrameRefused, refusal)
	}
	if !answered || opts.ProbeAcksOnly {
		res.Mode = LoadModeUnacked
	}
	for i := 1; i < len(frames); i++ {
		fn := frames[i][5]
		if err := send(frames[i]); err != nil {
			res.Elapsed = time.Since(started)
			return res, fmt.Errorf("frame %d write: %w", i, err)
		}
		if res.Mode == LoadModeAcked {
			ok, why, seen := waitAck(fn, opts.AckTimeout)
			if seen && !ok {
				res.Refusal = why
				res.Elapsed = time.Since(started)
				return res, fmt.Errorf("%w: frame %d %s", ErrFrameRefused, i, why)
			}
			if !seen {
				// The unit stopped answering mid-transfer; keep the remaining
				// frames paced but un-acked rather than stalling the load.
				res.Mode = LoadModeUnacked
			}
			continue
		}
		time.Sleep(opts.UnackedGap)
	}
	res.Acked = res.Mode == LoadModeAcked
	time.Sleep(opts.Settle)
	res.Elapsed = time.Since(started)
	return res, nil
}

// EditBufferHash fingerprints the edit buffer as the unit exposes it: a stored
// style dump (fn=0x03) addressed to 0x3FFF. fn=0x43 returns a different, much
// larger structure that does not follow a preset load.
func (s *Session) EditBufferHash() (string, error) {
	d, err := s.RequestStoredDump(0x3FFF, 4*time.Second)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, c := range d.Chunks {
		h.Write(c.Payload)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// WaitEditBufferChange polls the buffer until it stops matching before. The unit
// applies an acknowledged load asynchronously: a single read right after the
// last ack can still see the previous image.
func (s *Session) WaitEditBufferChange(before string, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		got, err := s.EditBufferHash()
		if err != nil {
			return false, err
		}
		if got != before {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// EditBufferRaw returns the decoded raw_patch of the working buffer, read as a
// 0x03 dump addressed to 0x3FFF.
func (s *Session) EditBufferRaw() ([]byte, error) {
	d, err := s.RequestStoredDump(0x3FFF, 4*time.Second)
	if err != nil {
		return nil, err
	}
	chunks := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		return nil, err
	}
	return dec.RawPatch, nil
}
