// Package emulator provides an in-memory FM3 stand-in for tests: it speaks the
// same SysEx framing as the device and answers the requests this project uses —
// fn=0x03 stored dump, fn=0x43 edit buffer, and the host->device preset write
// stream (0x77 head / 0x78 chunks / 0x79 footer) followed by a STORE.
//
// A dump becomes a stored preset only after STORE (fn=0x01, sub=0x26), mirroring
// the real device: sending frames without a store leaves the stored slots
// untouched. Single-parameter writes (fn=0x0B channel select, fn=0x01 sub 0x52
// continuous / 0x09 typed) are visible in the edit buffer at once, again like
// the unit, and land in the slot on the next STORE.
package emulator

import (
	"bytes"
	"sync"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// dumpChunks is the number of 0x78 frames in a complete FM3 dump (8 x 3072 B
// packed, matching patch.ChunkBodyBytes).
const dumpChunks = 8

// Link is a transport.Link backed by two pipes.
type Link struct {
	mu       sync.Mutex
	toDevice []byte
	toHost   []byte
	closed   bool
	mute     bool
	onWrite  func(frame []byte)
	chunk    int

	// stored holds the .syx bytes of every slot that has been stored.
	stored map[int][]byte
	// pending accumulates the current host->device dump until STORE commits it.
	pending    []byte
	writing    bool
	storeCalls int
	// lastStoreSlot is the slot of the most recent STORE, exposed for assertions.
	lastStoreSlot int
	// bufferChunks is the edit buffer as chunk payloads, replaced by an upload.
	bufferChunks [][]byte
	// dumpUploads counts complete host->device dumps (0x77..0x79) the unit
	// accepted. Seeded buffers do not count: only traffic from the host does.
	dumpUploads int
	// ignoreUpload mimics FM3 fw 13.00 before the 7F 7F retarget: the dump is
	// accepted but the buffer keeps its previous content.
	ignoreUpload bool
	// ackFrames makes the emulator answer every dump frame with `64 [fn] 00`,
	// the FM9-style per-frame acknowledgement.
	ackFrames bool
	// storeDelay postpones the STORE commit by that much, in a goroutine, so
	// tests can prove the host polls for the commit instead of sleeping.
	storeDelay time.Duration
	// partialDump, when > 0, truncates the fn=0x03 reply to that many chunk
	// frames (footer still sent), mimicking the unit right after STORE.
	partialDump int
	// dropAcks makes the emulator swallow that many frame acknowledgements
	// (fn 0x78/0x79). The frames are still accepted, so only the ack is lost.
	dropAcks int
	// channels is the active channel per effect id, set by fn=0x0B. Writes to
	// an eid not listed here land in channel 0, as on a freshly loaded preset.
	channels map[int]int
	// paramWrites counts fn=0x01 sub 0x52/0x09 writes applied to the buffer.
	paramWrites int
	// paramOffset shifts the param id each write addresses (fault injection).
	paramOffset int
}

// NewLink creates a link that answers requests using the default 8-chunk shape.
func NewLink() *Link {
	l := &Link{chunk: 3074, stored: map[int][]byte{}, channels: map[int]int{}, lastStoreSlot: -1, ackFrames: true}
	l.onWrite = l.answer
	return l
}

// SetChunkLength changes the payload size of emitted 0x78 chunks.
func (l *Link) SetChunkLength(n int) { l.chunk = n }

// SeedSlot installs a stored preset (full .syx bytes) that fn=0x03 will return.
func (l *Link) SeedSlot(slot int, syxBytes []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stored[slot] = append([]byte(nil), syxBytes...)
}

// Slot returns the stored .syx bytes of a slot, if any.
func (l *Link) Slot(slot int) ([]byte, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.stored[slot]
	return append([]byte(nil), b...), ok
}

// DumpUploads reports how many complete host->device dumps (0x77..0x79) the
// unit accepted. A buffer seeded in a test does not count.
func (l *Link) DumpUploads() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dumpUploads
}

