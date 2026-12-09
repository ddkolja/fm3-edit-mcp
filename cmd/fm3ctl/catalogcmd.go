package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	bodypkg "github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/cmdreg"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// ---- params -----------------------------------------------------------------

// paramsOpts is one parsed `params [BLOCK] [--usable]` request.
type paramsOpts struct {
	block  string
	usable bool
}

// parseParamsArgs parses the tail of `params`. "--reclaim" and "--wait N" are
// global options other commands share; they are accepted and skipped here so a
// flag never turns into a positional (regression class fixed in dab8ae0).
func parseParamsArgs(args []string) (paramsOpts, error) {
	var o paramsOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--usable":
			o.usable = true
		case a == "--reclaim":
			// global, handled by reclaimRequested()
		case a == "--wait":
			if i+1 >= len(args) {
				return o, errors.New("--wait needs a value")
			}
			i++
		case strings.HasPrefix(a, "--"):
			return o, fmt.Errorf("unknown flag %q", a)
		default:
			if o.block != "" {
				return o, fmt.Errorf("unexpected argument %q", a)
			}
			o.block = a
		}
	}
	return o, nil
}

// cmdParams lists catalog rows as JSON, optionally for one block and only the
// rows that are writable by name.
func cmdParams(args []string) {
	o, err := parseParamsArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl params [BLOCK] [--usable]")
		os.Exit(2)
	}
	cat, err := catalog.Default()
	if err != nil {
		fail(err)
	}
	var rows []catalog.Param
	if o.block == "" {
		rows = append(rows, cat.Params...)
	} else {
		rows = cat.ParamsOf(o.block)
		if rows == nil {
			// Lookup words UNKNOWN_BLOCK and lists the valid names.
			_, lerr := cat.Lookup(o.block, "")
			fail(lerr)
		}
	}
	if o.usable {
		usable := rows[:0]
		for _, p := range rows {
			if p.Usable() {
				usable = append(usable, p)
			}
		}
		rows = usable
	}
	if rows == nil {
		rows = []catalog.Param{}
	}
	out(cmap{"block": o.block, "usable_only": o.usable, "params": rows, "count": len(rows)})
}

// ---- params read ------------------------------------------------------------

// paramsReadOpts is one parsed `params read FILE --block B` request.
type paramsReadOpts struct {
	file  string
	block string
}

func parseParamsReadArgs(args []string) (paramsReadOpts, error) {
	var o paramsReadOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--block":
			if i+1 >= len(args) {
				return o, errors.New("--block needs a value")
			}
			i++
			o.block = args[i]
		case a == "--reclaim":
			// global
		case a == "--wait":
			if i+1 >= len(args) {
				return o, errors.New("--wait needs a value")
			}
			i++
		case strings.HasPrefix(a, "--"):
			return o, fmt.Errorf("unknown flag %q", a)
		default:
			if o.file != "" {
				return o, fmt.Errorf("unexpected argument %q", a)
			}
			o.file = a
		}
	}
	switch {
	case o.file == "":
		return o, errors.New("params read needs a .syx FILE")
	case o.block == "":
		return o, errors.New("--block is required")
	}
	return o, nil
}

// paramReadValue is one channel's value of one parameter.
type paramReadValue struct {
	Raw     uint16 `json:"raw"`
	Display string `json:"display"` // "" when the encoding is unknown
}

// paramReadRow is one catalog row read out of a preset body.
type paramReadRow struct {
	Knob     string                    `json:"knob"`
	ParamID  int                       `json:"param_id"`
	Status   catalog.Status            `json:"status"`
	Channels map[string]paramReadValue `json:"channels"`
}

