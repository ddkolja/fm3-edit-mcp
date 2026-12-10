package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/probe"
)

func f64(v float64) *float64 { return &v }
func iptr(v int) *int        { return &v }

func TestParseProbeArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    probeOpts
		wantErr bool
	}{
		{
			name: "knob continuous",
			args: []string{"--block", "Drive", "--knob", "drive", "--channel", "0", "--norm", "0.62"},
			want: probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)},
		},
		{
			name: "param id ordinal with reclaim first",
			args: []string{"--reclaim", "--block", "Delay", "--param-id", "8", "--channel", "B", "--ordinal", "3"},
			want: probeOpts{block: "Delay", knob: "", paramID: 8, channel: 1, ordinal: iptr(3)},
		},
		{
			name: "wait is skipped, not a value",
			args: []string{"--wait", "10", "--block", "Amp", "--knob", "drive", "--channel", "1", "--norm", "0.5", "--reclaim"},
			want: probeOpts{block: "Amp", knob: "drive", paramID: -1, channel: 1, norm: f64(0.5)},
		},
		{name: "no block", args: []string{"--knob", "drive", "--channel", "0", "--norm", "0.5"}, wantErr: true},
		{name: "no knob and no param id", args: []string{"--block", "Drive", "--channel", "0", "--norm", "0.5"}, wantErr: true},
		{name: "knob and param id", args: []string{"--block", "Drive", "--knob", "drive", "--param-id", "3", "--channel", "0", "--norm", "0.5"}, wantErr: true},
		{name: "no value mode", args: []string{"--block", "Drive", "--knob", "drive", "--channel", "0"}, wantErr: true},
		{name: "both value modes", args: []string{"--block", "Drive", "--knob", "drive", "--channel", "0", "--norm", "0.5", "--ordinal", "2"}, wantErr: true},
		{name: "channel out of range", args: []string{"--block", "Drive", "--knob", "drive", "--channel", "7", "--norm", "0.5"}, wantErr: true},
		{name: "norm out of range", args: []string{"--block", "Drive", "--knob", "drive", "--channel", "0", "--norm", "1.5"}, wantErr: true},
		{name: "block without value", args: []string{"--block"}, wantErr: true},
		{name: "unknown flag", args: []string{"--block", "Drive", "--knob", "drive", "--channel", "0", "--norm", "0.5", "--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseProbeArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseProbeArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseProbeArgs(%v): %v", tc.args, err)
			}
			if !sameProbeOpts(got, tc.want) {
				t.Fatalf("parseProbeArgs(%v) = %s, want %s", tc.args, dumpJSON(got), dumpJSON(tc.want))
			}
		})
	}
}

// sameProbeOpts compares option structs with pointer fields by value.
func sameProbeOpts(a, b probeOpts) bool {
	if a.block != b.block || a.knob != b.knob || a.paramID != b.paramID || a.channel != b.channel {
		return false
	}
	eq := func(x, y *float64) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return *x == *y
	}
	eqi := func(x, y *int) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return *x == *y
	}
	return eq(a.norm, b.norm) && eqi(a.ordinal, b.ordinal)
}

func dumpJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestParseFingerprintArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    fingerprintOpts
		wantErr bool
	}{
		{
			name: "file block out",
			args: []string{"/tmp/in.syx", "--block", "Drive", "--out", "/tmp/out.syx"},
			want: fingerprintOpts{file: "/tmp/in.syx", block: "Drive", out: "/tmp/out.syx"},
		},
		{
			name: "knobs list, reclaim skipped",
			args: []string{"--block", "Delay", "--knobs", "time,mix", "--out", "o.syx", "--reclaim", "/tmp/in.syx"},
			want: fingerprintOpts{file: "/tmp/in.syx", block: "Delay", knobs: "time,mix", out: "o.syx"},
		},
		{name: "no file", args: []string{"--block", "Drive", "--out", "o.syx"}, wantErr: true},
		{name: "no block", args: []string{"/tmp/in.syx", "--out", "o.syx"}, wantErr: true},
		{name: "no out", args: []string{"/tmp/in.syx", "--block", "Drive"}, wantErr: true},
		{name: "out without value", args: []string{"/tmp/in.syx", "--block", "Drive", "--out"}, wantErr: true},
		{name: "unknown flag", args: []string{"/tmp/in.syx", "--block", "Drive", "--out", "o.syx", "--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseFingerprintArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseFingerprintArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFingerprintArgs(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseFingerprintArgs(%v) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseProbePlanRejectsBadItems(t *testing.T) {
	bad := []string{
		`[{"block":"Drive","channel":0,"norm":0.5}]`,
		`[{"block":"Drive","knob":"drive","param_id":3,"channel":0,"norm":0.5}]`,
		`[{"block":"Drive","knob":"drive","channel":9,"norm":0.5}]`,
		`[{"block":"Drive","knob":"drive","channel":0}]`,
		`[{"block":"Drive","knob":"drive","channel":0,"norm":0.5,"ordinal":1}]`,
		`{"block":"Drive"}`,
	}
	for _, s := range bad {
		if _, err := parseProbePlan([]byte(s)); err == nil {
			t.Errorf("parseProbePlan(%s): want an error", s)
		}
	}
	items, err := parseProbePlan([]byte(`[{"block":"Drive","knob":"drive","channel":0,"norm":0.62},{"block":"Delay","param_id":8,"channel":1,"ordinal":3}]`))
	if err != nil {
		t.Fatalf("parseProbePlan: %v", err)
	}
	if len(items) != 2 || items[0].Block != "Drive" || items[1].ParamID == nil || *items[1].ParamID != 8 {
		t.Fatalf("unexpected plan: %s", dumpJSON(items))
	}
}

// ---- emulator-backed probe tests -------------------------------------------

// probeSession returns a session whose slot 511 and edit buffer both hold the
// fixture, so confirmSwitch succeeds (the emulator ignores the switch op).
func probeSession(t *testing.T) (*device.Session, *emulator.Link) {
	t.Helper()
	link := emulator.NewLink()
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { _ = s.Close() })

	src := readPresetFile(t, fixturePreset)
	dump, err := patchpkg.RetargetDump(src, probeSlot)
	if err != nil {
		t.Fatalf("retarget dump: %v", err)
	}
	link.SeedSlot(probeSlot, dump)
	pf, err := preset.ParseBytes("fixture", src)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	chunks := make([][]byte, 0, len(pf.Chunks))
	for _, c := range pf.Chunks {
		chunks = append(chunks, c.Payload)
	}
	link.SeedEditBuffer(chunks)
	return s, link
}

// TestRunProbeParamGolden is the P1 contract on the emulator: Drive drive
// channel 0 at 0.62 writes 40631 and Delay time channel 1 at 0.25 writes 16384,
// both PASS, always through slot 511.
func TestRunProbeParamGolden(t *testing.T) {
	cases := []struct {
		name  string
		opts  probeOpts
		want  uint16
		param int
	}{
		{
			name:  "Drive drive channel 0",
			opts:  probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)},
			want:  40631,
			param: 1,
		},
		{
			name:  "Delay time channel 1",
			opts:  probeOpts{block: "Delay", knob: "time", paramID: -1, channel: 1, norm: f64(0.25)},
			want:  16384,
			param: 8,
		},
	}
	cat := defaultCatalog(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, link := probeSession(t)
			res, err := runProbeParam(s, cat, tc.opts, probeRetry{})
			if err != nil {
				t.Fatalf("runProbeParam: %v", err)
			}
			if res.Verdict.Status != "PASS" {
				t.Fatalf("verdict = %s (%s), want PASS", res.Verdict.Status, res.Verdict.Detail)
			}
			if res.Want != tc.want {
				t.Errorf("want = %d, want %d", res.Want, tc.want)
			}
			if res.ParamID != tc.param || res.Channel != tc.opts.channel {
				t.Errorf("param_id/channel = %d/%d, want %d/%d", res.ParamID, res.Channel, tc.param, tc.opts.channel)
			}
			if got := link.LastStoreSlot(); got != probeSlot {
				t.Errorf("STORE slot = %d, want %d", got, probeSlot)
			}
		})
	}
}

