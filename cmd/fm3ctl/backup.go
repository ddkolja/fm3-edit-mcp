package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	backuppkg "github.com/nikolai/fm3-edit-mcp/internal/backup"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

// Backup/restore of preset slots: flags and printing only — the engine lives in
// internal/backup so the MCP server can reuse it.

// cmdBackup implements: fm3ctl backup DIR [--slots A-B] [--resume]
func cmdBackup(args []string) {
	dir := ""
	slots := ""
	resume := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--slots":
			i++
			if i < len(args) {
				slots = args[i]
			}
		case "--resume":
			resume = true
		default:
			dir = args[i]
		}
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "usage: fm3ctl backup DIR [--slots A-B] [--resume]")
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

// cmdRestore implements: fm3ctl restore DIR [--slots A-B] [--apply]
// Dry-run by default: prints what would change. With --apply it first backs up
// the slots it is about to overwrite (DIR/pre-restore-<ts>), then loads, stores
// and verifies every slot by readback.
func cmdRestore(args []string) {
	dir := ""
	slots := ""
	apply := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--slots":
			i++
			if i < len(args) {
				slots = args[i]
			}
		case "--apply":
			apply = true
		default:
			dir = args[i]
		}
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "usage: fm3ctl restore DIR [--slots A-B] [--apply]")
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
