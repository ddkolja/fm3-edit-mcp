package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	backuppkg "github.com/nikolai/fm3-edit-mcp/internal/backup"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// Backup/restore of preset slots: flags and printing only — the engine lives in
// internal/backup so the MCP server can reuse it.

type backupOpts struct {
	dir     string
	slots   string
	resume  bool
	reclaim bool // --reclaim; the port takeover itself is read from os.Args by reclaimRequested
}

// parseBackupArgs parses `backup DIR [--slots A-B] [--resume] [--reclaim]`; flags
// and the DIR positional may come in any order. A token starting with "--" is
// always a flag, never the DIR.
func parseBackupArgs(args []string) (backupOpts, error) {
	var o backupOpts
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--slots":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return o, errors.New("--slots needs a value")
			}
			i++
			o.slots = args[i]
		case "--resume":
			o.resume = true
		case "--reclaim":
			o.reclaim = true
		default:
			if strings.HasPrefix(a, "--") {
				return o, fmt.Errorf("unknown argument %q", a)
			}
			o.dir = a
		}
	}
	return o, nil
}

// cmdBackup implements: fm3ctl backup DIR [--slots A-B] [--resume] [--reclaim]
func cmdBackup(args []string) {
	o, perr := parseBackupArgs(args)
	if perr != nil {
		fmt.Fprintln(os.Stderr, "error:", perr)
	}
	dir, slots, resume := o.dir, o.slots, o.resume
	if perr != nil || dir == "" {
		fmt.Fprintln(os.Stderr, "usage: fm3ctl backup DIR [--slots A-B] [--resume] [--reclaim]")
		os.Exit(2)
	}
	from, to, err := backuppkg.ParseSlotRange(slots)
	if err != nil {
		fail(err)
	}

	s := connect(quietLogger())
	defer s.Close()

	failures := 0
	man, err := backuppkg.RunWith(s, dir, from, to, backuppkg.Options{
		Resume: resume,
		OnEntry: func(e backuppkg.Entry) {
			fmt.Printf("%d %s (%d B, crc=%v)\n", e.Slot, e.Name, e.Bytes, e.CRCValid)
		},
		OnError: func(slot int, err error) {
			fmt.Fprintf(os.Stderr, "slot %d: %v\n", slot, err)
			failures++
		},
	})
	if err != nil {
		fail(err)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	out(cmap{"dir": dir, "from": from, "to": to, "entries": len(man.Entries), "failures": failures, "manifest": manifestPath})
	if failures > 0 {
		os.Exit(1)
	}
}

type restoreOpts struct {
	dir     string
	slots   string
	apply   bool
	reclaim bool // --reclaim; the port takeover itself is read from os.Args by reclaimRequested
}

// parseRestoreArgs parses `restore DIR [--slots A-B] [--apply] [--reclaim]`; flags
// and the DIR positional may come in any order. A token starting with "--" is
// always a flag, never the DIR (--apply is destructive, so a misread DIR matters).
func parseRestoreArgs(args []string) (restoreOpts, error) {
	var o restoreOpts
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--slots":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return o, errors.New("--slots needs a value")
			}
			i++
			o.slots = args[i]
		case "--apply":
			o.apply = true
		case "--reclaim":
			o.reclaim = true
		default:
			if strings.HasPrefix(a, "--") {
				return o, fmt.Errorf("unknown argument %q", a)
			}
			o.dir = a
		}
	}
	return o, nil
}

// cmdRestore implements: fm3ctl restore DIR [--slots A-B] [--apply] [--reclaim]
// Dry-run by default: prints what would change. With --apply it first backs up
// the slots it is about to overwrite (DIR/pre-restore-<ts>), then loads, stores
// and verifies every slot by readback.
func cmdRestore(args []string) {
	o, perr := parseRestoreArgs(args)
	if perr != nil {
		fmt.Fprintln(os.Stderr, "error:", perr)
	}
	dir, slots, apply := o.dir, o.slots, o.apply
	if perr != nil || dir == "" {
		fmt.Fprintln(os.Stderr, "usage: fm3ctl restore DIR [--slots A-B] [--apply] [--reclaim]")
		os.Exit(2)
	}
	from, to, err := backuppkg.ParseSlotRange(slots)
	if err != nil {
		fail(err)
	}

	s := connect(quietLogger())
	defer s.Close()

	rep, err := backuppkg.Restore(s, dir, from, to, apply)
	if errors.Is(err, backuppkg.ErrNoEntries) {
		out(cmap{"error": err.Error(), "from": from, "to": to})
		os.Exit(1)
	}
	if err != nil {
		fail(err)
	}
	if rep.DryRun {
		out(cmap{"dry_run": true, "dir": rep.Dir, "entries": rep.Entries,
			"note": "ничего не записано; добавьте --apply"})
		return
	}
	out(cmap{"dir": rep.Dir, "pre_restore_backup": rep.PreRestoreBackup, "entries": rep.Entries})
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func chunkPayloads(p *preset.File) [][]byte {
	chunks := make([][]byte, 0, len(p.Chunks))
	for _, c := range p.Chunks {
		chunks = append(chunks, c.Payload)
	}
	return chunks
}

// wantPatchOf decodes a preset file's raw_patch (helper for the write path).
func wantPatchOf(p *preset.File) *patch.Decoded {
	dec, err := patch.DecodeRawPatch(chunkPayloads(p))
	if err != nil {
		fail(err)
	}
	return dec
}
