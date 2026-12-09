// Package mcpserver exposes the FM3 device API as MCP tools (stdio transport).
//
// Every tool result carries an explicit status for the underlying protocol
// operation: hardware_verified / protocol_verified / experimental /
// unsupported. A tool that only managed to send bytes never reports success.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nikolai/fm3-edit-mcp/internal/backup"
	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
	"github.com/nikolai/fm3-edit-mcp/internal/safety"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// App owns the device session and shared state.
type App struct {
	Log     *slog.Logger
	Port    string
	mu      sync.Mutex
	session *device.Session
	link    *transport.SerialLink
	plans   *safety.Manager
	history []Event
}

// Event is one entry of the operation log.
type Event struct {
	At     time.Time `json:"at"`
	Tool   string    `json:"tool"`
	OK     bool      `json:"ok"`
	Detail string    `json:"detail"`
}

// New creates the application.
func New(log *slog.Logger, port string) *App {
	return &App{Log: log, Port: port, plans: safety.NewManager(5 * time.Minute)}
}

func (a *App) record(tool string, ok bool, detail string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.history = append(a.history, Event{At: time.Now(), Tool: tool, OK: ok, Detail: detail})
	if len(a.history) > 500 {
		a.history = a.history[len(a.history)-500:]
	}
}

// Connect opens the control channel. Returns DEVICE_BUSY when FM3-Edit holds it.
func (a *App) Connect() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session != nil {
		return nil
	}
	link, err := transport.Open(a.Port)
	if err != nil {
		return err
	}
	a.link = link
	a.Port = link.Name()
	a.session = device.NewSession(link, a.Log)
	return nil
}

// Disconnect closes the channel.
func (a *App) Disconnect() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session == nil {
		return nil
	}
	err := a.session.Close()
	a.session = nil
	a.link = nil
	return err
}

func (a *App) use() (*device.Session, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.session == nil {
		return nil, errors.New("NOT_CONNECTED: call fm3_connect first")
	}
	return a.session, nil
}

// ── tool input/output shapes ───────────────────────────────────────────────

type Empty struct{}

type ConnectIn struct {
	Port string `json:"port,omitempty" jsonschema:"serial device path; empty = auto-detect /dev/tty.usbmodem*"`
}

type Status struct {
	Connected  bool   `json:"connected"`
	Port       string `json:"port,omitempty"`
	Busy       bool   `json:"port_busy"`
	BusyHolder string `json:"busy_holder,omitempty"`
	SelfHeld   bool   `json:"self_held,omitempty"`
}

type SlotIn struct {
	Slot int `json:"slot" jsonschema:"stored preset slot 0..511"`
}

type DumpOut struct {
	Status   string         `json:"status"`
	Device   string         `json:"device"`
	Preset   int            `json:"slot"`
	Summary  preset.Summary `json:"summary,omitempty"`
	HeadHex  string         `json:"head_hex,omitempty"`
	Chunks   int            `json:"chunks"`
	BodySize int            `json:"body_bytes"`
	Name     string         `json:"name,omitempty"`
	CRCValid bool           `json:"crc_valid"`
	RawBytes int            `json:"raw_bytes,omitempty"`
	Note     string         `json:"note,omitempty"`
	RawB64   string         `json:"raw_syx_base64,omitempty"`
	SavedTo  string         `json:"saved_to,omitempty"`
}

