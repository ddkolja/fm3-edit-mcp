// Save path: two-phase guarded write of a .syx preset into a stored slot.
//
// The sequence mirrors the only path verified on FM3 hardware (fw 13.00):
//
//	0x77 head -> 8 x 0x78 chunks -> 0x79 footer -> STORE (fn=0x01, sub=0x26)
//
// and the result is never reported as success on bytes sent alone: the slot is
// read back and the decoded raw_patch is compared.
package mcpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/safety"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// PrepareSaveIn is the phase-1 request.
type PrepareSaveIn struct {
	TargetSlot int    `json:"target_slot" jsonschema:"stored slot that will be overwritten (0..511)"`
	Source     string `json:"source" jsonschema:"absolute path to the .syx file whose preset will be written"`
	Dir        string `json:"dir,omitempty" jsonschema:"backup directory; default ~/fm3-mcp-backups"`
}

// SaveIn is the phase-2 request.
type SaveIn struct {
	Token string `json:"token" jsonschema:"confirmation token from fm3_prepare_save"`
}

// ReadbackOut is the verification half of a save.
type ReadbackOut struct {
	Read       bool   `json:"read"`
	Name       string `json:"name,omitempty"`
	CRCsValid  bool   `json:"crc_valid"`
	RawBytes   int    `json:"raw_bytes"`
	BodyBytes  int    `json:"body_bytes"`
	RawEqual   bool   `json:"raw_equal"`
	BodyEqual  bool   `json:"body_equal"`
	MatchError string `json:"match_error,omitempty"`
}

// LoadInfo reports how the edit-buffer load went on the wire, plus where its
// time went. ProbeMs is the header ack round-trip, AckMs the summed waits for
// frames 2..N, PacingMs the summed chunk-gap sleeps and SettleMs the final
// settle before the result is reported; all four come from device.LoadResult
// and are zero when the load was skipped (nothing went on the wire).
type LoadInfo struct {
	Mode     string `json:"mode,omitempty"`
	Acked    bool   `json:"acked"`
	Frames   int    `json:"frames"`
	Refusal  string `json:"refusal,omitempty"`
	ProbeMs  int64  `json:"probe_ms"`
	AckMs    int64  `json:"ack_ms"`
	PacingMs int64  `json:"pacing_ms"`
	SettleMs int64  `json:"settle_ms"`
}

// LoadModeSkippedIdentical is reported when the edit buffer already held exactly
// the source preset, so no dump frame was sent at all (Acked stays false and
// Frames 0: nothing went on the wire). STORE and the readback still run, and ok
// is still decided by the readback alone.
const LoadModeSkippedIdentical = "skipped_identical"

// SaveOut is the phase-2 result.
//
// StoreMs is the STORE-send to readback-match interval (the unit's silent
// commit window dominates a save), ReadbackMs the final verification dump.
// Load carries the load's own split; on a skipped_identical save it reports the
// mode with zeroed counters and timings.
type SaveOut struct {
	Status       string      `json:"status"`
	OK           bool        `json:"ok"`
	TargetSlot   int         `json:"target_slot"`
	TargetName   string      `json:"target_name,omitempty"`
	Source       string      `json:"source,omitempty"`
	SourceName   string      `json:"source_name,omitempty"`
	BackupPath   string      `json:"backup_path,omitempty"`
	WrittenBytes int         `json:"written_bytes"`
	Load         LoadInfo    `json:"load"`
	StoreSent    bool        `json:"store_sent"`
	StoreSlot    int         `json:"store_slot"`
	StoreMs      int64       `json:"store_ms"`
	Readback     ReadbackOut `json:"readback"`
	ReadbackMs   int64       `json:"readback_ms"`
	Note         string      `json:"note,omitempty"`
}

// ErrUploadInert means the device accepted the dump bytes but did not load them
// into the edit buffer, so a following STORE would persist whatever the buffer
// already held (a different preset). Measured on FM3 fw 13.00: the edit-buffer
// hash is identical before and after a 0x77/0x78/0x79 upload.
var ErrUploadInert = errors.New("UPLOAD_INERT: the device ignored the preset upload; STORE was not sent and nothing was written")

// ErrStoreNotCommitted means the STORE frame went out but the target slot never
// read back as the written preset within the polling window. Live FM3 fw 13.00
// commits a STORE asynchronously, so a fixed sleep is either too short (a
// premature readback reports a stale preset) or needlessly long.
var ErrStoreNotCommitted = errors.New("STORE_NOT_COMMITTED: the slot never matched the written preset within the timeout")

