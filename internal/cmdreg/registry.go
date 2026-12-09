// Package cmdreg is the machine-readable inventory of the fm3ctl commands and
// the MCP tools internal/mcpserver exposes.
//
// The rows live in the embedded commands.json. Tests in cmd/fm3ctl and
// internal/mcpserver compare the registry with the real code (the top-level
// `switch cmd` cases via go/ast and the tools (*App).Register adds via a live
// in-memory MCP session), so a command added without a row fails those tests.
//
// Convention: Device means some invocation opens the serial port (CLI
// connect()) or needs an open MCP session; Writes means some invocation can
// send a device-mutating frame (load, STORE, param, switch, scene). Local file
// output alone (dump, backup, setamp, patch, validate) sets neither.
package cmdreg

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"
)

// SchemaVersion is the only registry schema this package understands.
const SchemaVersion = 1

const (
	SurfaceCLI = "cli"
	SurfaceMCP = "mcp"
)

// statuses are the allowed values of Command.Status.
var statuses = []string{"hardware_verified", "offline", "diagnostic", "research"}

// commandKeys is the exact key set of one row, in the order errors report it.
var commandKeys = []string{"surface", "name", "args", "device", "writes", "status", "summary"}

//go:embed commands.json
var commandsJSON []byte

// Command is one row: a CLI command or an MCP tool.
type Command struct {
	// Surface selects the command family: SurfaceCLI or SurfaceMCP.
	Surface string `json:"surface"` // cli | mcp
	// Name is the `case` string of the CLI dispatcher or the MCP tool name.
	Name string `json:"name"`
	// Args is a human-readable argument sketch ("SLOT FILE", "{slot}");
	// it is empty only for commands that take no arguments.
	Args string `json:"args"`
	// Device is true when some documented invocation opens the serial port
	// (CLI connect()) or needs an open MCP session (App.use()). It is the
	// superset for conditional cases: `create` is true because --from and
	// --apply open the port even though a --file preview does not, and
	// `restore` / fm3_restore_slots are true because a dry run still connects
	// to read the target. False means no invocation touches the device.
	Device bool `json:"device"`
	// Writes is true when some invocation can send a device-mutating frame
	// (load, STORE, param, switch, scene), including guarded paths whose
	// default is a dry run (restore/fm3_restore_slots, fm3_apply_recipe,
	// fm3_create_from_donor). Writing local files only (dump, backup, setamp,
	// patch, validate) does not count.
	Writes bool `json:"writes"`
	// Status is the evidence level for the command as a whole:
	// hardware_verified (the underlying wire operation is confirmed by device
	// readback, not every derived name - see the summary), offline (no device),
	// diagnostic (probes/tools), research (experimental).
	Status string `json:"status"` // hardware_verified | offline | diagnostic | research
	// Summary is one English line: what the command does, its defaults, and
	// any caveat an agent needs before calling it.
	Summary string `json:"summary"`
}

// Registry is the decoded commands.json.
type Registry struct {
	Schema   int       `json:"schema"` // 1
	Commands []Command `json:"commands"`
}

var (
	defaultOnce     sync.Once
	defaultRegistry *Registry
	defaultErr      error
)

// Default parses the embedded commands.json once and returns the same
// read-only registry on every call, with the same error.
func Default() (*Registry, error) {
	defaultOnce.Do(func() {
		defaultRegistry, defaultErr = parse(commandsJSON)
	})
	return defaultRegistry, defaultErr
}

// parse decodes data strictly: unknown fields, trailing data, a row that does
// not carry exactly the seven contract keys, and any Validate violation are
// errors. The first word of each error is an UPPER_SNAKE code.
func parse(data []byte) (*Registry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Registry
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("CMDREG_DECODE: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("CMDREG_TRAILING: unexpected data after the registry")
	}
	if err := checkRawKeys(data); err != nil {
		return nil, err
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// checkRawKeys enforces the exact row shape. A missing key and an unknown key
// are both rejected, so a typo cannot silently default a field to false/""
// because encoding/json ignores unknown names.
func checkRawKeys(data []byte) error {
	var raw struct {
		Commands []map[string]json.RawMessage `json:"commands"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("CMDREG_KEYS: %w", err)
	}
	allowed := make(map[string]bool, len(commandKeys))
	for _, k := range commandKeys {
		allowed[k] = true
	}
	for i, row := range raw.Commands {
		for k := range row {
			if !allowed[k] {
				return fmt.Errorf("CMDREG_KEYS: command %d (%s) has unknown key %q", i, rawString(row["name"]), k)
			}
		}
		for _, k := range commandKeys {
			v, ok := row[k]
			if !ok {
				return fmt.Errorf("CMDREG_KEYS: command %d (%s) is missing key %q", i, rawString(row["name"]), k)
			}
			// encoding/json maps null onto the zero value, so a null field
			// would silently become false/"" and pass Validate. Reject it:
			// a row must state every value explicitly.
			if string(bytes.TrimSpace(v)) == "null" {
				return fmt.Errorf("CMDREG_KEYS: command %d (%s) has null value for key %q", i, rawString(row["name"]), k)
			}
		}
	}
	return nil
}

func rawString(v json.RawMessage) string {
	var s string
	if err := json.Unmarshal(v, &s); err != nil || s == "" {
		return "?"
	}
	return s
}

// Validate checks the registry invariants: schema 1, known surface and status
// values, non-empty name and summary, and unique (surface,name) pairs.
func (r *Registry) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("CMDREG_SCHEMA: schema must be %d, got %d", SchemaVersion, r.Schema)
	}
	if len(r.Commands) == 0 {
		return fmt.Errorf("CMDREG_EMPTY: registry has no commands")
	}
	seen := make(map[string]bool, len(r.Commands))
	for i, c := range r.Commands {
		if c.Surface != SurfaceCLI && c.Surface != SurfaceMCP {
			return fmt.Errorf("CMDREG_SURFACE: command %d: surface %q must be cli or mcp", i, c.Surface)
		}
		if c.Name == "" {
			return fmt.Errorf("CMDREG_NAME: command %d: empty name", i)
		}
		if c.Summary == "" {
			return fmt.Errorf("CMDREG_SUMMARY: %s %s: empty summary", c.Surface, c.Name)
		}
		if !validStatus(c.Status) {
			return fmt.Errorf("CMDREG_STATUS: %s %s: status %q must be one of %v", c.Surface, c.Name, c.Status, statuses)
		}
		key := c.Surface + "\x00" + c.Name
		if seen[key] {
			return fmt.Errorf("CMDREG_DUPLICATE: %s %s appears more than once", c.Surface, c.Name)
		}
		seen[key] = true
	}
	return nil
}

func validStatus(s string) bool {
	for _, v := range statuses {
		if s == v {
			return true
		}
	}
	return false
}

// Names returns the sorted command names of one surface; nil when the surface
// has no rows.
func (r *Registry) Names(surface string) []string {
	var names []string
	for _, c := range r.Commands {
		if c.Surface == surface {
			names = append(names, c.Name)
		}
	}
	sort.Strings(names)
	return names
}
