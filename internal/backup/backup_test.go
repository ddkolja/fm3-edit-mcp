package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// Real FM3 fw 13.00 dumps, already used by the mcpserver emulator tests.
const (
	presetA = "../../internal/mcpserver/testdata/slot200-metallica-mop.syx"
	presetB = "../../internal/mcpserver/testdata/slot199-before-write.syx"
)

func TestParseSlotRange(t *testing.T) {
	cases := []struct {
		spec    string
		lo, hi  int
		wantErr bool
	}{
		{"", 0, 511, false},
		{"7", 7, 7, false},
		{"505-511", 505, 511, false},
		{"511-505", 0, 0, true},
		{"abc", 0, 0, true},
		{"-3", 0, 0, true},
		{"0-99999", 0, 0, true},
	}
	for _, c := range cases {
		lo, hi, err := ParseSlotRange(c.spec)
		if (err != nil) != c.wantErr {
			t.Fatalf("%q: err=%v, want error=%v", c.spec, err, c.wantErr)
		}
		if err != nil {
			continue
		}
		if lo != c.lo || hi != c.hi {
			t.Fatalf("%q: got %d-%d, want %d-%d", c.spec, lo, hi, c.lo, c.hi)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"Metallica MOP": "Metallica_MOP",
		"<EMPTY>":       "EMPTY",
		"a/b\\c:d*e?f":  "abcdef",
		"":              "preset",
		"кириллица":     "preset",
		"long-name-1234567890123456789012345678901234567890": "long-name-123456789012345678901234567890",
	}
	for in, want := range cases {
		if got := SanitizeName(in); got != want {
			t.Fatalf("%q: got %q, want %q", in, got, want)
		}
	}
}

// offline makes port detection deterministic and never touches the host devices.
func offline(t *testing.T) {
	t.Helper()
	old := DetectPort
	DetectPort = func() (string, error) { return "", errors.New("offline") }
	t.Cleanup(func() { DetectPort = old })
}

func newSession(t *testing.T) (*device.Session, *emulator.Link) {
	t.Helper()
	link := emulator.NewLink()
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = s.Close() })
	return s, link
}

func readPreset(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func rawPatchOf(t *testing.T, syx []byte) []byte {
	t.Helper()
	pf, err := preset.ParseBytes("bytes", syx)
	if err != nil {
		t.Fatalf("parse preset: %v", err)
	}
	chunks := make([][]byte, 0, len(pf.Chunks))
	for _, c := range pf.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		t.Fatalf("decode raw patch: %v", err)
	}
	return dec.RawPatch
}

func syxFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".syx") {
			out = append(out, e.Name())
		}
	}
	return out
}

func loadManifest(t *testing.T, dir string) Manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var man Manifest
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	return man
}

// TestRunOnEmulatorWritesSlotsAndManifest is the contract check: three slots in,
// three .syx files plus a manifest whose entries carry 64-char SHA-256 pins.
func TestRunOnEmulatorWritesSlotsAndManifest(t *testing.T) {
	offline(t)
	a := readPreset(t, presetA)
	s, link := newSession(t)
	for _, slot := range []int{509, 510, 511} {
		link.SeedSlot(slot, a)
	}
	dir := t.TempDir()

	man, err := Run(s, dir, 509, 511)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(man.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(man.Entries))
	}
	if man.From != 509 || man.To != 511 {
		t.Fatalf("manifest range %d-%d, want 509-511", man.From, man.To)
	}
	if files := syxFiles(t, dir); len(files) != 3 {
		t.Fatalf("files = %v, want 3 .syx", files)
	}
	for i, e := range man.Entries {
		if e.Slot != 509+i {
			t.Fatalf("entry %d slot %d, want %d", i, e.Slot, 509+i)
		}
		if len(e.SHA256) != 64 {
			t.Fatalf("slot %d sha256 %q is not 64 hex chars", e.Slot, e.SHA256)
		}
		if _, err := os.Stat(filepath.Join(dir, e.File)); err != nil {
			t.Fatalf("slot %d file: %v", e.Slot, err)
		}
		if e.Bytes == 0 || !e.CRCValid {
			t.Fatalf("slot %d entry not populated: %+v", e.Slot, e)
		}
	}

	// The on-disk manifest is the same document the old CLI wrote.
	disk := loadManifest(t, dir)
	if len(disk.Entries) != 3 || disk.Entries[1].Slot != 510 {
		t.Fatalf("manifest on disk = %+v", disk)
	}
	if disk.CreatedAt == "" {
		t.Fatal("manifest lost created_at")
	}
	if disk.Entries[0].SHA256 != man.Entries[0].SHA256 {
		t.Fatal("manifest entry sha differs from returned manifest")
	}
}

