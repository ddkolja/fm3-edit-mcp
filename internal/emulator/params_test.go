package emulator

import (
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// paramFixture is a real FM3 dump: Drive (eid 118, cols 44) channel 0 param 1
// raw 0, Delay (eid 70, cols 89) channel 1 param 8 raw 1022.
const paramFixture = "../mcpserver/testdata/slot200-metallica-mop.syx"

// fixtureChunks reads the fixture and returns its 0x78 payloads, the form
// SeedEditBuffer expects.
func fixtureChunks(t *testing.T) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(paramFixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	frames, _ := sysex.SplitStream(raw)
	var chunks [][]byte
	for _, fr := range frames {
		f, err := sysex.Parse(fr)
		if err != nil {
			t.Fatalf("parse fixture frame: %v", err)
		}
		if f.Fn == 0x78 {
			chunks = append(chunks, append([]byte(nil), f.Payload...))
		}
	}
	if len(chunks) != dumpChunks {
		t.Fatalf("fixture has %d chunks, want %d", len(chunks), dumpChunks)
	}
	return chunks
}

// seededLink builds a link whose edit buffer holds the fixture, plus a session
// that talks to it.
func seededLink(t *testing.T) (*Link, *device.Session) {
	t.Helper()
	link := NewLink()
	link.SeedEditBuffer(fixtureChunks(t))
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = s.Close() })
	return link, s
}

// dumpBody asks for slot and returns the decoded body.
func dumpBody(t *testing.T, s *device.Session, slot int) []byte {
	t.Helper()
	dump, err := s.RequestStoredDump(slot, 2*time.Second)
	if err != nil {
		t.Fatalf("request dump %d: %v", slot, err)
	}
	chunks := make([][]byte, 0, len(dump.Chunks))
	for _, f := range dump.Chunks {
		chunks = append(chunks, f.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode dump %d: %v", slot, err)
	}
	return dec.Body
}

// blockOf resolves the eid to its (instance 1) chain block, as the emulator does.
func blockOf(t *testing.T, d []byte, eid int) body.ChainBlock {
	t.Helper()
	cat, err := catalog.Default()
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	blk, inst, ok := cat.BlockByEffectID(eid)
	if !ok || inst != 1 {
		t.Fatalf("eid %d does not resolve to instance 1 (ok=%v inst=%d)", eid, ok, inst)
	}
	blocks := body.FindBlocks(d, blk.Cols)
	if len(blocks) == 0 {
		t.Fatalf("block for eid %d (cols %v) absent from the body", eid, blk.Cols)
	}
	return blocks[0]
}

// paramWord reads one raw parameter word from a decoded body.
func paramWord(t *testing.T, d []byte, eid, ch, pid int) uint16 {
	t.Helper()
	raw, err := body.GetParamRaw(d, blockOf(t, d, eid), ch, pid)
	if err != nil {
		t.Fatalf("GetParamRaw(eid %d ch %d pid %d): %v", eid, ch, pid, err)
	}
	return raw
}

// paramOffset locates the byte offset of one parameter word.
func paramOffset(t *testing.T, d []byte, eid, ch, pid int) int {
	t.Helper()
	off, err := body.ParamOffset(blockOf(t, d, eid), ch, pid)
	if err != nil {
		t.Fatalf("ParamOffset(eid %d ch %d pid %d): %v", eid, ch, pid, err)
	}
	return off
}

// sendFrame writes one host frame into the emulator.
func sendFrame(t *testing.T, link *Link, fn byte, payload []byte) {
	t.Helper()
	if _, err := link.Write(sysex.Build(sysex.ModelFM3, fn, payload)); err != nil {
		t.Fatalf("write fn=%#02x: %v", fn, err)
	}
}

// selectChannel sends fn=0x0B [eid lo][eid hi][ch].
func selectChannel(t *testing.T, link *Link, eid, ch int) {
	t.Helper()
	e := [2]byte{byte(eid & 0x7F), byte((eid >> 7) & 0x7F)}
	sendFrame(t, link, 0x0B, []byte{e[0], e[1], byte(ch)})
}

// requireOnlyWordChanged asserts that before and after differ in exactly the
// word at off (both bytes) and nowhere else.
func requireOnlyWordChanged(t *testing.T, before, after []byte, off int) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("body length %d -> %d", len(before), len(after))
	}
	for i := range before {
		if i == off || i == off+1 {
			continue
		}
		if before[i] != after[i] {
			t.Fatalf("body byte %d changed (%#02x -> %#02x) outside the written word at %d",
				i, before[i], after[i], off)
		}
	}
}

// TestContinuousWriteLandsInActiveChannel is the core contract: a continuous
// write goes into the edit buffer body, into the channel the last fn=0x0B named,
// and the served 0x3FFF dump carries the new word.
func TestContinuousWriteLandsInActiveChannel(t *testing.T) {
	link, s := seededLink(t)
	before := dumpBody(t, s, patch.EditBufferSlot)
	if got := paramWord(t, before, 118, 0, 1); got != 0 {
		t.Fatalf("fixture precondition: Drive ch0 param1 raw = %d, want 0", got)
	}

	sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamContinuous(118, 1, 0.62)))

	if n := link.ParamWrites(); n != 1 {
		t.Fatalf("ParamWrites() = %d, want 1", n)
	}
	after := dumpBody(t, s, patch.EditBufferSlot)
	if got := paramWord(t, after, 118, 0, 1); got != 40631 {
		t.Fatalf("Drive ch0 param1 = %d, want 40631", got)
	}
	requireOnlyWordChanged(t, before, after, paramOffset(t, after, 118, 0, 1))
}

