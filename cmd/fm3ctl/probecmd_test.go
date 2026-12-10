package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/probe"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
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
	s, link, _ := countedProbeSession(t)
	return s, link
}

// bufReadCounter wraps the emulator link and counts the host's edit-buffer
// dump requests (fn=0x03 addressed to 0x3FFF): the traffic that wedges the unit.
type bufReadCounter struct {
	*emulator.Link
	mu sync.Mutex
	n  int
}

func (c *bufReadCounter) Write(p []byte) (int, error) {
	if frames, _ := sysex.SplitStream(p); len(frames) > 0 {
		for _, raw := range frames {
			f, err := sysex.Parse(raw)
			if err != nil || f.Fn != 0x03 || len(f.Payload) < 2 {
				continue
			}
			if int(sysex.Decode14(f.Payload[1], f.Payload[0])) == patchpkg.EditBufferSlot {
				c.mu.Lock()
				c.n++
				c.mu.Unlock()
			}
		}
	}
	return c.Link.Write(p)
}

func (c *bufReadCounter) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// countedProbeSession is probeSession plus the edit-buffer read counter. The
// settle between write and post-read is zeroed so the suite stays fast; the
// settle itself is proven by TestProbeParamSettlesBeforePostRead.
func countedProbeSession(t *testing.T) (*device.Session, *emulator.Link, *bufReadCounter) {
	t.Helper()
	origSettle := probeSettle
	probeSettle = 0
	t.Cleanup(func() { probeSettle = origSettle })

	link := emulator.NewLink()
	counter := &bufReadCounter{Link: link}
	s := device.NewSession(counter, slog.New(slog.NewTextHandler(io.Discard, nil)))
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
	return s, link, counter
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
			res, err := runProbeParam(s, cat, tc.opts, nil)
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
			if got := link.LastStoreSlot(); got != -1 {
				t.Errorf("STORE slot = %d, want -1: probes never write flash", got)
			}
		})
	}
}

// wordAt reads the little-endian u16 of a decoded body at an in-range offset.
func wordAt(d []byte, off int) uint16 {
	return uint16(d[off]) | uint16(d[off+1])<<8
}

// bufferWord reads one decoded word of the emulator's EDIT BUFFER at the
// address the catalog gives for (block, channel, param).
func bufferWord(t *testing.T, s *device.Session, cat *catalog.Catalog, block string, channel, param int) uint16 {
	t.Helper()
	buf, err := readEditBufferProbe(s, bufProbeTimeout, 3)
	if err != nil {
		t.Fatalf("read edit buffer: %v", err)
	}
	blk, _ := cat.Block(block)
	blocks := body.FindBlocks(buf.body, blk.Cols)
	if len(blocks) != 1 {
		t.Fatalf("%s blocks in the buffer = %d, want 1", block, len(blocks))
	}
	off, err := body.ParamOffset(blocks[0], channel, param)
	if err != nil {
		t.Fatalf("ParamOffset: %v", err)
	}
	return wordAt(buf.body, off)
}

// ---- A6 traffic diet: one buffer dump per probe, chained pre-images ----------

// samplePlan is six probes over six distinct words, so a fresh session after a
// power-cycle sees exactly what a continuing one would.
func samplePlan() []probePlanItem {
	return []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Delay", Knob: "time", Channel: 1, Norm: f64(0.25)},
		{Block: "Drive", Knob: "tone", Channel: 0, Norm: f64(0.3)},
		{Block: "Drive", Knob: "level", Channel: 0, Norm: f64(0.4)},
		{Block: "Drive", Knob: "mix", Channel: 0, Norm: f64(0.55)},
		{Block: "Drive", Knob: "drive", Channel: 1, Norm: f64(0.7)},
	}
}

// AMENDMENT A6: sustained sysex volume wedges the unit, so a probe costs ONE
// edit-buffer dump (the post-read). The pre-image of every probe but the first
// is the previous probe's post body, copied in software; the first one comes
// from the session's single initial dump. Reads in a session = the confirm
// poll (1 on the emulator) + 1 initial pre-dump + 1 per probe.
func TestProbePlanOneBufferDumpPerProbe(t *testing.T) {
	plan := samplePlan()
	s, link, counter := countedProbeSession(t)
	res := runProbePlan(s, defaultCatalog(t), plan)
	if res.Aborted || len(res.Results) != len(plan) {
		t.Fatalf("plan = %s, want %d results and no abort", dumpJSON(res), len(plan))
	}
	for _, r := range res.Results {
		if r.Verdict == nil || r.Verdict.Status != probe.StatusPass {
			t.Fatalf("result = %s, want PASS", dumpJSON(r))
		}
	}
	if got, want := counter.reads(), len(plan)+2; got != want {
		t.Fatalf("edit-buffer dumps = %d, want %d (confirm 1 + initial pre-dump 1 + %d probes x 1)", got, want, len(plan))
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d, want -1: probing must not write flash", got)
	}
}

