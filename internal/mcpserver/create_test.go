package mcpserver

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
)

const (
	// donorSlot holds the real slot-199 dump; dstSlot holds the real slot-200
	// dump, so a preview and a write both start from distinct device bytes.
	donorSlot = targetSlot
	dstSlot   = 200
)

// seedDonorApp wires the emulator with two different real dumps: the donor the
// recipe is applied to and the target slot that gets overwritten.
func seedDonorApp(t *testing.T) (*App, *emulator.Link, []byte, []byte) {
	t.Helper()
	donor, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatalf("read donor preset: %v", err)
	}
	dst, err := os.ReadFile(srcPreset)
	if err != nil {
		t.Fatalf("read target preset: %v", err)
	}
	link := emulator.NewLink()
	link.SeedSlot(donorSlot, donor)
	link.SeedSlot(dstSlot, dst)
	return newTestApp(t, link), link, donor, dst
}

// TestCreateFromDonorPreview proves the default path: the donor is read, the
// recipe applied offline and the diff returned, while nothing reaches the
// device (no STORE, both slots byte-identical).
func TestCreateFromDonorPreview(t *testing.T) {
	app, link, donor, dst := seedDonorApp(t)

	out, err := app.CreateFromDonor(CreateFromDonorIn{
		DonorSlot:  donorSlot,
		TargetSlot: dstSlot,
		Recipe: recipe.Recipe{
			Name: "Created From Donor",
			Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(3.5)},
		},
	})
	if err != nil {
		t.Fatalf("create preview: %v", err)
	}
	if out.Status != "dry_run" || out.OK {
		t.Fatalf("preview claims to have written: %+v", out)
	}
	if out.TargetSlot != dstSlot {
		t.Fatalf("target_slot %d, want %d", out.TargetSlot, dstSlot)
	}
	if out.NameBefore == "" || out.NameAfter != "Created From Donor" {
		t.Fatalf("names: before=%q after=%q", out.NameBefore, out.NameAfter)
	}
	if out.NameBefore == out.NameAfter {
		t.Fatalf("name did not change (%q): the fixture must differ", out.NameBefore)
	}
	if !containsField(out.ChangedFields, "name") {
		t.Fatalf("changed_fields %v is missing the name change", out.ChangedFields)
	}
	if out.BackupPath != "" || out.Readback.Read {
		t.Fatalf("a preview must not back up or read back: %+v", out)
	}

	if n := link.StoreCalls(); n != 0 {
		t.Fatalf("a preview sent %d STORE frame(s)", n)
	}
	if got, ok := link.Slot(donorSlot); !ok || !bytes.Equal(got, donor) {
		t.Fatal("a preview modified the donor slot")
	}
	if got, ok := link.Slot(dstSlot); !ok || !bytes.Equal(got, dst) {
		t.Fatal("a preview modified the target slot")
	}
}

