package device

import (
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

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
