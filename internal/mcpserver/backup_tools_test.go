package mcpserver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/backup"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// rawPatchOfBytes decodes in-memory .syx bytes to the raw patch the device
// compares; byte-identical .syx is not guaranteed after a readback.
func rawPatchOfBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	f, err := preset.ParseBytes("slot", raw)
	if err != nil {
		t.Fatalf("parse slot bytes: %v", err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode raw patch: %v", err)
	}
	return dec.RawPatch
}

// offlineBackup keeps internal/backup from probing the host for a serial port.
func offlineBackup(t *testing.T) {
	t.Helper()
	prev := backup.DetectPort
	backup.DetectPort = func() (string, error) { return "", errors.New("offline") }
	t.Cleanup(func() { backup.DetectPort = prev })
}

func seedRange(t *testing.T, link *emulator.Link, slots []int, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for _, slot := range slots {
		link.SeedSlot(slot, raw)
	}
	return raw
}

func TestBackupSlots(t *testing.T) {
	offlineBackup(t)
	link := emulator.NewLink()
	app := newTestApp(t, link)
	slots := []int{509, 510, 511}
	seedRange(t, link, slots, srcPreset)
	dir := t.TempDir()

	out, err := app.BackupSlots(BackupSlotsIn{Dir: dir, From: 509, To: 511})
	if err != nil {
		t.Fatalf("BackupSlots: %v", err)
	}
	if out.Dir != dir {
		t.Fatalf("Dir = %q, want %q", out.Dir, dir)
	}
	if len(out.Entries) != len(slots) {
		t.Fatalf("entries = %d, want %d", len(out.Entries), len(slots))
	}
	for _, e := range out.Entries {
		if len(e.SHA256) != 64 {
			t.Fatalf("slot %d sha256 = %q (len %d), want 64 chars", e.Slot, e.SHA256, len(e.SHA256))
		}
		if _, statErr := os.Stat(filepath.Join(dir, e.File)); statErr != nil {
			t.Fatalf("slot %d file: %v", e.Slot, statErr)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	syx, manifest := 0, false
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".syx") {
			syx++
		}
		if e.Name() == "manifest.json" {
			manifest = true
		}
	}
	if syx != len(slots) {
		t.Fatalf("syx files = %d, want %d", syx, len(slots))
	}
	if !manifest {
		t.Fatal("manifest.json missing")
	}
	if _, err := os.Stat(out.BackupPath); err != nil {
		t.Fatalf("backup_path %q: %v", out.BackupPath, err)
	}
	if got := link.StoreCalls(); got != 0 {
		t.Fatalf("backup sent %d STOREs", got)
	}
	if len(app.history) == 0 || app.history[len(app.history)-1].Tool != "fm3_backup_slots" || !app.history[len(app.history)-1].OK {
		t.Fatal("fm3_backup_slots was not recorded on success")
	}

	// resume reuses the manifest and still covers the whole range.
	resumed, err := app.BackupSlots(BackupSlotsIn{Dir: dir, From: 509, To: 511, Resume: true})
	if err != nil {
		t.Fatalf("BackupSlots resume: %v", err)
	}
	if len(resumed.Entries) != len(slots) {
		t.Fatalf("resume entries = %d, want %d", len(resumed.Entries), len(slots))
	}

	// Range errors are errors, not empty runs.
	if _, err := app.BackupSlots(BackupSlotsIn{Dir: dir, From: 511, To: 509}); err == nil {
		t.Fatal("from > to was accepted")
	}
	if _, err := app.BackupSlots(BackupSlotsIn{Dir: dir, From: 0, To: 512}); err == nil {
		t.Fatal("to=512 was accepted")
	}
}

