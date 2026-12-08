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
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

func ebHash(s *device.Session) (string, int, int) {
	eb, err := s.RequestEditBuffer(150*time.Millisecond, 3*time.Second)
	if err != nil {
		log.Fatalf("edit buffer: %v", err)
	}
	h := sha256.New()
	total := 0
	for _, b := range eb.Bodies {
		h.Write(b.Payload)
		total += len(b.Payload)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], len(eb.Bodies), total
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: upload-probe <file.syx>")
	}
	f, err := preset.Parse(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	dec, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		log.Fatal(err)
	}
	dump, err := patch.BuildDump(dec.RawPatch, 200)
	if err != nil {
		log.Fatal(err)
	}
	link, err := transport.Open("")
	if err != nil {
		log.Fatal(err)
	}
	s := device.NewSession(link, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer s.Close()

	before, n1, b1 := ebHash(s)
	fmt.Printf("edit buffer before: bodies=%d bytes=%d hash=%s\n", n1, b1, before)

	n, err := s.WritePresetDump(device.SplitFrames(dump), 3*time.Millisecond)
	if err != nil {
		log.Fatalf("write: %v", err)
	}
	fmt.Printf("pushed %d bytes (%d frames)\n", n, len(device.SplitFrames(dump)))
	time.Sleep(700 * time.Millisecond)

	after, n2, b2 := ebHash(s)
	fmt.Printf("edit buffer after:  bodies=%d bytes=%d hash=%s\n", n2, b2, after)
	fmt.Printf("upload changed the buffer: %v\n", before != after)
}