// The single-probe entry point is a one-probe session: confirm, one pre-dump,
// one post-dump.
func TestRunProbeParamSingleCostsConfirmPlusTwoDumps(t *testing.T) {
	s, _, counter := countedProbeSession(t)
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}
	if _, err := runProbeParam(s, defaultCatalog(t), o, nil); err != nil {
		t.Fatalf("runProbeParam: %v", err)
	}
	if got := counter.reads(); got != 3 {
		t.Fatalf("edit-buffer dumps = %d, want 3 (confirm + pre + post)", got)
	}
}

func TestProbeSettleDefaultIs800ms(t *testing.T) {
	if probeSettleDefault != 800*time.Millisecond {
		t.Fatalf("probeSettleDefault = %v, want 800ms", probeSettleDefault)
	}
}

// The settle sits between the write and the post-read: the unit needs the quiet
// time, and polling it for the result instead is what wedged it.
func TestProbeParamSettlesBeforePostRead(t *testing.T) {
	s, _, _ := countedProbeSession(t)
	probeSettle = 150 * time.Millisecond
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}
	res, err := runProbeParam(s, defaultCatalog(t), o, nil)
	if err != nil {
		t.Fatalf("runProbeParam: %v", err)
	}
	if got := res.TimingsMS["settle"]; got < 150 {
		t.Fatalf("settle phase = %d ms, want >= 150 (timings %v)", got, res.TimingsMS)
	}
}

// ---- A6 chunked sessions: --start N -------------------------------------------

// verdictsOf strips timings and attempts: what a chunk must reproduce.
func verdictsOf(res probePlanResult) []string {
	out := make([]string, 0, len(res.Results))
	for _, r := range res.Results {
		out = append(out, dumpJSON(struct {
			Index   int
			Block   string
			Knob    string
			ParamID int
			Channel int
			Verdict *probe.Verdict
			Error   string
		}{r.Index, r.Block, r.Knob, r.ParamID, r.Channel, r.Verdict, r.Error}))
	}
	return out
}

// A power-cycle between chunks reloads the donor from slot 511, which a fresh
// emulator session models. Three chunks must produce the verdicts of one run,
// each indexed by its position in the WHOLE plan.
func TestProbePlanChunkedEqualsSingleRun(t *testing.T) {
	plan := samplePlan()
	cat := defaultCatalog(t)

	s, _, _ := countedProbeSession(t)
	single := runProbePlanFrom(s, cat, plan, 0)
	if single.Aborted || len(single.Results) != len(plan) {
		t.Fatalf("single run = %s", dumpJSON(single))
	}
	want := verdictsOf(single)

	var got []string
	for _, c := range []struct{ start, end int }{{0, 2}, {2, 4}, {4, 6}} {
		cs, _, _ := countedProbeSession(t) // fresh session = power-cycled unit
		res := runProbePlanFrom(cs, cat, plan[:c.end], c.start)
		if res.Start != c.start {
			t.Errorf("chunk start field = %d, want %d", res.Start, c.start)
		}
		got = append(got, verdictsOf(res)...)
	}
	if len(got) != len(want) {
		t.Fatalf("chunked verdicts = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("probe %d: chunked %s\n   != single %s", i, got[i], want[i])
		}
	}
}

// Starting mid-plan is a new session: the switch is confirmed and ONE initial
// pre-dump is taken before the first remaining probe. Nothing before --start
// is written.
func TestProbePlanStartResumesWithConfirmAndPreDump(t *testing.T) {
	plan := samplePlan()
	s, link, counter := countedProbeSession(t)
	res := runProbePlanFrom(s, defaultCatalog(t), plan, 4)
	if res.Aborted || len(res.Results) != 2 {
		t.Fatalf("plan = %s, want 2 results", dumpJSON(res))
	}
	if res.Results[0].Index != 4 || res.Results[1].Index != 5 {
		t.Fatalf("indexes = %d,%d, want 4,5", res.Results[0].Index, res.Results[1].Index)
	}
	if got := link.ParamWrites(); got != 2 {
		t.Fatalf("param writes = %d, want 2: entries before --start must be skipped", got)
	}
	if got, want := counter.reads(), 2+2; got != want {
		t.Fatalf("edit-buffer dumps = %d, want %d (confirm 1 + initial pre-dump 1 + 2 probes)", got, want)
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d, want -1", got)
	}
}