func TestRestoreSlots(t *testing.T) {
	offlineBackup(t)
	link := emulator.NewLink()
	app := newTestApp(t, link)
	slots := []int{509, 510, 511}
	orig := seedRange(t, link, slots, srcPreset)
	dir := t.TempDir()
	if _, err := app.BackupSlots(BackupSlotsIn{Dir: dir, From: 509, To: 511}); err != nil {
		t.Fatalf("BackupSlots: %v", err)
	}

	corrupt, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(corrupt, orig) {
		t.Fatal("fixtures are identical - restore would pass without writing")
	}
	link.SeedSlot(510, corrupt)
	stores := link.StoreCalls()

	// Default (apply omitted) is a dry run and must write nothing.
	dry, err := app.RestoreSlots(RestoreSlotsIn{Dir: dir, From: 509, To: 511})
	if err != nil {
		t.Fatalf("RestoreSlots dry run: %v", err)
	}
	if !dry.DryRun {
		t.Fatal("DryRun = false on the default path")
	}
	if dry.PreRestoreBackup != "" {
		t.Fatalf("dry run made a safety copy at %q", dry.PreRestoreBackup)
	}
	if len(dry.Entries) != len(slots) {
		t.Fatalf("rows = %d, want %d", len(dry.Entries), len(slots))
	}
	if got := link.StoreCalls(); got != stores {
		t.Fatalf("dry run sent %d STOREs, want 0", got-stores)
	}
	if cur, _ := link.Slot(510); !bytes.Equal(cur, corrupt) {
		t.Fatal("dry run changed slot 510")
	}
	for _, row := range dry.Entries {
		if row.Slot == 510 && row.Same {
			t.Fatal("slot 510 reported identical after being overwritten")
		}
	}
	if dry.Verified != 0 {
		t.Fatalf("dry run verified %d rows", dry.Verified)
	}

	// Apply rebuilds the corrupted slot and proves it by readback.
	rep, err := app.RestoreSlots(RestoreSlotsIn{Dir: dir, From: 509, To: 511, Apply: true})
	if err != nil {
		t.Fatalf("RestoreSlots apply: %v", err)
	}
	if rep.DryRun {
		t.Fatal("DryRun = true with apply=true")
	}
	if rep.PreRestoreBackup == "" {
		t.Fatal("apply made no pre-restore safety copy")
	}
	if _, err := os.Stat(rep.PreRestoreBackup); err != nil {
		t.Fatalf("pre_restore_backup %q: %v", rep.PreRestoreBackup, err)
	}
	var slot510 *backup.Row
	for i := range rep.Entries {
		if rep.Entries[i].Slot == 510 {
			slot510 = &rep.Entries[i]
		}
	}
	if slot510 == nil {
		t.Fatal("slot 510 missing from the restore report")
	}
	if !slot510.Verified || slot510.Error != "" {
		t.Fatalf("slot 510 not verified: verified=%t error=%q", slot510.Verified, slot510.Error)
	}
	if rep.Verified < 1 {
		t.Fatalf("verified_count = %d, want >= 1", rep.Verified)
	}
	if got := link.StoreCalls(); got <= stores {
		t.Fatalf("apply sent %d STOREs, want > %d", got-stores, 0)
	}
	if cur, _ := link.Slot(510); !bytes.Equal(rawPatchOfBytes(t, cur), rawPatchOfBytes(t, orig)) {
		t.Fatal("slot 510 was not rebuilt to the backed-up image")
	}
	if last := app.history[len(app.history)-1]; last.Tool != "fm3_restore_slots" || !last.OK {
		t.Fatal("fm3_restore_slots was not recorded on success")
	}

	// A missing manifest surfaces the underlying file error.
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := app.RestoreSlots(RestoreSlotsIn{Dir: missing, From: 509, To: 511, Apply: true}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing manifest error = %v, want os.ErrNotExist", err)
	}
	// Out-of-range and inverted ranges are refused before touching the device.
	if _, err := app.RestoreSlots(RestoreSlotsIn{Dir: dir, From: 511, To: 509}); err == nil {
		t.Fatal("from > to was accepted")
	}
	if _, err := app.RestoreSlots(RestoreSlotsIn{Dir: dir, From: -1, To: 10}); err == nil {
		t.Fatal("negative from was accepted")
	}
}