// A wrong-word write is data, not a transport failure: FAIL_WRONG_WORD.
func TestRunProbeParamWrongWord(t *testing.T) {
	s, link := probeSession(t)
	link.SetParamWriteOffset(1)
	res, err := runProbeParam(s, defaultCatalog(t), probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}, probeRetry{})
	if err != nil {
		t.Fatalf("runProbeParam: %v", err)
	}
	if res.Verdict.Status != "FAIL_WRONG_WORD" {
		t.Fatalf("verdict = %s (%s), want FAIL_WRONG_WORD", res.Verdict.Status, res.Verdict.Detail)
	}
}

// A block missing from the pre-image is refused before any write. GEQ has no
// instance in the metallica fixture.
func TestRunProbeParamBlockNotFound(t *testing.T) {
	s, link := probeSession(t)
	cat := defaultCatalog(t)
	src := readPresetFile(t, fixturePreset)
	pf, _ := preset.ParseBytes("fixture", src)
	dec := decodePreset(t, pf)
	blk, ok := cat.Block("GEQ")
	if !ok {
		t.Fatal("catalog has no GEQ")
	}
	if n := len(body.FindBlocks(dec.Body, blk.Cols)); n != 0 {
		t.Skipf("GEQ blocks in the fixture: %d", n)
	}
	_, err := runProbeParam(s, cat, probeOpts{block: "GEQ", paramID: 0, channel: 0, norm: f64(0.5)}, probeRetry{})
	if err == nil || !strings.Contains(err.Error(), "BLOCK_NOT_FOUND") {
		t.Fatalf("err = %v, want BLOCK_NOT_FOUND", err)
	}
	if got := link.ParamWrites(); got != 0 {
		t.Fatalf("param writes = %d, want 0: the probe must refuse before writing", got)
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d, want -1: nothing may be committed", got)
	}
}

// Two address FAILs in one block stop that block; later items are not run.
func TestProbePlanStopsBlockAfterTwoAddressFails(t *testing.T) {
	s, link := probeSession(t)
	link.SetParamWriteOffset(1)
	plan := []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Drive", Knob: "tone", Channel: 0, Norm: f64(0.3)},
		{Block: "Drive", Knob: "level", Channel: 0, Norm: f64(0.4)},
	}
	res := runProbePlan(s, defaultCatalog(t), plan)
	if len(res.Results) != 2 {
		t.Fatalf("results = %d, want 2 (block stopped after two FAIL_WRONG_WORD)", len(res.Results))
	}
	if len(res.StoppedBlocks) != 1 || res.StoppedBlocks[0] != "Drive" {
		t.Fatalf("stopped_blocks = %v, want [Drive]", res.StoppedBlocks)
	}
	for _, r := range res.Results {
		if r.Verdict == nil || r.Verdict.Status != "FAIL_WRONG_WORD" {
			t.Fatalf("result = %s, want FAIL_WRONG_WORD", dumpJSON(r))
		}
	}
}

