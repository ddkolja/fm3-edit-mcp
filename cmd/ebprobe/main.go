package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// Probe the edit buffer as a 0x03 dump addressed to 0x3FFF: this is what the
// device expects a load to produce, so its shape tells us the image size.
func main() {
	link, err := transport.Open("")
	if err != nil {
		panic(err)
	}
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer s.Close()

	d, err := s.RequestStoredDump(patch.EditBufferSlot, 4*time.Second)
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	fmt.Printf("head payload: % x\n", d.Head.Payload)
	fmt.Printf("chunks: %d\n", len(d.Chunks))
	for i, c := range d.Chunks {
		fmt.Printf("  chunk %d: fn=0x%02X payload=%d prefix=% x\n", i, c.Fn, len(c.Payload), c.Payload[:4])
	}
	fmt.Printf("footer payload: % x\n", d.Footer.Payload)
	chunks := make([][]byte, 0, len(d.Chunks))
	for _, c := range d.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		fmt.Println("decode error:", err)
		return
	}
	if len(os.Args) > 1 {
		var buf []byte
		buf = append(buf, sysex.Build(d.Head.Model, d.Head.Fn, d.Head.Payload)...)
		for _, c := range d.Chunks {
			buf = append(buf, sysex.Build(c.Model, c.Fn, c.Payload)...)
		}
		buf = append(buf, sysex.Build(d.Footer.Model, d.Footer.Fn, d.Footer.Payload)...)
		if werr := os.WriteFile(os.Args[1], buf, 0o644); werr != nil {
			fmt.Println("write error:", werr)
		} else {
			fmt.Printf("saved edit-buffer dump to %s (%d bytes)\n", os.Args[1], len(buf))
		}
	}
	name, _ := patch.PresetName(chunks[0])
	fmt.Printf("name=%q raw=%d body=%d comp=%d crc=%v\n", name, len(dec.RawPatch), len(dec.Body), dec.CompSize, dec.CRCValid)
}
