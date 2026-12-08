package mcpserver

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/safety"
)

const (
	// Real FM3 fw 13.00 dumps captured from the hardware.
	srcPreset    = "testdata/slot200-metallica-mop.syx" // "Metallica MOP" - written by the test
	seededPreset = "testdata/slot199-before-write.syx"  // slot 199 before the save
	targetSlot   = 199
)

func newTestApp(t *testing.T, link *emulator.Link) *App {
	t.Helper()
	app := New(slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	app.AttachSession(link)
	t.Cleanup(func() { _ = app.Disconnect() })
	return app
}

func chunkPayloads(t *testing.T, path string) [][]byte {
	t.Helper()
	f, err := preset.Parse(path)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		out = append(out, c.Payload)
	}
	return out
}

func rawOf(t *testing.T, path string) *patch.Decoded {
	t.Helper()
	dec, err := patch.DecodeRawPatch(chunkPayloads(t, path))
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return dec
}

// TestSaveRoundTripOnEmulator covers the whole guarded save: prepare (backup +
// SHA-256 pins), write, STORE, readback compare.
func TestSaveRoundTripOnEmulator(t *testing.T) {
	seedBytes, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatal(err)
	}
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if plan.Token == "" || plan.SourceSHA256 == "" || plan.TargetSHA256 == "" {
		t.Fatalf("plan is not pinned: %+v", plan)
	}
	if plan.TargetName == "" || plan.BufferName == "" {
		t.Fatalf("plan lost the preset names: target=%q source=%q", plan.TargetName, plan.BufferName)
	}
	if plan.TargetName == plan.BufferName {
		t.Fatalf("target and source names are identical (%q): the test fixtures must differ", plan.TargetName)
	}
	if _, err := os.Stat(plan.BackupPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}

	out, err := app.SavePreset(plan.Token)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !out.OK || out.Status != "verified_by_readback" {
		t.Fatalf("save not verified: %+v", out)
	}
	if !out.Readback.RawEqual || !out.Readback.BodyEqual || !out.Readback.CRCsValid {
		t.Fatalf("readback mismatch: %+v", out.Readback)
	}
	if out.Readback.Name != plan.BufferName {
		t.Fatalf("readback name %q != source name %q", out.Readback.Name, plan.BufferName)
	}
	if !out.StoreSent || out.StoreSlot != targetSlot {
		t.Fatalf("store frame not confirmed: sent=%t slot=%d", out.StoreSent, out.StoreSlot)
	}

	// The device copy must now carry the source chunk payloads (the head holds
	// the slot, so whole-file bytes legitimately differ).
	got, ok := link.Slot(targetSlot)
	if !ok {
		t.Fatal("slot vanished from the emulator")
	}
	gotFile, err := preset.ParseBytes("emulator", got)
	if err != nil {
		t.Fatalf("emulator slot is not a valid .syx: %v", err)
	}
	want := chunkPayloads(t, srcPreset)
	if len(gotFile.Chunks) != len(want) {
		t.Fatalf("chunk count %d != %d", len(gotFile.Chunks), len(want))
	}
	for i := range want {
		// The first two bytes of a chunk are the chunk discriminator (index),
		// rewritten by BuildDump; the packed patch data must match.
		if !bytes.Equal(gotFile.Chunks[i].Payload[patch.ChunkDiscriminatorBytes:], want[i][patch.ChunkDiscriminatorBytes:]) {
			t.Fatalf("chunk %d differs after save", i)
		}
	}

	// And the slot really changed: the seeded preset had a different raw_patch.
	if bytes.Equal(rawOf(t, seededPreset).RawPatch, rawOf(t, srcPreset).RawPatch) {
		t.Fatal("fixtures are identical - the test would pass without writing")
	}
}

// storeElapsed runs one full guarded save on a fresh emulator whose STORE
// commit lands `delay` after the frame is sent, and returns the SavePreset
// wall clock. Only the STORE phase is varied, so the difference between two
// calls isolates the store wait.
func storeElapsed(t *testing.T, delay time.Duration) time.Duration {
	t.Helper()
	seedBytes, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatal(err)
	}
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	link.SetStoreDelay(delay)
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("prepare (delay %v): %v", delay, err)
	}

	start := time.Now()
	out, err := app.SavePreset(plan.Token)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("save (delay %v): %v", delay, err)
	}
	if !out.OK {
		t.Fatalf("save (delay %v) not verified: %+v", delay, out)
	}
	return elapsed
}

