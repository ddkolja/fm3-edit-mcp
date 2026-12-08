package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// ebHash fingerprints the edit buffer the way the unit exposes it as a preset
// dump (fn=0x03 addressed to 0x3FFF): that is the image a load is supposed to
// replace. fn=0x43 returns a much larger, different structure.
func ebHash(s *device.Session) (string, int, int) {
	d, err := s.RequestStoredDump(patch.EditBufferSlot, 4*time.Second)
	if err != nil {
		log.Fatalf("edit buffer dump: %v", err)
	}
	h := sha256.New()
	total := 0
	for _, c := range d.Chunks {
		h.Write(c.Payload)
		total += len(c.Payload)
	}
	name := ""
	if len(d.Chunks) > 0 {
		name, _ = patch.PresetName(d.Chunks[0].Payload)
	}
	fmt.Printf("   (buffer dump name=%q head=% x)\n", name, d.Head.Payload)
	return hex.EncodeToString(h.Sum(nil))[:16], len(d.Chunks), total
}

// upload-probe: load a preset dump into the edit buffer (7F 7F), report the
// per-frame ack mode, and whether the buffer actually changed.
func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: uploadprobe <file.syx>")
	}
	raw, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	dump, err := patch.RetargetDumpToEditBuffer(raw)
	if err != nil {
		log.Fatal(err)
	}
	frames := device.SplitFrames(dump)
	fmt.Printf("frames=%d bytes=%d\n", len(frames), len(dump))
	for i, f := range frames {
		fmt.Printf("  frame %d fn=0x%02X len=%d\n", i, f[5], len(f))
	}

	link, err := transport.Open("")
	if err != nil {
		log.Fatal(err)
	}
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer s.Close()

	before, n1, b1 := ebHash(s)
	fmt.Printf("buffer before: bodies=%d bytes=%d hash=%s\n", n1, b1, before)

	res, err := s.LoadEditBuffer(frames, device.LoadOptions{})
	fmt.Printf("load: mode=%s acked=%t frames=%d elapsed=%s refusal=%q err=%v\n",
		res.Mode, res.Acked, res.Frames, res.Elapsed, res.Refusal, err)

	time.Sleep(500 * time.Millisecond)
	after, n2, b2 := ebHash(s)
	fmt.Printf("buffer after:  bodies=%d bytes=%d hash=%s\n", n2, b2, after)
	fmt.Printf("changed: %v\n", before != after)

}