// Three probes that all fail their transport attempts in a row abort the whole
// plan. The run counts probes, not attempts: the abort fires after the third
// probe, so all three appear in the results (each with its error).
func TestProbePlanAbortsAfterThreeTransportErrors(t *testing.T) {
	s, link := probeSession(t)
	link.SetMute(true)
	plan := []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Drive", Knob: "tone", Channel: 0, Norm: f64(0.3)},
		{Block: "Drive", Knob: "level", Channel: 0, Norm: f64(0.4)},
	}
	res := runProbePlan(s, defaultCatalog(t), plan)
	if !res.Aborted {
		t.Fatalf("aborted = false, want true: %s", dumpJSON(res))
	}
	if len(res.Results) != len(plan) {
		t.Fatalf("results = %d, want %d (the third failure is the one that aborts): %s", len(res.Results), len(plan), dumpJSON(res))
	}
	last := res.Results[len(res.Results)-1]
	if last.Verdict != nil || !strings.Contains(last.Error, "SWITCH_UNCONFIRMED") {
		t.Fatalf("last result = %s, want a SWITCH_UNCONFIRMED error", dumpJSON(last))
	}
}

// planAllPass must be false for any non-PASS verdict, an error, or an abort.
func TestPlanAllPass(t *testing.T) {
	pass := probePlanResult{Results: []probePlanEntry{{Verdict: &probe.Verdict{Status: "PASS"}}}}
	if !planAllPass(pass) {
		t.Error("all-PASS plan reported as failed")
	}
	cases := []probePlanResult{
		{Results: []probePlanEntry{{Verdict: &probe.Verdict{Status: "FAIL_WRONG_WORD"}}}},
		{Results: []probePlanEntry{{Error: "DEVICE_INCOMPLETE_DUMP: x", Attempts: 2}}},
		{Results: []probePlanEntry{}, Aborted: true},
	}
	for i, c := range cases {
		if planAllPass(c) {
			t.Errorf("case %d: non-PASS plan reported as passing: %s", i, dumpJSON(c))
		}
	}
}

// ---- fingerprint (offline) -------------------------------------------------

func TestBuildFingerprintDriveHeadline(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	rows, dump, err := buildFingerprint(src, defaultCatalog(t), "Drive", nil)
	if err != nil {
		t.Fatalf("buildFingerprint: %v", err)
	}
	// type is an enum and the default plan skips it: drive/tone/level/mix x2.
	if len(rows) != 8 {
		t.Fatalf("rows = %d, want 8: %s", len(rows), dumpJSON(rows))
	}
	if len(dump) == 0 {
		t.Fatal("no output dump")
	}
}

func TestBuildFingerprintRejectsUnknownBlockAndEnumKnob(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	cat := defaultCatalog(t)
	if _, _, err := buildFingerprint(src, cat, "Nope", nil); err == nil || !strings.Contains(err.Error(), "UNKNOWN_BLOCK") {
		t.Fatalf("unknown block err = %v", err)
	}
	if _, _, err := buildFingerprint(src, cat, "Drive", []string{"type"}); err == nil || !strings.Contains(err.Error(), "ENUM_KNOB") {
		t.Fatalf("enum knob err = %v", err)
	}
}

// A block without headline knobs must say so instead of writing an empty plan.
func TestBuildFingerprintNoHeadlineMessage(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	_, _, err := buildFingerprint(src, defaultCatalog(t), "Cab", nil)
	if err == nil || !strings.Contains(err.Error(), "NO_HEADLINE") {
		t.Fatalf("err = %v, want NO_HEADLINE", err)
	}
	if !strings.Contains(err.Error(), "Cab") {
		t.Errorf("message %q must name the block", err)
	}
}

