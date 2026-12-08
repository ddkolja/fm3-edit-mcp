package main

import (
	"fmt"
	"os"

	"github.com/nikolai/fm3-edit-mcp/internal/patch"
	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

type view struct {
	path string
	raw  []byte
	body []byte
	name string
}

func load(path string) view {
	f, err := preset.Parse(path)
	if err != nil {
		panic(err)
	}
	chunks := make([][]byte, 0, len(f.Chunks))
	for _, c := range f.Chunks {
		chunks = append(chunks, c.Payload)
	}
	d, err := patch.DecodeRawPatch(chunks)
	if err != nil {
		panic(err)
	}
	n, _ := patch.PresetName(f.Chunks[0].Payload)
	fmt.Printf("%-60s name=%-16q raw=%5d body=%5d crc=%v\n", path, n, len(d.RawPatch), len(d.Body), d.CRCValid)
	return view{path: path, raw: d.RawPatch, body: d.Body, name: n}
}

func diff(a, b []byte, label string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	d := 0
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			if d < 10 {
				fmt.Printf("  %s byte %5d: %02x != %02x\n", label, i, a[i], b[i])
			}
			d++
		}
	}
	return d + (len(a) - n) + (len(b) - n)
}

func main() {
	if len(os.Args) != 3 {
		fmt.Println("usage: rawdiff <a.syx> <b.syx>")
		os.Exit(2)
	}
	a := load(os.Args[1])
	b := load(os.Args[2])
	fmt.Printf("  raw  differing bytes: %d\n", diff(a.raw, b.raw, "raw"))
	fmt.Printf("  body differing bytes: %d\n", diff(a.body, b.body, "body"))
}