// TestSaveWaitsForStoreCommit proves the STORE phase tracks the device's
// commit rather than a blind fixed sleep: the wall clock grows by roughly the
// commit delay when the delay goes from 0 to 1200 ms.
//
// Why this shape: a blind fixed sleep cannot pass - it burns the same time with
// delay 0 as with 1200 ms, so the delta stays near zero; and a readback that
// ignores the commit fails outright on the 1200 ms run. (A bound on the total
// wall clock would instead be measuring the ~1.5 s load phase, untouched
// until cards 08/09 - see contract A-3.)
func TestSaveWaitsForStoreCommit(t *testing.T) {
	base := storeElapsed(t, 0)
	slow := storeElapsed(t, 1200*time.Millisecond)

	delta := slow - base
	if delta < 900*time.Millisecond || delta > 1700*time.Millisecond {
		t.Fatalf("store wait does not follow the commit: base=%v slow=%v delta=%v", base, slow, delta)
	}
}

// TestSaveRefusesChangedDevice proves the plan is void once the slot moves
// between prepare and save.
func TestSaveRefusesChangedDevice(t *testing.T) {
	seedBytes, _ := os.ReadFile(seededPreset)
	srcBytes, _ := os.ReadFile(srcPreset)
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	link.SeedSlot(targetSlot, srcBytes) // someone changed the slot behind our back

	if _, err := app.SavePreset(plan.Token); !errors.Is(err, safety.ErrStateChanged) {
		t.Fatalf("want STATE_CHANGED, got %v", err)
	}
}

// TestSaveUnknownToken proves a bogus token cannot write.
func TestSaveUnknownToken(t *testing.T) {
	link := emulator.NewLink()
	app := newTestApp(t, link)
	if _, err := app.SavePreset("deadbeef"); !errors.Is(err, safety.ErrNoPlan) {
		t.Fatalf("want NO_SAVE_PLAN, got %v", err)
	}
	if link.StoreCalls() != 0 {
		t.Fatalf("a refused save still sent %d STORE frames", link.StoreCalls())
	}
}

// TestSaveNeverClaimsUnverifiedSuccess: with a silent device the write cannot
// be proved, so the tool must report ok=false and no verified status.
func TestSaveNeverClaimsUnverifiedSuccess(t *testing.T) {
	seedBytes, _ := os.ReadFile(seededPreset)
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	link.SetMute(true) // device goes quiet after the plan was made

	out, err := app.SavePreset(plan.Token)
	if err == nil && out.OK {
		t.Fatalf("reported a verified save with no readback: %+v", out)
	}
	if out.Status == "verified_by_readback" {
		t.Fatalf("status claims verification without a readback: %+v", out)
	}
}

