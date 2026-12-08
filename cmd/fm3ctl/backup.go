package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// Backup/restore of preset slots.
//
// A backup is a directory of .syx dumps plus manifest.json; every entry carries
// the SHA-256 of the file it produced, so a restore can tell whether the slot
// still holds what was backed up. Restoring is dry-run unless --apply is given,
// and it backs up the slots it is about to overwrite first.

type backupEntry struct {
	Slot     int    `json:"slot"`
	File     string `json:"file"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Bytes    int    `json:"bytes"`
	CRCValid bool   `json:"crc_valid"`
}

type backupManifest struct {
	CreatedAt string        `json:"created_at"`
	Port      string        `json:"port,omitempty"`
	From      int           `json:"from"`
	To        int           `json:"to"`
	Entries   []backupEntry `json:"entries"`
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "preset"
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return out
}

// parseSlotRange accepts "12-40" or "7" and returns inclusive bounds.
func parseSlotRange(spec string) (int, int, error) {
	if spec == "" {
		return 0, 511, nil
	}
	if i := strings.IndexByte(spec, '-'); i > 0 {
		lo, err1 := strconv.Atoi(spec[:i])
		hi, err2 := strconv.Atoi(spec[i+1:])
		if err1 != nil || err2 != nil || lo < 0 || hi < lo || hi > 0x3FFE {
			return 0, 0, fmt.Errorf("bad slot range %q", spec)
		}
		return lo, hi, nil
	}
	n, err := strconv.Atoi(spec)
	if err != nil || n < 0 || n > 0x3FFE {
		return 0, 0, fmt.Errorf("bad slot %q", spec)
	}
	return n, n, nil
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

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
	from, to, err := parseSlotRange(slots)
	if err != nil {
		fail(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail(err)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	man := backupManifest{CreatedAt: time.Now().Format(time.RFC3339), From: from, To: to}
	done := map[int]bool{}
	if resume {
		if raw, err := os.ReadFile(manifestPath); err == nil {
			var prev backupManifest
			if json.Unmarshal(raw, &prev) == nil {
				for _, e := range prev.Entries {
					if _, statErr := os.Stat(filepath.Join(dir, e.File)); statErr == nil {
						man.Entries = append(man.Entries, e)
						done[e.Slot] = true
					}
				}
			}
		}
	}

	s := connect(quietLogger())
	defer s.Close()

	if port, perr := transport.Detect(); perr == nil {
		man.Port = port
	}

	failures := 0
	for slot := from; slot <= to; slot++ {
		if done[slot] {
			continue
		}
		d, err := s.RequestStoredDump(slot, 4*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slot %d: %v\n", slot, err)
			failures++
			continue
		}
		buf := dumpBytes(d)
		name := "<EMPTY>"
		crcOK := false
		if len(d.Chunks) > 0 {
			if n, nerr := patch.PresetName(d.Chunks[0].Payload); nerr == nil && n != "" {
				name = n
			}
			chunks := make([][]byte, 0, len(d.Chunks))
			for _, c := range d.Chunks {
				chunks = append(chunks, c.Payload)
			}
			if dec, derr := patch.DecodeRawPatch(chunks); derr == nil {
				crcOK = dec.CRCValid
			}
		}
		file := fmt.Sprintf("%03d-%s.syx", slot, sanitizeName(name))
		if err := os.WriteFile(filepath.Join(dir, file), buf, 0o644); err != nil {
			fail(err)
		}
		man.Entries = append(man.Entries, backupEntry{
			Slot: slot, File: file, Name: name, SHA256: sha256Hex(buf), Bytes: len(buf), CRCValid: crcOK,
		})
		fmt.Printf("%d %s (%d B, crc=%v)\n", slot, name, len(buf), crcOK)
	}
	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(manifestPath, append(raw, '\n'), 0o644); err != nil {
		fail(err)
	}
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
	rawMan, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		fail(err)
	}
	var man backupManifest
	if err := json.Unmarshal(rawMan, &man); err != nil {
		fail(err)
	}
	from, to, err := parseSlotRange(slots)
	if err != nil {
		fail(err)
	}
	wanted := make([]backupEntry, 0, len(man.Entries))
	for _, e := range man.Entries {
		if e.Slot >= from && e.Slot <= to {
			wanted = append(wanted, e)
		}
	}
	if len(wanted) == 0 {
		out(cmap{"error": "no entries in the requested slot range", "from": from, "to": to})
		os.Exit(1)
	}

	s := connect(quietLogger())
	defer s.Close()

	type planRow struct {
		Slot     int    `json:"slot"`
		File     string `json:"file"`
		Backup   string `json:"backup_name"`
		Current  string `json:"current_name"`
		Same     bool   `json:"already_identical"`
		Verified bool   `json:"verified,omitempty"`
		Error    string `json:"error,omitempty"`
	}
	rows := make([]planRow, 0, len(wanted))
	for _, e := range wanted {
		cur, cerr := s.RequestStoredDump(e.Slot, 4*time.Second)
		row := planRow{Slot: e.Slot, File: e.File, Backup: e.Name}
		if cerr == nil && cur != nil {
			curBytes := dumpBytes(cur)
			row.Same = sha256Hex(curBytes) == e.SHA256
			if len(cur.Chunks) > 0 {
				if n, nerr := patch.PresetName(cur.Chunks[0].Payload); nerr == nil && n != "" {
					row.Current = n
				}
			}
		}
		rows = append(rows, row)
	}
	if !apply {
		out(cmap{"dry_run": true, "dir": dir, "entries": rows,
			"note": "ничего не записано; добавьте --apply"})
		return
	}

	// Safety net: сохранить текущее состояние затрагиваемых слотов.
	pre := filepath.Join(dir, "pre-restore-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(pre, 0o755); err == nil {
		preMan := backupManifest{CreatedAt: time.Now().Format(time.RFC3339), From: from, To: to}
		for _, row := range rows {
			cur, cerr := s.RequestStoredDump(row.Slot, 4*time.Second)
			if cerr != nil {
				continue
			}
			buf := dumpBytes(cur)
			name := row.Current
			if name == "" {
				name = "<EMPTY>"
			}
			file := fmt.Sprintf("%03d-%s.syx", row.Slot, sanitizeName(name))
			if werr := os.WriteFile(filepath.Join(pre, file), buf, 0o644); werr != nil {
				fail(werr)
			}
			preMan.Entries = append(preMan.Entries, backupEntry{
				Slot: row.Slot, File: file, Name: name, SHA256: sha256Hex(buf), Bytes: len(buf),
			})
		}
		if raw, merr := json.MarshalIndent(preMan, "", "  "); merr == nil {
			_ = os.WriteFile(filepath.Join(pre, "manifest.json"), append(raw, '\n'), 0o644)
		}
	}

	for i := range rows {
		row := &rows[i]
		if row.Same {
			continue
		}
		path := filepath.Join(dir, row.File)
		rawFile, rerr := os.ReadFile(path)
		if rerr != nil {
			row.Error = rerr.Error()
			continue
		}
		pf, perr := preset.Parse(path)
		if perr != nil {
			row.Error = perr.Error()
			continue
		}
		want, werr := patch.DecodeRawPatch(chunkPayloads(pf))
		if werr != nil {
			row.Error = werr.Error()
			continue
		}
		dump, rterr := patch.RetargetDumpToEditBuffer(rawFile)
		if rterr != nil {
			row.Error = rterr.Error()
			continue
		}
		before, herr := s.EditBufferHash()
		if herr != nil {
			row.Error = herr.Error()
			continue
		}
		if _, lerr := s.LoadEditBuffer(device.SplitFrames(dump), device.LoadOptions{}); lerr != nil {
			row.Error = lerr.Error()
			continue
		}
		changed, werr2 := s.WaitEditBufferChange(before, 2*time.Second)
		if werr2 != nil {
			row.Error = werr2.Error()
			continue
		}
		if !changed {
			cur, rerr := s.EditBufferRaw()
			if rerr != nil || string(cur) != string(want.RawPatch) {
				row.Error = "UPLOAD_INERT: буфер не изменился, STORE не отправлен"
				continue
			}
		}
		storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(row.Slot & 0x7F), byte((row.Slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
		if serr := s.Send(0x01, storePayload); serr != nil {
			row.Error = serr.Error()
			continue
		}
		time.Sleep(900 * time.Millisecond)
		back, berr := s.RequestStoredDump(row.Slot, 4*time.Second)
		if berr != nil {
			row.Error = berr.Error()
			continue
		}
		got, gerr := patch.DecodeRawPatch(dumpChunks(back))
		if gerr != nil {
			row.Error = gerr.Error()
			continue
		}
		if string(got.RawPatch) != string(want.RawPatch) {
			row.Error = "READBACK_MISMATCH: слот не совпал с бэкапом"
			continue
		}
		row.Verified = true
	}
	out(cmap{"dir": dir, "pre_restore_backup": pre, "entries": rows})
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func dumpChunks(d *device.PresetDump) [][]byte {
	chunks := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		chunks = append(chunks, c.Payload)
	}
	return chunks
}

func chunkPayloads(p *preset.File) [][]byte {
	chunks := make([][]byte, 0, len(p.Chunks))
	for _, c := range p.Chunks {
		chunks = append(chunks, c.Payload)
	}
	return chunks
}

func dumpBytes(d *device.PresetDump) []byte {
	var buf []byte
	buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
	for _, c := range d.Chunks {
		buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
	}
	buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
	return buf
}

// wantPatchOf decodes a preset file's raw_patch (helper for the write path).
func wantPatchOf(p *preset.File) *patch.Decoded {
	dec, err := patch.DecodeRawPatch(chunkPayloads(p))
	if err != nil {
		fail(err)
	}
	return dec
}