// SeedEditBuffer installs the edit buffer's chunk payloads as if a previous
// upload had landed there. It sends no frames, so DumpUploads stays untouched.
func (l *Link) SeedEditBuffer(chunks [][]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([][]byte, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, append([]byte(nil), c...))
	}
	l.bufferChunks = out
}

// StoreCalls reports how many STORE frames the host sent.
func (l *Link) StoreCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.storeCalls
}

// LastStoreSlot reports the slot of the last STORE (-1 before any).
func (l *Link) LastStoreSlot() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastStoreSlot
}

// Write receives a host frame and triggers a reply.
func (l *Link) Write(p []byte) (int, error) {
	l.mu.Lock()
	cp := append([]byte(nil), p...)
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return 0, errClosed
	}
	l.toDevice = append(l.toDevice, cp...)
	// Feed complete frames to the handler.
	for {
		frames, rest := sysex.SplitStream(l.toDevice)
		l.toDevice = rest
		if len(frames) == 0 {
			break
		}
		for _, f := range frames {
			l.onWrite(f)
		}
	}
	return len(p), nil
}

// Read drains queued host-bound bytes.
func (l *Link) Read(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.toHost) == 0 {
		return 0, nil
	}
	n := copy(p, l.toHost)
	l.toHost = l.toHost[n:]
	return n, nil
}

// Close marks the link closed.
func (l *Link) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	return nil
}

// Push lets tests inject raw bytes toward the host (unsolicited traffic,
// late replies, garbage).
func (l *Link) Push(b []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.toHost = append(l.toHost, b...)
}

// SetAckFrames toggles the per-frame `64 [fn] 00` acknowledgement.
func (l *Link) SetAckFrames(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ackFrames = on
}

// SetMute makes the emulator stop answering (simulates a silent device).
func (l *Link) SetMute(m bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mute = m
}

// SetStoreDelay makes STORE commit the slot d after the frame arrives, in a
// goroutine. Zero (the default) keeps the commit synchronous, inside the write
// handler.
func (l *Link) SetStoreDelay(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.storeDelay = d
}

// SetIgnoreUpload makes the emulator behave like FM3 fw 13.00: the host dump is
// accepted (bytes counted) but the edit buffer keeps its previous content.
func (l *Link) SetIgnoreUpload(ignore bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ignoreUpload = ignore
}

// SetPartialDump truncates the fn=0x03 reply to the first n chunk frames (the
// footer is still appended). n <= 0 restores the full 8-chunk reply. The real
// unit answers with a short chain for up to ~2.5 s after STORE.
func (l *Link) SetPartialDump(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partialDump = n
}

// ack answers a dump frame with `64 [fn] 00` when acknowledgements are on.
// Suppressed acknowledgements are counted down one per frame, so a host that
// resends the frame it is waiting on gets an ack the second time round.
func (l *Link) ack(fn byte) {
	l.mu.Lock()
	on := l.ackFrames
	if on && fn != 0x77 && l.dropAcks > 0 {
		l.dropAcks--
		on = false
	}
	l.mu.Unlock()
	if !on {
		return
	}
	l.Push(sysex.Build(sysex.ModelFM3, 0x64, []byte{fn, 0x00}))
}

// SetDropAcks swallows the next n frame acknowledgements (0x78 chunks and the
// 0x79 footer); the frames themselves are still accepted. The header ack
// (0x77) is never dropped: the host probes it once and does not resend it, so
// dropping it would only test the silent-port path.
func (l *Link) SetDropAcks(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropAcks = n
}

