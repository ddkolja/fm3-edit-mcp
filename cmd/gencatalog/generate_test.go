package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
)

const (
	testParamsPath = "testdata/params.ts"
	testRangesPath = "testdata/ranges.ts"

	committedCatalogPath = "../../internal/catalog/params.json"
	committedOverlayPath = "../../internal/catalog/overlay.json"
)

func readTestdata(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func testSource() catalog.Source {
	return catalog.Source{
		Repo:    "github.com/TheAndrewStaker/mcp-midi-control",
		Commit:  "2179fb4",
		Files:   []string{"packages/fractal-midi/src/gen3/fm3/params.ts", "packages/fractal-midi/src/gen3/fm3/ranges.generated.ts"},
		License: "Apache-2.0",
	}
}

func generate(t *testing.T, paramsTS, rangesTS, overlay []byte) *catalog.Catalog {
	t.Helper()
	c, err := Generate(paramsTS, rangesTS, overlay, testSource())
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return c
}

func findParam(t *testing.T, c *catalog.Catalog, block, knob string) catalog.Param {
	t.Helper()
	for _, p := range c.Params {
		if p.Block == block && p.Knob == knob {
			return p
		}
	}
	t.Fatalf("param %s.%s not found", block, knob)
	return catalog.Param{}
}

// wantErrCode asserts the failure carries the documented UPPER_SNAKE identifier.
func wantErrCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error %s, got nil", code)
	}
	if !strings.HasPrefix(err.Error(), code) {
		t.Fatalf("error = %q, want prefix %s", err.Error(), code)
	}
}

func TestGenerateDropsTableRecords(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	if len(c.Params) != 22 {
		t.Fatalf("rows = %d, want 22 (paramIds >= ref_stride are dropped)", len(c.Params))
	}
	for _, p := range c.Params {
		if p.Symbol == "DELAY_TABLE" {
			t.Fatalf("DELAY_TABLE (paramId >= stride) must be dropped")
		}
	}
	if c.Schema != 1 {
		t.Errorf("schema = %d, want 1", c.Schema)
	}
	if c.Firmware != "13.00" {
		t.Errorf("firmware = %q, want 13.00", c.Firmware)
	}
	if c.Source.Repo != "github.com/TheAndrewStaker/mcp-midi-control" || c.Source.Commit != "2179fb4" || c.Source.License != "Apache-2.0" {
		t.Errorf("source = %+v", c.Source)
	}
}

func TestGenerateBlockTable(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	want := []struct {
		block   string
		family  string
		eid     int
		stride  int
		cols    int
		headlen int
	}{
		{"Amp", "DISTORT", 58, 144, 144, 6},
		{"Cab", "CABINET", 62, 106, 106, 0},
		{"Reverb", "REVERB", 66, 71, 71, 6},
		{"Delay", "DELAY", 70, 88, 89, 6},
		{"Drive", "FUZZ", 118, 43, 44, 5},
		{"Pitch", "PITCH", 110, 114, 114, 0},
		{"PEQ", "PEQ", 54, 33, 33, 0},
		{"GEQ", "GEQ", 50, 20, 20, 0},
		{"Gate", "GATE", 146, 19, 19, 0},
	}
	if len(c.Blocks) != len(want) {
		t.Fatalf("blocks = %d, want %d", len(c.Blocks), len(want))
	}
	for i, w := range want {
		b := c.Blocks[i]
		if b.Block != w.block || b.Family != w.family || b.EffectBase != w.eid || b.RefStride != w.stride {
			t.Errorf("block %d = %+v, want %s/%s/eid %d/stride %d", i, b, w.block, w.family, w.eid, w.stride)
		}
		if len(b.Cols) != 1 || b.Cols[0] != w.cols {
			t.Errorf("%s cols = %v, want [%d]", w.block, b.Cols, w.cols)
		}
		if len(b.Headline) != w.headlen {
			t.Errorf("%s headline = %v", w.block, b.Headline)
		}
		if !strings.HasPrefix(b.AddressEvidence, "corpus full-20261208: ") {
			t.Errorf("%s address_evidence = %q", w.block, b.AddressEvidence)
		}
	}
	if got := c.Blocks[0].Headline; strings.Join(got, ",") != "drive,bass,mid,treble,master,presence" {
		t.Errorf("Amp headline = %v", got)
	}
	if got := c.Blocks[3].Headline; strings.Join(got, ",") != "time,feed,mix,level,locut,hicut" {
		t.Errorf("Delay headline = %v", got)
	}
	if got := c.Blocks[4].Headline; strings.Join(got, ",") != "type,drive,tone,level,mix" {
		t.Errorf("Drive headline = %v", got)
	}
}

