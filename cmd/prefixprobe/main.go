package main

import (
	"fmt"
	"os"

	"github.com/nikolai/fm3-edit-mcp/internal/preset"
)

func main() {
	for _, path := range os.Args[1:] {
		f, err := preset.Parse(path)
		if err != nil {
			fmt.Printf("%s: %v\n", path, err)
			continue
		}
		fmt.Printf("%s: head=% x chunks=%d\n", path, f.Head.Payload, len(f.Chunks))
		for i, c := range f.Chunks {
			fmt.Printf("   chunk %d prefix=% x len=%d\n", i, c.Payload[:4], len(c.Payload))
		}
	}
}