func (l *Link) answer(raw []byte) {
	l.mu.Lock()
	mute := l.mute
	l.mu.Unlock()
	if mute {
		return
	}
	f, err := sysex.Parse(raw)
	if err != nil {
		return
	}
	switch f.Fn {
	case 0x03: // stored dump request
		slot := int(sysex.Decode14(f.Payload[1], f.Payload[0]))
		l.mu.Lock()
		stored, ok := l.stored[slot]
		stored = append([]byte(nil), stored...)
		l.mu.Unlock()
		if ok && len(stored) > 0 {
			l.Push(stored)
			return
		}
		if slot == patch.EditBufferSlot {
			if reply, ok := l.editBufferDump(); ok {
				l.Push(reply)
				return
			}
		}
		reply := make([]byte, 0, 16+8*(l.chunk+11))
		reply = append(reply, sysex.Build(sysex.ModelFM3, 0x77, []byte{0x03, byte(slot & 0x7F), 0x00, 0x40, 0x00, 0x03})...)
		l.mu.Lock()
		limit := 8
		if l.partialDump > 0 && l.partialDump < limit {
			limit = l.partialDump
		}
		chunkLen := l.chunk
		l.mu.Unlock()
		for i := 0; i < limit; i++ {
			body := make([]byte, chunkLen)
			for j := range body {
				body[j] = byte((i*31 + j) & 0x7F)
			}
			reply = append(reply, sysex.Build(sysex.ModelFM3, 0x78, body)...)
		}
		reply = append(reply, sysex.Build(sysex.ModelFM3, 0x79, []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00})...)
		l.Push(reply)
	case 0x43: // edit buffer request
		l.mu.Lock()
		chunks := append([][]byte(nil), l.bufferChunks...)
		l.mu.Unlock()
		reply := sysex.Build(sysex.ModelFM3, 0x51, []byte{0x00, 0x40, 0x00})
		if len(chunks) > 0 {
			for _, c := range chunks {
				reply = append(reply, sysex.Build(sysex.ModelFM3, 0x52, c)...)
			}
		} else {
			for i := 0; i < 3; i++ {
				reply = append(reply, sysex.Build(sysex.ModelFM3, 0x52, make([]byte, 64))...)
			}
		}
		l.Push(reply)
	case 0x77: // start of a host->device dump
		l.mu.Lock()
		l.pending = raw
		l.writing = true
		l.mu.Unlock()
		l.ack(0x77)
	case 0x78: // dump body chunk
		l.mu.Lock()
		if l.writing {
			l.pending = append(l.pending, raw...)
		}
		l.mu.Unlock()
		l.ack(0x78)
	case 0x79: // dump footer: a complete upload replaces the edit buffer
		l.mu.Lock()
		if l.writing {
			l.pending = append(l.pending, raw...)
		}
		l.writing = false
		if len(l.pending) > 0 {
			l.dumpUploads++
		}
		ignore := l.ignoreUpload
		pending := append([]byte(nil), l.pending...)
		if !ignore && len(pending) > 0 {
			if frames, _ := sysex.SplitStream(pending); len(frames) > 0 {
				chunks := make([][]byte, 0, len(frames))
				for _, fr := range frames {
					if p, perr := sysex.Parse(fr); perr == nil && p.Fn == 0x78 {
						chunks = append(chunks, append([]byte(nil), p.Payload...))
					}
				}
				if len(chunks) > 0 {
					l.bufferChunks = absorbResentChunk(chunks)
				}
			}
		}
		l.mu.Unlock()
		l.ack(0x79)
	case 0x0B: // channel select: [eid lo][eid hi][ch]; the unit does not reply
		if len(f.Payload) < 3 {
			return
		}
		eid := sysex.Decode14(f.Payload[0], f.Payload[1])
		l.mu.Lock()
		l.selectChannelLocked(int(eid), int(f.Payload[2]))
		l.mu.Unlock()
	case 0x01: // function command: STORE (sub=0x26) commits a dump, sub 0x52/0x09 write one parameter
		if len(f.Payload) < 8 {
			return
		}
		if f.Payload[0] == subContinuous || f.Payload[0] == subTyped {
			l.mu.Lock()
			l.applyParamLocked(f.Payload)
			l.mu.Unlock()
			return
		}
		if f.Payload[0] != 0x26 {
			return
		}
		slot := int(f.Payload[6]) | int(f.Payload[7])<<7
		l.mu.Lock()
		l.storeCalls++
		l.lastStoreSlot = slot
		delay := l.storeDelay
		var commit []byte
		if len(l.pending) > 0 {
			// The stored copy is addressed to its slot, like the real device:
			// the edit-buffer head (7F 7F) is rewritten to the slot number.
			commit = retargetDump(l.pending, slot)
			l.pending = nil
		} else if dump, ok := l.editBufferDumpLocked(); ok {
			// STORE persists the edit buffer, not the last host dump: a preset
			// that already lives in the buffer can be stored without uploading
			// it again (the unit then only has to write flash).
			commit = retargetDump(dump, slot)
		}
		if commit != nil && delay <= 0 {
			l.stored[slot] = commit
		}
		l.mu.Unlock()
		if commit == nil || delay <= 0 {
			return
		}
		// The real unit acknowledges the STORE before the slot is written;
		// commit late so a host that sleeps blindly is caught.
		go func() {
			time.Sleep(delay)
			l.mu.Lock()
			defer l.mu.Unlock()
			l.stored[slot] = commit
		}()
	}
}

