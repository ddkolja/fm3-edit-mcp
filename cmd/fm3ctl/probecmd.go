package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	bodypkg "github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/probe"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

// probeSlot is the only slot a probe ever addresses. It is a constant on
// purpose: a scratch slot, never a musical preset, and no flag can move it.
const probeSlot = 511

// probeFullScale is the full-scale mapping the device uses for 0..1 knobs.
const probeFullScale = catalog.FullScale

// probeOpts is one address probe request.
type probeOpts struct {
	block   string
	knob    string
	paramID int // -1 when the knob names the row
	channel int
	norm    *float64 // continuous write value 0..1
	ordinal *int     // discrete write value
}

// probeResult is the JSON shape of one probe.
type probeResult struct {
	Verdict   probe.Verdict    `json:"verdict"`
	Block     string           `json:"block"`
	Knob      string           `json:"knob"`
	ParamID   int              `json:"param_id"`
	Channel   int              `json:"channel"`
	Want      uint16           `json:"want"`
	TimingsMS map[string]int64 `json:"timings_ms"`
}

// probeBaseline records that this session already confirmed the edit buffer
// holds slot 511. A probe never STOREs, so after the first write the buffer
// legitimately differs from the slot; only the FIRST probe of a session may
// demand that equality. A nil baseline always confirms (single-probe mode).
type probeBaseline struct{ confirmed bool }

// transientProbeError marks the failures the plan may retry: transport-level
// errors where the device, not the address, went wrong. A FAIL verdict is data
// and is never retried.
type transientProbeError struct{ err error }

func (e *transientProbeError) Error() string { return e.err.Error() }
func (e *transientProbeError) Unwrap() error { return e.err }

func transientErrorf(code string, err error) error {
	return &transientProbeError{err: fmt.Errorf("%s: %w", code, err)}
}

func isTransient(err error) bool {
	var te *transientProbeError
	return errors.As(err, &te)
}

// parseProbeArgs parses the single-probe flags. "--reclaim" and "--wait N" are
// global options: they are accepted and skipped so they never become values.
func parseProbeArgs(args []string) (probeOpts, error) {
	o := probeOpts{paramID: -1}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch a {
		case "--block":
			o.block, err = value()
		case "--knob":
			o.knob, err = value()
		case "--param-id":
			var v string
			if v, err = value(); err == nil {
				var n int
				if n, err = strconv.Atoi(v); err != nil {
					err = fmt.Errorf("--param-id %q: not a number", v)
				}
				o.paramID = n
			}
		case "--channel":
			var v string
			if v, err = value(); err == nil {
				if o.channel, err = parseChannel(v); err != nil {
					err = fmt.Errorf("--channel %q: want 0..3 or A..D", v)
				}
			}
		case "--norm":
			var v string
			if v, err = value(); err == nil {
				var f float64
				if f, err = strconv.ParseFloat(v, 64); err != nil {
					err = fmt.Errorf("--norm %q: not a number", v)
				}
				o.norm = &f
			}
		case "--ordinal":
			var v string
			if v, err = value(); err == nil {
				var n int
				if n, err = strconv.Atoi(v); err != nil {
					err = fmt.Errorf("--ordinal %q: not a number", v)
				}
				o.ordinal = &n
			}
		case "--reclaim":
			// global, handled by reclaimRequested()
		case "--wait":
			if i+1 >= len(args) {
				err = errors.New("--wait needs a value")
			} else {
				i++
			}
		default:
			err = fmt.Errorf("unknown argument %q", a)
		}
		if err != nil {
			return o, err
		}
	}
	switch {
	case o.block == "":
		return o, errors.New("--block is required")
	case o.knob == "" && o.paramID < 0:
		return o, errors.New("one of --knob K or --param-id N is required")
	case o.knob != "" && o.paramID >= 0:
		return o, errors.New("--knob and --param-id are mutually exclusive")
	case o.norm == nil && o.ordinal == nil:
		return o, errors.New("one of --norm F or --ordinal N is required")
	case o.norm != nil && o.ordinal != nil:
		return o, errors.New("--norm and --ordinal are mutually exclusive")
	case o.norm != nil && (*o.norm < 0 || *o.norm > 1):
		return o, fmt.Errorf("--norm %v out of the device scale 0..1", *o.norm)
	case o.ordinal != nil && *o.ordinal < 0:
		return o, fmt.Errorf("--ordinal %d must be >= 0", *o.ordinal)
	}
	return o, nil
}

