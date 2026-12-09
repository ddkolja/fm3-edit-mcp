package probe

import (
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
)

func defaultCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Default()
	if err != nil {
		t.Fatalf("catalog.Default: %v", err)
	}
	return c
}

// findRow returns the fingerprint row for one (knob, channel) pair.
func findRow(t *testing.T, rows []FingerprintRow, knob string, channel int) FingerprintRow {
	t.Helper()
	for _, r := range rows {
		if r.Knob == knob && r.Channel == channel {
			return r
		}
	}
	t.Fatalf("no row for %s channel %d in %+v", knob, channel, rows)
	return FingerprintRow{}
}

func TestFingerprintPlanDelayDefault(t *testing.T) {
	rows, err := FingerprintPlan(defaultCatalog(t), "Delay", nil)
	if err != nil {
		t.Fatalf("FingerprintPlan: %v", err)
	}
	if len(rows) != 12 { // 6 headline knobs x 2 channels
		t.Fatalf("rows = %d, want 12: %+v", len(rows), rows)
	}
	for i, r := range rows {
		if r.Block != "Delay" {
			t.Errorf("row %d block = %q, want Delay", i, r.Block)
		}
		wantCh := i % 2
		wantRaw := uint16(32767)
		if wantCh == 0 {
			wantRaw = 16384
		}
		if r.Channel != wantCh || r.Raw != wantRaw {
			t.Errorf("row %d (%s) channel/raw = %d/%d, want %d/%d", i, r.Knob, r.Channel, r.Raw, wantCh, wantRaw)
		}
	}

	locut := findRow(t, rows, "locut", 0)
	if locut.ParamID != 16 {
		t.Errorf("locut param_id = %d, want 16", locut.ParamID)
	}
	if locut.Label != "Low Cut" {
		t.Errorf("locut label = %q, want %q", locut.Label, "Low Cut")
	}
	// log 20..2000 at 0.25 FS
	if locut.Expected != "63.25 hz" {
		t.Errorf("locut A expected = %q, want %q", locut.Expected, "63.25 hz")
	}

	// Encodings the catalog does not know cannot be predicted offline.
	time := findRow(t, rows, "time", 1)
	if time.Expected != "read on FM3-Edit" {
		t.Errorf("time B expected = %q, want %q", time.Expected, "read on FM3-Edit")
	}
}

func TestFingerprintPlanDriveDefaultSkipsEnum(t *testing.T) {
	rows, err := FingerprintPlan(defaultCatalog(t), "Drive", nil)
	if err != nil {
		t.Fatalf("FingerprintPlan: %v", err)
	}
	if len(rows) != 8 { // drive tone level mix x 2 channels; "type" is an enum
		t.Fatalf("rows = %d, want 8: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.Knob == "type" {
			t.Fatalf("enum headline knob %q was planned", r.Knob)
		}
	}
	tone := findRow(t, rows, "tone", 0)
	if tone.Expected != "2.50" {
		t.Errorf("tone A expected = %q, want %q (knob10, unit %q)", tone.Expected, "2.50", "numeric")
	}
	if tone.ParamID != 2 {
		t.Errorf("tone param_id = %d, want 2", tone.ParamID)
	}
}

func TestFingerprintPlanExplicitEnumKnobIsError(t *testing.T) {
	_, err := FingerprintPlan(defaultCatalog(t), "Drive", []string{"type"})
	if err == nil {
		t.Fatal("expected an error for an explicitly requested enum knob")
	}
	if !strings.Contains(err.Error(), "ENUM_KNOB") {
		t.Errorf("error = %q, want an ENUM_KNOB prefix", err)
	}
}

func TestFingerprintPlanUnknownKnob(t *testing.T) {
	_, err := FingerprintPlan(defaultCatalog(t), "Delay", []string{"no_such_knob"})
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN_KNOB") {
		t.Fatalf("error = %v, want UNKNOWN_KNOB", err)
	}
}

func TestFingerprintPlanUnknownBlock(t *testing.T) {
	_, err := FingerprintPlan(defaultCatalog(t), "No Such Block", nil)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN_BLOCK") {
		t.Fatalf("error = %v, want UNKNOWN_BLOCK", err)
	}
}

func TestApplyFingerprintChangesExactlyThoseWords(t *testing.T) {
	d := loadFixtureBody(t)
	blk := fixtureBlock(t, 44) // Drive
	rows, err := FingerprintPlan(defaultCatalog(t), "Drive", nil)
	if err != nil {
		t.Fatalf("FingerprintPlan: %v", err)
	}
	original := append([]byte(nil), d...)

	if err := ApplyFingerprint(d, blk, rows); err != nil {
		t.Fatalf("ApplyFingerprint: %v", err)
	}

	// A word may already share one byte with the value it receives, so count
	// changed words rather than bytes.
	changedWords, changedBytes := 0, 0
	for i := 0; i+1 < len(d); i += 2 {
		if d[i] != original[i] || d[i+1] != original[i+1] {
			changedWords++
		}
		if d[i] != original[i] {
			changedBytes++
		}
		if d[i+1] != original[i+1] {
			changedBytes++
		}
	}
	if changedWords != len(rows) {
		t.Errorf("changed %d words, want %d (one word per row)", changedWords, len(rows))
	}
	if changedBytes > 2*len(rows) {
		t.Errorf("changed %d bytes, want at most %d", changedBytes, 2*len(rows))
	}
	for _, r := range rows {
		got, err := body.GetParamRaw(d, blk, r.Channel, r.ParamID)
		if err != nil {
			t.Fatalf("GetParamRaw(%d/%d): %v", r.Channel, r.ParamID, err)
		}
		if got != r.Raw {
			t.Errorf("%s channel %d raw = %d, want %d", r.Knob, r.Channel, got, r.Raw)
		}
	}
}

func TestApplyFingerprintRejectsOutOfRangeRowUntouched(t *testing.T) {
	d := loadFixtureBody(t)
	blk := fixtureBlock(t, 44)
	rows := []FingerprintRow{
		{Block: "Drive", Knob: "tone", ParamID: 2, Channel: 0, Raw: 16384},
		{Block: "Drive", Knob: "bogus", ParamID: blk.Cols, Channel: 0, Raw: 1},
	}
	original := append([]byte(nil), d...)

	err := ApplyFingerprint(d, blk, rows)
	if err == nil || !strings.Contains(err.Error(), "PARAM_OUT_OF_RANGE") {
		t.Fatalf("error = %v, want PARAM_OUT_OF_RANGE", err)
	}
	for i := range d {
		if d[i] != original[i] {
			t.Fatalf("body modified at offset %d by a rejected plan", i)
		}
	}
}