// The fingerprint writes must not touch words of other blocks.
func TestBuildFingerprintOnlyTouchesBlockWords(t *testing.T) {
	src := readPresetFile(t, fixturePreset)
	cat := defaultCatalog(t)
	pf, err := preset.ParseBytes("fixture", src)
	if err != nil {
		t.Fatal(err)
	}
	before := decodePreset(t, pf)
	_, dump, err := buildFingerprint(src, cat, "Drive", nil)
	if err != nil {
		t.Fatal(err)
	}
	outPF, err := preset.ParseBytes("fp", dump)
	if err != nil {
		t.Fatal(err)
	}
	after := decodePreset(t, outPF)
	blk, _ := cat.Block("Drive")
	bs := body.FindBlocks(before.Body, blk.Cols)
	as := body.FindBlocks(after.Body, blk.Cols)
	if len(bs) != 1 || len(as) != 1 {
		t.Fatalf("drive blocks before/after = %d/%d, want 1/1", len(bs), len(as))
	}
	lo := bs[0].Pos + body.ParamArrayWord*2
	hi := lo + bs[0].Cols*bs[0].Rows*2
	for off := 0; off+1 < len(before.Body); off += 2 {
		if off >= lo && off < hi {
			continue
		}
		b := uint16(before.Body[off]) | uint16(before.Body[off+1])<<8
		a := uint16(after.Body[off]) | uint16(after.Body[off+1])<<8
		if b != a {
			t.Fatalf("word at %d changed outside the Drive arrays (%d -> %d)", off, b, a)
		}
	}
}

// ---- probe-plan defect fixes (task-15) -------------------------------------

// A retry of a probe whose first attempt already stored the value must confirm
// the address: the pre-image reading want is the readback of a landed write,
// not a no-op. The hardware run reported INCONCLUSIVE here (Amp.bass, word 8
// went 26023 -> 29884 on attempt 1 and attempt 2 saw "already = want").
func TestRunProbeParamRetryAfterStoreConfirmsAddress(t *testing.T) {
	s, link := probeSession(t)
	cat := defaultCatalog(t)
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}

	first, err := runProbeParam(s, cat, o, probeRetry{})
	if err != nil {
		t.Fatalf("first attempt: %v", err)
	}
	if first.Verdict.Status != probe.StatusPass {
		t.Fatalf("first attempt = %s, want PASS", first.Verdict.Status)
	}
	if !first.changed || !first.stored {
		t.Fatalf("first attempt changed=%v stored=%v, want both true", first.changed, first.stored)
	}
	writes := link.ParamWrites()

	second, err := runProbeParam(s, cat, o, probeRetry{PriorStored: true})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if second.Verdict.Status != probe.StatusPass {
		t.Fatalf("retry verdict = %s (%s), want PASS: a stored write already proved the address",
			second.Verdict.Status, second.Verdict.Detail)
	}
	if !strings.Contains(second.Verdict.Detail, "previous attempt") {
		t.Errorf("detail %q must say the previous attempt stored the value", second.Verdict.Detail)
	}
	if got := link.ParamWrites(); got != writes {
		t.Errorf("retry wrote again (%d param writes, was %d): the readback alone confirms", got, writes)
	}

	// A fresh attempt on the same state (the slot now already holds want) changes
	// nothing: it must say so, because only a real change may confirm a retry.
	third, err := runProbeParam(s, cat, o, probeRetry{})
	if err != nil {
		t.Fatalf("third attempt: %v", err)
	}
	if third.changed {
		t.Error("a probe over a slot that already holds want reported changed=true: a no-op would confirm the retry")
	}
	if third.Verdict.Status != probe.StatusInconclusive {
		t.Fatalf("third verdict = %s (%s), want INCONCLUSIVE: nothing changed, so the address is unproven",
			third.Verdict.Status, third.Verdict.Detail)
	}
}

