package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
)

// blockSpec is the immutable part of the block table: the recipe-facing name,
// the ref family symbol, the grid eid of instance 1, the column count seen in
// fw 13.00 bodies, the ref stride we expect, the headline knobs, and the
// corpus evidence sentence.
type blockSpec struct {
	block    string
	family   string
	effectID int
	cols     []int
	stride   int
	headline []string
	evidence string
}

var blockSpecs = []blockSpec{
	{
		block: "Amp", family: "DISTORT", effectID: 58, cols: []int{144}, stride: 144,
		headline: []string{"drive", "bass", "mid", "treble", "master", "presence"},
		evidence: "corpus full-20261208: 185 blocks, 34 enum ids, 1.000",
	},
	{
		block: "Cab", family: "CABINET", effectID: 62, cols: []int{106}, stride: 106,
		headline: []string{},
		evidence: "corpus full-20261208: 161 blocks, 1.000",
	},
	{
		block: "Reverb", family: "REVERB", effectID: 66, cols: []int{71}, stride: 71,
		headline: []string{"type", "time", "mix", "predelay", "hicut", "size"},
		evidence: "corpus full-20261208: 185 blocks, 1.000",
	},
	{
		block: "Delay", family: "DELAY", effectID: 70, cols: []int{89}, stride: 88,
		headline: []string{"time", "feed", "mix", "level", "locut", "hicut"},
		evidence: "corpus full-20261208: 71 blocks (fw13 cols 89 vs ref 88, prefix aligned), 1.000",
	},
	{
		block: "Drive", family: "FUZZ", effectID: 118, cols: []int{44}, stride: 43,
		headline: []string{"type", "drive", "tone", "level", "mix"},
		evidence: "corpus full-20261208: 185 blocks (fw13 cols 44 vs ref 43, prefix aligned), 1.000",
	},
	{
		block: "Pitch", family: "PITCH", effectID: 110, cols: []int{114}, stride: 114,
		headline: []string{},
		evidence: "corpus full-20261208: 38 blocks, 1.000",
	},
	{
		block: "PEQ", family: "PEQ", effectID: 54, cols: []int{33}, stride: 33,
		headline: []string{},
		evidence: "corpus full-20261208: 135 blocks, 0.997",
	},
	{
		block: "GEQ", family: "GEQ", effectID: 50, cols: []int{20}, stride: 20,
		headline: []string{},
		evidence: "corpus full-20261208: 65 blocks, 1.000",
	},
	{
		block: "Gate", family: "GATE", effectID: 146, cols: []int{19}, stride: 19,
		headline: []string{},
		evidence: "corpus full-20261208: 70 blocks, 1.000",
	},
}

var (
	paramsRowRe   = regexp.MustCompile(`\{ family: '(\w+)', paramId: (\d+), name: '(\w+)'([^}]*)\}`)
	paramsExtraRe = regexp.MustCompile(`(displayLabel|unit): '([^']*)'`)

	rangesFamilyRe = regexp.MustCompile(`^  (\w+): \{\s*$`)
	rangesRowRe    = regexp.MustCompile(`^    (\d+): \{ kind: '(\w+)', displayMin: ([-\d.e]+), displayMax: ([-\d.e]+)`)
	rangesEnumRe   = regexp.MustCompile(`enumCount: (\d+)`)
	rangesTypeRe   = regexp.MustCompile(`typecode: 0x([0-9a-fA-F]+)`)
	sectionsRowRe  = regexp.MustCompile(`^  (\w+): \{ sectionTag: \d+, stride: (\d+)`)
)

// paramRow is one params.ts entry.
type paramRow struct {
	family string
	id     int
	symbol string
	label  string
	unit   string
}

// rangeRow is one ranges.generated.ts entry.
type rangeRow struct {
	kind      string
	min       float64
	max       float64
	typecode  int
	enumCount int
}

