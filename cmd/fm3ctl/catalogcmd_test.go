package main

import (
	"os"
	"strings"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
)

// Regression class from commit dab8ae0: "--reclaim"/"--wait N" must never be
// taken for a positional argument, and unknown flags are errors.
func TestParseParamsArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    paramsOpts
		wantErr bool
	}{
		{name: "empty", args: nil, want: paramsOpts{}},
		{name: "block", args: []string{"Drive"}, want: paramsOpts{block: "Drive"}},
		{name: "block then usable", args: []string{"Drive", "--usable"}, want: paramsOpts{block: "Drive", usable: true}},
		{name: "usable then block", args: []string{"--usable", "Drive"}, want: paramsOpts{block: "Drive", usable: true}},
		{name: "reclaim is not a block", args: []string{"--reclaim"}, want: paramsOpts{}},
		{name: "wait is not a block", args: []string{"--wait", "5"}, want: paramsOpts{}},
		{name: "block, reclaim, wait, usable", args: []string{"Delay", "--reclaim", "--wait", "3", "--usable"}, want: paramsOpts{block: "Delay", usable: true}},
		{name: "two positionals", args: []string{"Drive", "Delay"}, wantErr: true},
		{name: "wait without value", args: []string{"Drive", "--wait"}, wantErr: true},
		{name: "unknown flag", args: []string{"Drive", "--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseParamsArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseParamsArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseParamsArgs(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseParamsArgs(%v) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseParamsReadArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    paramsReadOpts
		wantErr bool
	}{
		{name: "file and block", args: []string{"/tmp/p.syx", "--block", "Drive"}, want: paramsReadOpts{file: "/tmp/p.syx", block: "Drive"}},
		{name: "block before file", args: []string{"--block", "Delay", "/tmp/p.syx"}, want: paramsReadOpts{file: "/tmp/p.syx", block: "Delay"}},
		{
			name: "reclaim and wait never become the file",
			args: []string{"--reclaim", "--wait", "4", "/tmp/p.syx", "--block", "Amp"},
			want: paramsReadOpts{file: "/tmp/p.syx", block: "Amp"},
		},
		{name: "no file", args: []string{"--block", "Drive"}, wantErr: true},
		{name: "no block", args: []string{"/tmp/p.syx"}, wantErr: true},
		{name: "block without value", args: []string{"/tmp/p.syx", "--block"}, wantErr: true},
		{name: "unknown flag", args: []string{"/tmp/p.syx", "--block", "Drive", "--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseParamsReadArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseParamsReadArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseParamsReadArgs(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseParamsReadArgs(%v) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseCommandsArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    commandsOpts
		wantErr bool
	}{
		{name: "empty lists both surfaces", args: nil, want: commandsOpts{}},
		{name: "cli", args: []string{"--surface", "cli"}, want: commandsOpts{surface: "cli"}},
		{name: "mcp", args: []string{"--surface", "mcp"}, want: commandsOpts{surface: "mcp"}},
		{name: "reclaim ignored", args: []string{"--reclaim", "--surface", "cli"}, want: commandsOpts{surface: "cli"}},
		{name: "bad surface", args: []string{"--surface", "http"}, wantErr: true},
		{name: "surface without value", args: []string{"--surface"}, wantErr: true},
		{name: "unknown flag", args: []string{"--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommandsArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseCommandsArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseCommandsArgs(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseCommandsArgs(%v) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

// DisplayUnit hides the reference's placeholders so the CLI never prints
// "2.50 numeric".
func TestCatalogDisplayUnit(t *testing.T) {
	cases := map[string]string{
		"":           "",
		"numeric":    "",
		"unverified": "",
		"knob_0_10":  "",
		"ms":         "ms",
		"Hz":         "Hz",
	}
	for in, want := range cases {
		if got := catalog.DisplayUnit(in); got != want {
			t.Errorf("DisplayUnit(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestParamsReadOnFingerprintOutput is the contract check for `params read`:
// the Drive tone rows of a fingerprint image read 16384 (channel A) and 32767
// (channel B), with display rendered in the catalog's units.
func TestParamsReadOnFingerprintOutput(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	cat := defaultCatalog(t)
	rows, dump, err := buildFingerprint(src, cat, "Drive", nil)
	if err != nil {
		t.Fatalf("buildFingerprint: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("buildFingerprint produced no rows")
	}
	pf, err := preset.ParseBytes("fp", dump)
	if err != nil {
		t.Fatalf("parse fingerprint dump: %v", err)
	}
	dec := decodePreset(t, pf)
	read, err := paramsReadRows(dec.Body, cat, "Drive")
	if err != nil {
		t.Fatalf("paramsReadRows: %v", err)
	}
	var tone *paramReadRow
	for i := range read {
		if read[i].Knob == "tone" {
			tone = &read[i]
		}
	}
	if tone == nil {
		t.Fatalf("no tone row in %+v", read)
	}
	if got := tone.Channels["A"].Raw; got != 16384 {
		t.Errorf("tone channel A raw = %d, want 16384", got)
	}
	if got := tone.Channels["B"].Raw; got != 32767 {
		t.Errorf("tone channel B raw = %d, want 32767", got)
	}
	if got := tone.Channels["A"].Display; got != "2.50" {
		t.Errorf("tone channel A display = %q, want 2.50", got)
	}
}

// The placeholder unit must not leak into a display string.
func TestParamsReadDropsPlaceholderUnit(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	cat := defaultCatalog(t)
	pf, err := preset.ParseBytes("src", src)
	if err != nil {
		t.Fatal(err)
	}
	dec := decodePreset(t, pf)
	rows, err := paramsReadRows(dec.Body, cat, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		for ch, v := range r.Channels {
			if strings.HasSuffix(v.Display, " numeric") || strings.HasSuffix(v.Display, " unverified") {
				t.Errorf("%s channel %s display = %q leaks a placeholder unit", r.Knob, ch, v.Display)
			}
		}
	}
}

// The CLI dry-run listing uses the same params[Block.knob] vocabulary as the
// MCP diff (amendment A2), not the legacy index form.
func TestDiffRecipeFieldsKnobVocabulary(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	pf, err := preset.ParseBytes("fixture", src)
	if err != nil {
		t.Fatal(err)
	}
	dec := decodePreset(t, pf)
	rec := recipe.Recipe{Params: []recipe.ParamSpec{{Block: "Drive", Knob: "drive", Channel: 0, Value: 3.0}}}
	raw, err := recipe.Apply(dec.RawPatch, rec)
	if err != nil {
		t.Fatalf("recipe.Apply: %v", err)
	}
	after, err := patchpkg.DecodeRawPatch(chunksOfRaw(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	fields := diffRecipeFields(dec.Body, after.Body, rec, "", "")
	want := "params[Drive.drive]"
	for _, f := range fields {
		if f == want {
			return
		}
	}
	t.Fatalf("changed fields = %v, want %s", fields, want)
}

// chunksOfRaw frames a raw patch as a preset and returns its chunk payloads.
func chunksOfRaw(t *testing.T, raw []byte) [][]byte {
	t.Helper()
	dump, err := patchpkg.BuildDump(raw, 511)
	if err != nil {
		t.Fatalf("frame raw patch: %v", err)
	}
	pf, err := preset.ParseBytes("raw", dump)
	if err != nil {
		t.Fatalf("parse framed raw patch: %v", err)
	}
	out := make([][]byte, 0, len(pf.Chunks))
	for _, c := range pf.Chunks {
		out = append(out, c.Payload)
	}
	return out
}

// readPresetFile reads one fixture from the shared testdata directory.
func readPresetFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// fixturePreset is a real FM3 dump shared with the MCP tests.
const fixturePreset = "../../internal/mcpserver/testdata/slot200-metallica-mop.syx"

// decodePreset decodes a parsed preset into its raw patch and body.
func decodePreset(t *testing.T, pf *preset.File) *patchpkg.Decoded {
	t.Helper()
	chs := make([][]byte, 0, len(pf.Chunks))
	for _, c := range pf.Chunks {
		chs = append(chs, c.Payload)
	}
	dec, err := patchpkg.DecodeRawPatch(chs)
	if err != nil {
		t.Fatalf("decode raw patch: %v", err)
	}
	return dec
}

// defaultCatalog loads the embedded catalog once for a test.
func defaultCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Default()
	if err != nil {
		t.Fatalf("catalog.Default: %v", err)
	}
	return c
}