func TestGenerateSortedParams(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	blockOrder := map[string]int{}
	for i, b := range c.Blocks {
		blockOrder[b.Block] = i
	}
	for i := 1; i < len(c.Params); i++ {
		prev, cur := c.Params[i-1], c.Params[i]
		if blockOrder[prev.Block] > blockOrder[cur.Block] ||
			(prev.Block == cur.Block && prev.ParamID >= cur.ParamID) {
			t.Fatalf("params not sorted by (block order, param_id): %s.%d before %s.%d",
				prev.Block, prev.ParamID, cur.Block, cur.ParamID)
		}
	}
}

func TestGenerateEncodings(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	cases := []struct {
		block, knob string
		enc         catalog.Encoding
		kind        string
		enumCount   int
		min, max    float64
	}{
		{"Cab", "bank1", catalog.EncEnum, "enum", 4, 0, 3},
		{"Delay", "mix", catalog.EncUnknown, "float", 0, 0, 100},
		{"Delay", "bypassmode", catalog.EncEnum, "enum", 5, 0, 4},
		{"Delay", "type", catalog.EncEnum, "enum", 8, 0, 7},
		{"Delay", "locut", catalog.EncLog, "float", 0, 20, 2000},
		{"Delay", "missing", catalog.EncUnknown, "", 0, 0, 0},
		{"Amp", "type", catalog.EncEnum, "enum", 331, 0, 330},
		{"Amp", "drive", catalog.EncKnob10, "float", 0, 0, 10},
		{"Amp", "hpfreq", catalog.EncLog, "float", 0, 10, 1000},
		{"Drive", "level", catalog.EncUnknown, "float", 0, -80, 20},
		// knob10 needs typecode 0x32 AND the exact 0..10 display range.
		{"Drive", "mix", catalog.EncUnknown, "float", 0, 0, 5},
		{"Drive", "minoff", catalog.EncUnknown, "float", 0, 1, 10},
		{"Delay", "time", catalog.EncUnknown, "float", 0, 0, 10},
		{"Reverb", "time", catalog.EncKnob10, "float", 0, 0, 10},
		{"Reverb", "mix", catalog.EncUnknown, "float", 0, 0, 100},
		{"Gate", "thresh", catalog.EncLog, "float", 0, 20, 2000},
	}
	for _, tc := range cases {
		p := findParam(t, c, tc.block, tc.knob)
		if p.Encoding != tc.enc || p.Kind != tc.kind || p.EnumCount != tc.enumCount ||
			p.DisplayMin != tc.min || p.DisplayMax != tc.max {
			t.Errorf("%s.%s = enc %s kind %q enum %d min %v max %v; want %s %q %d %v %v",
				tc.block, tc.knob, p.Encoding, p.Kind, p.EnumCount, p.DisplayMin, p.DisplayMax,
				tc.enc, tc.kind, tc.enumCount, tc.min, tc.max)
		}
	}
}

func TestGenerateLabelsUnitsSymbols(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	p := findParam(t, c, "Delay", "locut")
	if p.Symbol != "DELAY_LOCUT" || p.Label != "Low Cut" || p.Unit != "hz" || p.ParamID != 16 {
		t.Errorf("Delay.locut = %+v", p)
	}
	p = findParam(t, c, "Drive", "level")
	if p.Label != "" || p.Unit != "" || p.Evidence != "" {
		t.Errorf("Drive.level = %+v, want empty label/unit/evidence", p)
	}
}