// overlayFile is the hardware-evidence overlay: rows are kept raw so the row
// shape can be checked exactly (the card fixes the five keys a row may carry).
type overlayFile struct {
	Schema int                          `json:"schema"`
	Rows   []map[string]json.RawMessage `json:"rows"`
}

type overlayRow struct {
	Block    string
	Knob     string
	Status   string
	Encoding string
	Evidence string
}

var overlayRowKeys = []string{"block", "knob", "status", "encoding", "evidence"}

// Generate turns the two reference TypeScript data files plus an optional
// hardware-evidence overlay into the parameter catalog. It is deterministic and
// does no I/O, so it is the testable core of the generator.
func Generate(paramsTS, rangesTS, overlay []byte, src catalog.Source) (*catalog.Catalog, error) {
	params, err := parseParams(paramsTS)
	if err != nil {
		return nil, err
	}
	ranges, strides, err := parseRanges(rangesTS)
	if err != nil {
		return nil, err
	}

	cat := &catalog.Catalog{
		Schema:   1,
		Firmware: "13.00",
		Source:   src,
	}

	seen := map[string]bool{}
	seenKnob := map[string]bool{}
	for _, spec := range blockSpecs {
		stride, ok := strides[spec.family]
		if !ok {
			return nil, fmt.Errorf("STRIDE_MISMATCH: no stride for family %s in FM3_RANGE_SECTIONS", spec.family)
		}
		if stride != spec.stride {
			return nil, fmt.Errorf("STRIDE_MISMATCH: family %s stride %d, want %d", spec.family, stride, spec.stride)
		}
		cat.Blocks = append(cat.Blocks, catalog.Block{
			Block:           spec.block,
			Family:          spec.family,
			EffectBase:      spec.effectID,
			Cols:            append([]int(nil), spec.cols...),
			RefStride:       stride,
			Headline:        append([]string{}, spec.headline...),
			AddressEvidence: spec.evidence,
		})
	}

	for _, spec := range blockSpecs {
		familyRanges := ranges[spec.family]
		rows, ok := params[spec.family]
		if !ok || len(rows) == 0 {
			return nil, fmt.Errorf("PARAMS_PARSE: family %s has no rows in params.ts", spec.family)
		}
		for _, row := range rows {
			if row.id >= spec.stride {
				continue // table record (0xff00+ paramIds and similar), not addressable by name
			}
			key := spec.family + "." + row.symbol
			if seen[key] {
				return nil, fmt.Errorf("DUPLICATE_SYMBOL: %s appears more than once in params.ts", row.symbol)
			}
			seen[key] = true

			knob := strings.ToLower(strings.TrimPrefix(row.symbol, spec.family+"_"))
			knobKey := spec.block + "." + knob
			if seenKnob[knobKey] {
				return nil, fmt.Errorf("DUPLICATE_SYMBOL: %s maps to knob %s already used in %s", row.symbol, knob, spec.block)
			}
			seenKnob[knobKey] = true
			p := catalog.Param{
				Block:   spec.block,
				Knob:    knob,
				ParamID: row.id,
				Symbol:  row.symbol,
				Label:   row.label,
				Unit:    row.unit,
			}
			rr, hasRange := familyRanges[row.id]
			if !hasRange {
				p.Kind = ""
				p.Encoding = catalog.EncUnknown
			} else {
				p.Kind = rr.kind
				p.DisplayMin = rr.min
				p.DisplayMax = rr.max
				switch {
				case rr.kind == "enum":
					p.Encoding = catalog.EncEnum
					p.EnumCount = rr.enumCount
				case rr.kind == "float" && rr.typecode == 0x32 && rr.min == 0 && rr.max == 10:
					p.Encoding = catalog.EncKnob10
				case rr.typecode == 0x241:
					p.Encoding = catalog.EncLog
				default:
					p.Encoding = catalog.EncUnknown
				}
			}

			p.Status = catalog.StatusUnverified
			if (p.Encoding == catalog.EncEnum || p.Encoding == catalog.EncKnob10) &&
				spec.block != "Amp" && knob != "type" && knob != "model" {
				p.Status = catalog.StatusAddress
			}
			p.Evidence = ""
			cat.Params = append(cat.Params, p)
		}
	}

	order := map[string]int{}
	for i, spec := range blockSpecs {
		order[spec.block] = i
	}
	sort.SliceStable(cat.Params, func(i, j int) bool {
		a, b := cat.Params[i], cat.Params[j]
		if a.Block != b.Block {
			return order[a.Block] < order[b.Block]
		}
		return a.ParamID < b.ParamID
	})

	if err := applyOverlay(cat, overlay); err != nil {
		return nil, err
	}

	return cat, nil
}

