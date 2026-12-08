// Package backup saves FM3 preset slots to a directory and restores them.
//
// A backup is a directory of .syx dumps plus manifest.json; every entry carries
// the SHA-256 of the file it produced, so a restore can tell whether the slot
// still holds what was backed up. Restoring is dry-run unless asked to apply,
// and it backs up the slots it is about to overwrite first.
//
// The package never opens the serial port: the caller owns the *device.Session,
// which keeps the whole engine testable against internal/emulator.
package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// Entry is one slot in a manifest.
type Entry struct {
	Slot     int    `json:"slot"`
	File     string `json:"file"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256"`
	Bytes    int    `json:"bytes"`
	CRCValid bool   `json:"crc_valid"`
}

// Manifest is DIR/manifest.json. The JSON schema must stay as it is: published
// backups are read back by Restore and by other tools.
type Manifest struct {
	CreatedAt string  `json:"created_at"`
	Port      string  `json:"port,omitempty"`
	From      int     `json:"from"`
	To        int     `json:"to"`
	Entries   []Entry `json:"entries"`
}

// Row is one restore decision for one slot.
type Row struct {
	Slot     int    `json:"slot"`
	File     string `json:"file"`
	Backup   string `json:"backup_name"`
	Current  string `json:"current_name"`
	Same     bool   `json:"already_identical"`
	Verified bool   `json:"verified,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Report is the outcome of Restore.
type Report struct {
	Dir              string `json:"dir"`
	PreRestoreBackup string `json:"pre_restore_backup,omitempty"`
	DryRun           bool   `json:"dry_run,omitempty"`
	Entries          []Row  `json:"entries"`
}

// ErrNoEntries means the manifest holds nothing inside the requested range.
var ErrNoEntries = errors.New("no entries in the requested slot range")

// DetectPort finds the device port for the manifest. It is a variable so tests
// can run without a host device attached.
var DetectPort = transport.Detect

// Options carries the CLI switches that are not part of the slot geometry.
type Options struct {
	// Resume reuses DIR/manifest.json and skips slots whose file still exists.
	Resume bool
	// OnEntry is called for every slot that was dumped and written.
	OnEntry func(Entry)
	// OnError is called for a slot whose dump failed; the slot is left out of
	// the manifest and the run continues.
	OnError func(slot int, err error)
}

// Run backs up slots from..to into dst (inclusive).
func Run(s *device.Session, dst string, from, to int) (Manifest, error) {
	return RunWith(s, dst, from, to, Options{})
}

// RunWith is Run with the CLI switches. The manifest is written on success and
// on per-slot failures; an error means the backup could not be produced at all.
func RunWith(s *device.Session, dst string, from, to int, opts Options) (Manifest, error) {
	if s == nil {
		return Manifest{}, errors.New("backup: nil session")
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return Manifest{}, err
	}
	manifestPath := filepath.Join(dst, "manifest.json")
	man := Manifest{CreatedAt: time.Now().Format(time.RFC3339), From: from, To: to}
	done := map[int]bool{}
	if opts.Resume {
		if raw, err := os.ReadFile(manifestPath); err == nil {
			var prev Manifest
			if json.Unmarshal(raw, &prev) == nil {
				for _, e := range prev.Entries {
					if _, statErr := os.Stat(filepath.Join(dst, e.File)); statErr == nil {
						man.Entries = append(man.Entries, e)
						done[e.Slot] = true
					}
				}
			}
		}
	}
	if port, err := DetectPort(); err == nil {
		man.Port = port
	}

	for slot := from; slot <= to; slot++ {
		if done[slot] {
			continue
		}
		d, err := s.RequestStoredDump(slot, 4*time.Second)
		if err != nil {
			if opts.OnError != nil {
				opts.OnError(slot, err)
			}
			continue
		}
		buf := dumpBytes(d)
		name := "<EMPTY>"
		crcOK := false
		if len(d.Chunks) > 0 {
			if n, nerr := patch.PresetName(d.Chunks[0].Payload); nerr == nil && n != "" {
				name = n
			}
			if dec, derr := patch.DecodeRawPatch(dumpChunks(d)); derr == nil {
				crcOK = dec.CRCValid
			}
		}
		file := fmt.Sprintf("%03d-%s.syx", slot, SanitizeName(name))
		if err := os.WriteFile(filepath.Join(dst, file), buf, 0o644); err != nil {
			return Manifest{}, err
		}
		e := Entry{Slot: slot, File: file, Name: name, SHA256: sha256Hex(buf), Bytes: len(buf), CRCValid: crcOK}
		man.Entries = append(man.Entries, e)
		if opts.OnEntry != nil {
			opts.OnEntry(e)
		}
	}

	raw, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return Manifest{}, err
	}
	if err := os.WriteFile(manifestPath, append(raw, '\n'), 0o644); err != nil {
		return Manifest{}, err
	}
	return man, nil
}

// Restore reads DIR/manifest.json for slots from..to. It is dry-run (reads only)
// unless apply is set; applying first copies the affected slots into
// DIR/pre-restore-<ts>, then loads, stores and verifies every changed slot by
// readback.
func Restore(s *device.Session, dir string, from, to int, apply bool) (Report, error) {
	if s == nil {
		return Report{}, errors.New("backup: nil session")
	}
	rawMan, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return Report{}, err
	}
	var man Manifest
	if err := json.Unmarshal(rawMan, &man); err != nil {
		return Report{}, err
	}
	wanted := make([]Entry, 0, len(man.Entries))
	for _, e := range man.Entries {
		if e.Slot >= from && e.Slot <= to {
			wanted = append(wanted, e)
		}
	}
	if len(wanted) == 0 {
		return Report{}, ErrNoEntries
	}

	rows := make([]Row, 0, len(wanted))
	for _, e := range wanted {
		cur, cerr := s.RequestStoredDump(e.Slot, 4*time.Second)
		row := Row{Slot: e.Slot, File: e.File, Backup: e.Name}
		if cerr == nil && cur != nil {
			row.Same = sha256Hex(dumpBytes(cur)) == e.SHA256
			if len(cur.Chunks) > 0 {
				if n, nerr := patch.PresetName(cur.Chunks[0].Payload); nerr == nil && n != "" {
					row.Current = n
				}
			}
		}
		rows = append(rows, row)
	}

	rep := Report{Dir: dir, DryRun: !apply, Entries: rows}
	if !apply {
		return rep, nil
	}

	// Safety net: keep the current state of every slot this restore touches.
	pre := filepath.Join(dir, "pre-restore-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(pre, 0o755); err == nil {
		preMan := Manifest{CreatedAt: time.Now().Format(time.RFC3339), From: from, To: to}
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
			file := fmt.Sprintf("%03d-%s.syx", row.Slot, SanitizeName(name))
			if werr := os.WriteFile(filepath.Join(pre, file), buf, 0o644); werr != nil {
				return Report{}, werr
			}
			preMan.Entries = append(preMan.Entries, Entry{
				Slot: row.Slot, File: file, Name: name, SHA256: sha256Hex(buf), Bytes: len(buf),
			})
		}
		if raw, merr := json.MarshalIndent(preMan, "", "  "); merr == nil {
			_ = os.WriteFile(filepath.Join(pre, "manifest.json"), append(raw, '\n'), 0o644)
		}
		rep.PreRestoreBackup = pre
	}

	for i := range rows {
		row := &rows[i]
		if row.Same {
			continue
		}
		if err := restoreSlot(s, dir, row); err != nil {
			row.Error = err.Error()
			continue
		}
		row.Verified = true
	}
	return rep, nil
}

// restoreSlot loads one backed-up file into the edit buffer, stores it into its
// slot and verifies the readback.
func restoreSlot(s *device.Session, dir string, row *Row) error {
	path := filepath.Join(dir, row.File)
	rawFile, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pf, err := preset.Parse(path)
	if err != nil {
		return err
	}
	want, err := patch.DecodeRawPatch(chunkPayloads(pf))
	if err != nil {
		return err
	}
	dump, err := patch.RetargetDumpToEditBuffer(rawFile)
	if err != nil {
		return err
	}
	before, err := s.EditBufferHash()
	if err != nil {
		return err
	}
	if _, err := s.LoadEditBuffer(device.SplitFrames(dump), device.LoadOptions{}); err != nil {
		return err
	}
	changed, err := s.WaitEditBufferChange(before, 2*time.Second)
	if err != nil {
		return err
	}
	if !changed {
		cur, rerr := s.EditBufferRaw()
		if rerr != nil || string(cur) != string(want.RawPatch) {
			return errors.New("UPLOAD_INERT: буфер не изменился, STORE не отправлен")
		}
	}
	storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(row.Slot & 0x7F), byte((row.Slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	if err := s.Send(0x01, storePayload); err != nil {
		return err
	}
	ok, err := WaitStoredMatch(s, row.Slot, want.RawPatch, 4*time.Second)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("READBACK_MISMATCH: слот не совпал с бэкапом")
	}
	return nil
}

// SanitizeName turns a preset name into a safe file-name fragment.
func SanitizeName(s string) string {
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

// ParseSlotRange accepts "12-40" or "7" and returns inclusive bounds.
func ParseSlotRange(spec string) (int, int, error) {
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

func dumpChunks(d *device.PresetDump) [][]byte {
	if d == nil {
		return nil
	}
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
