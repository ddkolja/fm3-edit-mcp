package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/cmdreg"
)

// ── offline catalog / registry tools ───────────────────────────────────────
//
// Both tools read embedded data only: no device session, no port, no writes.

type ListParamsIn struct {
	Block      string `json:"block,omitempty" jsonschema:"recipe-facing block name (Amp Cab Reverb Delay Drive Pitch PEQ GEQ Gate); empty = all blocks in catalog order"`
	UsableOnly bool   `json:"usable_only,omitempty" jsonschema:"only rows writable by name: status verified|address and a known encoding"`
}

type ListParamsOut struct {
	Params []catalog.Param `json:"params"`
	Count  int             `json:"count"`
}

type ListCommandsIn struct {
	Surface string `json:"surface,omitempty" jsonschema:"cli | mcp; empty = both surfaces"`
}

type ListCommandsOut struct {
	Commands []cmdreg.Command `json:"commands"`
	Count    int              `json:"count"`
}

// listParams exposes the embedded parameter catalog. A known block returns its
// rows sorted by param id; no block returns every row in catalog order.
func (a *App) listParams(ctx context.Context, req *mcp.CallToolRequest, in ListParamsIn) (*mcp.CallToolResult, ListParamsOut, error) {
	cat, err := catalog.Default()
	if err != nil {
		a.record("fm3_list_params", false, err.Error())
		return nil, ListParamsOut{}, err
	}
	var rows []catalog.Param
	if in.Block != "" {
		if _, ok := cat.Block(in.Block); !ok {
			names := make([]string, 0, len(cat.Blocks))
			for _, b := range cat.Blocks {
				names = append(names, b.Block)
			}
			sort.Strings(names)
			err := fmt.Errorf("UNKNOWN_BLOCK: %q (valid: %s)", in.Block, strings.Join(names, ", "))
			a.record("fm3_list_params", false, err.Error())
			return nil, ListParamsOut{}, err
		}
		rows = cat.ParamsOf(in.Block)
	} else {
		rows = cat.Params
	}
	params := make([]catalog.Param, 0, len(rows))
	for _, p := range rows {
		if in.UsableOnly && !p.Usable() {
			continue
		}
		params = append(params, p)
	}
	a.record("fm3_list_params", true, fmt.Sprintf("block=%q usable_only=%t count=%d", in.Block, in.UsableOnly, len(params)))
	return nil, ListParamsOut{Params: params, Count: len(params)}, nil
}

// listCommands exposes the embedded command registry for one surface or both.
func (a *App) listCommands(ctx context.Context, req *mcp.CallToolRequest, in ListCommandsIn) (*mcp.CallToolResult, ListCommandsOut, error) {
	switch in.Surface {
	case "", "cli", "mcp":
	default:
		err := fmt.Errorf("INVALID_SURFACE: %q (valid: cli, mcp)", in.Surface)
		a.record("fm3_list_commands", false, err.Error())
		return nil, ListCommandsOut{}, err
	}
	reg, err := cmdreg.Default()
	if err != nil {
		a.record("fm3_list_commands", false, err.Error())
		return nil, ListCommandsOut{}, err
	}
	commands := make([]cmdreg.Command, 0, len(reg.Commands))
	for _, c := range reg.Commands {
		if in.Surface != "" && c.Surface != in.Surface {
			continue
		}
		commands = append(commands, c)
	}
	a.record("fm3_list_commands", true, fmt.Sprintf("surface=%q count=%d", in.Surface, len(commands)))
	return nil, ListCommandsOut{Commands: commands, Count: len(commands)}, nil
}