// applyOverlay applies hardware evidence last; it is the only path to linear
// and to verified.
func applyOverlay(cat *catalog.Catalog, overlay []byte) error {
	if len(bytes.TrimSpace(overlay)) == 0 {
		return nil
	}
	var ov overlayFile
	dec := json.NewDecoder(bytes.NewReader(overlay))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ov); err != nil {
		return fmt.Errorf("OVERLAY_DECODE: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("OVERLAY_DECODE: trailing data after overlay object")
	}
	if ov.Schema != 1 {
		return fmt.Errorf("OVERLAY_DECODE: schema %d, want 1", ov.Schema)
	}
	index := map[string]int{}
	for i, p := range cat.Params {
		index[p.Block+"."+p.Knob] = i
	}
	seen := map[string]bool{}
	for n, raw := range ov.Rows {
		row, err := decodeOverlayRow(n, raw)
		if err != nil {
			return err
		}
		key := row.Block + "." + row.Knob
		i, ok := index[key]
		if !ok {
			return fmt.Errorf("OVERLAY_UNKNOWN_ROW: row %d: %s is not in the catalog", n, key)
		}
		if seen[key] {
			return fmt.Errorf("OVERLAY_DUPLICATE_ROW: row %d repeats %s", n, key)
		}
		seen[key] = true
		st := catalog.Status(row.Status)
		switch st {
		case catalog.StatusVerified, catalog.StatusAddress, catalog.StatusUnverified:
		default:
			return fmt.Errorf("OVERLAY_BAD_ROW: %s has unknown status %q", key, row.Status)
		}
		enc := catalog.Encoding(row.Encoding)
		switch enc {
		case catalog.EncEnum, catalog.EncKnob10, catalog.EncLinear, catalog.EncLog, catalog.EncUnknown:
		default:
			return fmt.Errorf("OVERLAY_BAD_ROW: %s has unknown encoding %q", key, row.Encoding)
		}
		if st == catalog.StatusVerified && row.Evidence == "" {
			return fmt.Errorf("OVERLAY_EMPTY_EVIDENCE: %s is verified but carries no evidence path", key)
		}
		cat.Params[i].Status = st
		cat.Params[i].Encoding = enc
		cat.Params[i].Evidence = row.Evidence
	}
	return nil
}

// decodeOverlayRow enforces the exact row shape the card fixes: all five keys
// present, no other keys, every value a JSON string. A hand-edited overlay
// (task-12) must fail loudly instead of silently keeping a default.
func decodeOverlayRow(n int, raw map[string]json.RawMessage) (overlayRow, error) {
	for _, k := range overlayRowKeys {
		if _, ok := raw[k]; !ok {
			return overlayRow{}, fmt.Errorf("OVERLAY_MISSING_KEY: row %d has no %q", n, k)
		}
	}
	for k := range raw {
		if !slices.Contains(overlayRowKeys, k) {
			return overlayRow{}, fmt.Errorf("OVERLAY_BAD_ROW: row %d has unknown key %q", n, k)
		}
	}
	var row overlayRow
	dst := map[string]*string{
		"block":    &row.Block,
		"knob":     &row.Knob,
		"status":   &row.Status,
		"encoding": &row.Encoding,
		"evidence": &row.Evidence,
	}
	for _, k := range overlayRowKeys {
		if err := json.Unmarshal(raw[k], dst[k]); err != nil {
			return overlayRow{}, fmt.Errorf("OVERLAY_BAD_ROW: row %d key %q is not a string", n, k)
		}
	}
	return row, nil
}