// editBufferDump renders the current buffer as the unit does for a fn=0x03
// request addressed to 0x3FFF: head `7F 00`, the buffered chunks, and the XOR
// footer of the decoded patch.
func (l *Link) editBufferDump() ([]byte, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.editBufferDumpLocked()
}

// editBufferDumpLocked is editBufferDump for callers already holding l.mu.
func (l *Link) editBufferDumpLocked() ([]byte, bool) {
	chunks := append([][]byte(nil), l.bufferChunks...)
	if len(chunks) == 0 {
		return nil, false
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		return nil, false
	}
	xor := patch.ComputeRawPatchXOR(dec.RawPatch)
	reply := sysex.Build(sysex.ModelFM3, 0x77, []byte{0x7F, 0x00, 0x00, 0x40, 0x00})
	for _, c := range chunks {
		reply = append(reply, sysex.Build(sysex.ModelFM3, 0x78, c)...)
	}
	reply = append(reply, sysex.Build(sysex.ModelFM3, 0x79, []byte{byte(xor & 0x7F), byte((xor >> 7) & 0x7F), byte((xor >> 14) & 0x7F)})...)
	return reply, true
}

// absorbResentChunk drops one chunk when a dump arrived one chunk too long,
// i.e. the host resent a frame whose ack it missed. Chunk payloads carry no
// position (all eight say `00 08`), and trailing chunks of a preset are often
// byte-identical, so the duplicate cannot be spotted in the stream: each
// adjacent equal pair is tried and the image that decodes with a valid CRC is
// kept. Whether a real unit tolerates a resent chunk is not hardware-verified;
// this double accepts it in place so a load still lands whole.
func absorbResentChunk(chunks [][]byte) [][]byte {
	if len(chunks) != dumpChunks+1 {
		return chunks
	}
	for i := 1; i < len(chunks); i++ {
		if !bytes.Equal(chunks[i], chunks[i-1]) {
			continue
		}
		cand := make([][]byte, 0, dumpChunks)
		cand = append(cand, chunks[:i]...)
		cand = append(cand, chunks[i+1:]...)
		if dec, err := patch.DecodeRawPatch(cand); err == nil && dec.CRCValid {
			return cand
		}
	}
	return chunks
}

// retargetDump rewrites a dump's 0x77 head so it addresses slot, and rebuilds
// that frame (the frame checksum covers the head). Other frames are untouched.
func retargetDump(dump []byte, slot int) []byte {
	frames, _ := sysex.SplitStream(dump)
	out := make([]byte, 0, len(dump))
	for _, raw := range frames {
		f, err := sysex.Parse(raw)
		if err != nil {
			out = append(out, raw...)
			continue
		}
		if f.Fn == 0x77 && len(f.Payload) >= 2 {
			payload := append([]byte(nil), f.Payload...)
			payload[0] = byte((slot >> 7) & 0x7F)
			payload[1] = byte(slot & 0x7F)
			out = append(out, sysex.Build(f.Model, f.Fn, payload)...)
			continue
		}
		out = append(out, raw...)
	}
	return out
}

type closedErr struct{}

func (closedErr) Error() string { return "emulator: link closed" }

var errClosed error = closedErr{}