func TestGenerateStatus(t *testing.T) {
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), nil)

	want := map[string]catalog.Status{
		"Amp.type":         catalog.StatusUnverified, // Amp is never address-proven
		"Amp.drive":        catalog.StatusUnverified, // knob10 but Amp
		"Amp.model":        catalog.StatusUnverified, // type/model knobs
		"Delay.type":       catalog.StatusUnverified, // non-Amp type knob, still excluded
		"Delay.model":      catalog.StatusUnverified, // non-Amp model knob, still excluded
		"Reverb.type":      catalog.StatusUnverified, // enum type knob in another block
		"Delay.bypassmode": catalog.StatusAddress,    // enum, not Amp
		"Reverb.time":      catalog.StatusAddress,    // knob10, not Amp
		"Delay.locut":      catalog.StatusUnverified, // log is not enum|knob10
		"Delay.mix":        catalog.StatusUnverified, // unknown
		"Delay.missing":    catalog.StatusUnverified,
		"Drive.mix":        catalog.StatusUnverified,
		"Cab.bank1":        catalog.StatusAddress,
	}
	for key, st := range want {
		block, knob, ok := strings.Cut(key, ".")
		if !ok {
			t.Fatalf("bad key %q", key)
		}
		if got := findParam(t, c, block, knob).Status; got != st {
			t.Errorf("%s status = %s, want %s", key, got, st)
		}
	}
}

func TestGenerateOverlayApplied(t *testing.T) {
	// Delay.mix is unverified/unknown from the generator and Delay.locut is log:
	// the overlay must be able to change an encoding it does not agree with, and
	// its status/evidence must land on the same row.
	overlay := []byte(`{"schema": 1, "rows": [
	  {"block": "Delay", "knob": "locut", "status": "verified", "encoding": "log", "evidence": ".hermes/reports/hw2-fingerprint.md"},
	  {"block": "Delay", "knob": "mix", "status": "verified", "encoding": "linear", "evidence": "hw-linear"},
	  {"block": "Amp", "knob": "drive", "status": "verified", "encoding": "knob10", "evidence": "hw"}
	]}`)
	c := generate(t, readTestdata(t, testParamsPath), readTestdata(t, testRangesPath), overlay)

	p := findParam(t, c, "Delay", "locut")
	if p.Status != catalog.StatusVerified || p.Encoding != catalog.EncLog || p.Evidence != ".hermes/reports/hw2-fingerprint.md" {
		t.Errorf("Delay.locut after overlay = %+v", p)
	}
	p = findParam(t, c, "Delay", "mix")
	if p.Encoding != catalog.EncLinear {
		t.Errorf("Delay.mix encoding = %s, want linear (overlay must win over the generated unknown)", p.Encoding)
	}
	if p.Status != catalog.StatusVerified || p.Evidence != "hw-linear" {
		t.Errorf("Delay.mix after overlay = %+v", p)
	}
	p = findParam(t, c, "Amp", "drive")
	if p.Status != catalog.StatusVerified || p.Evidence != "hw" {
		t.Errorf("Amp.drive after overlay = %+v", p)
	}
	// untouched rows keep their generated status
	if got := findParam(t, c, "Drive", "level").Status; got != catalog.StatusUnverified {
		t.Errorf("Drive.level status = %s, want unverified", got)
	}
}