type ExportIn struct {
	Slot      int    `json:"slot" jsonschema:"stored preset slot 0..511"`
	Path      string `json:"path" jsonschema:"absolute path for the .syx file"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

type ValidateIn struct {
	Path string `json:"path" jsonschema:"absolute path to a .syx file"`
}

type BackupIn struct {
	Slot int    `json:"slot" jsonschema:"stored preset slot"`
	Dir  string `json:"dir,omitempty" jsonschema:"backup directory; default ~/fm3-mcp-backups"`
}

type HistoryOut struct {
	Events []Event `json:"events"`
	Count  int     `json:"count"`
}

// Register wires all tools into the server.
func (a *App) Register(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "fm3_connect",
		Description: "Open the exclusive USB-CDC control channel. Returns DEVICE_BUSY if FM3-Edit/Fractal-Bot holds the port."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ConnectIn) (*mcp.CallToolResult, Status, error) {
			a.Port = in.Port
			if err := a.Connect(); err != nil {
				a.record("fm3_connect", false, err.Error())
				return nil, Status{}, err
			}
			a.record("fm3_connect", true, a.Port)
			return nil, a.status(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_disconnect", Description: "Release the serial port."},
		func(ctx context.Context, req *mcp.CallToolRequest, in Empty) (*mcp.CallToolResult, Status, error) {
			_ = a.Disconnect()
			return nil, a.status(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_get_connection_status", Description: "Connection state and who holds the port."},
		func(ctx context.Context, req *mcp.CallToolRequest, in Empty) (*mcp.CallToolResult, Status, error) {
			return nil, a.status(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_get_device_info", Description: "Model, grid, scenes, channels and protocol status per capability."},
		func(ctx context.Context, req *mcp.CallToolRequest, in Empty) (*mcp.CallToolResult, map[string]any, error) {
			return nil, a.deviceInfo(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_diagnostics", Description: "Port discovery, busy holder, protocol verification matrix."},
		func(ctx context.Context, req *mcp.CallToolRequest, in Empty) (*mcp.CallToolResult, map[string]any, error) {
			return nil, a.diagnostics(), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_read_stored_preset",
		Description: "Read a stored preset via fn=0x03 and return the .syx envelope summary. Read-only. Status: experimental on FM3 fw 13.00."},
		func(ctx context.Context, req *mcp.CallToolRequest, in SlotIn) (*mcp.CallToolResult, DumpOut, error) {
			s, err := a.use()
			if err != nil {
				return nil, DumpOut{}, err
			}
			d, err := s.RequestStoredDump(in.Slot, 3*time.Second)
			if d == nil {
				a.record("fm3_read_stored_preset", false, fmt.Sprint(err))
				return nil, DumpOut{}, err
			}
			out := DumpOut{Status: "hardware_verified", Device: "Fractal FM3", Preset: in.Slot, Chunks: len(d.Chunks)}
			for _, c := range d.Chunks {
				out.BodySize += len(c.Payload)
			}
			out.HeadHex = fmt.Sprintf("% x", sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload))
			out.Summary = dumpSummary(d)
			if len(d.Chunks) > 0 {
				chunks := make([][]byte, 0, len(d.Chunks))
				for _, c := range d.Chunks {
					chunks = append(chunks, c.Payload)
				}
				if dec, decErr := patch.DecodeRawPatch(chunks); decErr == nil {
					out.CRCValid = dec.CRCValid
					out.RawBytes = len(dec.RawPatch)
					out.Name, _ = patch.PresetName(chunks[0])
				}
			}
			a.record("fm3_read_stored_preset", err == nil, fmt.Sprintf("slot=%d chunks=%d", in.Slot, len(d.Chunks)))
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_export_syx",
		Description: "Read a stored preset and write it to a .syx file (fn=0x03 -> 0x77/0x78/0x79). Read-only on the device."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ExportIn) (*mcp.CallToolResult, DumpOut, error) {
			s, err := a.use()
			if err != nil {
				return nil, DumpOut{}, err
			}
			if in.Path == "" {
				return nil, DumpOut{}, errors.New("path required")
			}
			if _, statErr := os.Stat(in.Path); statErr == nil && !in.Overwrite {
				return nil, DumpOut{}, errors.New("FILE_EXISTS: pass overwrite=true")
			}
			d, err := s.RequestStoredDump(in.Slot, 3*time.Second)
			if d == nil || d.Head.Payload == nil {
				a.record("fm3_export_syx", false, fmt.Sprint(err))
				return nil, DumpOut{}, fmt.Errorf("no dump: %v", err)
			}
			var buf []byte
			buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
			for _, c := range d.Chunks {
				buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
			}
			if d.Footer.Payload != nil {
				buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
			} else {
				return nil, DumpOut{}, device.ErrIncompleteDump
			}
			if dir := filepath.Dir(in.Path); dir != "" {
				_ = os.MkdirAll(dir, 0o755)
			}
			if err := os.WriteFile(in.Path, buf, 0o644); err != nil {
				return nil, DumpOut{}, err
			}
			a.record("fm3_export_syx", true, in.Path)
			out := DumpOut{Status: "hardware_verified", Device: "Fractal FM3", Preset: in.Slot,
				Chunks: len(d.Chunks), Summary: dumpSummary(d), SavedTo: in.Path}
			out.BodySize = out.Summary.BodyBytes
			out.HeadHex = out.Summary.HeadHex
			if len(d.Chunks) > 0 {
				chunks := make([][]byte, 0, len(d.Chunks))
				for _, c := range d.Chunks {
					chunks = append(chunks, c.Payload)
				}
				if dec, decErr := patch.DecodeRawPatch(chunks); decErr == nil {
					out.CRCValid = dec.CRCValid
					out.RawBytes = len(dec.RawPatch)
					out.Name, _ = patch.PresetName(chunks[0])
				}
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_validate_syx",
		Description: "Offline validation of a .syx preset file: framing, checksums, envelope completeness. Refuses firmware/system dumps."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ValidateIn) (*mcp.CallToolResult, map[string]any, error) {
			f, err := preset.Parse(in.Path)
			if err != nil {
				a.record("fm3_validate_syx", false, err.Error())
				return nil, map[string]any{"valid": false, "error": err.Error()}, nil
			}
			a.record("fm3_validate_syx", true, in.Path)
			return nil, map[string]any{"valid": true, "summary": f.Summarize()}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_backup_preset",
		Description: "Copy a stored preset to a timestamped .syx in the backup directory (read-only on the device)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in BackupIn) (*mcp.CallToolResult, map[string]any, error) {
			s, err := a.use()
			if err != nil {
				return nil, nil, err
			}
			dir := in.Dir
			if dir == "" {
				home, _ := os.UserHomeDir()
				dir = filepath.Join(home, "fm3-mcp-backups")
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, nil, err
			}
			d, err := s.RequestStoredDump(in.Slot, 3*time.Second)
			if d == nil || d.Footer.Payload == nil {
				a.record("fm3_backup_preset", false, fmt.Sprint(err))
				return nil, map[string]any{"ok": false, "error": fmt.Sprint(err)}, nil
			}
			var buf []byte
			buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
			for _, c := range d.Chunks {
				buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
			}
			buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
			path := filepath.Join(dir, fmt.Sprintf("slot%03d-%s.syx", in.Slot, time.Now().Format("20060102-150405")))
			if err := os.WriteFile(path, buf, 0o644); err != nil {
				return nil, nil, err
			}
			a.record("fm3_backup_preset", true, path)
			return nil, map[string]any{"ok": true, "path": path, "bytes": len(buf)}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_prepare_save",
		Description: "Phase 1 of a guarded save: validates the source .syx, reads the target slot, writes a backup and returns a plan plus confirmation token. Pins both sides by SHA-256. Performs no write."},
		func(ctx context.Context, req *mcp.CallToolRequest, in PrepareSaveIn) (*mcp.CallToolResult, safety.Plan, error) {
			plan, err := a.PrepareSave(in)
			if err != nil {
				a.record("fm3_prepare_save", false, err.Error())
				return nil, safety.Plan{}, err
			}
			return nil, plan, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_save_preset",
		Description: "Phase 2 of a guarded save: re-verifies source and target against the plan, sends 0x77/0x78/0x79, STOREs, reads the slot back and reports raw_equal. Success is only claimed from the readback."},
		func(ctx context.Context, req *mcp.CallToolRequest, in SaveIn) (*mcp.CallToolResult, SaveOut, error) {
			out, err := a.SavePreset(in.Token)
			if err != nil {
				a.record("fm3_save_preset", false, err.Error())
				return nil, out, err
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_apply_recipe",
		Description: "Apply a declarative recipe to a stored slot and return the diff (name_before, name_after, changed_fields). Dry run by default: nothing is written. With dry_run=false the result goes through the guarded save path (backup + SHA-256 pins + STORE + readback), never a bare STORE."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ApplyRecipeIn) (*mcp.CallToolResult, ApplyRecipeOut, error) {
			out, err := a.ApplyRecipe(in)
			if err != nil {
				a.record("fm3_apply_recipe", false, err.Error())
				return nil, out, err
			}
			a.record("fm3_apply_recipe", true, fmt.Sprintf("slot=%d dry_run=%t changed=%d status=%s", in.Slot, out.DryRun, len(out.ChangedFields), out.Status))
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_create_from_donor",
		Description: "Create a preset in a target slot from a donor slot plus a declarative recipe. Preview by default: the donor is read, the recipe applied offline and the diff returned with nothing written. With apply=true the applied image goes through the guarded save path against target_slot (backup, SHA-256 pins, STORE, readback); success is only claimed from the readback."},
		func(ctx context.Context, req *mcp.CallToolRequest, in CreateFromDonorIn) (*mcp.CallToolResult, CreateFromDonorOut, error) {
			out, err := a.CreateFromDonor(in)
			if err != nil {
				a.record("fm3_create_from_donor", false, err.Error())
				return nil, out, err
			}
			a.record("fm3_create_from_donor", true, fmt.Sprintf("donor=%d target=%d apply=%t changed=%d status=%s", in.DonorSlot, in.TargetSlot, in.Apply, len(out.ChangedFields), out.Status))
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_backup_slots",
		Description: "Back up stored slots from..to (0..511) to dir as .syx files plus manifest.json with SHA-256 per slot. Reads only; no STORE, no edit-buffer write. resume=true reuses an existing manifest and skips slots whose file is still present."},
		func(ctx context.Context, req *mcp.CallToolRequest, in BackupSlotsIn) (*mcp.CallToolResult, BackupSlotsOut, error) {
			out, err := a.BackupSlots(in)
			if err != nil {
				return nil, out, err
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_restore_slots",
		Description: "Restore slots from..to from a dir written by fm3_backup_slots. Dry run by default (apply=false): reads the manifest and current slots and reports the diff, nothing is written. With apply=true it first copies the affected slots to dir/pre-restore-<ts>, then loads, STOREs and verifies each changed slot by readback."},
		func(ctx context.Context, req *mcp.CallToolRequest, in RestoreSlotsIn) (*mcp.CallToolResult, RestoreSlotsOut, error) {
			out, err := a.RestoreSlots(in)
			if err != nil {
				return nil, out, err
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_get_operation_history", Description: "Recent tool invocations with outcome."},
		func(ctx context.Context, req *mcp.CallToolRequest, in Empty) (*mcp.CallToolResult, HistoryOut, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			out := make([]Event, len(a.history))
			copy(out, a.history)
			return nil, HistoryOut{Events: out, Count: len(out)}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_list_params",
		Description: "Offline parameter catalog (no device): rows with block, knob, param_id, symbol, label, encoding, display range and status. Filter by block and to rows writable by name (usable_only)."},
		a.listParams)

	mcp.AddTool(s, &mcp.Tool{Name: "fm3_list_commands",
		Description: "Offline command registry (no device): every CLI and MCP command with args, device/write flags, status and summary. Filter by surface cli|mcp."},
		a.listCommands)
}

// ── fm3_apply_recipe ───────────────────────────────────────────────────────
//
// ApplyRecipe computes a preset change without touching the device state: the
// slot is read, the recipe is applied to a copy of its raw_patch and the result
// is diffed against what the device holds. The diff vocabulary is fixed and
// sorted, so two runs over the same input always produce the same list:
//
//	name                          preset name
//	amp.channel<N>.type           amp block, channel 0..3, catalog type name
//	amp.channel<N>.<knob>         drive | bass | mid | treble | presence | master
//	params[<Block>:<index>]      one parameter word of a block channel (legacy index)
//	params[<Block>.<knob>]       one catalog-addressed knob of a block channel
//	scene[<n>].channel[<Block>]   scene channel assignment (A..D)
//	scene[<n>].bypass[<Block>]    scene bypass flag (true/false)

// ApplyRecipeIn is the fm3_apply_recipe request.
//
// DryRun is a pointer so an omitted field can never be read as "write": the
// default is a dry run.
type ApplyRecipeIn struct {
	Slot   int           `json:"slot" jsonschema:"stored preset slot 0..511 the recipe is applied to"`
	Recipe recipe.Recipe `json:"recipe" jsonschema:"declarative preset change (name, amp, params, scenes)"`
	DryRun *bool         `json:"dry_run,omitempty" jsonschema:"default true: compute the diff only, nothing is written"`
	Dir    string        `json:"dir,omitempty" jsonschema:"backup directory for a real run; default ~/fm3-mcp-backups"`
}

// FieldChange is one entry of the recipe diff.
type FieldChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// ApplyRecipeOut is the fm3_apply_recipe result.
type ApplyRecipeOut struct {
	Status        string        `json:"status"`
	Slot          int           `json:"slot"`
	DryRun        bool          `json:"dry_run"`
	NameBefore    string        `json:"name_before"`
	NameAfter     string        `json:"name_after"`
	ChangedFields []string      `json:"changed_fields"`
	Changes       []FieldChange `json:"changes,omitempty"`
	Save          *SaveOut      `json:"save,omitempty"`
	// Load, StoreMs and ReadbackMs mirror the save path's timings so the apply
	// path reports them at the top level too; a dry run leaves them zero.
	Load       LoadInfo `json:"load"`
	StoreMs    int64    `json:"store_ms"`
	ReadbackMs int64    `json:"readback_ms"`
	Note       string   `json:"note,omitempty"`
}

// ApplyRecipe reads the slot, applies the recipe offline and reports the diff.
// A bad recipe or an unknown amp type fails with the recipe's own error text
// (validation message, UNKNOWN_TYPE) before anything is written.
func (a *App) ApplyRecipe(in ApplyRecipeIn) (ApplyRecipeOut, error) {
	dry := true
	if in.DryRun != nil {
		dry = *in.DryRun
	}
	out := ApplyRecipeOut{Slot: in.Slot, DryRun: dry, ChangedFields: []string{}}
	if in.Slot < 0 || in.Slot > 511 {
		return out, errors.New("slot out of range 0..511")
	}
	// The recipe arrives as a typed value, which skips the format's validation;
	// re-parse it so a bad recipe fails with the same text the CLI reports
	// (channel 0..3, scene 0..7, values 0..10).
	rawRecipe, err := json.Marshal(in.Recipe)
	if err != nil {
		return out, fmt.Errorf("recipe: %w", err)
	}
	rec, err := recipe.Parse(bytes.NewReader(rawRecipe))
	if err != nil {
		return out, fmt.Errorf("recipe: %w", err)
	}
	s, err := a.use()
	if err != nil {
		return out, err
	}
	before, nameBefore, err := a.slotRaw(s, in.Slot)
	if err != nil {
		return out, fmt.Errorf("cannot read slot %d: %w", in.Slot, err)
	}
	if before.Empty {
		return out, fmt.Errorf("EMPTY_PATCH: slot %d carries no preset body", in.Slot)
	}
	// Apply on a copy: recipe.Apply never modifies the buffer it is given.
	afterRaw, err := recipe.Apply(before.RawPatch, rec)
	if err != nil {
		return out, err
	}
	nameAfter, afterBody, err := framedBody(afterRaw, in.Slot)
	if err != nil {
		return out, err
	}
	out.NameBefore = nameBefore
	out.NameAfter = nameAfter
	out.Changes = diffRecipe(before.Body, afterBody, rec, nameBefore, nameAfter)
	for _, c := range out.Changes {
		out.ChangedFields = append(out.ChangedFields, c.Field)
	}
	if dry {
		out.Status = "dry_run"
		out.Note = "nothing was written: dry_run is the default and this call only computed the diff"
		return out, nil
	}
	// Real run: never a bare STORE. The applied image is handed to the guarded
	// save path, which backs the slot up, pins both sides by SHA-256 and only
	// claims success from the readback.
	res, err := a.writeRecipe(in.Slot, afterRaw, in.Dir)
	if err != nil {
		out.Status = "write_failed"
		out.Note = err.Error()
		return out, err
	}
	out.Save = &res
	out.Load = res.Load
	out.StoreMs = res.StoreMs
	out.ReadbackMs = res.ReadbackMs
	out.Status = res.Status
	if !res.OK {
		out.Note = "the dump was sent but the readback did not confirm it"
	}
	return out, nil
}

// writeRecipe saves an applied raw_patch through the guarded save machinery:
// the image is framed into a .syx in a temp directory, then PrepareSave (backup
// + SHA-256 pins) and SavePreset (STORE + readback) run unchanged.
func (a *App) writeRecipe(slot int, rawPatch []byte, dir string) (SaveOut, error) {
	res, _, _, err := a.writeApplied(slot, rawPatch, dir)
	return res, err
}

// writeApplied stages an applied raw_patch as a .syx in a temp directory and
// runs the guarded save unchanged, reporting the prepare step and the write
// step separately so callers can account for both phases.
func (a *App) writeApplied(slot int, rawPatch []byte, dir string) (SaveOut, time.Duration, time.Duration, error) {
	dump, err := patch.BuildDump(rawPatch, slot)
	if err != nil {
		return SaveOut{}, 0, 0, err
	}
	tmp, err := os.MkdirTemp("", "fm3-recipe-")
	if err != nil {
		return SaveOut{}, 0, 0, err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, fmt.Sprintf("slot%03d-recipe.syx", slot))
	if err := os.WriteFile(src, dump, 0o644); err != nil {
		return SaveOut{}, 0, 0, err
	}
	prepStart := time.Now()
	plan, err := a.PrepareSave(PrepareSaveIn{TargetSlot: slot, Source: src, Dir: dir})
	prep := time.Since(prepStart)
	if err != nil {
		return SaveOut{}, prep, 0, fmt.Errorf("prepare: %w", err)
	}
	saveStart := time.Now()
	res, err := a.SavePreset(plan.Token)
	return res, prep, time.Since(saveStart), err
}

// ── fm3_create_from_donor ──────────────────────────────────────────────────

// CreateFromDonorIn is the fm3_create_from_donor request.
//
// Apply is a plain bool on purpose: only an explicit true reaches the write
// path, so an omitted field can never be read as "write".
type CreateFromDonorIn struct {
	DonorSlot  int           `json:"donor_slot" jsonschema:"stored slot whose preset is the starting point (0..511)"`
	TargetSlot int           `json:"target_slot" jsonschema:"stored slot that will be overwritten (0..511); must differ from donor_slot"`
	Recipe     recipe.Recipe `json:"recipe" jsonschema:"declarative preset change applied to the donor before it is written"`
	Apply      bool          `json:"apply" jsonschema:"default false: compute the diff only, nothing is written"`
	Dir        string        `json:"dir,omitempty" jsonschema:"backup directory for a real run; default ~/fm3-mcp-backups"`
}

// CreateFromDonorOut is the fm3_create_from_donor result.
//
// LoadMs times the guarded prepare step (stage the .syx, read the target, back
// it up, pin both sides) - it is not the wire load. The wire load is reported
// in Load with its own split (mode, acked, frames, probe/ack/pacing/settle ms),
// StoreMs is the STORE-send to readback-match interval and ReadbackMs the final
// verification dump. All three are zero on a preview.
type CreateFromDonorOut struct {
	Status        string      `json:"status"`
	OK            bool        `json:"ok"`
	TargetSlot    int         `json:"target_slot"`
	BackupPath    string      `json:"backup_path,omitempty"`
	NameBefore    string      `json:"name_before"`
	NameAfter     string      `json:"name_after"`
	ChangedFields []string    `json:"changed_fields"`
	Readback      ReadbackOut `json:"readback"`
	Load          LoadInfo    `json:"load"`
	LoadMs        int64       `json:"load_ms"`
	StoreMs       int64       `json:"store_ms"`
	ReadbackMs    int64       `json:"readback_ms"`
}

// CreateFromDonor reads the donor slot, applies the recipe offline and, with
// apply=true, writes the result to target_slot through the guarded save path.
// A bad recipe or an unknown amp type fails with the recipe's own error text
// (validation message, UNKNOWN_TYPE) before anything is written.
//
// The preview (apply=false) is the diff of the donor against the same donor
// with the recipe applied: name_before is the donor's name, name_after the
// applied one, changed_fields the sorted vocabulary diffRecipe produces.
func (a *App) CreateFromDonor(in CreateFromDonorIn) (CreateFromDonorOut, error) {
	out := CreateFromDonorOut{TargetSlot: in.TargetSlot, ChangedFields: []string{}}
	if in.DonorSlot < 0 || in.DonorSlot > 511 {
		return out, errors.New("donor_slot out of range 0..511")
	}
	if in.TargetSlot < 0 || in.TargetSlot > 511 {
		return out, errors.New("target_slot out of range 0..511")
	}
	if in.DonorSlot == in.TargetSlot {
		return out, fmt.Errorf("donor_slot and target_slot are both %d: a create needs two different slots", in.DonorSlot)
	}
	// The recipe arrives as a typed value, which skips the format's validation;
	// re-parse it so a bad recipe fails with the same text the CLI reports.
	rawRecipe, err := json.Marshal(in.Recipe)
	if err != nil {
		return out, fmt.Errorf("recipe: %w", err)
	}
	rec, err := recipe.Parse(bytes.NewReader(rawRecipe))
	if err != nil {
		return out, fmt.Errorf("recipe: %w", err)
	}
	s, err := a.use()
	if err != nil {
		return out, err
	}
	donor, nameBefore, err := a.slotRaw(s, in.DonorSlot)
	if err != nil {
		return out, fmt.Errorf("cannot read donor slot %d: %w", in.DonorSlot, err)
	}
	if donor.Empty {
		return out, fmt.Errorf("EMPTY_PATCH: donor slot %d carries no preset body", in.DonorSlot)
	}
	// Apply on a copy: recipe.Apply never modifies the buffer it is given.
	afterRaw, err := recipe.Apply(donor.RawPatch, rec)
	if err != nil {
		return out, err
	}
	nameAfter, afterBody, err := framedBody(afterRaw, in.TargetSlot)
	if err != nil {
		return out, err
	}
	out.NameBefore = nameBefore
	out.NameAfter = nameAfter
	for _, c := range diffRecipe(donor.Body, afterBody, rec, nameBefore, nameAfter) {
		out.ChangedFields = append(out.ChangedFields, c.Field)
	}
	if !in.Apply {
		out.Status = "dry_run"
		return out, nil
	}
	// Real run: never a bare STORE. The applied donor image is handed to the
	// same guarded save path fm3_apply_recipe uses, addressed to target_slot.
	res, prep, _, err := a.writeApplied(in.TargetSlot, afterRaw, in.Dir)
	out.LoadMs = prep.Milliseconds()
	out.Load = res.Load
	out.StoreMs = res.StoreMs
	out.ReadbackMs = res.ReadbackMs
	out.BackupPath = res.BackupPath
	out.Readback = res.Readback
	// Success is readback only.
	out.OK = res.Readback.Read && res.Readback.RawEqual
	out.Status = res.Status
	if err != nil {
		return out, err
	}
	if !out.OK && out.Status == "verified_by_readback" {
		out.Status = "verify_failed"
	}
	return out, nil
}

// framedBody re-frames an applied raw_patch into a .syx dump and decodes it the
// way the device reader does, returning the preset name and the body. This also
// proves the applied image still forms a legal 8-chunk preset.
func framedBody(rawPatch []byte, slot int) (string, []byte, error) {
	dump, err := patch.BuildDump(rawPatch, slot)
	if err != nil {
		return "", nil, err
	}
	f, err := preset.ParseBytes("applied", dump)
	if err != nil {
		return "", nil, fmt.Errorf("applied preset does not frame: %w", err)
	}
	if len(f.Chunks) == 0 {
		return "", nil, errors.New("applied preset carries no chunks")
	}
	name, _ := patch.PresetName(f.Chunks[0].Payload)
	payloads := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		payloads = append(payloads, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(payloads)
	if err != nil {
		return "", nil, err
	}
	return name, dec.Body, nil
}

// diffRecipe reports the recipe's fields whose before and after values differ.
// Only fields the recipe addressed are inspected, so the list is a description
// of the request, not of every byte that moved in the image.
func diffRecipe(before, after []byte, rec recipe.Recipe, nameBefore, nameAfter string) []FieldChange {
	var out []FieldChange
	add := func(field, b, a string) {
		if b == a {
			return
		}
		out = append(out, FieldChange{Field: field, Before: b, After: a})
	}
	add("name", nameBefore, nameAfter)
	bBody, aBody := body.Decode(before), body.Decode(after)
	if rec.Amp != nil {
		ch := rec.Amp.Channel
		b, _ := ampChannel(bBody, ch)
		a, _ := ampChannel(aBody, ch)
		pre := fmt.Sprintf("amp.channel%d.", ch)
		add(pre+"type", b.Type, a.Type)
		add(pre+"drive", knob(b.Drive), knob(a.Drive))
		add(pre+"bass", knob(b.Bass), knob(a.Bass))
		add(pre+"mid", knob(b.Mid), knob(a.Mid))
		add(pre+"treble", knob(b.Treble), knob(a.Treble))
		add(pre+"presence", knob(b.Presence), knob(a.Presence))
		add(pre+"master", knob(b.Master), knob(a.Master))
	}
	for _, p := range rec.Params {
		if p.Knob != "" {
			bv, okB, av, okA := catalogKnobDiff(before, after, p)
			if !okB || !okA {
				continue
			}
			add(fmt.Sprintf("params[%s.%s]", p.Block, p.Knob), bv, av)
			continue
		}
		index := 0
		if p.Index != nil {
			index = *p.Index
		}
		bv, okB := blockParam(before, bBody, p.Block, p.Channel, index)
		av, okA := blockParam(after, aBody, p.Block, p.Channel, index)
		if !okB || !okA {
			continue
		}
		add(fmt.Sprintf("params[%s:%d]", p.Block, index), knob(bv), knob(av))
	}
	for _, s := range rec.Scenes {
		for block := range s.Channels {
			add(fmt.Sprintf("scene[%d].channel[%s]", s.Scene, block),
				sceneChannel(bBody, block, s.Scene), sceneChannel(aBody, block, s.Scene))
		}
		for block := range s.Bypass {
			add(fmt.Sprintf("scene[%d].bypass[%s]", s.Scene, block),
				sceneBypass(bBody, block, s.Scene), sceneBypass(aBody, block, s.Scene))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Field < out[j].Field })
	return out
}

// knob renders a 0..10 display value at the resolution the device shows.
func knob(v float64) string { return fmt.Sprintf("%.2f", v) }

func findBlock(b body.Body, name string) (body.Block, bool) {
	for _, blk := range b.Blocks {
		if blk.Block == name {
			return blk, true
		}
	}
	return body.Block{}, false
}

func ampChannel(b body.Body, ch int) (body.ChannelData, bool) {
	if ch < 0 || ch > 3 {
		return body.ChannelData{}, false
	}
	blk, ok := findBlock(b, "Amp")
	if !ok {
		return body.ChannelData{}, false
	}
	c, ok := blk.Channels[string("ABCD"[ch])]
	return c, ok
}

// blockParam reads one parameter word of a block channel straight from the
// decompressed body, using the same offset arithmetic as body.ApplyParams.
func blockParam(bodyBytes []byte, b body.Body, name string, ch, index int) (float64, bool) {
	blk, ok := findBlock(b, name)
	if !ok || ch < 0 || ch > 3 || index < 0 {
		return 0, false
	}
	off := blk.ParamsOffset + ch*blk.Cols*2 + index*2
	if off < 0 || off+1 >= len(bodyBytes) {
		return 0, false
	}
	v := int(bodyBytes[off]) | int(bodyBytes[off+1])<<8
	return float64(v) / 65535.0 * 10.0, true
}

// catalogKnobDiff reads one knob-addressed param out of the before and after
// bodies and renders both in the catalog row's display units.
func catalogKnobDiff(before, after []byte, p recipe.ParamSpec) (string, bool, string, bool) {
	cat, err := catalog.Default()
	if err != nil {
		return "", false, "", false
	}
	cp, err := cat.Lookup(p.Block, p.Knob)
	if err != nil {
		return "", false, "", false
	}
	cb, ok := cat.Block(p.Block)
	if !ok {
		return "", false, "", false
	}
	bBlocks := body.FindBlocks(before, cb.Cols)
	aBlocks := body.FindBlocks(after, cb.Cols)
	if len(bBlocks) != 1 || len(aBlocks) != 1 {
		return "", false, "", false
	}
	bRaw, errB := body.GetParamRaw(before, bBlocks[0], p.Channel, cp.ParamID)
	aRaw, errA := body.GetParamRaw(after, aBlocks[0], p.Channel, cp.ParamID)
	if errB != nil || errA != nil {
		return "", false, "", false
	}
	bv, okB := catalogKnobValue(cp, bRaw)
	av, okA := catalogKnobValue(cp, aRaw)
	return bv, okB, av, okA
}

// catalogKnobValue renders one raw word in the catalog row's display units;
// enums are ordinals and print as integers.
func catalogKnobValue(p catalog.Param, raw uint16) (string, bool) {
	v, err := catalog.Decode(p, raw)
	if err != nil {
		return "", false
	}
	if p.Encoding == catalog.EncEnum {
		return fmt.Sprintf("%d", int(v)), true
	}
	return knob(v), true
}

func sceneChannel(b body.Body, name string, scene int) string {
	blk, ok := findBlock(b, name)
	if !ok || scene < 0 || scene >= len(blk.SceneChannels) {
		return ""
	}
	return blk.SceneChannels[scene]
}

func sceneBypass(b body.Body, name string, scene int) string {
	blk, ok := findBlock(b, name)
	if !ok || scene < 0 || scene >= len(blk.SceneBypass) {
		return ""
	}
	if blk.SceneBypass[scene] {
		return "true"
	}
	return "false"
}

func (a *App) status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := Status{Connected: a.session != nil, Port: a.Port}
	port := a.Port
	if port == "" {
		port, _ = transport.Detect()
	}
	// When this server owns the port, lsof reports our own PID as the holder:
	// that is not a conflict, and surfacing it as port_busy made every caller
	// believe the device was taken by FM3-Edit.
	if a.session != nil {
		st.SelfHeld = true
		if a.Port == "" {
			st.Port = port
		}
		return st
	}
	if port != "" {
		busy, holder := transport.IsBusy(port)
		st.Busy = busy
		st.BusyHolder = holder
		if a.Port == "" && !busy {
			st.Port = port
		}
	}
	return st
}

func (a *App) deviceInfo() map[string]any {
	return map[string]any{
		"device":     "Fractal FM3",
		"model_byte": "0x11",
		"transport":  "USB-CDC serial (/dev/tty.usbmodem*)",
		"firmware":   "13.00 (observed in FM3-Edit; not yet read over serial)",
		"grid":       map[string]int{"rows": 4, "cols": 12},
		"scenes":     8,
		"channels":   []string{"A", "B", "C", "D"},
		"operations": map[string]string{
			"sysex_framing":        "hardware_verified",
			"checksum_xor7":        "hardware_verified",
			"request_stored_dump":  "hardware_verified",
			"request_edit_buffer":  "hardware_verified",
			"write_host_to_device": "hardware_verified (fm3ctl clone: raw_equal after STORE)",
			"store_fn01_sub26":     "hardware_verified",
			"set_amp_type_sub09":   "hardware_verified (effect 58, param 6)",
			"set_continuous_sub52": "hardware_verified (float32 display/10)",
			"scene_channel_write":  "hardware_verified (fn=0x0C scene, fn=0x0B channel, then STORE)",
			"cabinet_bank_cab":     "hardware_verified (param 0 = bank, param 4 = cab index, sub 0x09)",
			"syx_import":           "implemented: fm3_prepare_save + fm3_save_preset, verified by readback on the emulator",
		},
	}
}

func (a *App) diagnostics() map[string]any {
	st := a.status()
	port, _ := transport.Detect()
	out := map[string]any{
		"status":         st,
		"detected_port":  port,
		"planned_port":   a.Port,
		"tools":          []string{"fm3_connect", "fm3_disconnect", "fm3_get_connection_status", "fm3_get_device_info", "fm3_diagnostics", "fm3_read_stored_preset", "fm3_export_syx", "fm3_validate_syx", "fm3_backup_preset", "fm3_prepare_save", "fm3_save_preset", "fm3_apply_recipe", "fm3_create_from_donor", "fm3_backup_slots", "fm3_restore_slots", "fm3_get_operation_history"},
		"write_enabled":  true,
		"write_path":     "fm3_prepare_save (plan + backup + SHA-256) -> fm3_save_preset (write + STORE + readback compare)",
		"version":        Version,
		"go":             "1.27",
		"serial_backend": "go.bug.st/serial",
	}
	return out
}

// ── fm3_backup_slots / fm3_restore_slots ───────────────────────────────────

// BackupSlotsIn is the fm3_backup_slots request.
type BackupSlotsIn struct {
	Dir    string `json:"dir" jsonschema:"destination directory for .syx files and manifest.json; empty = ~/fm3-mcp-backups"`
	From   int    `json:"from" jsonschema:"first stored preset slot 0..511 (inclusive)"`
	To     int    `json:"to" jsonschema:"last stored preset slot 0..511 (inclusive)"`
	Resume bool   `json:"resume,omitempty" jsonschema:"default false: skip slots whose .syx already exists and reuse the existing manifest"`
}

// BackupSlotsOut is the fm3_backup_slots result: the manifest fields plus where
// the backup landed. It mirrors backup.Manifest field for field.
type BackupSlotsOut struct {
	CreatedAt  string         `json:"created_at"`
	Port       string         `json:"port,omitempty"`
	From       int            `json:"from"`
	To         int            `json:"to"`
	Entries    []backup.Entry `json:"entries"`
	Dir        string         `json:"dir"`
	BackupPath string         `json:"backup_path"`
}

// RestoreSlotsIn is the fm3_restore_slots request.
//
// Apply defaults to false: an omitted field can never mean "write".
type RestoreSlotsIn struct {
	Dir   string `json:"dir" jsonschema:"directory written by fm3_backup_slots (holds manifest.json)"`
	From  int    `json:"from" jsonschema:"first stored preset slot 0..511 (inclusive)"`
	To    int    `json:"to" jsonschema:"last stored preset slot 0..511 (inclusive)"`
	Apply bool   `json:"apply,omitempty" jsonschema:"default false: dry run, nothing is written; true loads, STOREs and verifies every changed slot"`
}

// RestoreSlotsOut is the fm3_restore_slots result: the report fields plus the
// number of slots verified by readback.
type RestoreSlotsOut struct {
	Dir              string       `json:"dir"`
	PreRestoreBackup string       `json:"pre_restore_backup,omitempty"`
	DryRun           bool         `json:"dry_run,omitempty"`
	Entries          []backup.Row `json:"entries"`
	Verified         int          `json:"verified_count"`
}

const (
	slotMin = 0
	slotMax = 511
)

func checkSlotRange(from, to int) error {
	if from < slotMin || from > slotMax || to < slotMin || to > slotMax {
		return fmt.Errorf("slot range %d..%d out of bounds: slots are %d..%d", from, to, slotMin, slotMax)
	}
	if from > to {
		return fmt.Errorf("from (%d) is greater than to (%d)", from, to)
	}
	return nil
}

// BackupSlots dumps stored slots from..to through internal/backup, sharing the
// already-open session. Read-only on the device: no STORE is sent.
func (a *App) BackupSlots(in BackupSlotsIn) (BackupSlotsOut, error) {
	dir := in.Dir
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "fm3-mcp-backups")
	}
	out := BackupSlotsOut{Dir: dir, BackupPath: dir}
	if err := checkSlotRange(in.From, in.To); err != nil {
		a.record("fm3_backup_slots", false, err.Error())
		return out, err
	}
	s, err := a.use()
	if err != nil {
		a.record("fm3_backup_slots", false, err.Error())
		return out, err
	}
	man, err := backup.RunWith(s, dir, in.From, in.To, backup.Options{Resume: in.Resume})
	out.CreatedAt, out.Port, out.From, out.To, out.Entries = man.CreatedAt, man.Port, man.From, man.To, man.Entries
	out.BackupPath = filepath.Join(dir, "manifest.json")
	if err != nil {
		a.record("fm3_backup_slots", false, err.Error())
		return out, err
	}
	a.record("fm3_backup_slots", true, fmt.Sprintf("dir=%s from=%d to=%d entries=%d", dir, in.From, in.To, len(man.Entries)))
	return out, nil
}

// RestoreSlots reads DIR/manifest.json through internal/backup. It performs no
// write unless in.Apply is set; the session is shared, never re-opened.
func (a *App) RestoreSlots(in RestoreSlotsIn) (RestoreSlotsOut, error) {
	out := RestoreSlotsOut{Dir: in.Dir, DryRun: !in.Apply}
	if err := checkSlotRange(in.From, in.To); err != nil {
		a.record("fm3_restore_slots", false, err.Error())
		return out, err
	}
	s, err := a.use()
	if err != nil {
		a.record("fm3_restore_slots", false, err.Error())
		return out, err
	}
	rep, err := backup.Restore(s, in.Dir, in.From, in.To, in.Apply)
	out.Dir, out.PreRestoreBackup, out.DryRun, out.Entries = rep.Dir, rep.PreRestoreBackup, rep.DryRun, rep.Entries
	for _, row := range rep.Entries {
		if row.Verified {
			out.Verified++
		}
	}
	if err != nil {
		a.record("fm3_restore_slots", false, err.Error())
		return out, err
	}
	a.record("fm3_restore_slots", true, fmt.Sprintf("dir=%s from=%d to=%d apply=%t rows=%d verified=%d", in.Dir, in.From, in.To, in.Apply, len(rep.Entries), out.Verified))
	return out, nil
}

// Version is the build version.
const Version = "0.2.0"

// Serve runs the stdio MCP server.
func (a *App) Serve(ctx context.Context) error {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fm3-edit-mcp", Version: Version}, &mcp.ServerOptions{Logger: a.Log})
	a.Register(srv)
	return srv.Run(ctx, &mcp.StdioTransport{})
}

// MarshalJSONForTest keeps json import used in builds without tools.
var _ = json.Marshal
