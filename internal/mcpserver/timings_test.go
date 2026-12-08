package mcpserver

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
)

// timingFields decodes any result struct into its JSON shape, so the assertions
// cover what an MCP client actually receives rather than the Go field names.
func timingFields(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return m
}

// loadTimings asserts the load object is present with all four split fields,
// none of them negative, and returns it for further checks.
func loadTimings(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	raw, ok := m["load"]
	if !ok {
		t.Fatalf("result carries no load object: %v", m)
	}
	load, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("load is not an object: %T", raw)
	}
	for _, key := range []string{"mode", "acked", "frames", "probe_ms", "ack_ms", "pacing_ms", "settle_ms"} {
		if _, ok := load[key]; !ok {
			t.Fatalf("load is missing %q: %v", key, load)
		}
	}
	for _, key := range []string{"probe_ms", "ack_ms", "pacing_ms", "settle_ms"} {
		if v := load[key].(float64); v < 0 {
			t.Fatalf("load.%s is negative: %v", key, v)
		}
	}
	return load
}

func nonNegativeTop(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		raw, ok := m[key]
		if !ok {
			t.Fatalf("result is missing %q: %v", key, m)
		}
		if v, ok := raw.(float64); !ok || v < 0 {
			t.Fatalf("%q is not a non-negative number: %v", key, raw)
		}
	}
}

// TestSaveTimingsOnEmulator proves a guarded save reports the wire timings: the
// load split, store_ms for the STORE-to-match window and readback_ms for the
// final verification dump.
func TestSaveTimingsOnEmulator(t *testing.T) {
	seedBytes, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatal(err)
	}
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	link.SeedEditBuffer(chunkPayloads(t, seededPreset)) // differs: the load must run
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	out, err := app.SavePreset(plan.Token)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !out.OK || out.Status != "verified_by_readback" {
		t.Fatalf("save not verified: %+v", out)
	}

	m := timingFields(t, out)
	load := loadTimings(t, m)
	nonNegativeTop(t, m, "store_ms", "readback_ms")

	if mode, _ := load["mode"].(string); mode != "acked" && mode != "unacked" {
		t.Fatalf("load mode = %q, want acked or unacked", mode)
	}
	if frames, _ := load["frames"].(float64); frames <= 0 {
		t.Fatalf("load frames = %v, want > 0 for a real load", load["frames"])
	}
	if n := link.DumpUploads(); n != 1 {
		t.Fatalf("dump uploads = %d, want 1", n)
	}
	t.Logf("save timings: load=%v store_ms=%v readback_ms=%v", load, m["store_ms"], m["readback_ms"])
}

// TestSaveTimingsSkippedIdentical proves the skipped load reports its mode with
// frames 0 and zeroed split timings, while STORE and readback still get timed.
func TestSaveTimingsSkippedIdentical(t *testing.T) {
	seedBytes, err := os.ReadFile(seededPreset)
	if err != nil {
		t.Fatal(err)
	}
	link := emulator.NewLink()
	link.SeedSlot(targetSlot, seedBytes)
	link.SeedEditBuffer(chunkPayloads(t, srcPreset)) // already the source preset
	app := newTestApp(t, link)

	plan, err := app.PrepareSave(PrepareSaveIn{TargetSlot: targetSlot, Source: srcPreset, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	out, err := app.SavePreset(plan.Token)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if !out.OK {
		t.Fatalf("save not verified: %+v", out)
	}

	m := timingFields(t, out)
	load := loadTimings(t, m)
	nonNegativeTop(t, m, "store_ms", "readback_ms")

	if mode, _ := load["mode"].(string); mode != LoadModeSkippedIdentical {
		t.Fatalf("load mode = %q, want %q", mode, LoadModeSkippedIdentical)
	}
	if frames, _ := load["frames"].(float64); frames != 0 {
		t.Fatalf("load frames = %v, want 0 for a skipped load", load["frames"])
	}
	for _, key := range []string{"probe_ms", "ack_ms", "pacing_ms", "settle_ms"} {
		if v := load[key].(float64); v != 0 {
			t.Fatalf("skipped load reports %s=%v, want 0", key, v)
		}
	}
	if n := link.DumpUploads(); n != 0 {
		t.Fatalf("a skipped load still sent %d dump uploads", n)
	}
}

// TestRecipeAndCreateTimings proves the other two write paths surface the same
// numbers: fm3_apply_recipe and fm3_create_from_donor on their apply path.
func TestRecipeAndCreateTimings(t *testing.T) {
	t.Run("apply_recipe", func(t *testing.T) {
		app, link, _ := seedRecipeApp(t)
		no := false
		out, err := app.ApplyRecipe(ApplyRecipeIn{
			Slot:   targetSlot,
			DryRun: &no,
			Dir:    t.TempDir(),
			Recipe: recipe.Recipe{
				Name: "Recipe Timed",
				Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(5.5)},
			},
		})
		if err != nil {
			t.Fatalf("apply recipe: %v", err)
		}
		if out.Save == nil || !out.Save.OK {
			t.Fatalf("apply not verified: %+v", out)
		}
		if n := link.StoreCalls(); n != 1 {
			t.Fatalf("store calls = %d, want 1", n)
		}
		m := timingFields(t, out)
		loadTimings(t, m)
		nonNegativeTop(t, m, "store_ms", "readback_ms")
	})

	t.Run("create_from_donor", func(t *testing.T) {
		app, link, _, _ := seedDonorApp(t)
		out, err := app.CreateFromDonor(CreateFromDonorIn{
			DonorSlot:  donorSlot,
			TargetSlot: dstSlot,
			Dir:        t.TempDir(),
			Apply:      true,
			Recipe: recipe.Recipe{
				Name: "Create Timed",
				Amp:  &recipe.AmpSpec{Channel: 0, Drive: recipeKnob(3.5)},
			},
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if !out.OK {
			t.Fatalf("create not verified: %+v", out)
		}
		if n := link.StoreCalls(); n != 1 {
			t.Fatalf("store calls = %d, want 1", n)
		}
		m := timingFields(t, out)
		loadTimings(t, m)
		nonNegativeTop(t, m, "store_ms", "readback_ms", "load_ms")
	})
}