func TestGenerateOverlayErrors(t *testing.T) {
	tests := []struct {
		name string
		row  string
		code string
	}{
		{"unknown knob", `{"block": "Delay", "knob": "nope", "status": "verified", "encoding": "log", "evidence": "x"}`, "OVERLAY_UNKNOWN_ROW"},
		{"unknown block", `{"block": "Chorus", "knob": "mix", "status": "verified", "encoding": "log", "evidence": "x"}`, "OVERLAY_UNKNOWN_ROW"},
		{"dropped param", `{"block": "Delay", "knob": "table", "status": "verified", "encoding": "log", "evidence": "x"}`, "OVERLAY_UNKNOWN_ROW"},
		{"unknown key", `{"block": "Delay", "knob": "mix", "status": "verified", "encoding": "log", "evidence": "x", "bogus": 1}`, "OVERLAY_BAD_ROW"},
		{"bad status", `{"block": "Delay", "knob": "mix", "status": "bogus", "encoding": "log", "evidence": "x"}`, "OVERLAY_BAD_ROW"},
		{"bad encoding", `{"block": "Delay", "knob": "mix", "status": "verified", "encoding": "bogus", "evidence": "x"}`, "OVERLAY_BAD_ROW"},
		{"missing key", `{"block": "Delay", "knob": "mix", "status": "verified", "encoding": "log"}`, "OVERLAY_MISSING_KEY"},
		{"non-string value", `{"block": "Delay", "knob": "mix", "status": "verified", "encoding": "log", "evidence": 3}`, "OVERLAY_BAD_ROW"},
		{"verified without evidence", `{"block": "Delay", "knob": "mix", "status": "verified", "encoding": "log", "evidence": ""}`, "OVERLAY_EMPTY_EVIDENCE"},
	}
	params := readTestdata(t, testParamsPath)
	ranges := readTestdata(t, testRangesPath)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ov := fmt.Sprintf(`{"schema": 1, "rows": [%s]}`, tc.row)
			_, err := Generate(params, ranges, []byte(ov), testSource())
			wantErrCode(t, err, tc.code)
		})
	}

	t.Run("duplicate rows", func(t *testing.T) {
		row := `{"block": "Delay", "knob": "mix", "status": "address", "encoding": "unknown", "evidence": ""}`
		ov := fmt.Sprintf(`{"schema": 1, "rows": [%s, %s]}`, row, row)
		_, err := Generate(params, ranges, []byte(ov), testSource())
		wantErrCode(t, err, "OVERLAY_DUPLICATE_ROW")
	})
	t.Run("bad json", func(t *testing.T) {
		_, err := Generate(params, ranges, []byte(`{"schema": 1, "rows": [`), testSource())
		wantErrCode(t, err, "OVERLAY_DECODE")
	})
	t.Run("bad schema", func(t *testing.T) {
		_, err := Generate(params, ranges, []byte(`{"schema": 2, "rows": []}`), testSource())
		wantErrCode(t, err, "OVERLAY_DECODE")
	})
}

func TestGenerateOverlayEmpty(t *testing.T) {
	params := readTestdata(t, testParamsPath)
	ranges := readTestdata(t, testRangesPath)
	base := generate(t, params, ranges, nil)
	for _, ov := range [][]byte{nil, []byte(""), []byte(`{"schema": 1, "rows": []}`)} {
		c := generate(t, params, ranges, ov)
		if len(c.Params) != len(base.Params) {
			t.Fatalf("overlay %q changed row count: %d != %d", ov, len(c.Params), len(base.Params))
		}
	}
}

func TestGenerateDuplicateSymbol(t *testing.T) {
	params := appendRow(t, `{ family: 'DELAY', paramId: 1, name: 'DELAY_MIX', displayLabel: 'Mix again' },`)
	_, err := Generate(params, readTestdata(t, testRangesPath), nil, testSource())
	wantErrCode(t, err, "DUPLICATE_SYMBOL")
}

func TestGenerateDuplicateKnob(t *testing.T) {
	// Different symbols, same knob after trimming the family prefix.
	params := appendRow(t, `{ family: 'DELAY', paramId: 41, name: 'MIX', displayLabel: 'Mix again' },`)
	_, err := Generate(params, readTestdata(t, testRangesPath), nil, testSource())
	wantErrCode(t, err, "DUPLICATE_SYMBOL")
}

// appendRow adds one params.ts row to the testdata excerpt.
func appendRow(t *testing.T, row string) []byte {
	t.Helper()
	base := string(readTestdata(t, testParamsPath))
	return []byte(strings.Replace(base, "];", row+"\n];", 1))
}

func TestGenerateStrideMismatch(t *testing.T) {
	params := readTestdata(t, testParamsPath)
	ranges := readTestdata(t, testRangesPath)

	tests := map[string]string{
		"missing stride row": strings.Replace(string(ranges),
			"DELAY: { sectionTag: 13, stride: 88, recordCount: 88 },", "", 1),
		"stride differs": strings.Replace(string(ranges),
			"DELAY: { sectionTag: 13, stride: 88, recordCount: 88 },", "DELAY: { sectionTag: 13, stride: 87, recordCount: 88 },", 1),
	}
	for name, rs := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Generate(params, []byte(rs), nil, testSource())
			wantErrCode(t, err, "STRIDE_MISMATCH")
		})
	}
}