// TestRestoreDryRunWritesNothing proves the default path only reads.
func TestRestoreDryRunWritesNothing(t *testing.T) {
	offline(t)
	a := readPreset(t, presetA)
	b := readPreset(t, presetB)
	s, link := newSession(t)
	for _, slot := range []int{509, 510, 511} {
		link.SeedSlot(slot, a)
	}
	dir := t.TempDir()
	if _, err := Run(s, dir, 509, 511); err != nil {
		t.Fatalf("Run: %v", err)
	}
	before := syxFiles(t, dir)
	link.SeedSlot(510, b) // someone overwrote the slot

	rep, err := Restore(s, dir, 509, 511, false)
	if err != nil {
		t.Fatalf("Restore dry-run: %v", err)
	}
	if !rep.DryRun {
		t.Fatal("DryRun = false on a read-only restore")
	}
	if rep.PreRestoreBackup != "" {
		t.Fatalf("dry run made a safety copy at %q", rep.PreRestoreBackup)
	}
	row := rowFor(t, rep, 510)
	if row.Same {
		t.Fatal("slot 510 reported identical after being overwritten")
	}
	if !rowFor(t, rep, 509).Same {
		t.Fatal("slot 509 should be reported identical")
	}
	after := syxFiles(t, dir)
	if len(after) != len(before) {
		t.Fatalf("dry run wrote files: %v -> %v", before, after)
	}
	if ents, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	} else {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "pre-restore-") {
				t.Fatalf("dry run created %s", e.Name())
			}
		}
	}
}

// TestRestoreApplyRestoresLostSlot covers the write path end to end: safety copy,
// load -> STORE -> readback, and the already_identical skip.
func TestRestoreApplyRestoresLostSlot(t *testing.T) {
	offline(t)
	a := readPreset(t, presetA)
	b := readPreset(t, presetB)
	if bytes.Equal(rawPatchOf(t, a), rawPatchOf(t, b)) {
		t.Fatal("fixtures are identical - the test would pass without writing")
	}
	s, link := newSession(t)
	for _, slot := range []int{509, 510, 511} {
		link.SeedSlot(slot, a)
	}
	dir := t.TempDir()
	man, err := Run(s, dir, 509, 511)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	link.SeedSlot(510, b)

	rep, err := Restore(s, dir, 509, 511, true)
	if err != nil {
		t.Fatalf("Restore apply: %v", err)
	}
	if rep.DryRun {
		t.Fatal("DryRun = true on an applied restore")
	}
	lost := rowFor(t, rep, 510)
	if !lost.Verified || lost.Error != "" {
		t.Fatalf("slot 510 not verified: %+v", lost)
	}
	if got := rawPatchOf(t, mustSlot(t, link, 510)); !bytes.Equal(got, rawPatchOf(t, readPreset(t, presetA))) {
		t.Fatal("slot 510 bytes do not match the backup")
	}
	if rowFor(t, rep, 509).Same != true {
		t.Fatal("slot 509 should have been skipped as already_identical")
	}
	if link.LastStoreSlot() != 510 {
		t.Fatalf("last STORE slot %d, want only 510", link.LastStoreSlot())
	}

	// Pre-restore safety copy: the overwritten content of 510 must be in it.
	if rep.PreRestoreBackup == "" {
		t.Fatal("no pre-restore backup recorded")
	}
	pre := loadManifest(t, rep.PreRestoreBackup)
	var found *Entry
	for i := range pre.Entries {
		if pre.Entries[i].Slot == 510 {
			found = &pre.Entries[i]
		}
	}
	if found == nil {
		t.Fatalf("pre-restore manifest has no slot 510: %+v", pre.Entries)
	}
	saved, err := os.ReadFile(filepath.Join(rep.PreRestoreBackup, found.File))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawPatchOf(t, saved), rawPatchOf(t, b)) {
		t.Fatal("pre-restore copy does not hold the overwritten preset")
	}
	_ = man
}

// TestRunResumeSkipsExistingFiles locks --resume: slots whose file is already on
// disk are not re-dumped and keep their pinned SHA-256.
func TestRunResumeSkipsExistingFiles(t *testing.T) {
	offline(t)
	a := readPreset(t, presetA)
	b := readPreset(t, presetB)
	s, link := newSession(t)
	for _, slot := range []int{509, 510, 511} {
		link.SeedSlot(slot, a)
	}
	dir := t.TempDir()
	first, err := Run(s, dir, 509, 511)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	link.SeedSlot(509, b)

	again, err := RunWith(s, dir, 509, 511, Options{Resume: true})
	if err != nil {
		t.Fatalf("Run resume: %v", err)
	}
	if len(again.Entries) != 3 {
		t.Fatalf("entries = %d, want the 3 resumed ones", len(again.Entries))
	}
	if got, want := again.Entries[0].SHA256, first.Entries[0].SHA256; got != want {
		t.Fatalf("resumed slot 509 was re-dumped: sha %s != %s", got, want)
	}
}

func TestRestoreUnknownRange(t *testing.T) {
	offline(t)
	a := readPreset(t, presetA)
	s, link := newSession(t)
	link.SeedSlot(509, a)
	dir := t.TempDir()
	if _, err := Run(s, dir, 509, 509); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := Restore(s, dir, 500, 501, false); !errors.Is(err, ErrNoEntries) {
		t.Fatalf("Restore out of range: err = %v, want ErrNoEntries", err)
	}
}

func rowFor(t *testing.T, rep Report, slot int) Row {
	t.Helper()
	for _, r := range rep.Entries {
		if r.Slot == slot {
			return r
		}
	}
	t.Fatalf("no row for slot %d in %+v", slot, rep.Entries)
	return Row{}
}

func mustSlot(t *testing.T, link *emulator.Link, slot int) []byte {
	t.Helper()
	b, ok := link.Slot(slot)
	if !ok {
		t.Fatalf("slot %d vanished from the emulator", slot)
	}
	return b
}