// AttachSession wires a session over an already-open link. Tests use this with
// the in-memory emulator; production code goes through Connect().
func (a *App) AttachSession(link transport.Link) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.session = device.NewSession(link, a.Log)
	a.link = nil
}

// editBufferHash fingerprints the working buffer; the unit answers fn=0x03 for
// 0x3FFF with the buffer image. This is the honest test of whether a load
// reached the device (fn=0x43 is a different structure and does not follow it).
func editBufferHash(s *device.Session) (string, error) {
	return s.EditBufferHash()
}

// ── shared helpers ─────────────────────────────────────────────────────────

// slotRaw reads a stored slot and returns its decoded container plus the
// preset name (decoded from the first chunk, the only place the name lives).
func (a *App) slotRaw(s *device.Session, slot int) (*patch.Decoded, string, error) {
	return a.slotRawWithin(s, slot, 3*time.Second)
}

// slotRawWithin is slotRaw with an explicit dump timeout, so the STORE poller
// can keep every read inside its window.
func (a *App) slotRawWithin(s *device.Session, slot int, timeout time.Duration) (*patch.Decoded, string, error) {
	d, err := s.RequestStoredDump(slot, timeout)
	if err != nil {
		return nil, "", err
	}
	if d == nil || d.Footer.Payload == nil {
		return nil, "", device.ErrIncompleteDump
	}
	chunks := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		chunks = append(chunks, c.Payload)
	}
	if len(chunks) == 0 {
		return nil, "", device.ErrIncompleteDump
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		return nil, "", err
	}
	name, _ := patch.PresetName(chunks[0])
	return dec, name, nil
}

// waitStoredMatch polls the stored slot every 100 ms until its decoded
// raw_patch equals want, or the timeout elapses. A timeout returns (false, nil)
// so the caller can report verify_failed; an error is returned only when the
// device cannot be read at all (no usable dump came back on any poll).
func (a *App) waitStoredMatch(s *device.Session, slot int, want []byte, timeout time.Duration) (bool, error) {
	const pollInterval = 100 * time.Millisecond
	if len(want) == 0 {
		return false, errors.New("waitStoredMatch: empty expected raw_patch")
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	readsOK := false
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		// Keep every read inside the polling window; 500 ms is ample for an
		// 8-chunk stored dump while still allowing several retries.
		readTimeout := 500 * time.Millisecond
		if remaining < readTimeout {
			readTimeout = remaining
		}
		got, _, err := a.slotRawWithin(s, slot, readTimeout)
		if err != nil {
			lastErr = err
		} else {
			readsOK = true
			if string(got.RawPatch) == string(want) {
				return true, nil
			}
		}
		if pause := time.Until(deadline); pause > 0 {
			if pause > pollInterval {
				pause = pollInterval
			}
			time.Sleep(pause)
		}
	}
	if !readsOK && lastErr != nil {
		return false, lastErr
	}
	return false, nil
}

// fileRaw parses a .syx file and returns its decoded container and name.
func fileRaw(path string) (*patch.Decoded, string, error) {
	f, err := preset.Parse(path)
	if err != nil {
		return nil, "", err
	}
	if len(f.Chunks) != 8 {
		return nil, "", fmt.Errorf("preset must carry 8 chunks, got %d", len(f.Chunks))
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		return nil, "", err
	}
	if dec.Empty {
		return nil, "", errors.New("source preset is empty")
	}
	if !dec.CRCValid {
		return nil, "", fmt.Errorf("source preset CRC mismatch: stored=%04x computed=%04x", dec.StoredCRC, dec.ComputedCRC)
	}
	name, _ := patch.PresetName(chunks[0])
	return dec, name, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func dumpBytes(d *device.PresetDump) []byte {
	var buf []byte
	buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
	for _, c := range d.Chunks {
		buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
	}
	if d.Footer.Payload != nil {
		buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
	}
	return buf
}

// dumpSummary describes a received dump from the frames themselves, so callers
// never see zeroed counters when the device actually returned 8 chunks.
func dumpSummary(d *device.PresetDump) preset.Summary {
	sum := preset.Summary{
		ModelByte: fmt.Sprintf("0x%02X", d.Head.Model),
		HeadHex:   fmt.Sprintf("% x", sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)),
		Chunks:    len(d.Chunks),
	}
	if len(d.Chunks) > 0 {
		sum.ChunkLength = len(d.Chunks[0].Payload)
	}
	for _, c := range d.Chunks {
		sum.BodyBytes += len(c.Payload)
	}
	if d.Footer.Payload != nil {
		sum.FooterHex = fmt.Sprintf("% x", sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload))
	}
	sum.ByteLength = len(dumpBytes(d))
	return sum
}

