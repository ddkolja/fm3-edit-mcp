package device

import (
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// fixtureFrames reads a .syx fixture and returns its raw frames.
func fixtureFrames(t *testing.T, path string) [][]byte {
	t.Helper()
	pf, err := preset.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	return SplitFrames(pf.Bytes())
}

// chunkPayloads returns the 0x78 payloads of a dump, i.e. what the unit keeps
// in its edit buffer after accepting those frames.
func chunkPayloads(t *testing.T, frames [][]byte) [][]byte {
	t.Helper()
	var out [][]byte
	for _, raw := range frames {
		f, err := sysex.Parse(raw)
		if err != nil {
			t.Fatalf("fixture frame: %v", err)
		}
		if f.Fn == FnPresetDumpChunk {
			out = append(out, f.Payload)
		}
	}
	return out
}

// rawPatchOf decodes chunk payloads into the raw patch the unit would hold.
func rawPatchOf(t *testing.T, chunks [][]byte) []byte {
	t.Helper()
	d, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode fixture chunks: %v", err)
	}
	return d.RawPatch
}

// TestLoadRetriesOnceOnMissingAck covers card 22: a lost frame ack costs one
// resend of that frame, not a drop to un-acked pacing; a transfer that keeps
// losing acks retries at most once and then finishes un-acked, leaving the
// caller to judge the buffer by read-back.
func TestLoadRetriesOnceOnMissingAck(t *testing.T) {
	frames := fixtureFrames(t, "../../internal/mcpserver/testdata/slot200-metallica-mop.syx")
	prior := chunkPayloads(t, fixtureFrames(t, "../../internal/mcpserver/testdata/slot199-before-write.syx"))
	opts := LoadOptions{
		AckTimeout: 100 * time.Millisecond,
		UnackedGap: 2 * time.Millisecond,
		Settle:     10 * time.Millisecond,
	}

	// One swallowed ack: the frame is resent and the acked mode is kept.
	s, l := newSession(t)
	l.SeedEditBuffer(prior)
	before, err := s.EditBufferHash()
	if err != nil {
		t.Fatalf("hash before: %v", err)
	}
	l.SetDropAcks(1)
	res, err := s.LoadEditBuffer(frames, opts)
	if err != nil {
		t.Fatalf("one dropped ack: %v", err)
	}
	if res.Mode != LoadModeAcked {
		t.Fatalf("one dropped ack: mode=%s, want %s", res.Mode, LoadModeAcked)
	}
	if res.Retries != 1 {
		t.Fatalf("one dropped ack: retries=%d, want 1", res.Retries)
	}
	changed, err := s.WaitEditBufferChange(before, 2*time.Second)
	if err != nil {
		t.Fatalf("one dropped ack: read-back %v", err)
	}
	if !changed {
		t.Fatal("one dropped ack: edit buffer unchanged after load")
	}
	// The resend must land the chunk once, not twice: a shifted or padded
	// image would still change the hash, so compare the decoded patch.
	got, err := s.EditBufferRaw()
	if err != nil {
		t.Fatalf("one dropped ack: buffer read %v", err)
	}
	want := rawPatchOf(t, chunkPayloads(t, frames))
	if string(got) != string(want) {
		t.Fatalf("one dropped ack: buffer holds %d bytes, want the %d-byte fixture patch", len(got), len(want))
	}
	t.Logf("one dropped ack: mode=%s retries=%d ack=%dms elapsed=%v",
		res.Mode, res.Retries, res.AckMs, res.Elapsed)

	// Five swallowed acks: one retry, then un-acked for the rest of the
	// transfer, and the buffer still takes the dump.
	s2, l2 := newSession(t)
	l2.SeedEditBuffer(prior)
	before2, err := s2.EditBufferHash()
	if err != nil {
		t.Fatalf("hash before (five): %v", err)
	}
	l2.SetDropAcks(5)
	res2, err2 := s2.LoadEditBuffer(frames, opts)
	if res2.Retries > 1 {
		t.Fatalf("five dropped acks: retries=%d, want <= 1", res2.Retries)
	}
	if err2 != nil {
		// Failing loudly is acceptable, silently claiming acked is not.
		if res2.Mode == LoadModeAcked {
			t.Fatalf("five dropped acks: mode=%s with error %v", res2.Mode, err2)
		}
		t.Logf("five dropped acks: explicit failure: %v (mode=%s retries=%d)",
			err2, res2.Mode, res2.Retries)
		return
	}
	if res2.Mode != LoadModeUnacked {
		t.Fatalf("five dropped acks: mode=%s, want %s", res2.Mode, LoadModeUnacked)
	}
	changed2, err := s2.WaitEditBufferChange(before2, 2*time.Second)
	if err != nil {
		t.Fatalf("five dropped acks: read-back %v", err)
	}
	if !changed2 {
		t.Fatal("five dropped acks: edit buffer unchanged after load")
	}
	got2, err := s2.EditBufferRaw()
	if err != nil {
		t.Fatalf("five dropped acks: buffer read %v", err)
	}
	if string(got2) != string(want) {
		t.Fatalf("five dropped acks: buffer holds %d bytes, want the %d-byte fixture patch", len(got2), len(want))
	}
	t.Logf("five dropped acks: mode=%s retries=%d ack=%dms elapsed=%v",
		res2.Mode, res2.Retries, res2.AckMs, res2.Elapsed)
}