// TestDumpSummaryReportsRealCounters guards the wrapper defect where read/export
// returned a zeroed summary while the device had actually sent 8 chunks.
func TestDumpSummaryReportsRealCounters(t *testing.T) {
	seedBytes, _ := os.ReadFile(srcPreset)
	link := emulator.NewLink()
	link.SeedSlot(200, seedBytes)
	app := newTestApp(t, link)

	s, err := app.use()
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.RequestStoredDump(200, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	sum := dumpSummary(d)
	if sum.Chunks != 8 || sum.BodyBytes != 24592 || sum.ByteLength != 24680 {
		t.Fatalf("summary counters wrong: %+v", sum)
	}
}

// TestNoStoreNoChange locks the device semantics the emulator now mirrors:
// frames alone never land in a slot, only STORE commits them.
func TestNoStoreNoChange(t *testing.T) {
	seedBytes, _ := os.ReadFile(seededPreset)
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	app := newTestApp(t, link)

	s, err := app.use()
	if err != nil {
		t.Fatal(err)
	}
	dec, err := patch.DecodeRawPatch(chunkPayloads(t, srcPreset))
	if err != nil {
		t.Fatal(err)
	}
	dump, err := patch.BuildDump(dec.RawPatch, targetSlot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WritePresetDump(device.SplitFrames(dump), 0); err != nil {
		t.Fatal(err)
	}
	got, _ := link.Slot(targetSlot)
	if !bytes.Equal(got, seedBytes) {
		t.Fatal("a dump without STORE changed the stored slot")
	}
}

// TestSaveRefusesChangedSource proves the source file is pinned too: rewriting
// it after prepare voids the plan and no STORE is sent.
func TestSaveRefusesChangedSource(t *testing.T) {
	seedBytes, _ := os.ReadFile(seededPreset)
	srcBytes, _ := os.ReadFile(srcPreset)
	dir := t.TempDir()
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	app := newTestApp(t, link)

	srcCopy := filepath.Join(dir, "source.syx")
	if err := os.WriteFile(srcCopy, srcBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcCopy, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcCopy, seedBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SavePreset(plan.Token); !errors.Is(err, safety.ErrStateChanged) {
		t.Fatalf("want STATE_CHANGED, got %v", err)
	}
	if link.StoreCalls() != 0 {
		t.Fatalf("a voided plan still sent %d STORE frames", link.StoreCalls())
	}
}

// TestSaveRefusesInertUpload reproduces FM3 fw 13.00: the upload is accepted but
// the edit buffer keeps its content, so STORE would save a *different* preset
// into the target slot. The save must abort before STORE.
func TestSaveRefusesInertUpload(t *testing.T) {
	seedBytes, _ := os.ReadFile(seededPreset)
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	link.SetIgnoreUpload(true)
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	out, err := app.SavePreset(plan.Token)
	if !errors.Is(err, ErrUploadInert) {
		t.Fatalf("want UPLOAD_INERT, got %v (out=%+v)", err, out)
	}
	if out.Status != "upload_inert" {
		t.Fatalf("status should name the inert upload, got %q", out.Status)
	}
	if link.StoreCalls() != 0 {
		t.Fatalf("inert upload still sent %d STORE frames", link.StoreCalls())
	}
	got, _ := link.Slot(targetSlot)
	if !bytes.Equal(got, seedBytes) {
		t.Fatal("target slot changed although the save was refused")
	}
}

// TestSaveSkipsLoadWhenBufferAlreadyHoldsSource locks the cheapest copy path:
// when the edit buffer already holds exactly the source preset, the ~1.2 s load
// is pure cost (measured on the FM3: it only delays the STORE), so no dump frame
// must go out and the mode must say so. When the buffer holds something else the
// load must still run, exactly once.
func TestSaveSkipsLoadWhenBufferAlreadyHoldsSource(t *testing.T) {
	t.Run("identical buffer skips the load", func(t *testing.T) {
		seedBytes, _ := os.ReadFile(seededPreset)
		link := emulator.NewLink()
		link.SeedSlot(targetSlot, seedBytes)
		link.SeedEditBuffer(chunkPayloads(t, srcPreset))
		app := newTestApp(t, link)

		plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		out, err := app.SavePreset(plan.Token)
		if err != nil {
			t.Fatalf("save: %v (out=%+v)", err, out)
		}
		if !out.OK || out.Status != "verified_by_readback" {
			t.Fatalf("save not verified: %+v", out)
		}
		if out.Load.Mode != "skipped_identical" {
			t.Fatalf("load mode = %q, want skipped_identical (out=%+v)", out.Load.Mode, out)
		}
		if out.Load.Frames != 0 {
			t.Fatalf("load reported %d frames, want 0", out.Load.Frames)
		}
		if n := link.DumpUploads(); n != 0 {
			t.Fatalf("a load was still sent into an identical buffer: %d dump uploads", n)
		}
		if link.StoreCalls() != 1 {
			t.Fatalf("store calls = %d, want 1", link.StoreCalls())
		}
		t.Logf("identical buffer: load mode=%q frames=%d dump_uploads=%d store_calls=%d",
			out.Load.Mode, out.Load.Frames, link.DumpUploads(), link.StoreCalls())
	})

	t.Run("different buffer still loads", func(t *testing.T) {
		seedBytes, _ := os.ReadFile(seededPreset)
		link := emulator.NewLink()
		link.SeedSlot(targetSlot, seedBytes)
		link.SeedEditBuffer(chunkPayloads(t, seededPreset)) // buffer holds another preset
		app := newTestApp(t, link)

		plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		out, err := app.SavePreset(plan.Token)
		if err != nil {
			t.Fatalf("save: %v (out=%+v)", err, out)
		}
		if !out.OK {
			t.Fatalf("save not verified: %+v", out)
		}
		if out.Load.Mode != "acked" && out.Load.Mode != "unacked" {
			t.Fatalf("load mode = %q, want acked or unacked", out.Load.Mode)
		}
		if n := link.DumpUploads(); n != 1 {
			t.Fatalf("dump uploads = %d, want exactly 1", n)
		}
		t.Logf("different buffer: load mode=%q frames=%d dump_uploads=%d",
			out.Load.Mode, out.Load.Frames, link.DumpUploads())
	})
}