// parseParams extracts every "  { family: 'F', paramId: N, name: 'SYM', ... },"
// line of params.ts, grouped by family and kept in file order.
func parseParams(src []byte) (map[string][]paramRow, error) {
	out := map[string][]paramRow{}
	for i, line := range strings.Split(string(src), "\n") {
		m := paramsRowRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id, err := strconv.Atoi(m[2])
		if err != nil {
			return nil, fmt.Errorf("PARAMS_PARSE: line %d: bad paramId %q", i+1, m[2])
		}
		row := paramRow{family: m[1], id: id, symbol: m[3]}
		for _, extra := range paramsExtraRe.FindAllStringSubmatch(m[4], -1) {
			switch extra[1] {
			case "displayLabel":
				row.label = extra[2]
			case "unit":
				row.unit = extra[2]
			}
		}
		out[row.family] = append(out[row.family], row)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("PARAMS_PARSE: no parameter rows found")
	}
	return out, nil
}

// parseRanges extracts the per-family range rows and the FM3_RANGE_SECTIONS
// stride table.
func parseRanges(src []byte) (map[string]map[int]rangeRow, map[string]int, error) {
	ranges := map[string]map[int]rangeRow{}
	strides := map[string]int{}
	family := ""
	for i, line := range strings.Split(string(src), "\n") {
		if m := sectionsRowRe.FindStringSubmatch(line); m != nil {
			n, err := strconv.Atoi(m[2])
			if err != nil {
				return nil, nil, fmt.Errorf("RANGES_PARSE: line %d: bad stride %q", i+1, m[2])
			}
			strides[m[1]] = n
			family = ""
			continue
		}
		if m := rangesFamilyRe.FindStringSubmatch(line); m != nil {
			family = m[1]
			if ranges[family] == nil {
				ranges[family] = map[int]rangeRow{}
			}
			continue
		}
		if strings.TrimSpace(line) == "}," {
			family = ""
			continue
		}
		if family == "" {
			continue
		}
		m := rangesRowRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, nil, fmt.Errorf("RANGES_PARSE: line %d: bad param id %q", i+1, m[1])
		}
		min, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			return nil, nil, fmt.Errorf("RANGES_PARSE: line %d: bad displayMin %q", i+1, m[3])
		}
		max, err := strconv.ParseFloat(m[4], 64)
		if err != nil {
			return nil, nil, fmt.Errorf("RANGES_PARSE: line %d: bad displayMax %q", i+1, m[4])
		}
		rr := rangeRow{kind: m[2], min: min, max: max}
		if em := rangesEnumRe.FindStringSubmatch(line); em != nil {
			rr.enumCount, _ = strconv.Atoi(em[1])
		}
		if tm := rangesTypeRe.FindStringSubmatch(line); tm != nil {
			tc, err := strconv.ParseUint(tm[1], 16, 32)
			if err != nil {
				return nil, nil, fmt.Errorf("RANGES_PARSE: line %d: bad typecode %q", i+1, tm[1])
			}
			rr.typecode = int(tc)
		}
		ranges[family][id] = rr
	}
	if len(strides) == 0 {
		return nil, nil, fmt.Errorf("RANGES_PARSE: no FM3_RANGE_SECTIONS strides found")
	}
	return ranges, strides, nil
}

// marshalCatalog renders the catalog exactly as it is committed.
func marshalCatalog(cat *catalog.Catalog) ([]byte, error) {
	b, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("MARSHAL: %v", err)
	}
	return append(b, '\n'), nil
}