// ── phase 1 ────────────────────────────────────────────────────────────────

// PrepareSave reads the target slot, pins both sides by hash, writes a backup
// and returns a plan with a confirmation token. It performs no write.
func (a *App) PrepareSave(in PrepareSaveIn) (safety.Plan, error) {
	if in.Source == "" {
		return safety.Plan{}, errors.New("source .syx path required")
	}
	if in.TargetSlot < 0 || in.TargetSlot > 511 {
		return safety.Plan{}, errors.New("target slot out of range 0..511")
	}
	src, srcName, err := fileRaw(in.Source)
	if err != nil {
		return safety.Plan{}, fmt.Errorf("source: %w", err)
	}
	s, err := a.use()
	if err != nil {
		return safety.Plan{}, err
	}
	tgt, tgtName, err := a.slotRaw(s, in.TargetSlot)
	if err != nil {
		return safety.Plan{}, fmt.Errorf("cannot read target slot: %w", err)
	}
	// Full .syx backup of the slot we are about to overwrite.
	d, err := s.RequestStoredDump(in.TargetSlot, 3*time.Second)
	if err != nil || d == nil || d.Footer.Payload == nil {
		return safety.Plan{}, fmt.Errorf("cannot back up target slot: %v", err)
	}
	dir := in.Dir
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "fm3-mcp-backups")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return safety.Plan{}, err
	}
	bpath := filepath.Join(dir, fmt.Sprintf("pre-save-slot%03d-%s.syx", in.TargetSlot, time.Now().Format("20060102-150405")))
	if err := os.WriteFile(bpath, dumpBytes(d), 0o644); err != nil {
		return safety.Plan{}, err
	}
	plan, err := a.plans.Prepare(safety.Plan{
		TargetSlot:   in.TargetSlot,
		TargetName:   tgtName,
		BufferSlot:   in.TargetSlot, // identity of the source is carried by SourceSHA256
		BufferName:   srcName,
		BackupPath:   bpath,
		Fingerprint:  sha256Hex(tgt.RawPatch),
		SourcePath:   in.Source,
		SourceSHA256: sha256Hex(src.RawPatch),
		TargetSHA256: sha256Hex(tgt.RawPatch),
		Note:         "phase 1 only: no write performed",
	})
	if err != nil {
		return safety.Plan{}, err
	}
	a.record("fm3_prepare_save", true, fmt.Sprintf("slot=%d source=%s backup=%s", in.TargetSlot, in.Source, bpath))
	return plan, nil
}

// ── phase 2 ────────────────────────────────────────────────────────────────

