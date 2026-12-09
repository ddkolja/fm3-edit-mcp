package mcpserver

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nikolai/fm3-edit-mcp/internal/cmdreg"
)

// TestMCPRegistrySync keeps internal/cmdreg/commands.json equal to the tools
// (*App).Register adds: the registry is listed from a live in-memory MCP
// session, so no device and no binary are involved.
func TestMCPRegistrySync(t *testing.T) {
	got := liveToolNames(t)
	if len(got) == 0 {
		t.Fatal("ListTools returned no tools")
	}
	reg, err := cmdreg.Default()
	if err != nil {
		t.Fatalf("cmdreg.Default: %v", err)
	}
	if missing, extra := diffMCPNames(reg, got); len(missing)+len(extra) > 0 {
		t.Fatalf("registry out of sync with (*App).Register\nmissing from commands.json: %v\nextra in commands.json: %v",
			missing, extra)
	}
}

// TestMCPRegistryDriftBothWays proves the comparison reports both directions
// against the live tool list: a row dropped from a copy of the registry is
// "missing", a bogus row with no tool behind it is "extra".
func TestMCPRegistryDriftBothWays(t *testing.T) {
	reg, err := cmdreg.Default()
	if err != nil {
		t.Fatalf("cmdreg.Default: %v", err)
	}
	got := liveToolNames(t)

	t.Run("missing row", func(t *testing.T) {
		cp := cloneRegistry(reg)
		cp.Commands = withoutSurfaceName(cp.Commands, "mcp", "fm3_validate_syx")
		missing, extra := diffMCPNames(cp, got)
		if !reflect.DeepEqual(missing, []string{"fm3_validate_syx"}) || len(extra) != 0 {
			t.Fatalf("missing = %v, extra = %v; want [fm3_validate_syx] and none", missing, extra)
		}
	})

	t.Run("extra row", func(t *testing.T) {
		cp := cloneRegistry(reg)
		cp.Commands = append(cp.Commands, cmdreg.Command{
			Surface: "mcp", Name: "fm3_ghost", Status: "diagnostic", Summary: "no tool behind it",
		})
		missing, extra := diffMCPNames(cp, got)
		if len(missing) != 0 || !reflect.DeepEqual(extra, []string{"fm3_ghost"}) {
			t.Fatalf("missing = %v, extra = %v; want none and [fm3_ghost]", missing, extra)
		}
	})
}

// liveToolNames registers a throwaway App on an in-memory MCP server and
// returns the sorted tool names a client sees.
func liveToolNames(t *testing.T) []string {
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

	client := mcp.NewClient(&mcp.Implementation{Name: "registry-test", Version: "test"}, nil)
	cs, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// diffMCPNames compares the mcp rows of reg with the tool names the server
// lists: missing is listed by the server but absent from the registry, extra is
// in the registry with no tool behind it.
func diffMCPNames(reg *cmdreg.Registry, got []string) (missing, extra []string) {
	want := reg.Names("mcp")
	inWant := make(map[string]bool, len(want))
	for _, n := range want {
		inWant[n] = true
	}
	inGot := make(map[string]bool, len(got))
	for _, n := range got {
		inGot[n] = true
	}
	for _, n := range got {
		if !inWant[n] {
			missing = append(missing, n)
		}
	}
	for _, n := range want {
		if !inGot[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// cloneRegistry returns a deep copy of reg so a test can mutate rows without
// touching the cached default or the embedded file.
func cloneRegistry(reg *cmdreg.Registry) *cmdreg.Registry {
	cp := &cmdreg.Registry{Schema: reg.Schema, Commands: make([]cmdreg.Command, 0, len(reg.Commands))}
	cp.Commands = append(cp.Commands, reg.Commands...)
	return cp
}

func withoutSurfaceName(cmds []cmdreg.Command, surface, name string) []cmdreg.Command {
	out := make([]cmdreg.Command, 0, len(cmds))
	for _, c := range cmds {
		if c.Surface == surface && c.Name == name {
			continue
		}
		out = append(out, c)
	}
	return out
}
