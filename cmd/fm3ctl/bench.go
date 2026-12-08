package main

// bench pacing: перебирает пресеты пейсинга загрузки edit-буфера и печатает
// по одной компактной JSON-строке на прогон. Это измерение, которое решает
// новые дефолты LoadOptions (B4). Каждый прогон доказывается реальной сменой
// буфера: EditBufferHash до, LoadEditBuffer, WaitEditBufferChange(500ms) после;
// ok = изменение буфера И per-frame ack.
//
// Перед каждым прогоном буфер переводится на другой пресет (слот 199, читается
// с устройства): повторная загрузка того же изображения hash не меняет, и
// прогон выглядел бы как "не сработало" (ср. note UPLOAD_INERT в main.go).
// Время этой подготовки в измерение не входит.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

const (
	benchTargetFixture = "internal/mcpserver/testdata/slot200-metallica-mop.syx"
	benchAltSlot       = 199
	benchRepeats       = 3
	benchChangeTimeout = 500 * time.Millisecond
)

func cmdBench(args []string) {
	if len(args) == 0 || args[0] != "pacing" {
		usage()
		os.Exit(2)
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	s := connect(log)
	defer s.Close()

	target := loadBenchFixture(benchTargetFixture)
	alt, err := readBenchAlt(s, benchAltSlot)
	if err != nil {
		fail(fmt.Errorf("bench alternate preset: %w", err))
	}

	cands := []device.LoadOptions{
		{ChunkBytes: 64, ChunkGap: 12 * time.Millisecond, BurstSlices: 4},
		{ChunkBytes: 128, ChunkGap: 6 * time.Millisecond, BurstSlices: 4},
		{ChunkBytes: 256, ChunkGap: 4 * time.Millisecond, BurstSlices: 8},
		{ChunkBytes: 512, ChunkGap: 2 * time.Millisecond, BurstSlices: 8},
		{ChunkBytes: 1024, ChunkGap: 0, BurstSlices: 1},
	}

	emit := func(v cmap) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	row := func(c device.LoadOptions, run int) cmap {
		return cmap{"chunk_bytes": c.ChunkBytes, "gap_ms": c.ChunkGap.Milliseconds(),
			"burst": c.BurstSlices, "run": run}
	}

	noAnswer := 0
	aborted := false
	for _, c := range cands {
		for run := 1; run <= benchRepeats && !aborted; run++ {
			r := row(c, run)
			// Подготовка: другой пресет в буфере, чтобы целевая загрузка
			// гарантированно меняла изображение.
			if _, altErr := s.LoadEditBuffer(alt, device.LoadOptions{}); altErr != nil {
				r["ms"] = -1
				r["ok"] = false
				r["preload_error"] = altErr.Error()
				emit(r)
				if _, hashErr := s.EditBufferHash(); hashErr != nil {
					noAnswer++
				}
				if noAnswer >= benchRepeats {
					aborted = true
				}
				continue
			}

			before, err := s.EditBufferHash()
			if err != nil {
				r["ms"] = -1
				r["ok"] = false
				r["error"] = err.Error()
				emit(r)
				noAnswer++
				if noAnswer >= benchRepeats {
					aborted = true
				}
				continue
			}

			res, loadErr := s.LoadEditBuffer(target, c)
			changed := false
			var waitErr error
			if loadErr == nil {
				changed, waitErr = s.WaitEditBufferChange(before, benchChangeTimeout)
			}
			if loadErr != nil {
				noAnswer = 0 // отказ кадра — не мёртвый порт
			}

			r["ms"] = res.Elapsed.Milliseconds()
			r["ok"] = loadErr == nil && waitErr == nil && changed && res.Acked
			r["changed"] = changed
			r["acked"] = res.Acked
			r["mode"] = res.Mode
			r["pacing_ms"] = res.PacingMs
			r["ack_ms"] = res.AckMs
			r["settle_ms"] = res.SettleMs
			if loadErr != nil {
				r["error"] = loadErr.Error()
			}
			if waitErr != nil {
				r["error"] = waitErr.Error()
				noAnswer++
			}
			emit(r)
			if noAnswer >= benchRepeats {
				aborted = true
			}
		}
	}
	if aborted {
		fmt.Fprintln(os.Stderr, "bench: edit buffer unreachable, sweep aborted")
		os.Exit(1)
	}
}

// loadBenchFixture читает .syx и перенацеливает дамп на edit-буфер (7F 7F).
func loadBenchFixture(path string) [][]byte {
	pf, err := preset.Parse(path)
	if err != nil {
		fail(fmt.Errorf("bench fixture %s: %w", path, err))
	}
	dump, err := patch.RetargetDumpToEditBuffer(pf.Bytes())
	if err != nil {
		fail(fmt.Errorf("bench retarget %s: %w", path, err))
	}
	return device.SplitFrames(dump)
}

// readBenchAlt читает хранимый пресет с устройства и перенацеливает его на
// edit-буфер — это «другое изображение» для подготовки между прогонами.
func readBenchAlt(s *device.Session, slot int) ([][]byte, error) {
	d, err := s.RequestStoredDump(slot, 3*time.Second)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Footer.Payload == nil {
		return nil, fmt.Errorf("slot %d: incomplete dump", slot)
	}
	var buf []byte
	buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
	for _, c := range d.Chunks {
		buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
	}
	buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
	dump, err := patch.RetargetDumpToEditBuffer(buf)
	if err != nil {
		return nil, err
	}
	return device.SplitFrames(dump), nil
}