// TestLoadTimings checks that LoadEditBuffer reports the four phase timings it
// measured on the wire, not zero placeholders. The emulator acks a header in
// well under a millisecond, so the acking probe only has to be non-negative
// here; the muted half of the test proves the probe window is really measured.
func TestLoadTimings(t *testing.T) {
	pf, err := preset.Parse("../../internal/mcpserver/testdata/slot200-metallica-mop.syx")
	if err != nil {
		t.Fatal(err)
	}
	frames := SplitFrames(pf.Bytes())
	if len(frames) != 10 {
		t.Fatalf("fixture frames=%d, want 10", len(frames))
	}

	s, _ := newSession(t)
	res, err := s.LoadEditBuffer(frames, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if res.Frames != 10 {
		t.Fatalf("Frames=%d, want 10", res.Frames)
	}
	if res.ProbeMs < 0 {
		t.Fatalf("ProbeMs=%d, want >= 0", res.ProbeMs)
	}
	// The default 512 B / 8-slice burst never reaches a burst boundary on a
	// ~1.1 kB frame, so the default pacing is legitimately zero; that ChunkGap
	// is really honoured is proven by the narrow-slice load below.
	if res.PacingMs < 0 {
		t.Fatalf("PacingMs=%d, want >= 0", res.PacingMs)
	}
	if res.SettleMs <= 0 {
		t.Fatalf("SettleMs=%d, want > 0 (default Settle is 100ms)", res.SettleMs)
	}
	if res.AckMs < 0 {
		t.Fatalf("AckMs=%d, want >= 0", res.AckMs)
	}
	if res.Elapsed <= 0 {
		t.Fatalf("Elapsed=%v, want > 0", res.Elapsed)
	}
	t.Logf("acked load: probe=%dms ack=%dms pacing=%dms settle=%dms frames=%d mode=%s elapsed=%v",
		res.ProbeMs, res.AckMs, res.PacingMs, res.SettleMs, res.Frames, res.Mode, res.Elapsed)

	// Narrow slices with a burst boundary every slice force the pacing path to
	// fire, so a zero or ignored ChunkGap cannot pass unnoticed.
	fast, _ := newSession(t)
	pres, perr := fast.LoadEditBuffer(frames, LoadOptions{
		ChunkBytes:  128,
		ChunkGap:    time.Millisecond,
		BurstSlices: 1,
	})
	if perr != nil {
		t.Fatal(perr)
	}
	if pres.PacingMs <= 0 {
		t.Fatalf("PacingMs=%d, want > 0 on a 128 B / 1-slice burst load", pres.PacingMs)
	}

	// A silent unit blocks the header probe for the whole HeaderProbe window,
	// so ProbeMs must reflect that wait rather than a constant.
	quiet, ql := newSession(t)
	ql.SetMute(true)
	qres, qerr := quiet.LoadEditBuffer(frames, LoadOptions{
		HeaderProbe: 60 * time.Millisecond,
		UnackedGap:  2 * time.Millisecond,
		Settle:      10 * time.Millisecond,
	})
	if qerr != nil {
		t.Fatal(qerr)
	}
	if qres.Mode != LoadModeUnacked {
		t.Fatalf("mode=%s, want %s", qres.Mode, LoadModeUnacked)
	}
	if qres.ProbeMs < 50 {
		t.Fatalf("ProbeMs=%d, want >= 50 on a silent header probe", qres.ProbeMs)
	}
	t.Logf("silent load: probe=%dms ack=%dms pacing=%dms settle=%dms mode=%s",
		qres.ProbeMs, qres.AckMs, qres.PacingMs, qres.SettleMs, qres.Mode)
}