// TestChannelSelectRoutesWrite keeps channel state per eid: Delay ch1 moves,
// Delay ch0 does not, even though both are the same block.
func TestChannelSelectRoutesWrite(t *testing.T) {
	link, s := seededLink(t)
	before := dumpBody(t, s, patch.EditBufferSlot)
	if got := paramWord(t, before, 70, 1, 8); got != 1022 {
		t.Fatalf("fixture precondition: Delay ch1 param8 raw = %d, want 1022", got)
	}

	selectChannel(t, link, 70, 1)
	sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamContinuous(70, 8, 0.25)))

	after := dumpBody(t, s, patch.EditBufferSlot)
	if got := paramWord(t, after, 70, 1, 8); got != 16384 {
		t.Fatalf("Delay ch1 param8 = %d, want 16384", got)
	}
	if got, want := paramWord(t, after, 70, 0, 8), paramWord(t, before, 70, 0, 8); got != want {
		t.Fatalf("Delay ch0 param8 = %d, want unchanged %d", got, want)
	}
	requireOnlyWordChanged(t, before, after, paramOffset(t, after, 70, 1, 8))
}

// TestTypedWriteLandsInChannelZero covers sub 0x09 with no channel select: the
// write goes to channel 0 and stores the ordinal as a plain uint16.
func TestTypedWriteLandsInChannelZero(t *testing.T) {
	link, s := seededLink(t)
	before := dumpBody(t, s, patch.EditBufferSlot)

	sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamTyped(70, 3, 1)))

	after := dumpBody(t, s, patch.EditBufferSlot)
	if got := paramWord(t, after, 70, 0, 3); got != 1 {
		t.Fatalf("Delay ch0 param3 = %d, want 1", got)
	}
	requireOnlyWordChanged(t, before, after, paramOffset(t, after, 70, 0, 3))
}

// TestStoreCommitsParamWrite proves the edited buffer is what a STORE writes to
// the slot, i.e. param writes did not bypass the buffer.
func TestStoreCommitsParamWrite(t *testing.T) {
	link, s := seededLink(t)
	sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamContinuous(118, 1, 0.62)))

	const slot = 500
	sendFrame(t, link, 0x01, mustPayload(t, device.BuildStorePreset(slot)))
	if n := link.StoreCalls(); n != 1 {
		t.Fatalf("StoreCalls() = %d, want 1", n)
	}

	stored := dumpBody(t, s, slot)
	if got := paramWord(t, stored, 118, 0, 1); got != 40631 {
		t.Fatalf("stored Drive ch0 param1 = %d, want 40631", got)
	}
}

// TestParamWriteOffsetInjectsFault keeps the Judge FAIL_WRONG_WORD cases
// reachable: with an offset the neighbouring word changes instead, and a frame
// the emulator cannot place leaves the buffer alone.
func TestParamWriteOffsetInjectsFault(t *testing.T) {
	t.Run("offset shifts the written word", func(t *testing.T) {
		link, s := seededLink(t)
		before := dumpBody(t, s, patch.EditBufferSlot)
		link.SetParamWriteOffset(1)

		sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamContinuous(118, 1, 0.62)))

		after := dumpBody(t, s, patch.EditBufferSlot)
		if got := paramWord(t, after, 118, 0, 2); got != 40631 {
			t.Fatalf("Drive ch0 param2 = %d, want 40631 (offset 1)", got)
		}
		if got := paramWord(t, after, 118, 0, 1); got != 0 {
			t.Fatalf("Drive ch0 param1 = %d, want untouched 0", got)
		}
		requireOnlyWordChanged(t, before, after, paramOffset(t, after, 118, 0, 2))
	})

	t.Run("unknown eid is ignored", func(t *testing.T) {
		link, s := seededLink(t)
		before := dumpBody(t, s, patch.EditBufferSlot)

		selectChannel(t, link, 999, 1)
		sendFrame(t, link, 0x01, mustPayload(t, device.BuildSetParamContinuous(999, 4, 0.5)))

		after := dumpBody(t, s, patch.EditBufferSlot)
		if string(before) != string(after) {
			t.Fatal("buffer changed after a write to an unknown effect id")
		}
		if n := link.ParamWrites(); n != 0 {
			t.Fatalf("ParamWrites() = %d, want 0 for an ignored frame", n)
		}
	})
}

// mustPayload strips the SysEx envelope off a frame the device builders emit, so
// a test can re-send it as (fn, payload) or feed it raw.
func mustPayload(t *testing.T, frame []byte) []byte {
	t.Helper()
	f, err := sysex.Parse(frame)
	if err != nil {
		t.Fatalf("parse builder frame: %v", err)
	}
	return f.Payload
}