// parseChannel accepts 0..3 and the channel letters A..D.
func parseChannel(s string) (int, error) {
	if len(s) == 1 {
		if c := strings.ToUpper(s); c >= "A" && c <= "D" {
			return int(c[0] - 'A'), nil
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 3 {
		return 0, errors.New("channel out of range")
	}
	return n, nil
}

// resolveProbeParam finds the catalog row a probe addresses.
func resolveProbeParam(cat *catalog.Catalog, o probeOpts) (catalog.Param, error) {
	if _, ok := cat.Block(o.block); !ok {
		_, err := cat.Lookup(o.block, "")
		return catalog.Param{}, err
	}
	if o.knob != "" {
		return cat.Lookup(o.block, o.knob)
	}
	for _, p := range cat.ParamsOf(o.block) {
		if p.ParamID == o.paramID {
			return p, nil
		}
	}
	return catalog.Param{}, fmt.Errorf("UNKNOWN_PARAM_ID: block %s has no param_id %d", o.block, o.paramID)
}

// probeWant maps the requested value onto the 16-bit word the device stores:
// a continuous write is floor(F*65534+0.5), a discrete one is the ordinal.
func probeWant(o probeOpts) (want, tol uint16) {
	if o.ordinal != nil {
		return uint16(*o.ordinal), 0
	}
	return uint16(math.Floor(*o.norm*float64(probeFullScale) + 0.5)), 1
}

// Reads of the edit buffer around one probe write. The write lands in the
// buffer at once but the unit answers asynchronously, so the post-image is read
// until it has changed and then agrees with itself; a write that changes nothing
// is only declared so after probeSettleReads reads.
const (
	probePreReads    = 3
	probeSettleReads = 4
)

// readSettledBuffer reads the edit buffer until it differs from preHash and two
// consecutive reads agree. When it never differs it returns the last read after
// attempts reads (the "nothing changed" evidence); when every read fails it
// returns the last error.
func readSettledBuffer(s *device.Session, preHash string, attempts int) (editBufferProbe, error) {
	var (
		prev    string
		last    editBufferProbe
		have    bool
		changed bool
		lastErr error
	)
	for i := 0; i < attempts; i++ {
		p, err := readEditBufferProbe(s, bufPollTimeout, 1)
		if err != nil {
			lastErr = err
		} else {
			if p.hash != preHash {
				changed = true
			}
			if changed && have && p.hash == prev {
				return p, nil
			}
			prev, last, have = p.hash, p, true
		}
		if i+1 < attempts {
			time.Sleep(bufProbeGap)
		}
	}
	if have {
		return last, nil
	}
	return editBufferProbe{}, lastErr
}

// runProbeParam is the testable seam of P1 (AMENDMENT A5, no flash writes):
// confirm that the edit buffer holds slot 511 (first probe of a session only),
// capture the buffer pre-image, select the channel, write one parameter, read
// the buffer back until it settles and Judge the two decoded bodies. The write
// lands in the edit buffer immediately, so no STORE is ever sent; the bracket
// restore discards the probe writes. It never addresses another slot.
//
// base carries the session's confirmed-baseline flag (nil = always confirm).
func runProbeParam(s *device.Session, cat *catalog.Catalog, o probeOpts, base *probeBaseline) (probeResult, error) {
	res := probeResult{Block: o.block, Knob: o.knob, ParamID: o.paramID, Channel: o.channel,
		TimingsMS: map[string]int64{}}
	total := time.Now()
	mark := total
	phase := func(key string) {
		now := time.Now()
		res.TimingsMS[key] = now.Sub(mark).Milliseconds()
		mark = now
	}

	p, err := resolveProbeParam(cat, o)
	if err != nil {
		return res, err
	}
	res.Knob, res.ParamID = p.Knob, p.ParamID
	want, tol := probeWant(o)
	res.Want = want

	blk, _ := cat.Block(o.block)
	if base == nil || !base.confirmed {
		confirmed, _, cerr := confirmSwitch(s, probeSlot, switchConfirmCeiling)
		phase("confirm")
		if !confirmed {
			if cerr == nil {
				cerr = errors.New("edit buffer did not take the body of the slot")
			}
			return res, transientErrorf("SWITCH_UNCONFIRMED", cerr)
		}
		if base != nil {
			base.confirmed = true
		}
	}

	pre, _, err := waitBufStable(s, probePreReads, bufPollTimeout)
	phase("pre_buffer")
	if err != nil {
		return res, transientErrorf("DEVICE_INCOMPLETE_DUMP", err)
	}
	blocks := bodypkg.FindBlocks(pre.body, blk.Cols)
	switch len(blocks) {
	case 0:
		return res, fmt.Errorf("BLOCK_NOT_FOUND: no %s block (cols %v) in the edit buffer (slot %d)", o.block, blk.Cols, probeSlot)
	case 1:
	default:
		return res, fmt.Errorf("AMBIGUOUS_BLOCK: %d %s blocks (cols %v) in the edit buffer (slot %d); addressing one is undefined", len(blocks), o.block, blk.Cols, probeSlot)
	}
	chain := blocks[0]

	// fn=0x0B selects the channel: without it the write lands in whatever
	// channel was active, which looks exactly like "the write did nothing".
	eid := uint16(blk.EffectBase)
	e := sysex.Encode14(eid)
	if err := s.SendRaw(sysex.Build(sysex.ModelFM3, 0x0B, []byte{e[0], e[1], byte(o.channel)})); err != nil {
		return res, transientErrorf("DEVICE_SEND_FAILED", err)
	}
	var frame []byte
	if o.ordinal != nil {
		frame = device.BuildSetParamTyped(eid, uint16(p.ParamID), float32(*o.ordinal))
	} else {
		frame = device.BuildSetParamContinuous(eid, uint16(p.ParamID), float32(*o.norm))
	}
	if err := s.SendRaw(frame); err != nil {
		return res, transientErrorf("DEVICE_SEND_FAILED", err)
	}
	phase("write")

	post, err := readSettledBuffer(s, pre.hash, probeSettleReads)
	phase("post_buffer")
	if err != nil {
		return res, transientErrorf("DEVICE_INCOMPLETE_DUMP", err)
	}
	res.Verdict = probe.Judge(pre.body, post.body, chain, o.channel, p.ParamID, res.Want, tol)
	res.TimingsMS["total"] = time.Since(total).Milliseconds()
	return res, nil
}

// ---- probeparam --plan ------------------------------------------------------

// probePlanItem is one line of a probe plan file.
type probePlanItem struct {
	Block   string   `json:"block"`
	Knob    string   `json:"knob,omitempty"`
	ParamID *int     `json:"param_id,omitempty"`
	Channel int      `json:"channel"`
	Norm    *float64 `json:"norm,omitempty"`
	Ordinal *int     `json:"ordinal,omitempty"`
}

func (it probePlanItem) opts() probeOpts {
	o := probeOpts{block: it.Block, knob: it.Knob, paramID: -1, channel: it.Channel, norm: it.Norm, ordinal: it.Ordinal}
	if it.ParamID != nil {
		o.paramID = *it.ParamID
	}
	return o
}

// parseProbePlan decodes the plan array strictly and validates every item the
// same way the single-probe flags are validated.
func parseProbePlan(data []byte) ([]probePlanItem, error) {
	var items []probePlanItem
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&items); err != nil {
		return nil, fmt.Errorf("PROBE_PLAN_INVALID: %w", err)
	}
	if len(items) == 0 {
		return nil, errors.New("PROBE_PLAN_INVALID: the plan is empty")
	}
	for i, it := range items {
		if _, err := parseProbeArgs(it.flagArgs()); err != nil {
			return nil, fmt.Errorf("PROBE_PLAN_INVALID: item %d: %w", i, err)
		}
	}
	return items, nil
}

// flagArgs renders an item back into the single-probe flag vocabulary so both
// paths share one validator.
func (it probePlanItem) flagArgs() []string {
	args := []string{"--block", it.Block}
	if it.ParamID != nil {
		args = append(args, "--param-id", strconv.Itoa(*it.ParamID))
	}
	if it.Knob != "" || it.ParamID == nil {
		args = append(args, "--knob", it.Knob)
	}
	args = append(args, "--channel", strconv.Itoa(it.Channel))
	if it.Norm != nil {
		args = append(args, "--norm", strconv.FormatFloat(*it.Norm, 'g', -1, 64))
	}
	if it.Ordinal != nil {
		args = append(args, "--ordinal", strconv.Itoa(*it.Ordinal))
	}
	if it.Norm == nil && it.Ordinal == nil {
		args = append(args, "--norm")
	}
	return args
}

// probePlanEntry is one executed plan item in the output.
type probePlanEntry struct {
	Block    string         `json:"block"`
	Knob     string         `json:"knob"`
	ParamID  int            `json:"param_id"`
	Channel  int            `json:"channel"`
	Attempts int            `json:"attempts"`
	Verdict  *probe.Verdict `json:"verdict,omitempty"`
	Error    string         `json:"error,omitempty"`
}

// probePlanResult is the whole plan's outcome.
type probePlanResult struct {
	Results       []probePlanEntry `json:"results"`
	StoppedBlocks []string         `json:"stopped_blocks"`
	Aborted       bool             `json:"aborted"`
}

// addressFailStatus is true for the verdicts that count toward stopping a block:
// the write landed somewhere else, so another attempt on the same block cannot
// help. FAIL_VALUE/FAIL_EXTRA_WORDS are recorded but do not count.
func addressFailStatus(status string) bool {
	return status == probe.StatusFailNoChange || status == probe.StatusFailWrongWord
}

// probeRunner executes one plan attempt. It is a var so the plan's stop rules
// can be tested against scripted failures without a device.
var probeRunner = runProbeParam

// runProbePlan executes the plan under the plan.md §7 stop rules: at most two
// attempts per probe and only on transport errors; two address FAILs stop that
// block; three transport failures IN A ROW abort the plan. The run counts
// probes, not attempts: a probe that fails both of its attempts counts once, and
// any step that produces an outcome (a verdict, or a non-transport error) resets
// the run.
func runProbePlan(s *device.Session, cat *catalog.Catalog, items []probePlanItem) probePlanResult {
	res := probePlanResult{Results: []probePlanEntry{}, StoppedBlocks: []string{}}
	stopped := map[string]bool{}
	addressFails := map[string]int{}
	transportRun := 0
	// One baseline for the whole plan: the buffer is confirmed against slot 511
	// once; later probes continue on the buffer the earlier ones wrote.
	base := &probeBaseline{}

	for _, it := range items {
		if stopped[it.Block] {
			continue
		}
		entry := probePlanEntry{Block: it.Block, Knob: it.Knob, ParamID: -1, Channel: it.Channel}
		if it.ParamID != nil {
			entry.ParamID = *it.ParamID
		}
		var lastErr error
		for attempt := 1; attempt <= 2; attempt++ {
			entry.Attempts = attempt
			r, err := probeRunner(s, cat, it.opts(), base)
			if err == nil {
				entry.Verdict = &r.Verdict
				entry.Knob, entry.ParamID = r.Knob, r.ParamID
				lastErr = nil
				break
			}
			lastErr = err
			if !isTransient(err) {
				break
			}
		}
		if entry.Verdict == nil {
			entry.Error = fmt.Sprint(lastErr)
			if isTransient(lastErr) {
				transportRun++
				if transportRun >= 3 {
					res.Aborted = true
				}
			} else {
				transportRun = 0
			}
		} else {
			transportRun = 0
			if addressFailStatus(entry.Verdict.Status) {
				addressFails[it.Block]++
				if addressFails[it.Block] >= 2 && !stopped[it.Block] {
					stopped[it.Block] = true
					res.StoppedBlocks = append(res.StoppedBlocks, it.Block)
				}
			}
		}
		res.Results = append(res.Results, entry)
		if res.Aborted {
			break
		}
	}
	sort.Strings(res.StoppedBlocks)
	return res
}

// planAllPass reports whether every executed probe PASSed with nothing aborted.
func planAllPass(res probePlanResult) bool {
	if res.Aborted {
		return false
	}
	for _, r := range res.Results {
		if r.Verdict == nil || r.Verdict.Status != probe.StatusPass {
			return false
		}
	}
	return true
}

// ---- fingerprint (offline) --------------------------------------------------

// fingerprintOpts is one parsed `fingerprint FILE --block B [--knobs a,b] --out O`.
type fingerprintOpts struct {
	file  string
	block string
	knobs string
	out   string
}

func parseFingerprintArgs(args []string) (fingerprintOpts, error) {
	var o fingerprintOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch a {
		case "--block":
			o.block, err = value()
		case "--knobs":
			o.knobs, err = value()
		case "--out":
			o.out, err = value()
		case "--reclaim":
			// global
		case "--wait":
			if i+1 >= len(args) {
				err = errors.New("--wait needs a value")
			} else {
				i++
			}
		default:
			if strings.HasPrefix(a, "--") {
				err = fmt.Errorf("unknown flag %q", a)
			} else if o.file != "" {
				err = fmt.Errorf("unexpected argument %q", a)
			} else {
				o.file = a
			}
		}
		if err != nil {
			return o, err
		}
	}
	switch {
	case o.file == "":
		return o, errors.New("fingerprint needs a .syx FILE")
	case o.block == "":
		return o, errors.New("--block is required")
	case o.out == "":
		return o, errors.New("--out is required")
	}
	return o, nil
}

