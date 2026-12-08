// Command genfixture builds a differently-named FM3 preset fixture out of a
// real hardware dump: it renames the preset inside chunk 0, recomputes the
// container CRC and reframes the dump for the target slot.
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatalf("usage: genfixture <src.syx> <name> <out.syx>")
	}
	src, name, out := os.Args[1], os.Args[2], os.Args[3]
	f, err := preset.Parse(src)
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
	if len(name) > 32 {
		log.Fatal("name must be <= 32 bytes")
	}
	// The name occupies 16 words starting at word 4 of chunk 0; chunk 0 starts
	// at raw offset 0 and every word is little-endian at 2*n.
	raw := append([]byte(nil), dec.RawPatch...)
	for i := 0; i < 16; i++ {
		lo, hi := byte(0), byte(0)
		if 2*i < len(name) {
			lo = name[2*i]
		}
		if 2*i+1 < len(name) {
			hi = name[2*i+1]
		}
		raw[2*(patch.PresetNameFirstWord+i)] = lo
		raw[2*(patch.PresetNameFirstWord+i)+1] = hi
	}
	fixed := patch.ReencodeRawPatch(raw, dec.Body)
	dump, err := patch.BuildDump(fixed, 199)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(out, dump, 0o644); err != nil {
		log.Fatal(err)
	}
	check, err := preset.Parse(out)
	if err != nil {
		log.Fatal(err)
	}
	got, _ := patch.PresetName(check.Chunks[0].Payload)
	fmt.Printf("wrote %s: name=%q chunks=%d bytes=%d\n", out, got, len(check.Chunks), len(dump))
}