// The plan must wait out the device's post-STORE silence before the next
// probe's switch: on hardware the following confirmSwitch got no frames and the
// plan aborted with SWITCH_UNCONFIRMED/DEVICE_NO_DUMP (probes 6-7).
//
// The emulator cannot reproduce the silence itself (its truncated-dump knob only
// covers unseeded slots), so this asserts the seam: the harness runs the
// store-commit wait between probes.
func TestProbePlanWaitsOutStoreSilenceBeforeNextSwitch(t *testing.T) {
	s, link := probeSession(t)
	link.SetStoreDelay(250 * time.Millisecond) // the unit commits late, then stays quiet

	var waited int
	orig := probeStoreSettled
	probeStoreSettled = func(sess *device.Session, want []byte) {
		waited++
		if len(want) == 0 {
			t.Error("store settle wait got an empty expectation")
		}
		orig(sess, want)
	}
	defer func() { probeStoreSettled = orig }()

	plan := []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Delay", Knob: "time", Channel: 1, Norm: f64(0.25)},
	}
	res := runProbePlan(s, defaultCatalog(t), plan)
	if len(res.Results) != 2 {
		t.Fatalf("results = %d, want 2: %s", len(res.Results), dumpJSON(res))
	}
	for _, r := range res.Results {
		if r.Verdict == nil || r.Verdict.Status != probe.StatusPass {
			t.Fatalf("result = %s, want PASS", dumpJSON(r))
		}
	}
	if waited == 0 {
		t.Fatal("no store settle wait between probes: the next switch starts inside the post-STORE silence window")
	}
}

// The abort rule counts transport failures IN A ROW, one per probe (after its
// retry), not one per attempt across the whole plan: two failing probes used to
// reach the 3-error threshold mid-second-probe and kill the plan.
func TestProbePlanTransportFailureRunRules(t *testing.T) {
	cases := []struct {
		name        string
		failing     map[string]bool
		wantAborted bool
	}{
		{name: "two failures then a success does not abort", failing: map[string]bool{"Drive": true, "Delay": true}},
		{name: "three failures in a row abort", failing: map[string]bool{"Drive": true, "Delay": true, "Amp": true}, wantAborted: true},
	}
	plan := []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Delay", Knob: "time", Channel: 1, Norm: f64(0.25)},
		{Block: "Amp", Knob: "drive", Channel: 0, Norm: f64(0.5)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orig := probeRunner
			probeRunner = func(_ *device.Session, _ *catalog.Catalog, o probeOpts, _ probeRetry) (probeResult, error) {
				res := probeResult{Block: o.block, Knob: o.knob, Want: 1}
				if tc.failing[o.block] {
					return res, transientErrorf("DEVICE_INCOMPLETE_DUMP", errors.New("short dump"))
				}
				res.Verdict = probe.Verdict{Status: probe.StatusPass}
				return res, nil
			}
			defer func() { probeRunner = orig }()

			res := runProbePlan(nil, nil, plan)
			if res.Aborted != tc.wantAborted {
				t.Fatalf("aborted = %v, want %v: %s", res.Aborted, tc.wantAborted, dumpJSON(res))
			}
			if len(res.Results) != len(plan) {
				t.Fatalf("results = %d, want %d: %s", len(res.Results), len(plan), dumpJSON(res))
			}
			if !tc.wantAborted {
				last := res.Results[len(res.Results)-1]
				if last.Verdict == nil || last.Verdict.Status != probe.StatusPass {
					t.Fatalf("last result = %s, want PASS (the run was reset by a success)", dumpJSON(last))
				}
			}
		})
	}
}

// The plan must carry "an earlier attempt changed and stored the value" into the
// retry: attempt 1 lands a real change, STOREs, then the post-image read fails
// transiently; attempt 2 must be told so and confirm via the readback.
func TestProbePlanRetryConfirmsWhenFirstAttemptChangedAndStored(t *testing.T) {
	origRunner, origSettle := probeRunner, probeStoreSettled
	var retries []probeRetry
	probeRunner = func(_ *device.Session, _ *catalog.Catalog, o probeOpts, retry probeRetry) (probeResult, error) {
		retries = append(retries, retry)
		res := probeResult{Block: o.block, Knob: o.knob, ParamID: 1, Channel: o.channel, Want: 13107}
		if len(retries) == 1 {
			// The write landed and STOREd (the word moved 26023 -> 13107), then the
			// post-image dump came back short.
			res.stored, res.storedRaw, res.changed = true, []byte("stored"), true
			return res, transientErrorf("DEVICE_INCOMPLETE_DUMP", errors.New("post-image dump came back short"))
		}
		res.Verdict = probe.Verdict{Status: probe.StatusPass, Want: 13107}
		return res, nil
	}
	probeStoreSettled = func(*device.Session, []byte) {}
	defer func() { probeRunner, probeStoreSettled = origRunner, origSettle }()

	res := runProbePlan(nil, nil, []probePlanItem{{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)}})
	if len(retries) != 2 {
		t.Fatalf("attempts = %d, want 2", len(retries))
	}
	if retries[1].PriorStored != true {
		t.Fatal("the retry was not told that attempt 1 changed and stored the value: it would re-prove nothing")
	}
	if len(res.Results) != 1 || res.Results[0].Verdict == nil || res.Results[0].Verdict.Status != probe.StatusPass {
		t.Fatalf("result = %s, want PASS", dumpJSON(res))
	}
}