// knobList splits the --knobs flag.
func knobList(s string) []string {
	var out []string
	for _, kn := range strings.Split(s, ",") {
		if kn = strings.TrimSpace(kn); kn != "" {
			out = append(out, kn)
		}
	}
	return out
}

// buildFingerprint plans the P3 writes for one block, applies them to the
// decoded body and frames the result for the preset's own slot. Everything is
// offline: no session, no device.
func buildFingerprint(src []byte, cat *catalog.Catalog, block string, knobs []string) ([]probe.FingerprintRow, []byte, error) {
	pf, err := preset.ParseBytes("fingerprint", src)
	if err != nil {
		return nil, nil, err
	}
	blk, ok := cat.Block(block)
	if !ok {
		_, lerr := cat.Lookup(block, "")
		return nil, nil, lerr
	}
	rows, err := probe.FingerprintPlan(cat, block, knobs)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		return nil, nil, fmt.Errorf("NO_HEADLINE: block %s has no headline knobs to fingerprint; pass --knobs a,b", block)
	}
	dec, err := patchpkg.DecodeRawPatch(chunkPayloads(pf))
	if err != nil {
		return nil, nil, fmt.Errorf("decode %s: %w", block, err)
	}
	blocks := bodypkg.FindBlocks(dec.Body, blk.Cols)
	switch len(blocks) {
	case 0:
		return nil, nil, fmt.Errorf("BLOCK_NOT_FOUND: no %s block (cols %v) in the preset body", block, blk.Cols)
	case 1:
	default:
		return nil, nil, fmt.Errorf("AMBIGUOUS_BLOCK: %d %s blocks (cols %v) match; addressing one is undefined", len(blocks), block, blk.Cols)
	}
	body := append([]byte(nil), dec.Body...)
	if err := probe.ApplyFingerprint(body, blocks[0], rows); err != nil {
		return nil, nil, err
	}
	raw := patchpkg.ReencodeRawPatch(dec.RawPatch, body)
	slot := int(pf.Head.Payload[0])<<7 | int(pf.Head.Payload[1])
	dump, err := patchpkg.BuildDump(raw, slot)
	if err != nil {
		return nil, nil, err
	}
	return rows, dump, nil
}