func TestGenerateNoRowsForFamily(t *testing.T) {
	params := []byte(`export const FM3_PARAMS: readonly Param[] = [
  { family: 'DISTORT', paramId: 6, name: 'DISTORT_TYPE', displayLabel: 'Type' },
];`)
	_, err := Generate(params, readTestdata(t, testRangesPath), nil, testSource())
	wantErrCode(t, err, "PARAMS_PARSE")
}

func TestGenerateIdAtStrideDropped(t *testing.T) {
	// A params.ts id outside the stride must never leak into the catalog even when
	// the ranges table has no entry for that id.
	params := appendRow(t, `{ family: 'GATE', paramId: 19, name: 'GATE_AT_STRIDE', displayLabel: 'At stride' },`)
	c := generate(t, params, readTestdata(t, testRangesPath), nil)
	for _, p := range c.Params {
		if p.Knob == "at_stride" {
			t.Fatalf("GATE id 19 (== stride) must be dropped, got %+v", p)
		}
	}
	if got := findParam(t, c, "Gate", "thresh"); got.ParamID != 0 {
		t.Errorf("Gate.thresh = %+v", got)
	}
}

// TestCommittedCatalogGolden pins the card's numbers to the committed JSON so a
// generator or data regression fails under plain `go test ./...`.
func TestCommittedCatalogGolden(t *testing.T) {
	raw, err := os.ReadFile(committedCatalogPath)
	if err != nil {
		t.Fatalf("read %s: %v", committedCatalogPath, err)
	}
	var c catalog.Catalog
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decode %s: %v", committedCatalogPath, err)
	}
	if c.Schema != 1 || c.Firmware != "13.00" || c.Source.Commit != "2179fb4" || len(c.Source.Files) != 2 {
		t.Errorf("header = schema %d firmware %q source %+v", c.Schema, c.Firmware, c.Source)
	}
	if len(c.Params) != 625 {
		t.Fatalf("rows = %d, want 625", len(c.Params))
	}

	blocks := []string{"Amp", "Cab", "Reverb", "Delay", "Drive", "Pitch", "PEQ", "GEQ", "Gate"}
	if len(c.Blocks) != len(blocks) {
		t.Fatalf("blocks = %d, want %d", len(c.Blocks), len(blocks))
	}
	for i, name := range blocks {
		if c.Blocks[i].Block != name {
			t.Errorf("block %d = %q, want %q", i, c.Blocks[i].Block, name)
		}
	}

	wantRows := map[string]int{"Amp": 142, "Cab": 95, "Reverb": 71, "Delay": 88, "Drive": 43, "Pitch": 114, "PEQ": 33, "GEQ": 20, "Gate": 19}
	wantAddress := map[string]int{"Amp": 0, "Cab": 31, "Reverb": 13, "Delay": 24, "Drive": 15, "Pitch": 32, "PEQ": 14, "GEQ": 2, "Gate": 5}
	rows := map[string]int{}
	addr := map[string]int{}
	enc := map[catalog.Encoding]int{}
	for _, p := range c.Params {
		rows[p.Block]++
		if p.Status == catalog.StatusAddress {
			addr[p.Block]++
		}
		enc[p.Encoding]++
	}
	for name, want := range wantRows {
		if rows[name] != want {
			t.Errorf("%s rows = %d, want %d", name, rows[name], want)
		}
	}
	for name, want := range wantAddress {
		if addr[name] != want {
			t.Errorf("%s address rows = %d, want %d", name, addr[name], want)
		}
	}
	for e, want := range map[catalog.Encoding]int{
		catalog.EncUnknown: 390, catalog.EncEnum: 165, catalog.EncKnob10: 42, catalog.EncLog: 21, catalog.EncLinear: 7,
	} {
		if enc[e] != want {
			t.Errorf("encoding %s = %d, want %d", e, enc[e], want)
		}
	}
	verified := 0
	for _, p := range c.Params {
		if p.Status == catalog.StatusVerified {
			verified++
		}
	}
	if verified != 18 {
		t.Errorf("verified rows = %d, want 18", verified)
	}
}