func TestSplitProbeFlags(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantPlan string
		wantRest []string
		wantErr  bool
	}{
		{name: "plan only", args: []string{"--plan", "p.json"}, wantPlan: "p.json"},
		{name: "plan start reclaim", args: []string{"--plan", "p.json", "--start", "5", "--reclaim"}, wantPlan: "p.json", wantRest: []string{"--reclaim"}},
		{name: "start before plan", args: []string{"--start", "0", "--plan", "p.json"}, wantPlan: "p.json"},
		{name: "plan without file", args: []string{"--plan"}, wantErr: true},
		{name: "start without value", args: []string{"--plan", "p.json", "--start"}, wantErr: true},
		{name: "start not a number", args: []string{"--plan", "p.json", "--start", "x"}, wantErr: true},
		{name: "start negative", args: []string{"--plan", "p.json", "--start", "-1"}, wantErr: true},
		{name: "start without plan", args: []string{"--start", "3", "--block", "Drive"}, wantErr: true},
		{name: "single mode untouched", args: []string{"--block", "Drive", "--knob", "drive"}, wantRest: []string{"--block", "Drive", "--knob", "drive"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := splitProbeFlags(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("splitProbeFlags(%v) = %+v, want an error", tc.args, f)
				}
				return
			}
			if err != nil {
				t.Fatalf("splitProbeFlags(%v): %v", tc.args, err)
			}
			if f.plan != tc.wantPlan || strings.Join(f.rest, " ") != strings.Join(tc.wantRest, " ") {
				t.Fatalf("splitProbeFlags(%v) = %+v, want plan %q rest %v", tc.args, f, tc.wantPlan, tc.wantRest)
			}
		})
	}
	f, _ := splitProbeFlags([]string{"--plan", "p.json", "--start", "7"})
	if f.start != 7 {
		t.Errorf("start = %d, want 7", f.start)
	}
}

func TestValidateProbeStart(t *testing.T) {
	for _, tc := range []struct {
		start, n int
		ok       bool
	}{{0, 13, true}, {12, 13, true}, {13, 13, false}, {20, 13, false}, {-1, 13, false}} {
		err := validateProbeStart(tc.start, tc.n)
		if (err == nil) != tc.ok {
			t.Errorf("validateProbeStart(%d, %d) = %v, ok want %v", tc.start, tc.n, err, tc.ok)
		}
	}
}

// A write that was sent but whose post-read failed leaves the buffer state
// unknown: the chained pre-image must be dropped, so the next probe re-reads
// instead of judging against a stale body.
func TestRunProbeParamFailedPostReadDropsChain(t *testing.T) {
	s, link, _ := countedProbeSession(t)
	pre, err := readEditBufferProbe(s, bufProbeTimeout, 3)
	if err != nil {
		t.Fatalf("read edit buffer: %v", err)
	}
	base := &probeBaseline{confirmed: true, prev: pre.body}
	link.SetMute(true)
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}
	_, err = runProbeParam(s, defaultCatalog(t), o, base)
	if err == nil || !isTransient(err) {
		t.Fatalf("err = %v, want a transient transport error", err)
	}
	if base.prev != nil {
		t.Fatal("chained pre-image survived a failed post-read; the next probe would judge against a stale body")
	}
}

// ---- A5 ---------------------------------------------------------------------

// AMENDMENT A5: a probe never writes flash. The sub 0x52/0x09 write lands in the
// edit buffer, the verdict is read from the buffer, and no STORE is ever sent.
func TestRunProbeParamNeverStores(t *testing.T) {
	s, link := probeSession(t)
	cat := defaultCatalog(t)
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}

	res, err := runProbeParam(s, cat, o, nil)
	if err != nil {
		t.Fatalf("runProbeParam: %v", err)
	}
	if res.Verdict.Status != probe.StatusPass {
		t.Fatalf("verdict = %s (%s), want PASS", res.Verdict.Status, res.Verdict.Detail)
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d, want -1: a probe must not write flash", got)
	}
	if got := link.ParamWrites(); got != 1 {
		t.Fatalf("param writes = %d, want 1", got)
	}
	if got := bufferWord(t, s, cat, "Drive", 0, res.ParamID); got != res.Want {
		t.Fatalf("edit buffer word = %d, want %d: the verdict must describe the buffer", got, res.Want)
	}
	for _, key := range []string{"store", "post_dump"} {
		if _, ok := res.TimingsMS[key]; ok {
			t.Errorf("timings carry the removed %q phase", key)
		}
	}
}