// cmdFingerprint writes the fingerprint .syx and prints the checklist.
func cmdFingerprint(args []string) {
	o, err := parseFingerprintArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl fingerprint FILE --block B [--knobs a,b] --out OUT.syx")
		os.Exit(2)
	}
	srcAbs, err := filepath.Abs(o.file)
	if err != nil {
		fail(err)
	}
	outAbs, err := filepath.Abs(o.out)
	if err != nil {
		fail(err)
	}
	if srcAbs == outAbs {
		fail(fmt.Errorf("--out must differ from the input file %s (no in-place overwrite)", o.file))
	}
	src, err := os.ReadFile(o.file)
	if err != nil {
		fail(err)
	}
	cat, err := catalog.Default()
	if err != nil {
		fail(err)
	}
	rows, dump, err := buildFingerprint(src, cat, o.block, knobList(o.knobs))
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(o.out, dump, 0o644); err != nil {
		fail(err)
	}
	out(cmap{"file": o.file, "out": o.out, "block": o.block, "rows": rows, "count": len(rows), "bytes": len(dump)})
}

// ---- entry points -----------------------------------------------------------

// newLogger is the stderr logger every device command uses.
func newLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// cmdProbeParam dispatches `probeparam` in single or plan mode.
func cmdProbeParam(args []string) {
	log := newLogger()
	planFile := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--plan" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "error: --plan needs a file")
				os.Exit(2)
			}
			planFile = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}

	if planFile == "" {
		o, err := parseProbeArgs(rest)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			fmt.Fprintln(os.Stderr, "usage: fm3ctl probeparam --block B (--knob K | --param-id N) --channel C (--norm F | --ordinal N) [--reclaim]")
			os.Exit(2)
		}
		cat, err := catalog.Default()
		if err != nil {
			fail(err)
		}
		s := connect(log)
		defer s.Close()
		res, err := runProbeParam(s, cat, o, nil)
		if err != nil {
			fail(err)
		}
		out(res)
		if res.Verdict.Status != probe.StatusPass {
			os.Exit(1)
		}
		return
	}

	if err := onlyGlobalFlags(rest); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl probeparam --plan FILE.json [--reclaim]")
		os.Exit(2)
	}
	data, err := os.ReadFile(planFile)
	if err != nil {
		fail(err)
	}
	items, err := parseProbePlan(data)
	if err != nil {
		fail(err)
	}
	cat, err := catalog.Default()
	if err != nil {
		fail(err)
	}
	s := connect(log)
	defer s.Close()
	res := runProbePlan(s, cat, items)
	out(res)
	if !planAllPass(res) {
		os.Exit(1)
	}
}

// onlyGlobalFlags accepts the flags every command shares and nothing else.
func onlyGlobalFlags(args []string) error {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--reclaim":
		case a == "--wait":
			if i+1 >= len(args) {
				return errors.New("--wait needs a value")
			}
			i++
		default:
			return fmt.Errorf("unexpected argument %q", a)
		}
	}
	return nil
}
