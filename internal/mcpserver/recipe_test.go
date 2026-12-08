package mcpserver

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
)

func recipeKnob(v float64) *float64 { return &v }

// seedRecipeApp wires the emulator with the real slot-199 dump the save tests
// use, so the recipe tests read the same bytes a device would return.
func seedRecipeApp(t *testing.T) (*App, *emulator.Link, []byte) {
	t.Helper()
	seed, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatalf("read seed preset: %v", err)
	}
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seed)
	return newTestApp(t, link), link, seed
}

// TestApplyRecipeDryRun proves the default path: the diff comes back and the
// device state is untouched (no STORE, byte-identical seed).
func TestApplyRecipeDryRun(t *testing.T) {
	app, link, seed := seedRecipeApp(t)

	cur, ok := ampChannel(body.Decode(rawOf(t, seededPreset).Body), 0)
	if !ok {
		t.Fatal("seed preset has no Amp channel A")
	}
	// Pick a knob value the preset does not already hold, so the diff must list
	// amp.channel0.drive instead of passing by accident.
	want := 2.0
	if cur.Drive > 1.99 && cur.Drive < 2.01 {
		want = 7.0
	}

	dry := true
	out, err := app.ApplyRecipe(ApplyRecipeIn{
		Slot:   targetSlot,
		DryRun: &dry,
		Recipe: recipe.Recipe{
			Name: "Recipe Dry Run",
			Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(want)},
		},
	})
	if err != nil {
		t.Fatalf("apply recipe: %v", err)
	}
	if out.Status != "dry_run" || !out.DryRun || out.Slot != targetSlot {
		t.Fatalf("unexpected envelope: %+v", out)
	}
	if out.NameBefore == "" || out.NameAfter != "Recipe Dry Run" {
		t.Fatalf("names: before=%q after=%q", out.NameBefore, out.NameAfter)
	}
	if out.NameBefore == out.NameAfter {
		t.Fatalf("name did not change (%q): the fixture must differ", out.NameBefore)
	}
	if len(out.ChangedFields) == 0 {
		t.Fatal("changed_fields is empty")
	}
	if len(out.ChangedFields) != len(out.Changes) {
		t.Fatalf("changed_fields (%d) and changes (%d) disagree", len(out.ChangedFields), len(out.Changes))
	}
	for i, f := range out.ChangedFields {
		if i > 0 && out.ChangedFields[i-1] >= f {
			t.Fatalf("changed_fields is not sorted: %v", out.ChangedFields)
		}
	}
	for _, want := range []string{"name", "amp.channel0.drive"} {
		if !containsField(out.ChangedFields, want) {
			t.Fatalf("changed_fields %v is missing %q", out.ChangedFields, want)
		}
	}
	for _, c := range out.Changes {
		if c.Field == "amp.channel0.drive" {
			if c.Before == c.After {
				t.Fatalf("drive reported as changed but both sides are %q", c.Before)
			}
		}
	}

	if n := link.StoreCalls(); n != 0 {
		t.Fatalf("dry run sent %d STORE frame(s)", n)
	}
	got, ok := link.Slot(targetSlot)
	if !ok {
		t.Fatal("slot vanished from the emulator")
	}
	if !bytes.Equal(got, seed) {
		t.Fatal("dry run modified the stored slot bytes")
	}
}

// TestApplyRecipeWritesThroughSavePath covers dry_run=false: the applied image
// must go through PrepareSave (backup + SHA-256 pins) and SavePreset (STORE +
// readback), never a bare STORE.
func TestApplyRecipeWritesThroughSavePath(t *testing.T) {
	app, link, seed := seedRecipeApp(t)

	no := false
	out, err := app.ApplyRecipe(ApplyRecipeIn{
		Slot:   targetSlot,
		DryRun: &no,
		Dir:    t.TempDir(),
		Recipe: recipe.Recipe{
			Name: "Recipe Written",
			Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(6.5)},
		},
	})
	if err != nil {
		t.Fatalf("apply recipe: %v", err)
	}
	if out.DryRun {
		t.Fatal("dry_run came back true for a real run")
	}
	if out.Save == nil {
		t.Fatalf("real run did not report the save: %+v", out)
	}
	if !out.Save.OK || out.Status != "verified_by_readback" {
		t.Fatalf("write not verified by readback: %+v", out.Save)
	}
	if out.Save.TargetSlot != targetSlot {
		t.Fatalf("save went to slot %d, want %d", out.Save.TargetSlot, targetSlot)
	}
	if out.Save.BackupPath == "" {
		t.Fatal("no backup was taken before the write")
	}
	if _, statErr := os.Stat(out.Save.BackupPath); statErr != nil {
		t.Fatalf("backup missing: %v", statErr)
	}
	if n := link.StoreCalls(); n != 1 {
		t.Fatalf("expected exactly one STORE, got %d", n)
	}

	got, ok := link.Slot(targetSlot)
	if !ok {
		t.Fatal("slot vanished from the emulator")
	}
	if bytes.Equal(got, seed) {
		t.Fatal("the slot was not written")
	}
	f, err := preset.ParseBytes("emulator", got)
	if err != nil {
		t.Fatalf("stored slot is not a valid .syx: %v", err)
	}
	if len(f.Chunks) != 8 {
		t.Fatalf("stored slot has %d chunks, want 8", len(f.Chunks))
	}
	gotName := out.Save.Readback.Name
	if gotName != "Recipe Written" {
		t.Fatalf("readback name %q is not the recipe name", gotName)
	}
	if out.NameAfter != gotName {
		t.Fatalf("name_after %q != readback name %q", out.NameAfter, gotName)
	}
}

// TestApplyRecipeRejectsBadInput checks that a bad recipe fails with the
// recipe's own message and that nothing reaches the device.
func TestApplyRecipeRejectsBadInput(t *testing.T) {
	app, link, seed := seedRecipeApp(t)
	dry := true

	cases := []struct {
		name string
		in   ApplyRecipeIn
		want string
	}{
		{
			name: "unknown amp type",
			in: ApplyRecipeIn{Slot: targetSlot, DryRun: &dry,
				Recipe: recipe.Recipe{Amp: &recipe.AmpSpec{Channel: 0, Type: "Not An Amp"}}},
			want: "UNKNOWN_TYPE",
		},
		{
			name: "channel out of range",
			in: ApplyRecipeIn{Slot: targetSlot, DryRun: &dry,
				Recipe: recipe.Recipe{Amp: &recipe.AmpSpec{Channel: 4}}},
			want: "channel must be 0..3",
		},
		{
			name: "slot out of range",
			in: ApplyRecipeIn{Slot: 900, DryRun: &dry,
				Recipe: recipe.Recipe{Name: "x"}},
			want: "slot out of range",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := app.ApplyRecipe(tc.in)
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not carry %q", err, tc.want)
			}
		})
	}

	if n := link.StoreCalls(); n != 0 {
		t.Fatalf("a rejected recipe sent %d STORE frame(s)", n)
	}
	got, ok := link.Slot(targetSlot)
	if !ok || !bytes.Equal(got, seed) {
		t.Fatal("a rejected recipe modified the stored slot")
	}
}

func containsField(fields []string, want string) bool {
	for _, f := range fields {
		if f == want {
			return true
		}
	}
	return false
}