// Without STORE the buffer no longer equals slot 511 after the first probe, so a
// plan must not demand that equality again: every probe of one session lands.
func TestProbePlanRunsManyProbesWithoutStore(t *testing.T) {
	s, link := probeSession(t)
	plan := []probePlanItem{
		{Block: "Drive", Knob: "drive", Channel: 0, Norm: f64(0.62)},
		{Block: "Delay", Knob: "time", Channel: 1, Norm: f64(0.25)},
		{Block: "Drive", Knob: "tone", Channel: 0, Norm: f64(0.3)},
		{Block: "Drive", Knob: "level", Channel: 0, Norm: f64(0.4)},
	}
	res := runProbePlan(s, defaultCatalog(t), plan)
	if res.Aborted || len(res.Results) != len(plan) {
		t.Fatalf("plan = %s, want %d results and no abort", dumpJSON(res), len(plan))
	}
	for _, r := range res.Results {
		if r.Verdict == nil || r.Verdict.Status != probe.StatusPass {
			t.Fatalf("result = %s, want PASS", dumpJSON(r))
		}
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d after the plan, want -1: probing must not write flash", got)
	}
	if got := link.ParamWrites(); got != len(plan) {
		t.Fatalf("param writes = %d, want %d", got, len(plan))
	}
}

// The HW runs recorded FAIL_NO_CHANGE from stored reads that could have raced
// the wedge. The same verdict must come from the buffer when the write truly
// lands nowhere (the emulator drops a write whose address is outside the body).
func TestRunProbeParamNoChangeFromBuffer(t *testing.T) {
	s, link := probeSession(t)
	link.SetParamWriteOffset(1 << 20)
	res, err := runProbeParam(s, defaultCatalog(t), probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}, nil)
	if err != nil {
		t.Fatalf("runProbeParam: %v", err)
	}
	if res.Verdict.Status != probe.StatusFailNoChange {
		t.Fatalf("verdict = %s (%s), want FAIL_NO_CHANGE", res.Verdict.Status, res.Verdict.Detail)
	}
	if got := link.LastStoreSlot(); got != -1 {
		t.Fatalf("STORE slot = %d, want -1", got)
	}
}

// A second probe over a word the buffer already holds cannot prove the address:
// INCONCLUSIVE, judged from the buffer pre-image.
func TestRunProbeParamAlreadyWantIsInconclusive(t *testing.T) {
	s, _ := probeSession(t)
	cat := defaultCatalog(t)
	o := probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}
	base := &probeBaseline{} // one session: only the first probe confirms buffer == slot
	if res, err := runProbeParam(s, cat, o, base); err != nil || res.Verdict.Status != probe.StatusPass {
		t.Fatalf("first probe = %v / %s, want PASS", err, dumpJSON(res.Verdict))
	}
	res, err := runProbeParam(s, cat, o, base)
	if err != nil {
		t.Fatalf("second probe: %v", err)
	}
	if res.Verdict.Status != probe.StatusInconclusive {
		t.Fatalf("verdict = %s (%s), want INCONCLUSIVE", res.Verdict.Status, res.Verdict.Detail)
	}
}

// A wrong-word write is data, not a transport failure: FAIL_WRONG_WORD.
func TestRunProbeParamWrongWord(t *testing.T) {
	s, link := probeSession(t)
	link.SetParamWriteOffset(1)
	res, err := runProbeParam(s, defaultCatalog(t), probeOpts{block: "Drive", knob: "drive", paramID: -1, channel: 0, norm: f64(0.62)}, nil)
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
	_, err := runProbeParam(s, cat, probeOpts{block: "GEQ", paramID: 0, channel: 0, norm: f64(0.5)}, nil)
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

// ---- probe-plan defect fixes (task-15, store-retry parts superseded by A5) --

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
			probeRunner = func(_ *device.Session, _ *catalog.Catalog, o probeOpts, _ *probeBaseline) (probeResult, error) {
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
