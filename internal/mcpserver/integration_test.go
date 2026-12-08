package mcpserver_test

import (
	"bufio"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestStdioHandshake launches the built server and performs the MCP
// initialize + tools/list handshake the way a real client does.
func TestStdioHandshake(t *testing.T) {
	bin, err := filepath.Abs("../../bin/fm3-edit-mcp")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	enc := json.NewEncoder(stdin)
	dec := json.NewDecoder(bufio.NewReader(stdout))

	send := func(v map[string]any) { _ = enc.Encode(v) }

	send(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "integration", "version": "1"},
		},
	})
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	deadline := time.After(10 * time.Second)
	gotInit := false
	for !gotInit {
		select {
		case <-deadline:
			t.Fatal("no initialize response")
		default:
		}
		var msg map[string]json.RawMessage
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		var id float64
		_ = json.Unmarshal(msg["id"], &id)
		if int(id) == 1 {
			gotInit = true
		}
	}

	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	deadline = time.After(10 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no tools/list response")
		default:
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		var id float64
		_ = json.Unmarshal(msg.ID, &id)
		if int(id) != 2 {
			continue
		}
		if len(msg.Result.Tools) < 10 {
			t.Fatalf("expected >=10 tools, got %d", len(msg.Result.Tools))
		}
		names := map[string]bool{}
		for _, tl := range msg.Result.Tools {
			names[tl.Name] = true
		}
		for _, want := range []string{"fm3_connect", "fm3_diagnostics", "fm3_read_stored_preset", "fm3_prepare_save", "fm3_save_preset"} {
			if !names[want] {
				t.Fatalf("missing tool %s (have %v)", want, names)
			}
		}
		return
	}
}
