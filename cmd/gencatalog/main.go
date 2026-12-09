package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
)

const (
	sourceRepo    = "github.com/TheAndrewStaker/mcp-midi-control"
	sourceLicense = "Apache-2.0"

	paramsRel = "packages/fractal-midi/src/gen3/fm3/params.ts"
	rangesRel = "packages/fractal-midi/src/gen3/fm3/ranges.generated.ts"
)

func main() {
	ref := flag.String("ref", "", "path to the mcp-midi-control checkout")
	overlayPath := flag.String("overlay", "internal/catalog/overlay.json", "hardware-evidence overlay JSON")
	outPath := flag.String("out", "internal/catalog/params.json", "catalog JSON to write")
	flag.Parse()
	if *ref == "" {
		fmt.Fprintln(os.Stderr, "USAGE: gencatalog --ref <mcp-midi-control> [--overlay FILE] [--out FILE]")
		os.Exit(2)
	}
	if err := run(*ref, *overlayPath, *outPath); err != nil {
		fmt.Fprintf(os.Stderr, "gencatalog: %v\n", err)
		os.Exit(1)
	}
}

func run(ref, overlayPath, outPath string) error {
	commit, err := gitOutput(ref, "rev-parse", "--short", "HEAD")
	if err != nil {
		return fmt.Errorf("REF_COMMIT: %v", err)
	}
	dirty, err := gitOutput(ref, "status", "--porcelain", "--", paramsRel, rangesRel)
	if err != nil {
		return fmt.Errorf("REF_STATUS: %v", err)
	}
	if strings.TrimSpace(dirty) != "" {
		return fmt.Errorf("REF_DIRTY: %s has uncommitted changes:\n%s", ref, strings.TrimSpace(dirty))
	}

	paramsTS, err := os.ReadFile(filepath.Join(ref, paramsRel))
	if err != nil {
		return fmt.Errorf("REF_READ: %v", err)
	}
	rangesTS, err := os.ReadFile(filepath.Join(ref, rangesRel))
	if err != nil {
		return fmt.Errorf("REF_READ: %v", err)
	}
	overlay, err := os.ReadFile(overlayPath)
	if err != nil {
		return fmt.Errorf("OVERLAY_READ: %v", err)
	}

	src := catalog.Source{
		Repo:    sourceRepo,
		Commit:  commit,
		Files:   []string{paramsRel, rangesRel},
		License: sourceLicense,
	}
	cat, err := Generate(paramsTS, rangesTS, overlay, src)
	if err != nil {
		return err
	}
	out, err := marshalCatalog(cat)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(outPath); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("WRITE_OUTPUT: %v", err)
		}
	}
	// Write-then-rename so a failure mid-write cannot truncate the committed JSON.
	tmp := outPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("WRITE_OUTPUT: %v", err)
	}
	if err := os.Rename(tmp, outPath); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("WRITE_OUTPUT: %v", err)
	}
	fmt.Printf("wrote %s (%d blocks, %d params)\n", outPath, len(cat.Blocks), len(cat.Params))
	return nil
}

// gitOutput runs git inside dir and returns its trimmed stdout.
func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