// ...but a first attempt that changed NOTHING (the slot already held want) is no
// evidence: it must not confirm the retry, which then writes and reports what it
// actually saw (INCONCLUSIVE here) instead of a false PASS.
func TestProbePlanRetryAfterNoOpAttemptDoesNotConfirm(t *testing.T) {
	origRunner, origSettle := probeRunner, probeStoreSettled
	var retries []probeRetry
	probeRunner = func(_ *device.Session, _ *catalog.Catalog, o probeOpts, retry probeRetry) (probeResult, error) {
		retries = append(retries, retry)
		res := probeResult{Block: o.block, Knob: o.knob, ParamID: 1, Channel: o.channel, Want: 13107, changed: false}
		if len(retries) == 1 {
			// The slot already read want: the write stored a value it already had.
			res.stored, res.storedRaw = true, []byte("stored")
			return res, transientErrorf("DEVICE_INCOMPLETE_DUMP", errors.New("post-image dump came back short"))
		}
		res.Verdict = probe.Verdict{Status: probe.StatusInconclusive, Want: 13107}
		return res, nil
	}
	probeStoreSettled = func(*device.Session, []byte) {}
	defer func() { probeRunner, probeStoreSettled = origRunner, origSettle }()

	res := runProbePlan(nil, nil, []probePlanItem{{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)}})
	if len(retries) != 2 {
		t.Fatalf("attempts = %d, want 2", len(retries))
	}
	if retries[1].PriorStored {
		t.Fatal("a no-op attempt confirmed the retry: the address was never shown to change")
	}
	if got := res.Results[0].Verdict; got == nil || got.Status != probe.StatusInconclusive {
		t.Fatalf("verdict = %s, want INCONCLUSIVE", dumpJSON(res))
	}
}

// An AppleScript quit that fails with -128 ("user canceled") is a modal dialog
// in FM3-Edit, not a transient error: it must surface once as an actionable
// error and never send the caller into a relaunch loop.
func TestQuitEditorErrorClassifiesCanceledDialog(t *testing.T) {
	canceled := []string{
		"execution error: Отменено пользователем. (-128)",
		"execution error: User canceled. (-128)",
		"0:12: execution error: The operation couldn't be completed. (-128)",
	}
	for _, out := range canceled {
		err := quitEditorError(out, errors.New("exit status 1"))
		if !errors.Is(err, errEditorDialog) {
			t.Fatalf("quitEditorError(%q) = %v, want an editor-dialog error", out, err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "FM3") || !strings.Contains(msg, "manually") {
			t.Errorf("message %q must tell the user to close FM3-Edit manually", msg)
		}
		if !strings.Contains(msg, "-128") {
			t.Errorf("message %q must name the AppleScript -128 cause", msg)
		}
	}

	plain := quitEditorError("execution error: something else went wrong (1)", errors.New("exit status 1"))
	if errors.Is(plain, errEditorDialog) {
		t.Fatalf("an unrelated quit failure was classified as a dialog: %v", plain)
	}
	if !strings.Contains(plain.Error(), "FM3") {
		t.Errorf("message %q must name the editor", plain.Error())
	}
}

var _ = catalog.FullScale
