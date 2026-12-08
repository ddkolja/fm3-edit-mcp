// Command fm3ctl is a thin CLI over the same device API the MCP server uses.
// It exists so the protocol layer can be exercised without an MCP client.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	backuppkg "github.com/nikolai/fm3-edit-mcp/internal/backup"
	bodypkg "github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/device"
	patchpkg "github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/recipe"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	switch cmd {
	case "status":
		port, err := transport.Detect()
		if err != nil {
			fail(err)
		}
		busy, holder := transport.IsBusy(port)
		out(cmap{"port": port, "busy": busy, "holder": holder})
	case "diag":
		port, _ := transport.Detect()
		busy, holder := transport.IsBusy(port)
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
		out(cmap{"slot": slot, "path": path, "bytes": len(buf), "chunks": len(d.Chunks)})
	case "write":
		// fm3ctl write FILE [SLOT] — загрузить пресет в edit buffer (7F 7F),
		// сохранить в слот и проверить readback'ом. Без SLOT берётся слот из head файла.
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		path, slotArg, timings := parseWriteArgs(os.Args[2:])
		pf, err := preset.Parse(path)
		if err != nil {
			fail(err)
		}
		slot := int(pf.Head.Payload[0])<<7 | int(pf.Head.Payload[1])
		if slotArg != "" {
			slot = 0
			fmt.Sscanf(slotArg, "%d", &slot)
		}
		s := connect(log)
		defer s.Close()

		// Единственный работающий путь записи: адрес 7F 7F и кадры из дампа как есть.
		dump, err := patchpkg.RetargetDumpToEditBuffer(pf.Bytes())
		if err != nil {
			fail(err)
		}
		wantRaw := wantPatchOf(pf).RawPatch
		res := cmap{"slot": slot}
		writeSlot(s, slot, dump, wantRaw, chunkPayloads(pf), timings, false, res)
		out(res)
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
		args := os.Args[3:]
		var slot = -1
		ch := 0
		var outPath string
		edit := bodypkg.AmpEdit{}
		num := func(s string) *float64 { var f float64; fmt.Sscanf(s, "%f", &f); return &f }
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "--slot":
				i++
				fmt.Sscanf(args[i], "%d", &slot)
			case "--ch":
				i++
				switch args[i] {
				case "A", "a":
					ch = 0
				case "B", "b":
					ch = 1
				case "C", "c":
					ch = 2
				case "D", "d":
					ch = 3
				}
			case "--out":
				i++
				outPath = args[i]
			case "--type":
				i++
				var t int
				fmt.Sscanf(args[i], "%d", &t)
				edit.TypeID = &t
			case "--drive":
				i++
				edit.Drive = num(args[i])
			case "--bass":
				i++
				edit.Bass = num(args[i])
			case "--mid":
				i++
				edit.Mid = num(args[i])
			case "--treble":
				i++
				edit.Treble = num(args[i])
			case "--master":
				i++
				edit.Master = num(args[i])
			case "--presence":
				i++
				edit.Presence = num(args[i])
			case "--depth":
				i++
				edit.Depth = num(args[i])
			case "--sag":
				i++
				edit.Sag = num(args[i])
			}
		}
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
		out(cmap{"name": name, "crc_valid": dec.CRCValid, "body_bytes": len(dec.Body), "grid": bd.Grid, "blocks": bd.Blocks})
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
			_ = s.SendRaw(device.BuildStorePreset(199))
			time.Sleep(900 * time.Millisecond)
			d, err := s.RequestStoredDump(199, 3*time.Second)
			if d == nil || d.Footer.Payload == nil {
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "error": fmt.Sprint(err)})
				continue
			}
			chs := make([][]byte, 0, len(d.Chunks))
			for _, c := range d.Chunks {
				chs = append(chs, c.Payload)
			}
			dec, derr := patchpkg.DecodeRawPatch(chs)
			if derr != nil {
				results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "decode_error": derr.Error()})
				continue
			}
			bd := bodypkg.Decode(dec.Body)
			drive := -1.0
			for _, b := range bd.Blocks {
				if b.Block == "Amp" {
					drive = b.Channels["A"].Drive
				}
			}
			results = append(results, cmap{"sub": fmt.Sprintf("0x%02X", sub), "amp_drive_chA": drive})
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
		time.Sleep(900 * time.Millisecond)
		out(cmap{"switched_to": slot})
	case "store":
		if len(os.Args) < 3 {
			usage()
			os.Exit(2)
		}
		var slot int
		fmt.Sscanf(os.Args[2], "%d", &slot)
		s := connect(log)
		defer s.Close()
		payload := []byte{0x26, 0, 0, 0, 0, 0, byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
		if err := s.Send(0x01, payload); err != nil {
			fail(err)
		}
		time.Sleep(900 * time.Millisecond)
		d, err := s.RequestStoredDump(slot, 3*time.Second)
		res := cmap{"stored_slot": slot}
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
		time.Sleep(500 * time.Millisecond)
		storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(dst & 0x7F), byte((dst >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
		if err := s.Send(0x01, storePayload); err != nil {
			fail(err)
		}
		time.Sleep(900 * time.Millisecond)
		d, err := s.RequestStoredDump(dst, 3*time.Second)
		res := cmap{"written_bytes": n, "target_slot": dst, "source": srcPath, "store_sent": true}
		if d == nil || d.Footer.Payload == nil {
			res["read_back"] = false
			res["error"] = fmt.Sprint(err)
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
		res["raw_equal"] = string(gp.RawPatch) == string(dec.RawPatch)
		res["body_equal"] = string(gp.Body) == string(dec.Body)
		out(res)
	case "edit-buffer":
		s := connect(log)
		defer s.Close()
		d, err := s.RequestEditBuffer(120*time.Millisecond, 2*time.Second)
		if err != nil {
			fail(err)
		}
		out(cmap{"bodies": len(d.Bodies), "head_hex": fmt.Sprintf("% x", sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload))})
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
func writeSlot(s *device.Session, slot int, dump, wantRaw []byte, wantChunks [][]byte, timings, canonical bool, res cmap) {
	// Если в буфере уже лежит ровно этот пресет ("скопировать текущий звук в
	// другой слот"), загрузка — чистый убыток: ~1.2 s кадров, после которых
	// STORE всё равно сохраняет буфер. Дамп не отправляем вовсе. Нечитаемый
	// буфер (пустой прибор, мусорный ответ) не пропускает загрузку.
	bufRaw, bufErr := s.EditBufferRaw()
	bufChanged := false
	if bufErr == nil && string(bufRaw) == string(wantRaw) {
		res["load_mode"] = "skipped_identical"
		res["load_acked"] = false
		res["note"] = "буфер уже содержал этот пресет; загрузка пропущена"
	} else {
		bufBefore, err := s.EditBufferHash()
		if err != nil {
			fail(err)
		}
		loadRes, err := s.LoadEditBuffer(device.SplitFrames(dump), device.LoadOptions{})
		res["load_mode"] = loadRes.Mode
		res["load_acked"] = loadRes.Acked
		if timings {
			res["load_probe_ms"] = loadRes.ProbeMs
			res["load_ack_ms"] = loadRes.AckMs
			res["load_pacing_ms"] = loadRes.PacingMs
			res["load_settle_ms"] = loadRes.SettleMs
		}
		if err != nil {
			res["error"] = err.Error()
			out(res)
			os.Exit(1)
		}
		changed, err := s.WaitEditBufferChange(bufBefore, 2*time.Second)
		if err != nil {
			fail(err)
		}
		bufChanged = changed
		if !changed && !canonical {
			cur, rawErr := s.EditBufferRaw()
			if rawErr != nil || string(cur) != string(wantRaw) {
				res["error"] = "UPLOAD_INERT: буфер не изменился, STORE не отправлен"
				out(res)
				os.Exit(1)
			}
			res["note"] = "буфер уже содержал этот пресет"
		}
	}
	res["buffer_changed"] = true
	if canonical {
		// The buffer now holds the loaded image in the device's own encoding;
		// those are the only bytes STORE can hand back.
		cur, err := s.EditBufferRaw()
		if err != nil {
			fail(fmt.Errorf("read edit buffer after load: %w", err))
		}
		wantRaw = cur
		res["verify_source"] = "edit_buffer"
		if !bufChanged {
			// The unit re-encodes on load, so an acked load of an image the
			// buffer already held is a byte-level no-op here. STORE still
			// writes the buffer; the readback name check below catches a load
			// that was silently dropped.
			res["note"] = "буфер уже содержал это изображение (в кодировке прибора); загрузка не изменила байты"
			res["buffer_changed"] = false
		}
	}
	storePayload := []byte{0x26, 0, 0, 0, 0, 0, byte(slot & 0x7F), byte((slot >> 7) & 0x7F), 0, 0, 0, 0, 0, 0, 0}
	storeStart := time.Now()
	if err := s.Send(0x01, storePayload); err != nil {
		fail(err)
	}
	res["store_sent"] = true
	// Poll the slot instead of sleeping blindly after STORE. Measured on this
	// unit: after a STORE the FM3 ignores sysex for ~1.4-2.3 s while it writes
	// flash, so the poll window must cover that; a 1.5 s cap timed out.
	const storePollTimeout = 3 * time.Second
	stored, err := backuppkg.WaitStoredMatch(s, slot, wantRaw, storePollTimeout)
	if timings {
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
	if timings {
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

// ---- create: donor + recipe → target slot -----------------------------------

// createOpts is one parsed `create` request; from is -1 when --file is the donor.
type createOpts struct {
	from   int
	file   string
	recipe string
	to     int
	apply  bool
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
	writeSlot(s, o.to, loadDump, afterRaw, chunkPayloads(applied), false, true, res)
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
		bv, okB := paramWord(before, bBody, p.Block, p.Channel, p.Index)
		av, okA := paramWord(after, aBody, p.Block, p.Channel, p.Index)
		if !okB || !okA {
			continue
		}
		add(fmt.Sprintf("params[%s:%d]", p.Block, p.Index), knobText(bv), knobText(av))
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
	link, err := transport.Open("")
	if err != nil {
		fail(err)
	}
	return device.NewSession(link, log)
}

type cmap = map[string]any

func out(v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func fail(err error) {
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
  probe / listen            сырые пробы и приём кадров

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
  backup DIR [--slots A-B] [--resume]
                            сохранить слоты в каталог + manifest.json
  restore DIR [--slots A-B] [--apply]
                            восстановить из бэкапа (по умолчанию dry-run)
  push FILE                 отправить дамп без STORE (диагностика)
  bench pacing              замер пейсинга загрузки буфера (5 кандидатов × 3 прогона)
  trysubs EID PARAM VALUE   перебор sub-action (диагностика)
  buildmop ...              сборка пресета (исследовательское)`)
}