// paramsReadRows reads every catalog row of one block out of a decoded body.
// The block must be located exactly once: a body can hold several instances
// and an ambiguous read would silently report the wrong words.
func paramsReadRows(bodyBytes []byte, cat *catalog.Catalog, block string) ([]paramReadRow, error) {
	blk, ok := cat.Block(block)
	if !ok {
		_, err := cat.Lookup(block, "")
		return nil, err
	}
	blocks := bodypkg.FindBlocks(bodyBytes, blk.Cols)
	switch len(blocks) {
	case 0:
		return nil, fmt.Errorf("BLOCK_NOT_FOUND: no %s block (cols %v) in the preset body", block, blk.Cols)
	case 1:
	default:
		return nil, fmt.Errorf("AMBIGUOUS_BLOCK: %d %s blocks (cols %v) match; addressing one is undefined", len(blocks), block, blk.Cols)
	}
	b := blocks[0]
	nch := b.Rows
	if nch > 4 {
		nch = 4
	}
	if nch < 1 {
		nch = 1
	}
	rows := make([]paramReadRow, 0, len(cat.ParamsOf(block)))
	for _, p := range cat.ParamsOf(block) {
		row := paramReadRow{Knob: p.Knob, ParamID: p.ParamID, Status: p.Status,
			Channels: make(map[string]paramReadValue, nch)}
		for ch := 0; ch < nch; ch++ {
			raw, err := bodypkg.GetParamRaw(bodyBytes, b, ch, p.ParamID)
			if err != nil {
				return nil, fmt.Errorf("%s.%s channel %d: %w", block, p.Knob, ch, err)
			}
			row.Channels[string("ABCD"[ch])] = paramReadValue{Raw: raw, Display: paramDisplay(p, raw)}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// paramDisplay renders a raw word in the catalog row's display units; an
// unknown encoding has no display value at all.
func paramDisplay(p catalog.Param, raw uint16) string {
	if p.Encoding == catalog.EncUnknown {
		return ""
	}
	v, err := catalog.Decode(p, raw)
	if err != nil {
		return ""
	}
	s := fmt.Sprintf("%.2f", v)
	if p.Encoding == catalog.EncEnum {
		s = fmt.Sprintf("%d", int(v))
	}
	if unit := catalog.DisplayUnit(p.Unit); unit != "" {
		s += " " + unit
	}
	return s
}

// cmdParamsRead prints one block's parameter words from a .syx file, without a
// device.
func cmdParamsRead(args []string) {
	o, err := parseParamsReadArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl params read FILE --block B")
		os.Exit(2)
	}
	cat, err := catalog.Default()
	if err != nil {
		fail(err)
	}
	pf, err := preset.Parse(o.file)
	if err != nil {
		fail(err)
	}
	dec, err := patchpkg.DecodeRawPatch(chunkPayloads(pf))
	if err != nil {
		fail(fmt.Errorf("decode %s: %w", o.file, err))
	}
	rows, err := paramsReadRows(dec.Body, cat, o.block)
	if err != nil {
		fail(err)
	}
	out(cmap{"file": o.file, "block": o.block, "params": rows, "count": len(rows)})
}

// ---- commands ---------------------------------------------------------------

// commandsOpts is one parsed `commands [--surface cli|mcp]` request.
type commandsOpts struct {
	surface string
}

func parseCommandsArgs(args []string) (commandsOpts, error) {
	var o commandsOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--surface":
			if i+1 >= len(args) {
				return o, errors.New("--surface needs a value")
			}
			i++
			o.surface = args[i]
			if o.surface != "cli" && o.surface != "mcp" {
				return o, fmt.Errorf("--surface %q: want cli or mcp", o.surface)
			}
		case a == "--reclaim":
			// global
		case a == "--wait":
			if i+1 >= len(args) {
				return o, errors.New("--wait needs a value")
			}
			i++
		default:
			return o, fmt.Errorf("unexpected argument %q", a)
		}
	}
	return o, nil
}

// cmdCommands prints the command registry, so a caller can see what exists on
// each surface without reading commands.json.
func cmdCommands(args []string) {
	o, err := parseCommandsArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl commands [--surface cli|mcp]")
		os.Exit(2)
	}
	reg, err := cmdreg.Default()
	if err != nil {
		fail(err)
	}
	rows := make([]cmdreg.Command, 0, len(reg.Commands))
	for _, c := range reg.Commands {
		if o.surface != "" && c.Surface != o.surface {
			continue
		}
		rows = append(rows, c)
	}
	out(cmap{"surface": o.surface, "commands": rows, "count": len(rows)})
}
