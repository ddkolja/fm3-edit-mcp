// Command fm3ctl is a thin CLI over the same device API the MCP server uses.
// It exists so the protocol layer can be exercised without an MCP client.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	backuppkg "github.com/nikolai/fm3-edit-mcp/internal/backup"
	bodypkg "github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// reportPortStatus prints who holds the control endpoint. The dial-in (tty.*)
// and call-out (cu.*) nodes are the same device, and FM3-Edit takes the cu node:
// checking only tty.* reports a free port while every open fails with EBUSY.
func reportPortStatus() {
	port, err := transport.Detect()
	if err != nil {
		fail(err)
	}
	busy, holder := transport.IsBusyAny(port)
	out(cmap{"port": port, "busy": busy, "holder": holder})
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	switch cmd {
	case "status":
		reportPortStatus()
	case "diag":
		port, _ := transport.Detect()
		busy, holder := transport.IsBusyAny(port)
		out(cmap{"port": port, "busy": busy, "holder": holder,
			"protocol": cmap{
				"framing":      "hardware_verified",
				"checksum":     "hardware_verified",
				"read_preset":  "hardware_verified",
				"edit_buffer":  "hardware_verified (verify via fn=0x03 3FFF, fn=0x43 is another structure)",
				"write":        "hardware_verified (7F 7F retarget + per-frame ack + STORE + readback)",
				"scene_chan":   "hardware_verified (active scene only)",
				"cab_setparam": "unsupported",
			}})
	case "validate":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		f, err := preset.Parse(os.Args[2])
		if err != nil {
			out(cmap{"valid": false, "error": err.Error()})
			os.Exit(1)
		}
		out(cmap{"valid": true, "summary": f.Summarize()})
	case "dump":
		if len(os.Args) < 4 {
			usage()
			os.Exit(2)
		}
		var slot int
		fmt.Sscanf(os.Args[2], "%d", &slot)
		path := os.Args[3]
		s := connect(log)
		defer s.Close()
		d, err := s.RequestStoredDump(slot, 3*time.Second)
		retried := false
		if (d == nil || d.Footer.Payload == nil) && errors.Is(err, device.ErrIncompleteDump) {
			// The unit answers 0x03 with a short 0x77/0x78/0x79 chain for up
			// to ~2.5 s after a load/STORE. One retry after a short pause is
			// enough for a dump taken right after a write; a second failure is
			// reported as before.
			time.Sleep(300 * time.Millisecond)
			d, err = s.RequestStoredDump(slot, 3*time.Second)
			retried = true
		}
		if d == nil || d.Footer.Payload == nil {
			fail(fmt.Errorf("no complete dump: %v", err))
		}
		var buf []byte
		buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
		for _, c := range d.Chunks {
			buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
		}
		buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
		if err := os.WriteFile(path, buf, 0o644); err != nil {
			fail(err)
		}
		out(cmap{"slot": slot, "path": path, "bytes": len(buf), "chunks": len(d.Chunks), "retried": retried})
	case "write":
		// fm3ctl write FILE [SLOT] — загрузить пресет в edit buffer (7F 7F),
		// сохранить в слот и проверить readback'ом. Без SLOT берётся слот из head файла.
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		path, slotArg, timings := parseWriteArgs(os.Args[2:])
		tw := newWriteClock(timings)
		pf, err := preset.Parse(path)
		if err != nil {
			fail(err)
		}
		slot := int(pf.Head.Payload[0])<<7 | int(pf.Head.Payload[1])
		if slotArg != "" {
			slot = 0
			fmt.Sscanf(slotArg, "%d", &slot)
		}

		// Единственный работающий путь записи: адрес 7F 7F и кадры из дампа как есть.
		dump, err := patchpkg.RetargetDumpToEditBuffer(pf.Bytes())
		if err != nil {
			fail(err)
		}
		wantRaw := wantPatchOf(pf).RawPatch
		tw.phase("prep")
		s := connect(log)
		defer s.Close()
		tw.phase("connect")
		res := cmap{"slot": slot}
		// The device re-encodes every loaded image with its own Huffman coder, so
		// an offline container can never come back byte-for-byte; canonical=true
		// compares the STORE against the buffer the unit itself produced, and the
		// offline image is checked by body_equal. The slot name is verified after
		// the readback, because a dropped load would otherwise look equal.
		writeSlot(s, slot, dump, wantRaw, chunkPayloads(pf), tw, true, res)
		nameAfter, _ := patchpkg.PresetName(pf.Chunks[0].Payload)
		readName, _ := res["name"].(string)
		res["name_matches"] = readName == nameAfter
		if ok, _ := res["raw_equal"].(bool); ok && readName == nameAfter {
			res["status"] = "verified_by_readback"
		} else {
			res["status"] = "verify_failed"
		}
		tw.total(res)
		out(res)
		if res["status"] != "verified_by_readback" {
			os.Exit(1)
		}
	case "create":
		// fm3ctl create --from SLOT | --file F --recipe R.json --to SLOT [--apply]
		// Донор читается один раз (устройство или файл), рецепт применяется
		// офлайн; по умолчанию печатается диф и ничего не пишется.
		cmdCreate(os.Args[2:], log)
	case "bench":
		cmdBench(os.Args[2:])
	case "backup":
		cmdBackup(os.Args[2:])
	case "restore":
		cmdRestore(os.Args[2:])
	case "setamp":
		// fm3ctl setamp SRC.syx --slot N --ch A --type 21 --drive 7 --bass 2 ... --out DST.syx
		if len(os.Args) < 4 {
			usage()
			os.Exit(2)
		}
		src := os.Args[2]
		sa, perr := parseSetampArgs(os.Args[3:])
		if perr != nil {
			fmt.Fprintln(os.Stderr, "error:", perr)
			usage()
			os.Exit(2)
		}
		slot, ch, outPath, edit := sa.slot, sa.ch, sa.outPath, sa.edit
		edit.Channel = ch
		if outPath == "" {
			fail(fmt.Errorf("--out is required"))
		}
		pf, err := preset.Parse(src)
		if err != nil {
			fail(err)
		}
		chs := make([][]byte, 0, len(pf.Chunks))
		for _, c := range pf.Chunks {
			chs = append(chs, c.Payload)
		}
		dec, err := patchpkg.DecodeRawPatch(chs)
		if err != nil {
			fail(err)
		}
		newBody := append([]byte(nil), dec.Body...)
		if err := bodypkg.ApplyAmpEdit(newBody, edit); err != nil {
			fail(err)
		}
		raw := patchpkg.ReencodeRawPatch(dec.RawPatch, newBody)
		target := slot
		if target < 0 {
			target = int(pf.Head.Payload[0])<<7 | int(pf.Head.Payload[1])
		}
		dump, err := patchpkg.BuildDump(raw, target)
		if err != nil {
			fail(err)
		}
		if err := os.WriteFile(outPath, dump, 0o644); err != nil {
			fail(err)
		}
		out(cmap{"out": outPath, "slot": target, "bytes": len(dump), "channel": string("ABCD"[ch])})
	case "patch":
		// fm3ctl patch FILE --recipe R.json --out OUT.syx — офлайн: применить
		// рецепт к файлу пресета и записать новый .syx в тот же слот.
		// Устройство не открывается; OUT пишется только после успешного apply.
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		src := os.Args[2]
		recipePath, outPath := parsePatchArgs(os.Args[3:])
		if recipePath == "" || outPath == "" {
			fmt.Fprintln(os.Stderr, "usage: fm3ctl patch FILE --recipe R.json --out OUT.syx")
			os.Exit(2)
		}
		srcAbs, err := filepath.Abs(src)
		if err != nil {
			fail(err)
		}
		outAbs, err := filepath.Abs(outPath)
		if err != nil {
			fail(err)
		}
		if srcAbs == outAbs {
			fail(fmt.Errorf("--out must differ from the input file %s (no in-place overwrite)", src))
		}
		rf, err := os.Open(recipePath)
		if err != nil {
			fail(err)
		}
		rec, err := recipe.Parse(rf)
		rf.Close()
		if err != nil {
			fail(fmt.Errorf("recipe %s: %w", recipePath, err))
		}
		pf, err := preset.Parse(src)
		if err != nil {
			fail(err)
		}
		chunks := make([][]byte, 0, len(pf.Chunks))
		for _, c := range pf.Chunks {
			chunks = append(chunks, c.Payload)
		}
		dec, err := patchpkg.DecodeRawPatch(chunks)
		if err != nil {
			fail(err)
		}
		nameBefore, _ := patchpkg.PresetName(pf.Chunks[0].Payload)
		raw, err := recipe.Apply(dec.RawPatch, rec)
		if err != nil {
			fail(fmt.Errorf("apply recipe: %w", err))
		}
		slot := int(pf.Head.Payload[0])<<7 | int(pf.Head.Payload[1])
		dump, err := patchpkg.BuildDump(raw, slot)
		if err != nil {
			fail(err)
		}
		if err := os.WriteFile(outPath, dump, 0o644); err != nil {
			fail(err)
		}
		// Read the artifact back: the summary reports what landed on disk.
		back, err := preset.Parse(outPath)
		if err != nil {
			fail(fmt.Errorf("read back %s: %w", outPath, err))
		}
		backChunks := make([][]byte, 0, len(back.Chunks))
		for _, c := range back.Chunks {
			backChunks = append(backChunks, c.Payload)
		}
		backDec, err := patchpkg.DecodeRawPatch(backChunks)
		if err != nil {
			fail(fmt.Errorf("decode %s: %w", outPath, err))
		}
		nameAfter, _ := patchpkg.PresetName(back.Chunks[0].Payload)
		out(cmap{"out": outPath, "slot": slot, "name_before": nameBefore, "name_after": nameAfter,
			"bytes": len(dump), "crc_valid": backDec.CRCValid})
	case "inspect":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		pf, err := preset.Parse(os.Args[2])
		if err != nil {
			fail(err)
		}
		chunks := make([][]byte, 0, len(pf.Chunks))
		for _, c := range pf.Chunks {
			chunks = append(chunks, c.Payload)
		}
		dec, err := patchpkg.DecodeRawPatch(chunks)
		if err != nil {
			fail(err)
		}
		name, _ := patchpkg.PresetName(pf.Chunks[0].Payload)
		bd := bodypkg.Decode(dec.Body)
		sceneNames := make([]string, 0, 8)
		for i := 0; i < 8; i++ {
			n, _ := bodypkg.SceneName(dec.Body, i)
			sceneNames = append(sceneNames, n)
		}
		out(cmap{"name": name, "crc_valid": dec.CRCValid, "body_bytes": len(dec.Body),
			"scene_names": sceneNames, "grid": bd.Grid, "blocks": bd.Blocks})
	case "push":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		pf, err := preset.Parse(os.Args[2])
		if err != nil {
			fail(err)
		}
		chunks := make([][]byte, 0, len(pf.Chunks))
		for _, c := range pf.Chunks {
			chunks = append(chunks, c.Payload)
		}
		want, err := patchpkg.DecodeRawPatch(chunks)
		if err != nil {
			fail(err)
		}
		s := connect(log)
		defer s.Close()
		n, err := s.WritePresetDump(device.SplitFrames(pf.Bytes()), 3*time.Millisecond)
		if err != nil {
			fail(err)
		}
		time.Sleep(700 * time.Millisecond)
		eb, err := s.RequestEditBuffer(150*time.Millisecond, 2*time.Second)
		res := cmap{"pushed_bytes": n}
		if err != nil {
			res["edit_buffer_error"] = err.Error()
			out(res)
			os.Exit(1)
		}
		got := make([][]byte, 0, len(eb.Bodies))
		for _, b := range eb.Bodies {
			got = append(got, b.Payload)
		}
		gd, err := patchpkg.DecodeRawPatch(got)
		res["bodies"] = len(eb.Bodies)
		if err != nil {
			res["decode_error"] = err.Error()
			out(res)
			os.Exit(1)
		}
		res["crc_valid"] = gd.CRCValid
		res["raw_equal"] = string(gd.RawPatch) == string(want.RawPatch)
		res["want_len"] = len(want.RawPatch)
		res["got_len"] = len(gd.RawPatch)
		out(res)
	case "trysubs":
		// fm3ctl trysubs EFFECT PARAM VALUE  — probe sub-actions against the live unit
		if len(os.Args) < 5 {
			usage()
			os.Exit(2)
		}
		var eff, par, val int
		fmt.Sscanf(os.Args[2], "%d", &eff)
		fmt.Sscanf(os.Args[3], "%d", &par)
		fmt.Sscanf(os.Args[4], "%d", &val)
		f32 := math.Float32bits(float32(val))
		var f5 [5]byte
		for i := 0; i < 4; i++ {
			f5[i] = byte((f32 >> (7 * uint(i))) & 0x7F)
		}
		f5[4] = byte((f32 >> 28) & 0x0F)
		subs := []byte{0x09, 0x52, 0x56, 0x57, 0x53, 0x54, 0x55}
		s := connect(log)
		defer s.Close()
		results := []cmap{}
		for _, sub := range subs {
			_ = s.SendRaw(device.BuildSwitchPreset(199))
			time.Sleep(500 * time.Millisecond)
			_ = s.SendRaw(device.BuildParamFrameRaw(sub, uint16(eff), uint16(par), f5))
			time.Sleep(600 * time.Millisecond)
			// The buffer the unit holds after the param frame is the canonical
			// image STORE will commit; poll the slot for it instead of sleeping.
			wantBuf, werr := readEditBufferProbe(s, bufProbeTimeout, bufPollAttempts)
			if werr != nil {
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "error": "read edit buffer before STORE: " + werr.Error(), "matched": false})
				continue
			}
			_ = s.SendRaw(device.BuildStorePreset(199))
			matched, merr := backuppkg.WaitStoredMatch(s, 199, wantBuf.raw, storePollTimeout)
			d, err := s.RequestStoredDump(199, 3*time.Second)
			if d == nil || d.Footer.Payload == nil {
				if err == nil {
					err = merr
				}
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "error": fmt.Sprint(err), "matched": matched})
				continue
			}
			chs := make([][]byte, 0, len(d.Chunks))
			for _, c := range d.Chunks {
				chs = append(chs, c.Payload)
			}
			dec, derr := patchpkg.DecodeRawPatch(chs)
			if derr != nil {
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "decode_error": derr.Error(), "matched": matched})
				continue
			}
			bd := bodypkg.Decode(dec.Body)
			drive := -1.0
			for _, b := range bd.Blocks {
				if b.Block == "Amp" {
					drive = b.Channels["A"].Drive
				}
			}
			if !matched {
				// Slot 199 never took the buffer: drive would be a stale value.
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "matched": false, "error": "STORE_NOT_COMMITTED: slot did not match the edit buffer"})
				continue
			}
			results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "amp_drive_chA": drive, "matched": true})
		}
		out(cmap{"effect": eff, "param": par, "value": val, "results": results})
	case "probe":
		if len(os.Args) < 5 {
			usage()
			os.Exit(2)
		}
		var eff, par, ord int
		fmt.Sscanf(os.Args[2], "%d", &eff)
		fmt.Sscanf(os.Args[3], "%d", &par)
		fmt.Sscanf(os.Args[4], "%d", &ord)
		s := connect(log)
		defer s.Close()
		frame := device.BuildSetParamTyped(uint16(eff), uint16(par), float32(ord))
		if err := s.SendRaw(frame); err != nil {
			fail(err)
		}
		frames := s.Listen(3 * time.Second)
		list := []string{}
		for _, f := range frames {
			pl := f.Payload
			if len(pl) > 16 {
				pl = pl[:16]
			}
			list = append(list, fmt.Sprintf("fn=0x%02X % x", f.Fn, pl))
		}
		out(cmap{"sent": fmt.Sprintf("% x", frame), "frames": len(list), "reply": list})
	case "listen":
		secs := 5.0
		if len(os.Args) > 2 {
			fmt.Sscanf(os.Args[2], "%f", &secs)
		}
		s := connect(log)
		defer s.Close()
		frames := s.Listen(time.Duration(secs * float64(time.Second)))
		type fr struct {
			Fn      int    `json:"fn"`
			Payload string `json:"payload"`
			Hex     string `json:"hex"`
		}
		list := make([]fr, 0, len(frames))
		for _, f := range frames {
			pl := f.Payload
			if len(pl) > 24 {
				pl = pl[:24]
			}
			list = append(list, fr{Fn: int(f.Fn), Payload: fmt.Sprintf("% x", pl), Hex: fmt.Sprintf("% x", sysex.Build(f.Model, f.Fn, f.Payload))[:120]})
		}
		out(cmap{"frames": len(list), "list": list})
	case "buildmop":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		var slot int
		fmt.Sscanf(os.Args[2], "%d", &slot)
		s := connect(log)
		defer s.Close()
		gap := 350 * time.Millisecond
		if err := s.SwitchPresetLive(slot, 800*time.Millisecond); err != nil {
			fail(err)
		}
		specs := []device.AmpChannelSpec{
			{Channel: 0, TypeID: 21, Drive: 7, Bass: 2, Mid: 4, Treble: 7, Presence: 4.5, Master: 4},
			{Channel: 1, TypeID: 22, Drive: 7.5, Bass: 2.5, Mid: 4.5, Treble: 6.5, Presence: 4, Master: 4.5},
			{Channel: 2, TypeID: 23, Drive: 6, Bass: 3, Mid: 5, Treble: 6, Presence: 4, Master: 4},
			{Channel: 3, TypeID: 19, Drive: 3, Bass: 4, Mid: 5, Treble: 5, Presence: 3, Master: 6},
		}
		for _, sp := range specs {
			if err := s.ApplyAmpChannel(device.AmpEffectID, sp, gap); err != nil {
				fail(err)
			}
		}
		scenes := []int{0, 0, 1, 3, 2, 1, 3, 0}
		for i, ch := range scenes {
			if err := s.SetSceneChannelLive(device.AmpEffectID, i, ch, 300*time.Millisecond); err != nil {
				fail(err)
			}
		}
		if err := s.StoreLive(slot, 900*time.Millisecond); err != nil {
			fail(err)
		}
		d, err := s.RequestStoredDump(slot, 3*time.Second)
		if d == nil || d.Footer.Payload == nil {
			fail(fmt.Errorf("no readback: %v", err))
		}
		chs := make([][]byte, 0, len(d.Chunks))
		for _, c := range d.Chunks {
			chs = append(chs, c.Payload)
		}
		dec, err := patchpkg.DecodeRawPatch(chs)
		if err != nil {
			fail(err)
		}
		bd := bodypkg.Decode(dec.Body)
		report := cmap{"slot": slot, "crc_valid": dec.CRCValid}
		for _, b := range bd.Blocks {
			if b.Block == "Amp" {
				report["scene_channels"] = b.SceneChannels
				amps := cmap{}
				for k, v := range b.Channels {
					amps[k] = cmap{"type_id": v.TypeID, "drive": v.Drive, "bass": v.Bass, "mid": v.Mid, "treble": v.Treble, "presence": v.Presence, "master": v.Master}
				}
				report["channels"] = amps
			}
		}
		out(report)
	case "scene":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		var sc int
		fmt.Sscanf(os.Args[2], "%d", &sc)
		s := connect(log)
		defer s.Close()
		if err := s.SendRaw(sysex.Build(sysex.ModelFM3, 0x0C, []byte{byte(sc)})); err != nil {
			fail(err)
		}
		time.Sleep(400 * time.Millisecond)
		out(cmap{"scene": sc, "sent": true})
	case "chan":
		if len(os.Args) < 4 {
			usage()
			os.Exit(2)
		}
		var eff, ch int
		fmt.Sscanf(os.Args[2], "%d", &eff)
		fmt.Sscanf(os.Args[3], "%d", &ch)
		s := connect(log)
		defer s.Close()
		e := sysex.Encode14(uint16(eff))
		if err := s.SendRaw(sysex.Build(sysex.ModelFM3, 0x0B, []byte{e[0], e[1], byte(ch)})); err != nil {
			fail(err)
		}
		time.Sleep(500 * time.Millisecond)
		out(cmap{"effect_id": eff, "channel": ch, "sent": true})
	case "setparam":
		if len(os.Args) < 5 {
			usage()
			os.Exit(2)
		}
		var eff, par int
		var norm float64
		fmt.Sscanf(os.Args[2], "%d", &eff)
		fmt.Sscanf(os.Args[3], "%d", &par)
		fmt.Sscanf(os.Args[4], "%f", &norm)
		s := connect(log)
		defer s.Close()
		frame := device.BuildSetParamContinuous(uint16(eff), uint16(par), float32(norm))
		if err := s.SendRaw(frame); err != nil {
			fail(err)
		}
		out(cmap{"sent": true, "effect_id": eff, "param_id": par, "normalized": norm, "frame": fmt.Sprintf("% x", frame)})
	case "settype":
		if len(os.Args) < 5 {
			usage()
			os.Exit(2)
		}
		var eff, par, ord int
		fmt.Sscanf(os.Args[2], "%d", &eff)
		fmt.Sscanf(os.Args[3], "%d", &par)
		fmt.Sscanf(os.Args[4], "%d", &ord)
		s := connect(log)
		defer s.Close()
		frame := device.BuildSetParamTyped(uint16(eff), uint16(par), float32(ord))
		if err := s.SendRaw(frame); err != nil {
			fail(err)
		}
		out(cmap{"sent": true, "effect_id": eff, "param_id": par, "ordinal": ord})
	case "switch":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		var slot int
		fmt.Sscanf(os.Args[2], "%d", &slot)
		s := connect(log)
		defer s.Close()
		if err := s.SendRaw(device.BuildSwitchPreset(slot)); err != nil {
			fail(err)
		}
		// Confirm by readback instead of sleeping: the edit buffer must come to
		// hold the target slot's body. Byte equality is not the contract — the
		// unit may re-encode on load.
		confirmed, confirmMs, cerr := confirmSwitch(s, slot, switchConfirmCeiling)
		res := cmap{"switched_to": slot, "confirmed": confirmed, "confirm_ms": confirmMs}
		if !confirmed {
			res["error"] = fmt.Sprintf("SWITCH_UNCONFIRMED: edit buffer did not take the body of slot %d within %s", slot, switchConfirmCeiling)
			if cerr != nil {
				res["error"] = fmt.Sprintf("%v (last read error: %v)", res["error"], cerr)
			}
			out(res)
			os.Exit(1)
		}
		out(res)
	case "store":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		var slot int
		fmt.Sscanf(os.Args[2], "%d", &slot)
		s := connect(log)
		defer s.Close()
		// The edit buffer is what STORE commits; read it once before STORE and
		// poll the slot for exactly those bytes instead of sleeping.
		wantBuf, err := readEditBufferProbe(s, bufProbeTimeout, bufPollAttempts)
		if err != nil {
			fail(fmt.Errorf("read edit buffer before STORE: %w", err))
		}
		payload := []byte{0x26, 0, 0, 0, 0, 0, byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
		if err := s.Send(0x01, payload); err != nil {
			fail(err)
		}
		res := cmap{"stored_slot": slot}
		matched, merr := backuppkg.WaitStoredMatch(s, slot, wantBuf.raw, storePollTimeout)
		res["matched"] = matched
		if !matched {
			res["read_back"] = false
			if merr != nil {
				res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: poll error after %s: %v", storePollTimeout, merr)
			} else {
				res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: slot did not match the edit buffer within %s", storePollTimeout)
			}
			out(res)
			os.Exit(1)
		}
		d, err := s.RequestStoredDump(slot, 3*time.Second)
		if d == nil || d.Footer.Payload == nil {
			res["read_back"] = false
			res["error"] = fmt.Sprint(err)
			out(res)
			os.Exit(1)
		}
		nm, _ := patchpkg.PresetName(d.Chunks[0].Payload)
		res["read_back"] = true
		res["name"] = nm
		out(res)
	case "clone":
		if len(os.Args) < 4 {
			usage()
			os.Exit(2)
		}
		srcPath := os.Args[2]
		var dst int
		fmt.Sscanf(os.Args[3], "%d", &dst)
		pf, err := preset.Parse(srcPath)
		if err != nil {
			fail(err)
		}
		chunks := make([][]byte, 0, len(pf.Chunks))
		for _, c := range pf.Chunks {
			chunks = append(chunks, c.Payload)
		}
		dec, err := patchpkg.DecodeRawPatch(chunks)
		if err != nil {
			fail(err)
		}
		dump, err := patchpkg.BuildDump(dec.RawPatch, dst)
		if err != nil {
			fail(err)
		}
		s := connect(log)
		defer s.Close()
		n, err := s.WritePresetDump(device.SplitFrames(dump), 3*time.Millisecond)
		if err != nil {
			fail(err)
		}
		// The unit re-encodes every loaded image, so wait for the buffer to
		// settle and take the unit's own bytes as the expected image.
		settled, _, serr := waitBufStable(s, bufPollAttempts, bufProbeTimeout)
		if serr != nil {
			fail(fmt.Errorf("read edit buffer after load: %w", serr))
		}
		wantRaw := settled.raw
		storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(dst & 0x7F), byte((dst >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
		if err := s.Send(0x01, storePayload); err != nil {
			fail(err)
		}
		res := cmap{"written_bytes": n, "target_slot": dst, "source": srcPath, "store_sent": true}
		matched, merr := backuppkg.WaitStoredMatch(s, dst, wantRaw, storePollTimeout)
		res["matched"] = matched
		// On a mismatch the dump and compares still run so the operator sees
		// what actually landed; the exit status is non-zero at the end.
		if !matched {
			if merr != nil {
				res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: poll error after %s: %v", storePollTimeout, merr)
			} else {
				res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: slot did not match the edit buffer within %s", storePollTimeout)
			}
		}
		d, err := s.RequestStoredDump(dst, 3*time.Second)
		if d == nil || d.Footer.Payload == nil {
			res["read_back"] = false
			if matched {
				res["error"] = fmt.Sprint(err)
			}
			out(res)
			os.Exit(1)
		}
		got := make([][]byte, 0, len(d.Chunks))
		for _, c := range d.Chunks {
			got = append(got, c.Payload)
		}
		gp, err := patchpkg.DecodeRawPatch(got)
		if err != nil {
			res["decode_error"] = err.Error()
			out(res)
			os.Exit(1)
		}
		nm, _ := patchpkg.PresetName(d.Chunks[0].Payload)
		res["read_back"] = true
		res["name"] = nm
		res["crc_valid"] = gp.CRCValid
		res["raw_equal"] = string(gp.RawPatch) == string(wantRaw)
		res["body_equal"] = string(gp.Body) == string(dec.Body)
		out(res)
		if !matched {
			os.Exit(1)
		}
	case "edit-buffer":
		s := connect(log)
		defer s.Close()
		d, err := s.RequestEditBuffer(120*time.Millisecond, 2*time.Second)
		if err != nil {
			fail(err)
		}
		out(cmap{"bodies": len(d.Bodies), "head_hex": fmt.Sprintf("% x", sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload))})
	case "params":
		if len(os.Args) > 2 && os.Args[2] == "read" {
			cmdParamsRead(os.Args[3:])
		} else {
			cmdParams(os.Args[2:])
		}
	case "commands":
		cmdCommands(os.Args[2:])
	case "probeparam":
		cmdProbeParam(os.Args[2:])
	case "fingerprint":
		cmdFingerprint(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

// writeSlot is the single verified write path shared by `write` and `create`:
// load the dump into the edit buffer (7F 7F), STORE the slot, then read the slot
// back and compare raw bytes. It fills res and exits non-zero on failure.
// Success is readback only — res["raw_equal"] is the verdict, never bytes sent.
//
// canonical=true is for images this program encoded itself: the FM3 re-encodes
// every loaded image with its own Huffman coder, so the offline bytes can never
// come back from a slot. The expected bytes then come from the device's own
// edit buffer after the load, and the offline image is compared by body
// (body_equal) instead of by container bytes.
func writeSlot(s *device.Session, slot int, dump, wantRaw []byte, wantChunks [][]byte, tw *writeClock, canonical bool, res cmap) {
	// Чтение 0x3FFF (fn=0x03) — единственный способ увидеть рабочий буфер, но
	// сразу после STORE прибор отдаёт его усечённой цепочкой ~2 s. Раньше его
	// читали ДВАЖДЫ до загрузки (EditBufferRaw + EditBufferHash) только чтобы
	// решить, пропускать ли загрузку; теперь загрузка (~0.25 s) дешевле этого
	// чтения, и проверка перенесена туда, где она сильнее: буфер опрашивается
	// до STORE и должен содержать сам пресет (UPLOAD_INERT).
	if tw.timings() {
		// Нет отдельного чтения буфера до загрузки: буфер читается один раз
		// после неё, это время входит в waitbuf_ms.
		res["bufprobe_ms"] = int64(0)
	}
	loadRes, err := s.LoadEditBuffer(device.SplitFrames(dump), device.LoadOptions{})
	res["load_mode"] = loadRes.Mode
	res["load_acked"] = loadRes.Acked
	if tw.timings() {
		res["load_probe_ms"] = loadRes.ProbeMs
		res["load_ack_ms"] = loadRes.AckMs
		res["load_pacing_ms"] = loadRes.PacingMs
		res["load_settle_ms"] = loadRes.SettleMs
		res["load_ms"] = loadRes.Elapsed.Milliseconds()
	}
	tw.phase("load")
	if err != nil {
		res["error"] = err.Error()
		out(res)
		os.Exit(1)
	}
	if canonical {
		// The buffer now holds the loaded image in the device's own encoding;
		// those are the only bytes STORE can hand back. The offline image is
		// never byte-identical, so wait until two reads agree on what landed.
		cur, reads, perr := waitBufStable(s, bufPollAttempts, bufProbeTimeout)
		tw.phase("waitbuf")
		if perr != nil {
			fail(fmt.Errorf("read edit buffer after load: %w", perr))
		}
		wantRaw = cur.raw
		res["verify_source"] = "edit_buffer"
		if tw.timings() {
			res["waitbuf_reads"] = reads
		}
	} else {
		matched, reads, merr := waitBufMatch(s, wantRaw, bufPollAttempts, bufPollTimeout)
		tw.phase("waitbuf")
		if tw.timings() {
			res["waitbuf_reads"] = reads
			if merr != nil {
				res["waitbuf_error"] = merr.Error()
			}
		}
		if merr != nil || !matched {
			res["error"] = "UPLOAD_INERT: буфер не изменился, STORE не отправлен"
			out(res)
			os.Exit(1)
		}
	}
	res["buffer_changed"] = true
	storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	storeStart := time.Now()
	if err := s.Send(0x01, storePayload); err != nil {
		fail(err)
	}
	res["store_sent"] = true
	// Poll the slot instead of sleeping blindly after STORE (window: storePollTimeout).
	stored, err := backuppkg.WaitStoredMatch(s, slot, wantRaw, storePollTimeout)
	if tw.timings() {
		res["store_ms"] = time.Since(storeStart).Milliseconds()
	}
	if err != nil {
		res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: poll error after %s: %v", storePollTimeout, err)
		out(res)
		os.Exit(1)
	}
	if !stored {
		res["error"] = fmt.Sprintf("STORE_NOT_COMMITTED: слот не совпал с пресетом за %s", storePollTimeout)
		out(res)
		os.Exit(1)
	}

	readbackStart := time.Now()
	d, err := s.RequestStoredDump(slot, 3*time.Second)
	if err != nil || d == nil || d.Footer.Payload == nil {
		res["read_back"] = false
		res["error"] = fmt.Sprint(err)
		out(res)
		os.Exit(1)
	}
	got := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		got = append(got, c.Payload)
	}
	wantPatch, err1 := patchpkg.DecodeRawPatch(wantChunks)
	gotPatch, err2 := patchpkg.DecodeRawPatch(got)
	res["read_back"] = true
	if err1 != nil || err2 != nil {
		res["decode_error"] = fmt.Sprint(err1, err2)
		out(res)
		os.Exit(1)
	}
	res["name"] = func() string { n, _ := patchpkg.PresetName(d.Chunks[0].Payload); return n }()
	if tw.timings() {
		res["readback_ms"] = time.Since(readbackStart).Milliseconds()
	}
	res["crc_valid"] = gotPatch.CRCValid
	res["body_equal"] = string(wantPatch.Body) == string(gotPatch.Body)
	if canonical {
		// Compare the stored bytes with the expected image the device itself
		// produced; the offline container is checked by body_equal above.
		res["raw_equal"] = string(wantRaw) == string(gotPatch.RawPatch)
	} else {
		res["raw_equal"] = string(wantPatch.RawPatch) == string(gotPatch.RawPatch)
	}
}

// ---- per-phase timings and edit-buffer probes ------------------------------

const (
	// A complete edit-buffer read (fn=0x03 at 0x3FFF) takes ~55 ms once the
	// unit answers. Right after a STORE it streams a truncated chain over ~2 s;
	// that read must be consumed to its footer, because abandoning it leaves
	// frames in flight that corrupt the next exchange (measured: un-acked
	// loads and DEVICE_NO_DUMP on every following command).
	bufProbeTimeout = 4 * time.Second
	bufProbeGap     = 150 * time.Millisecond

	// The post-load poll waits for the buffer to hold the preset; it normally
	// lands within ~1 s. Three reads of at most 1.5 s bound a silent unit at
	// ~4.5 s instead of the old 4 s-per-read loop that could reach minutes.
	bufPollTimeout  = 1500 * time.Millisecond
	bufPollAttempts = 3

	// Every post-STORE wait (write, store, clone, trysubs) polls the slot for
	// this long. Measured: the unit ignores sysex for ~1.4-2.3 s while it
	// writes flash, so the window must cover that.
	storePollTimeout = 3 * time.Second

	// `switch` confirms by polling the edit buffer every switchConfirmStep for
	// at most switchConfirmCeiling.
	switchConfirmStep    = 150 * time.Millisecond
	switchConfirmCeiling = 3 * time.Second
)

// confirmSwitch waits until the edit buffer's decoded body equals the decoded
// body of the stored slot, i.e. the unit has loaded that preset. Raw bytes are
// not compared: the unit may re-encode on load. It returns whether the switch
// was confirmed, how long it took, and the last error if one explains a failure.
//
// The ceiling bounds when a new read may START; every read gets the full
// bufPollTimeout budget so a shrinking ceiling never abandons a dump
// mid-stream (abandoned reads leave frames in flight). Worst case the call
// overruns the ceiling by one read budget.
func confirmSwitch(s *device.Session, slot int, ceiling time.Duration) (bool, int64, error) {
	start := time.Now()
	deadline := start.Add(ceiling)
	elapsed := func() int64 { return time.Since(start).Milliseconds() }
	pause := func() {
		p := time.Until(deadline)
		if p > switchConfirmStep {
			p = switchConfirmStep
		}
		if p > 0 {
			time.Sleep(p)
		}
	}
	var lastErr error
	// The target body comes from the slot, read once (retried only while the
	// unit is still busy and no usable dump has come back).
	var wantBody []byte
	haveWant := false
	for !haveWant {
		if !time.Now().Before(deadline) {
			return false, elapsed(), lastErr
		}
		d, err := s.RequestStoredDump(slot, bufPollTimeout)
		if err == nil && d != nil && d.Footer.Payload != nil && len(d.Chunks) > 0 {
			dec, derr := patchpkg.DecodeRawPatch(dumpChunkPayloads(d))
			if derr != nil {
				return false, elapsed(), derr
			}
			if len(dec.Body) == 0 {
				return false, elapsed(), fmt.Errorf("slot %d decoded to an empty body; nothing to compare", slot)
			}
			wantBody, haveWant = dec.Body, true
			continue
		}
		if err == nil {
			err = device.ErrIncompleteDump
		}
		lastErr = err
		pause()
	}
	for time.Now().Before(deadline) {
		p, err := readEditBufferProbe(s, bufPollTimeout, 1)
		if err != nil {
			lastErr = err
		} else if string(p.body) == string(wantBody) {
			return true, elapsed(), nil
		} else {
			lastErr = nil
		}
		pause()
	}
	return false, elapsed(), lastErr
}

// writeClock stamps sequential phases of one `write` into res. A nil or
// disabled clock is a no-op, so `create --apply` shares the code path.
type writeClock struct {
	enabled bool
	t0      time.Time
	mark    time.Time
	accum   map[string]int64
}

func newWriteClock(enabled bool) *writeClock {
	if !enabled {
		return &writeClock{}
	}
	now := time.Now()
	return &writeClock{enabled: true, t0: now, mark: now, accum: map[string]int64{}}
}

func (c *writeClock) timings() bool { return c != nil && c.enabled }

// phase records the time since the previous mark under key+"_ms" and moves it.
func (c *writeClock) phase(key string) {
	if !c.timings() {
		return
	}
	now := time.Now()
	c.accum[key] = now.Sub(c.mark).Milliseconds()
	c.mark = now
}

// total adds the wall clock and how much of it the printed phases cover.
func (c *writeClock) total(res cmap) {
	if !c.timings() {
		return
	}
	elapsed := time.Since(c.t0)
	var sum int64
	for _, k := range []string{"prep", "connect", "bufprobe", "load", "waitbuf"} {
		if v, ok := c.accum[k]; ok {
			res[k+"_ms"] = v
			sum += v
		}
	}
	for _, k := range []string{"store_ms", "readback_ms"} {
		if v, ok := res[k].(int64); ok {
			sum += v
		}
	}
	res["total_ms"] = elapsed.Milliseconds()
	res["phases_ms"] = sum
	if ms := elapsed.Milliseconds(); ms > 0 {
		res["phases_pct"] = int(sum * 100 / ms)
	}
}

// editBufferProbe is one read of the edit buffer decoded both ways: the raw
// patch bytes, the decoded body, and the hash of the chunk payloads it was
// decoded from.
type editBufferProbe struct {
	raw  []byte
	body []byte
	hash string
}

// readEditBufferProbe reads the edit buffer once and derives both views.
// EditBufferRaw and EditBufferHash each issue their own full dump request for
// the same answer; this does one request, decoded and hashed.
func readEditBufferProbe(s *device.Session, timeout time.Duration, attempts int) (editBufferProbe, error) {
	var lastErr error
	for i := 0; i < attempts; i++ {
		d, err := s.RequestStoredDump(0x3FFF, timeout)
		if err == nil && d != nil && d.Footer.Payload != nil && len(d.Chunks) > 0 {
			chunks := dumpChunkPayloads(d)
			dec, derr := patchpkg.DecodeRawPatch(chunks)
			if derr != nil {
				// Complete data that will not decode is not device silence:
				// retrying cannot fix it.
				return editBufferProbe{}, derr
			}
			h := sha256.New()
			for _, c := range d.Chunks {
				h.Write(c.Payload)
			}
			return editBufferProbe{raw: dec.RawPatch, body: dec.Body, hash: hex.EncodeToString(h.Sum(nil))}, nil
		}
		if err == nil {
			err = device.ErrIncompleteDump
		}
		lastErr = err
		if i+1 < attempts {
			time.Sleep(bufProbeGap)
		}
	}
	if lastErr == nil {
		lastErr = device.ErrIncompleteDump
	}
	return editBufferProbe{}, lastErr
}

// waitBufMatch polls the buffer until it holds exactly want. This is the
// UPLOAD_INERT guard in its strongest form: STORE is only sent once the device
// reports the loaded preset, whether or not the load changed anything.
func waitBufMatch(s *device.Session, want []byte, attempts int, timeout time.Duration) (bool, int, error) {
	var lastErr error
	readsOK := false
	for i := 0; i < attempts; i++ {
		p, err := readEditBufferProbe(s, timeout, 1)
		if err != nil {
			lastErr = err
		} else {
			readsOK = true
			if string(p.raw) == string(want) {
				return true, i + 1, nil
			}
		}
		if i+1 < attempts {
			time.Sleep(bufProbeGap)
		}
	}
	if readsOK {
		return false, attempts, nil
	}
	return false, attempts, lastErr
}

// waitBufStable returns the buffer once two consecutive reads agree, i.e. the
// unit has settled after a load. Used when no before-state was readable.
func waitBufStable(s *device.Session, attempts int, timeout time.Duration) (editBufferProbe, int, error) {
	var prev string
	var last editBufferProbe
	var lastErr error
	for i := 0; i < attempts; i++ {
		p, err := readEditBufferProbe(s, timeout, 1)
		if err != nil {
			lastErr = err
		} else {
			if prev != "" && p.hash == prev {
				return p, i + 1, nil
			}
			prev = p.hash
			last = p
		}
		if i+1 < attempts {
			time.Sleep(bufProbeGap)
		}
	}
	if prev != "" {
		return last, attempts, nil
	}
	return editBufferProbe{}, attempts, lastErr
}

// ---- create: donor + recipe → target slot -----------------------------------

// createOpts is one parsed `create` request; from is -1 when --file is the donor.
type createOpts struct {
	from   int
	file   string
	recipe string
	to     int
	apply  bool
}

type setampOpts struct {
	slot    int // -1: take the slot from the source file
	ch      int // 0..3 = A..D
	outPath string
	edit    bodypkg.AmpEdit
}

// parseSetampArgs parses the flags after SRC in
// `setamp SRC.syx [--slot N] [--ch A-D] [--type N] [--drive|--bass|--mid|--treble|
// --master|--presence|--depth|--sag X] --out DST.syx`. A truncated flag (no value, or the
// next token is another "--" flag) and unknown tokens are errors; nothing indexes past args.
// Value syntax stays lenient as before (an unparsable number reads as 0).
func parseSetampArgs(args []string) (setampOpts, error) {
	o := setampOpts{slot: -1}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		num := func() (*float64, error) {
			v, err := value()
			if err != nil {
				return nil, err
			}
			var f float64
			fmt.Sscanf(v, "%f", &f)
			return &f, nil
		}
		var err error
		switch a {
		case "--slot":
			var v string
			if v, err = value(); err == nil {
				fmt.Sscanf(v, "%d", &o.slot)
			}
		case "--ch":
			var v string
			if v, err = value(); err == nil {
				switch v {
				case "A", "a":
					o.ch = 0
				case "B", "b":
					o.ch = 1
				case "C", "c":
					o.ch = 2
				case "D", "d":
					o.ch = 3
				}
			}
		case "--out":
			o.outPath, err = value()
		case "--type":
			var v string
			if v, err = value(); err == nil {
				var t int
				fmt.Sscanf(v, "%d", &t)
				o.edit.TypeID = &t
			}
		case "--drive":
			o.edit.Drive, err = num()
		case "--bass":
			o.edit.Bass, err = num()
		case "--mid":
			o.edit.Mid, err = num()
		case "--treble":
			o.edit.Treble, err = num()
		case "--master":
			o.edit.Master, err = num()
		case "--presence":
			o.edit.Presence, err = num()
		case "--depth":
			o.edit.Depth, err = num()
		case "--sag":
			o.edit.Sag, err = num()
		default:
			err = fmt.Errorf("unknown argument %q", a)
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

// parseCreateArgs parses `create --from SLOT | --file F --recipe R.json --to SLOT [--apply]`.
// Syntax problems are returned as errors; range checks live in cmdCreate.
func parseCreateArgs(args []string) (createOpts, error) {
	o := createOpts{from: -1, to: -1}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch a {
		case "--apply":
			o.apply = true
		case "--from", "--to":
			v, err := value()
			if err != nil {
				return o, err
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return o, fmt.Errorf("%s %q: not a slot number", a, v)
			}
			if a == "--from" {
				o.from = n
			} else {
				o.to = n
			}
		case "--file", "--recipe":
			v, err := value()
			if err != nil {
				return o, err
			}
			if a == "--file" {
				o.file = v
			} else {
				o.recipe = v
			}
		default:
			return o, fmt.Errorf("unknown argument %q", a)
		}
	}
	switch {
	case o.recipe == "":
		return o, errors.New("--recipe is required")
	case o.to < 0:
		return o, errors.New("--to is required")
	case o.from < 0 && o.file == "":
		return o, errors.New("one of --from SLOT or --file F is required")
	case o.from >= 0 && o.file != "":
		return o, errors.New("--from and --file are mutually exclusive")
	}
	return o, nil
}

// cmdCreate reads the donor once, applies the recipe offline and previews the
// diff. With --apply it backs the target slot up first, then writes through the
// same guarded path as `write` and reports the readback verdict.
func cmdCreate(args []string, log *slog.Logger) {
	o, err := parseCreateArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprintln(os.Stderr, "usage: fm3ctl create --from SLOT | --file F --recipe R.json --to SLOT [--apply]")
		os.Exit(2)
	}
	if o.to < 0 || o.to > 511 {
		fail(fmt.Errorf("--to %d out of range 0..511", o.to))
	}
	if o.from >= 0 {
		if o.from > 511 {
			fail(fmt.Errorf("--from %d out of range 0..511", o.from))
		}
		if o.from == o.to {
			fail(fmt.Errorf("--from and --to are both %d: create needs two different slots", o.to))
		}
	}
	rf, err := os.Open(o.recipe)
	if err != nil {
		fail(err)
	}
	rec, err := recipe.Parse(rf)
	rf.Close()
	if err != nil {
		fail(fmt.Errorf("recipe %s: %w", o.recipe, err))
	}

	// --file alone needs no port: the preview stays fully offline.
	var s *device.Session
	if o.from >= 0 || o.apply {
		s = connect(log)
		defer s.Close()
	}

	var donor *patchpkg.Decoded
	var nameBefore string
	var donorLabel any = o.file
	if o.file != "" {
		pf, err := preset.Parse(o.file)
		if err != nil {
			fail(err)
		}
		donor, err = patchpkg.DecodeRawPatch(chunkPayloads(pf))
		if err != nil {
			fail(fmt.Errorf("donor %s: %w", o.file, err))
		}
		nameBefore, _ = patchpkg.PresetName(pf.Chunks[0].Payload)
	} else {
		d, derr := readSlotDump(s, o.from)
		if derr != nil {
			fail(fmt.Errorf("cannot read donor slot %d: %v", o.from, derr))
		}
		donor, err = patchpkg.DecodeRawPatch(dumpChunkPayloads(d))
		if err != nil {
			fail(fmt.Errorf("decode donor slot %d: %w", o.from, err))
		}
		nameBefore, _ = patchpkg.PresetName(d.Chunks[0].Payload)
		donorLabel = o.from
	}
	if donor.Empty {
		fail(errors.New("EMPTY_PATCH: donor carries no preset body"))
	}

	afterRaw, err := recipe.Apply(donor.RawPatch, rec)
	if err != nil {
		fail(fmt.Errorf("apply recipe: %w", err))
	}
	// Frame the applied image for the target slot: this also proves it is still
	// a legal 8-chunk preset before anything reaches the device.
	dump, err := patchpkg.BuildDump(afterRaw, o.to)
	if err != nil {
		fail(err)
	}
	applied, err := preset.ParseBytes("applied", dump)
	if err != nil {
		fail(fmt.Errorf("applied preset does not frame: %w", err))
	}
	afterDec, err := patchpkg.DecodeRawPatch(chunkPayloads(applied))
	if err != nil {
		fail(err)
	}
	nameAfter, _ := patchpkg.PresetName(applied.Chunks[0].Payload)

	res := cmap{
		"donor":          donorLabel,
		"target":         o.to,
		"name_before":    nameBefore,
		"name_after":     nameAfter,
		"changed_fields": diffRecipeFields(donor.Body, afterDec.Body, rec, nameBefore, nameAfter),
		"applied":        false,
	}
	if !o.apply {
		out(res)
		return
	}

	// A create overwrites the target: back it up first, never after.
	backupPath, err := backupSlotBeforeCreate(s, o.to)
	if err != nil {
		fail(fmt.Errorf("backup target slot %d: %w", o.to, err))
	}
	res["backup"] = backupPath
	res["applied"] = true
	// The load path is 7F 7F-addressed, exactly like `write`: a dump that still
	// carries the slot address is acknowledged but never lands in the buffer.
	loadDump, err := patchpkg.RetargetDumpToEditBuffer(dump)
	if err != nil {
		fail(err)
	}
	writeSlot(s, o.to, loadDump, afterRaw, chunkPayloads(applied), nil, true, res)
	ok, _ := res["raw_equal"].(bool)
	// A load the unit dropped would leave the old name in the slot, and the
	// canonical comparison alone cannot see that: check the name it reports.
	readName, _ := res["name"].(string)
	nameOK := readName == nameAfter
	res["name_matches"] = nameOK
	if ok && !nameOK {
		ok = false
		res["error"] = fmt.Sprintf("VERIFY_FAILED: slot %d reports %q, want %q", o.to, readName, nameAfter)
	}
	if ok {
		res["status"] = "verified_by_readback"
	} else {
		res["status"] = "verify_failed"
	}
	out(res)
	if !ok {
		os.Exit(1)
	}
}

// backupSlotBeforeCreate writes the target slot to
// ~/fm3-mcp-backups/pre-create-<ts>/slotNNN.syx before a create overwrites it.
// A slot that cannot be read aborts the create — no backup, no write.
func backupSlotBeforeCreate(s *device.Session, slot int) (string, error) {
	d, err := readSlotDump(s, slot)
	if err != nil {
		return "", err
	}
	var buf []byte
	buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
	for _, c := range d.Chunks {
		buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
	}
	buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "fm3-mcp-backups", "pre-create-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("slot%03d.syx", slot))
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// dumpChunkPayloads flattens a device dump into chunk payloads.
func dumpChunkPayloads(d *device.PresetDump) [][]byte {
	chs := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		chs = append(chs, c.Payload)
	}
	return chs
}

// readSlotDump reads one slot until a complete 8-chunk dump arrives. The unit
// drops frames for the first request after the port opens (measured here: an
// incomplete 0x77/0x78/0x79 chain), so a fresh session needs a retry; the
// attempt count is bounded and the last error is returned unchanged.
func readSlotDump(s *device.Session, slot int) (*device.PresetDump, error) {
	const attempts = 3
	var err error
	for i := 0; i < attempts; i++ {
		var d *device.PresetDump
		d, err = s.RequestStoredDump(slot, 3*time.Second)
		if err == nil && d != nil && d.Footer.Payload != nil {
			return d, nil
		}
		if d == nil || d.Footer.Payload == nil {
			if err == nil {
				err = device.ErrIncompleteDump
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return nil, err
}

// diffRecipeFields lists the recipe fields whose donor and applied values
// differ, in the vocabulary fm3_create_from_donor reports.
func diffRecipeFields(before, after []byte, rec recipe.Recipe, nameBefore, nameAfter string) []string {
	changed := []string{}
	add := func(field, b, a string) {
		if b != a {
			changed = append(changed, field)
		}
	}
	add("name", nameBefore, nameAfter)
	bBody, aBody := bodypkg.Decode(before), bodypkg.Decode(after)
	if rec.Amp != nil {
		ch := rec.Amp.Channel
		b, _ := ampChannelOf(bBody, ch)
		a, _ := ampChannelOf(aBody, ch)
		pre := fmt.Sprintf("amp.channel%d.", ch)
		add(pre+"type", b.Type, a.Type)
		add(pre+"drive", knobText(b.Drive), knobText(a.Drive))
		add(pre+"bass", knobText(b.Bass), knobText(a.Bass))
		add(pre+"mid", knobText(b.Mid), knobText(a.Mid))
		add(pre+"treble", knobText(b.Treble), knobText(a.Treble))
		add(pre+"presence", knobText(b.Presence), knobText(a.Presence))
		add(pre+"master", knobText(b.Master), knobText(a.Master))
	}
	for _, p := range rec.Params {
		if p.Knob != "" {
			// Knob-addressed params are listed in the catalog's vocabulary,
			// the same one fm3_create_from_donor reports.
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
		bv, okB := paramWord(before, bBody, p.Block, p.Channel, index)
		av, okA := paramWord(after, aBody, p.Block, p.Channel, index)
		if !okB || !okA {
			continue
		}
		add(fmt.Sprintf("params[%s:%d]", p.Block, index), knobText(bv), knobText(av))
	}
	for _, sc := range rec.Scenes {
		for block := range sc.Channels {
			add(fmt.Sprintf("scene[%d].channel[%s]", sc.Scene, block),
				sceneChannelOf(bBody, block, sc.Scene), sceneChannelOf(aBody, block, sc.Scene))
		}
		for block := range sc.Bypass {
			add(fmt.Sprintf("scene[%d].bypass[%s]", sc.Scene, block),
				sceneBypassOf(bBody, block, sc.Scene), sceneBypassOf(aBody, block, sc.Scene))
		}
	}
	sort.Strings(changed)
	return changed
}

// catalogKnobDiff reads one knob-addressed param out of the before and after
// bodies and renders both in the catalog row's display units. The block must
// appear exactly once in both images; anything else is under-reported here,
// never guessed.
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
	bBlocks := bodypkg.FindBlocks(before, cb.Cols)
	aBlocks := bodypkg.FindBlocks(after, cb.Cols)
	if len(bBlocks) != 1 || len(aBlocks) != 1 {
		return "", false, "", false
	}
	bRaw, errB := bodypkg.GetParamRaw(before, bBlocks[0], p.Channel, cp.ParamID)
	aRaw, errA := bodypkg.GetParamRaw(after, aBlocks[0], p.Channel, cp.ParamID)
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
	return knobText(v), true
}

func findBlockOf(b bodypkg.Body, name string) (bodypkg.Block, bool) {
	for _, blk := range b.Blocks {
		if blk.Block == name {
			return blk, true
		}
	}
	return bodypkg.Block{}, false
}

func ampChannelOf(b bodypkg.Body, ch int) (bodypkg.ChannelData, bool) {
	if ch < 0 || ch > 3 {
		return bodypkg.ChannelData{}, false
	}
	blk, ok := findBlockOf(b, "Amp")
	if !ok {
		return bodypkg.ChannelData{}, false
	}
	c, ok := blk.Channels[string("ABCD"[ch])]
	return c, ok
}

// paramWord reads one parameter word of a block channel straight from the
// decompressed body, using the same offset arithmetic as body.ApplyParams.
func paramWord(bodyBytes []byte, b bodypkg.Body, name string, ch, index int) (float64, bool) {
	blk, ok := findBlockOf(b, name)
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

func sceneChannelOf(b bodypkg.Body, name string, scene int) string {
	blk, ok := findBlockOf(b, name)
	if !ok || scene < 0 || scene >= len(blk.SceneChannels) {
		return ""
	}
	return blk.SceneChannels[scene]
}

func sceneBypassOf(b bodypkg.Body, name string, scene int) string {
	blk, ok := findBlockOf(b, name)
	if !ok || scene < 0 || scene >= len(blk.SceneBypass) {
		return ""
	}
	if blk.SceneBypass[scene] {
		return "true"
	}
	return "false"
}

// knobText renders a 0..10 display value at the resolution the device shows.
func knobText(v float64) string { return fmt.Sprintf("%.2f", v) }

func connect(log *slog.Logger) *device.Session {
	wait, hasWait := portWait()
	deadline := time.Now().Add(wait)
	for {
		link, err := transport.Open("")
		if err == nil {
			return device.NewSession(link, log)
		}
		if errors.Is(err, transport.ErrDeviceBusy) && reclaimRequested() && !editorStopped {
			// FM3-Edit holds the call-out node exclusively: nothing else can drive
			// the unit while it is connected. Quit it gracefully (never kill),
			// take the port, and bring the editor back when this command is done.
			if qerr := quitEditor(); qerr != nil {
				// Surface it once and exit without relaunching: on the -128 path
				// the user has to close the editor by hand, and on any other
				// failure editorStopped is still false, so restoreEditor is a
				// no-op anyway.
				fail(qerr)
			}
			editorStopped = true
			continue
		}
		if !hasWait || !errors.Is(err, transport.ErrDeviceBusy) || time.Now().After(deadline) {
			restoreEditor()
			fail(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// reclaimRequested reports whether the caller allows taking the port away from
// FM3-Edit for the duration of one command.
func reclaimRequested() bool {
	if v := strings.TrimSpace(os.Getenv("FM3_RECLAIM_EDITOR")); v == "1" || strings.EqualFold(v, "true") {
		return true
	}
	for _, a := range os.Args[1:] {
		if a == "--reclaim" {
			return true
		}
	}
	return false
}

// editorStopped records that this run quit FM3-Edit and must launch it again.
var editorStopped bool

const fm3EditorBundle = "com.FractalAudio.FM3Edit"

// errEditorDialog marks an AppleScript quit that failed because FM3-Edit is
// showing a modal dialog (error -128, "user canceled"). It is not retryable: the
// user has to close the editor by hand, so the command reports it once and exits
// instead of relaunching the editor in a loop.
var errEditorDialog = errors.New("FM3_EDITOR_DIALOG")

// quitEditorError classifies one failed AppleScript quit. -128 is AppleScript's
// "user canceled": an unsaved-changes prompt is the usual cause, and the editor
// keeps refusing until the user answers it.
func quitEditorError(out string, err error) error {
	lower := strings.ToLower(out)
	if strings.Contains(out, "-128") || strings.Contains(lower, "user canceled") || strings.Contains(out, "Отменено") {
		return fmt.Errorf("%w: FM3-Edit opened a dialog and refused to quit (AppleScript -128, user canceled). Close FM3-Edit manually (an unsaved-changes prompt is the usual cause) and re-run with --reclaim: %v", errEditorDialog, err)
	}
	return fmt.Errorf("quit %s: %v (%s)", fm3EditorBundle, err, strings.TrimSpace(out))
}

// quitEditor asks FM3-Edit to quit through AppleScript and waits for the serial
// node to be released. A kill is never used: an unsaved-edit dialog or a hung
// quit is reported instead of forcing the process down.
func quitEditor() error {
	if out, err := exec.Command("osascript", "-e", `tell application id "`+fm3EditorBundle+`" to quit`).CombinedOutput(); err != nil {
		return quitEditorError(string(out), err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if len(procsByName("FM3-Edit")) == 0 {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("FM3-Edit did not quit within 20s (unsaved changes?); port not taken")
}

// restoreEditor relaunches the editor this run quit. It is idempotent and safe
// to call from the normal exit path and from fail().
func restoreEditor() {
	if !editorStopped {
		return
	}
	editorStopped = false
	_ = exec.Command("open", "-b", fm3EditorBundle).Run()
}

func procsByName(name string) []string {
	out, _ := exec.Command("pgrep", "-fl", name).Output()
	return strings.Fields(string(out))
}

// portWait reads the --wait N seconds / FM3_WAIT_PORT option: with a port held by
// FM3-Edit the command then waits for the editor to let go instead of dying at
// once, so closing or disconnecting the editor is all the user has to do.
func portWait() (time.Duration, bool) {
	secs := 0
	has := false
	if v := strings.TrimSpace(os.Getenv("FM3_WAIT_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			secs, has = n, true
		}
	}
	for i, a := range os.Args {
		if a == "--wait" && i+1 < len(os.Args) {
			if n, err := strconv.Atoi(os.Args[i+1]); err == nil && n > 0 {
				secs, has = n, true
			}
		}
	}
	return time.Duration(secs) * time.Second, has
}

type cmap = map[string]any

func out(v any) {
	restoreEditor()
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func fail(err error) {
	restoreEditor()
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// parseWriteArgs разбирает `write FILE [SLOT] [--timings]`. Файл — первый
// аргумент, слот — первый позиционный после него; флаги распознаются отдельно,
// иначе SLOT нельзя было бы опустить.
func parseWriteArgs(args []string) (path, slotArg string, timings bool) {
	if len(args) == 0 {
		return "", "", false
	}
	path = args[0]
	for _, a := range args[1:] {
		switch {
		case a == "--timings":
			timings = true
		case strings.HasPrefix(a, "--"):
			continue // неизвестный флаг — не слот
		case slotArg == "":
			slotArg = a
		}
	}
	return path, slotArg, timings
}

// parsePatchArgs разбирает хвост `patch FILE --recipe R.json --out OUT.syx`.
func parsePatchArgs(args []string) (recipePath, outPath string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--recipe":
			if i+1 < len(args) {
				i++
				recipePath = args[i]
			}
		case "--out":
			if i+1 < len(args) {
				i++
				outPath = args[i]
			}
		}
	}
	return recipePath, outPath
}

func usage() {
	fmt.Fprintln(os.Stderr, `fm3ctl <command>

Чтение и диагностика:
  status                    порт, кто держит
  diag                      матрица возможностей протокола
  dump SLOT FILE            прочитать пресет в .syx
  inspect FILE              имя, CRC, блоки, сцены пресета из файла
  validate FILE             офлайн-валидация .syx
  edit-buffer               прочитать активный рабочий буфер (fn=0x43)
  probe EID PARAM ORD       послать typed-запись и собрать ответы прибора
  listen [SECONDS]          слушать кадры прибора (по умолчанию 5 с)
  params [BLOCK] [--usable] каталог параметров блока (JSON)
  params read FILE --block B
                            считанные значения каналов A..D из .syx (raw + display)
  commands [--surface cli|mcp]
                            реестр команд CLI и MCP
  fingerprint FILE --block B [--knobs a,b] --out OUT.syx
                            офлайн-отпечаток: A=16384, B=32767, чек-лист JSON

Запись (подтверждено на FM3 fw 13.00):
  write FILE [SLOT] [--timings]
                            загрузить пресет в буфер (7F 7F), STORE, readback;
                            --timings печатает *_ms по каждой стадии
  clone SRC DST             копировать пресет из файла в слот (старый путь)
  switch SLOT               переключить пресет (fn=0x01 sub=0x27)
  store SLOT                сохранить буфер в слот (fn=0x01 sub=0x26)
  setamp SRC --slot N ...   правка ампа: --type --drive --bass --mid --treble --master --presence
  patch FILE --recipe R.json --out OUT.syx
                            офлайн: применить рецепт и записать новый .syx (без устройства)
  create --from SLOT | --file F --recipe R.json --to SLOT [--apply]
                            создать пресет из донора: диф по умолчанию, с --apply
                            бэкап целевого слота + запись через write-путь
  setparam EID PARAM VALUE  непрерывная ручка (float32 display/10)
  settype EID TYPE          тип модели блока
  scene N / chan EID CH     сцена и канал блока
  backup DIR [--slots A-B] [--resume] [--reclaim]
                            сохранить слоты в каталог + manifest.json
  restore DIR [--slots A-B] [--apply] [--reclaim]
                            восстановить из бэкапа (по умолчанию dry-run)
  push FILE                 отправить дамп без STORE (диагностика)
  bench pacing              замер пейсинга загрузки буфера (5 кандидатов × 3 прогона)
  trysubs EID PARAM VALUE   перебор sub-action (диагностика)
  probeparam --block B (--knob K | --param-id N) --channel C (--norm F | --ordinal N) [--reclaim]
                            адресная проба на слоте 511 без STORE: запись в буфер, вердикт по буферу (PASS или FAIL, exit 1)
  probeparam --plan FILE.json [--start N] [--reclaim]
                            серия проб с правилами остановки (один коннект); --start N пропускает первые N проб (возобновление сессии после power-cycle), по одному дампу буфера на пробу
  buildmop ...              сборка пресета (исследовательское)`)
}