// SavePreset performs the guarded write: verify source and target still match
// the plan, send the dump, STORE, read the slot back and compare.
func (a *App) SavePreset(token string) (SaveOut, error) {
	out := SaveOut{Status: "hardware_unverified", Note: "write sequence verified on FM3 fw 13.00 via fm3ctl; this MCP path awaits a live readback"}
	plan, err := a.plans.Peek(token)
	if err != nil {
		return out, err
	}
	out.TargetSlot = plan.TargetSlot
	out.TargetName = plan.TargetName
	out.Source = plan.SourcePath
	out.SourceName = plan.BufferName
	out.BackupPath = plan.BackupPath

	src, _, err := fileRaw(plan.SourcePath)
	if err != nil {
		return out, fmt.Errorf("source changed: %w", err)
	}
	if sha256Hex(src.RawPatch) != plan.SourceSHA256 {
		return out, safety.ErrStateChanged
	}
	s, err := a.use()
	if err != nil {
		return out, err
	}
	cur, _, err := a.slotRaw(s, plan.TargetSlot)
	if err != nil {
		return out, fmt.Errorf("cannot re-read target slot: %w", err)
	}
	if sha256Hex(cur.RawPatch) != plan.TargetSHA256 {
		return out, safety.ErrStateChanged
	}
	if _, err := a.plans.Confirm(token, plan.BufferName, plan.BufferSlot); err != nil {
		return out, err
	}

	// A dump into a buffer that already holds exactly this preset is pure cost:
	// measured on FM3 fw 13.00 it buys nothing and only delays the STORE, so the
	// "copy my current preset to another slot" case skips the ~1.2 s load and
	// goes straight to STORE. The result is still only trusted from the readback.
	// An unreadable buffer (empty unit, garbage reply) never skips: it loads.
	bufRaw, bufErr := s.EditBufferRaw()
	if bufErr == nil && string(bufRaw) == string(src.RawPatch) {
		out.Load = LoadInfo{Mode: LoadModeSkippedIdentical}
		out.Note = "edit buffer already held this preset; the load was skipped"
	} else {
		// A load must be addressed to the edit buffer (7F 7F). The dump is taken from
		// the source file verbatim and only its header is rewritten: rebuilding the
		// frames from raw_patch loses the device's own chunk prefixes and the unit
		// then refuses every chunk with result 0x11 (image size incorrect).
		rawFile, err := os.ReadFile(plan.SourcePath)
		if err != nil {
			return out, err
		}
		dump, err := patch.RetargetDumpToEditBuffer(rawFile)
		if err != nil {
			return out, err
		}
		bufBefore, err := editBufferHash(s)
		if err != nil {
			return out, fmt.Errorf("cannot fingerprint the edit buffer: %w", err)
		}
		loadRes, loadErr := s.LoadEditBuffer(device.SplitFrames(dump), device.LoadOptions{})
		out.WrittenBytes = len(dump)
		out.Load = LoadInfo{
			Mode:     loadRes.Mode,
			Acked:    loadRes.Acked,
			Frames:   loadRes.Frames,
			Refusal:  loadRes.Refusal,
			ProbeMs:  loadRes.ProbeMs,
			AckMs:    loadRes.AckMs,
			PacingMs: loadRes.PacingMs,
			SettleMs: loadRes.SettleMs,
		}
		if loadErr != nil {
			a.record("fm3_save_preset", false, "load: "+loadErr.Error())
			return out, loadErr
		}
		changed, err := s.WaitEditBufferChange(bufBefore, 2*time.Second)
		if err != nil {
			return out, fmt.Errorf("cannot re-fingerprint the edit buffer: %w", err)
		}
		if !changed {
			// The buffer did not move: either the unit ignored the load, or the
			// buffer already holds exactly this preset (a plain copy to another
			// slot). Only the second case may go on to STORE.
			cur, rawErr := s.EditBufferRaw()
			if rawErr != nil || string(cur) != string(src.RawPatch) {
				out.Status = "upload_inert"
				out.Note = "device ignored the edit-buffer load (buffer unchanged); STORE not sent"
				a.record("fm3_save_preset", false, out.Note)
				return out, ErrUploadInert
			}
			out.Note = "edit buffer already held this preset; load was a no-op"
		}
	}
	time.Sleep(200 * time.Millisecond)

	storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(plan.TargetSlot & 0x7F), byte((plan.TargetSlot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	// store_ms is the whole silent commit window: from the STORE frame going out
	// to the poll that first sees the slot carry the written preset.
	storeStart := time.Now()
	if err := s.Send(0x01, storePayload); err != nil {
		a.record("fm3_save_preset", false, "store: "+err.Error())
		return out, err
	}
	out.StoreSent = true
	out.StoreSlot = plan.TargetSlot

	// The unit commits a STORE asynchronously; poll the slot instead of sleeping.
	matched, waitErr := a.waitStoredMatch(s, plan.TargetSlot, src.RawPatch, 1500*time.Millisecond)
	if waitErr != nil {
		out.Readback.MatchError = waitErr.Error()
		a.record("fm3_save_preset", false, "readback: "+waitErr.Error())
		return out, waitErr
	}
	if !matched {
		out.Status = "verify_failed"
		out.Note = "STORE sent but the slot never matched within 1.5 s"
		a.record("fm3_save_preset", false, out.Note)
		return out, ErrStoreNotCommitted
	}
	out.StoreMs = time.Since(storeStart).Milliseconds()

	readStart := time.Now()
	got, gotName, err := a.slotRaw(s, plan.TargetSlot)
	if err != nil {
		out.Readback.MatchError = err.Error()
		a.record("fm3_save_preset", false, "readback: "+err.Error())
		return out, nil
	}
	out.Readback.Read = true
	out.ReadbackMs = time.Since(readStart).Milliseconds()
	out.Readback.Name = gotName
	out.Readback.CRCsValid = got.CRCValid
	out.Readback.RawBytes = len(got.RawPatch)
	out.Readback.BodyBytes = len(got.Body)
	out.Readback.RawEqual = string(got.RawPatch) == string(src.RawPatch)
	out.Readback.BodyEqual = string(got.Body) == string(src.Body)
	out.OK = out.Readback.Read && out.Readback.RawEqual
	if out.OK {
		out.Status = "verified_by_readback"
		out.Note = ""
	} else {
		out.Status = "verify_failed"
		out.Readback.MatchError = "device returned a different preset than the one written"
	}
	a.record("fm3_save_preset", out.OK, fmt.Sprintf("slot=%d raw_equal=%t body_equal=%t", plan.TargetSlot, out.Readback.RawEqual, out.Readback.BodyEqual))
	return out, nil
}
