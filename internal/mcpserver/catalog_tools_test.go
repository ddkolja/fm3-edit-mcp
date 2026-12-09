package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/cmdreg"
)

// newToolSession registers a throwaway App on an in-memory MCP server and
// returns a connected client session. No device is touched.
func newToolSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "fm3-edit-mcp", Version: "test"}, nil)
	app := New(slog.New(slog.NewTextHandler(io.Discard, nil)), "")
	app.Register(srv)

	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "catalog-tools-test", Version: "test"}, nil)
	cs, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callTool invokes a tool and returns the result plus the decoded structured
// output. A tool error (IsError) is reported as the joined text content.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, []byte, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: CallTool: %v", name, err)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("%s: marshal structured content: %v", name, err)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	return res, raw, text
}

func TestListParamsDriveUsable(t *testing.T) {
	cat, err := catalog.Default()
	if err != nil {
		t.Fatalf("catalog.Default: %v", err)
	}
	want := make([]catalog.Param, 0)
	for _, p := range cat.ParamsOf("Drive") {
		if p.Usable() {
			want = append(want, p)
		}
	}
	if len(want) == 0 {
		t.Fatal("catalog has no usable Drive rows; test data is broken")
	}

	cs := newToolSession(t)
	res, raw, text := callTool(t, cs, "fm3_list_params", map[string]any{"block": "Drive", "usable_only": true})
	if res.IsError {
		t.Fatalf("IsError with text %q", text)
	}
	var out ListParamsOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode ListParamsOut: %v", err)
	}
	if out.Count != len(want) {
		t.Fatalf("count = %d, want %d", out.Count, len(want))
	}
	if len(out.Params) != len(want) {
		t.Fatalf("params len = %d, want %d", len(out.Params), len(want))
	}
	for i, p := range out.Params {
		if p.Block != "Drive" {
			t.Fatalf("params[%d].Block = %q, want Drive", i, p.Block)
		}
		if !p.Usable() {
			t.Fatalf("params[%d] = %s.%s is not usable (status %s, encoding %s)", i, p.Block, p.Knob, p.Status, p.Encoding)
		}
		if p != want[i] {
			t.Fatalf("params[%d] = %+v, want %+v", i, p, want[i])
		}
	}
}

func TestListParamsAllBlocksInCatalogOrder(t *testing.T) {
	cat, err := catalog.Default()
	if err != nil {
		t.Fatalf("catalog.Default: %v", err)
	}

	cs := newToolSession(t)
	res, raw, text := callTool(t, cs, "fm3_list_params", map[string]any{})
	if res.IsError {
		t.Fatalf("IsError with text %q", text)
	}
	var out ListParamsOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode ListParamsOut: %v", err)
	}
	if out.Count != len(cat.Params) || len(out.Params) != len(cat.Params) {
		t.Fatalf("count = %d, params len = %d, want %d", out.Count, len(out.Params), len(cat.Params))
	}
	for i := range cat.Params {
		if out.Params[i] != cat.Params[i] {
			t.Fatalf("params[%d] = %+v, want catalog order %+v", i, out.Params[i], cat.Params[i])
		}
	}
}

func TestListParamsUnknownBlock(t *testing.T) {
	cs := newToolSession(t)
	res, _, text := callTool(t, cs, "fm3_list_params", map[string]any{"block": "Nope"})
	if !res.IsError {
		t.Fatalf("expected tool error for unknown block, got structured %s", text)
	}
	if !strings.Contains(text, "UNKNOWN_BLOCK") {
		t.Fatalf("error text %q does not start with UNKNOWN_BLOCK", text)
	}
	if !strings.Contains(text, "Drive") {
		t.Fatalf("error text %q does not list valid blocks", text)
	}
}

func TestListCommandsMCP(t *testing.T) {
	cs := newToolSession(t)
	res, raw, text := callTool(t, cs, "fm3_list_commands", map[string]any{"surface": "mcp"})
	if res.IsError {
		t.Fatalf("IsError with text %q", text)
	}
	var out ListCommandsOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode ListCommandsOut: %v", err)
	}
	if out.Count != 18 {
		t.Fatalf("count = %d, want 18", out.Count)
	}
	if len(out.Commands) != 18 {
		t.Fatalf("commands len = %d, want 18", len(out.Commands))
	}
	for i, c := range out.Commands {
		if c.Surface != "mcp" {
			t.Fatalf("commands[%d].Surface = %q, want mcp", i, c.Surface)
		}
	}
}

func TestListCommandsAllSurfaces(t *testing.T) {
	reg, err := cmdreg.Default()
	if err != nil {
		t.Fatalf("cmdreg.Default: %v", err)
	}
	cs := newToolSession(t)
	res, raw, text := callTool(t, cs, "fm3_list_commands", map[string]any{})
	if res.IsError {
		t.Fatalf("IsError with text %q", text)
	}
	var out ListCommandsOut
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode ListCommandsOut: %v", err)
	}
	if out.Count != len(reg.Commands) {
		t.Fatalf("count = %d, want %d", out.Count, len(reg.Commands))
	}
}

func TestListCommandsUnknownSurface(t *testing.T) {
	cs := newToolSession(t)
	res, _, text := callTool(t, cs, "fm3_list_commands", map[string]any{"surface": "web"})
	if !res.IsError {
		t.Fatalf("expected tool error for unknown surface, got structured %s", text)
	}
	if !strings.Contains(text, "INVALID_SURFACE") {
		t.Fatalf("error text %q does not start with INVALID_SURFACE", text)
	}
}