// writeEmptyOverlay writes a test-local overlay with no rows, so tests that use
// the tiny testdata ref do not depend on the committed overlay's rows (which
// name Reverb/Amp rows the excerpt does not contain).
func writeEmptyOverlay(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(path, []byte("{\"schema\": 1, \"rows\": []}\n"), 0o644); err != nil {
		t.Fatalf("write test overlay: %v", err)
	}
	return path
}

// generateFromRefDir regenerates the catalog bytes from a ref checkout.
func generateFromRefDir(t *testing.T, refDir string) []byte {
	t.Helper()
	return generateFromRefDirOverlay(t, refDir, committedOverlayPath)
}

// generateFromRefDirOverlay is generateFromRefDir with an explicit overlay.
func generateFromRefDirOverlay(t *testing.T, refDir, overlayPath string) []byte {
	t.Helper()
	params, err := os.ReadFile(filepath.Join(refDir, paramsRel))
	if err != nil {
		t.Fatalf("read ref params.ts: %v", err)
	}
	ranges, err := os.ReadFile(filepath.Join(refDir, rangesRel))
	if err != nil {
		t.Fatalf("read ref ranges: %v", err)
	}
	overlay, err := os.ReadFile(overlayPath)
	if err != nil {
		t.Fatalf("read overlay: %v", err)
	}
	cat, err := Generate(params, ranges, overlay, testSource())
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got, err := marshalCatalog(cat)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return got
}

// compareWithCommitted is the single drift check: regenerated bytes must equal
// the committed catalog byte for byte.
func compareWithCommitted(got []byte) error {
	want, err := os.ReadFile(committedCatalogPath)
	if err != nil {
		return fmt.Errorf("read committed params.json: %v", err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("regenerated catalog differs from internal/catalog/params.json (%d vs %d bytes)", len(got), len(want))
	}
	return nil
}

func TestRegenerate(t *testing.T) {
	ref := os.Getenv("FM3_REF_DIR")
	if ref == "" {
		t.Skip("FM3_REF_DIR not set")
	}
	if err := compareWithCommitted(generateFromRefDir(t, ref)); err != nil {
		t.Fatal(err)
	}
}

// TestRegenerateRejectsStaleRef proves the drift check actually fires: a ref
// checkout that yields different bytes must fail with the documented error
// instead of passing silently.
func TestRegenerateRejectsStaleRef(t *testing.T) {
	dir := writeTestdataRef(t)
	err := compareWithCommitted(generateFromRefDirOverlay(t, dir, writeEmptyOverlay(t)))
	wantErrCode(t, err, "regenerated catalog differs from internal/catalog/params.json")
}

func TestRunCleanAndDirtyRef(t *testing.T) {
	dir := writeTestdataRef(t)
	git(t, dir, "init", "-q")
	git(t, dir, "add", paramsRel, rangesRel)
	git(t, dir, "commit", "-q", "-m", "ref")

	overlay := writeEmptyOverlay(t)
	out := filepath.Join(t.TempDir(), "params.json")
	if err := run(dir, overlay, out); err != nil {
		t.Fatalf("run on clean ref: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	var c catalog.Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if len(c.Params) != 22 {
		t.Errorf("output rows = %d, want 22", len(c.Params))
	}

	// A dirty reference file must stop the generator before it writes anything.
	f, err := os.OpenFile(filepath.Join(dir, paramsRel), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open ref params.ts: %v", err)
	}
	if _, err := f.WriteString("// dirty\n"); err != nil {
		t.Fatalf("dirty ref params.ts: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close ref params.ts: %v", err)
	}
	wantErrCode(t, run(dir, overlay, out), "REF_DIRTY")
}

// writeTestdataRef lays out a ref checkout holding the testdata excerpts.
func writeTestdataRef(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for rel, src := range map[string]string{paramsRel: testParamsPath, rangesRel: testRangesPath} {
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, readTestdata(t, src), 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	return dir
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-c", "user.name=gencatalog-test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