// TestCreateFromDonorWritesThroughSavePath covers apply=true: the applied
// donor image is written to the target slot through the guarded save path
// (backup + SHA-256 pins + STORE + readback), and the donor is left alone.
func TestCreateFromDonorWritesThroughSavePath(t *testing.T) {
	app, link, donor, dst := seedDonorApp(t)
	dir := t.TempDir()

	out, err := app.CreateFromDonor(CreateFromDonorIn{
		DonorSlot:  donorSlot,
		TargetSlot: dstSlot,
		Dir:        dir,
		Apply:      true,
		Recipe: recipe.Recipe{
			Name: "Created From Donor",
			Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(4.5)},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !out.OK || out.Status != "verified_by_readback" {
		t.Fatalf("write not verified by readback: %+v", out)
	}
	if !out.Readback.RawEqual || !out.Readback.CRCsValid || !out.Readback.Read {
		t.Fatalf("readback does not confirm the write: %+v", out.Readback)
	}
	if out.Readback.Name != "Created From Donor" || out.NameAfter != out.Readback.Name {
		t.Fatalf("name_after %q / readback name %q", out.NameAfter, out.Readback.Name)
	}
	if out.BackupPath == "" {
		t.Fatal("no backup was taken before the write")
	}
	if _, statErr := os.Stat(out.BackupPath); statErr != nil {
		t.Fatalf("backup missing: %v", statErr)
	}
	if !strings.HasPrefix(out.BackupPath, dir) {
		t.Fatalf("backup %q ignores the requested dir %q", out.BackupPath, dir)
	}
	if n := link.StoreCalls(); n != 1 {
		t.Fatalf("expected exactly one STORE, got %d", n)
	}

	got, ok := link.Slot(dstSlot)
	if !ok {
		t.Fatal("target slot vanished from the emulator")
	}
	if bytes.Equal(got, dst) {
		t.Fatal("the target slot was not written")
	}
	f, err := preset.ParseBytes("emulator", got)
	if err != nil {
		t.Fatalf("target slot is not a valid .syx: %v", err)
	}
	if len(f.Chunks) != 8 {
		t.Fatalf("target slot has %d chunks, want 8", len(f.Chunks))
	}
	if kept, ok := link.Slot(donorSlot); !ok || !bytes.Equal(kept, donor) {
		t.Fatal("the donor slot changed; a create must only write the target")
	}
}

// TestCreateFromDonorRefusesBadInput checks that a bad request fails before any
// write and that the recipe's own error text survives.
func TestCreateFromDonorRefusesBadInput(t *testing.T) {
	app, link, donor, dst := seedDonorApp(t)

	cases := []struct {
		name string
		in   CreateFromDonorIn
		want string
	}{
		{
			name: "unknown amp type",
			in: CreateFromDonorIn{DonorSlot: donorSlot, TargetSlot: dstSlot, Apply: true,
				Recipe: recipe.Recipe{Amp: &recipe.AmpSpec{Channel: 0, Type: "Not An Amp"}}},
			want: "UNKNOWN_TYPE",
		},
		{
			name: "same slot",
			in: CreateFromDonorIn{DonorSlot: donorSlot, TargetSlot: donorSlot, Apply: true,
				Recipe: recipe.Recipe{Name: "x"}},
			want: "different slots",
		},
		{
			name: "donor out of range",
			in: CreateFromDonorIn{DonorSlot: 900, TargetSlot: dstSlot, Apply: true,
				Recipe: recipe.Recipe{Name: "x"}},
			want: "donor_slot out of range",
		},
		{
			name: "target out of range",
			in: CreateFromDonorIn{DonorSlot: donorSlot, TargetSlot: -1, Apply: true,
				Recipe: recipe.Recipe{Name: "x"}},
			want: "target_slot out of range",
		},
		{
			name: "channel out of range",
			in: CreateFromDonorIn{DonorSlot: donorSlot, TargetSlot: dstSlot, Apply: true,
				Recipe: recipe.Recipe{Amp: &recipe.AmpSpec{Channel: 4}}},
			want: "channel must be 0..3",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := app.CreateFromDonor(tc.in)
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not carry %q", err, tc.want)
			}
		})
	}

	if n := link.StoreCalls(); n != 0 {
		t.Fatalf("a rejected create sent %d STORE frame(s)", n)
	}
	if got, ok := link.Slot(donorSlot); !ok || !bytes.Equal(got, donor) {
		t.Fatal("a rejected create modified the donor slot")
	}
	if got, ok := link.Slot(dstSlot); !ok || !bytes.Equal(got, dst) {
		t.Fatal("a rejected create modified the target slot")
	}
}

// TestCreateFromDonorRefusesInertUpload keeps the UPLOAD_INERT guard on this
// path too: a device that ignores the load must never be followed by a STORE.
func TestCreateFromDonorRefusesInertUpload(t *testing.T) {
	app, link, _, dst := seedDonorApp(t)
	link.SetIgnoreUpload(true)

	out, err := app.CreateFromDonor(CreateFromDonorIn{
		DonorSlot:  donorSlot,
		TargetSlot: dstSlot,
		Dir:        t.TempDir(),
		Apply:      true,
		Recipe: recipe.Recipe{
			Name: "Created From Donor",
			Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(7.5)},
		},
	})
	if !errors.Is(err, ErrUploadInert) {
		t.Fatalf("want UPLOAD_INERT, got %v (out=%+v)", err, out)
	}
	if out.OK {
		t.Fatalf("an inert upload reported success: %+v", out)
	}
	if out.Status != "upload_inert" {
		t.Fatalf("status should name the inert upload, got %q", out.Status)
	}
	if n := link.StoreCalls(); n != 0 {
		t.Fatalf("inert upload still sent %d STORE frame(s)", n)
	}
	if got, ok := link.Slot(dstSlot); !ok || !bytes.Equal(got, dst) {
		t.Fatal("the target slot changed although the create was refused")
	}
}
