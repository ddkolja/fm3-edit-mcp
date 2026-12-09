package recipe

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/catalog"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
)

// Apply writes a recipe into an unpacked raw_patch and returns a new image with
// a fresh CRC. The input is never modified: the decompressed body and the
// re-encoded container are both copies, so a rejected recipe leaves the caller's
// buffer intact.
//
// The order of operations is fixed: every knob-addressed param is resolved
// against the catalog first (a bad name, an unverified row or an out-of-range
// value fails before any body edit), then indexed params, then the amp block,
// then scenes, then the name last — the body is edited and re-encoded before the
// name is written, so the CRC is only ever computed over the final image.
func Apply(rawPatch []byte, r Recipe) ([]byte, error) {
	// Legacy recipes never touch the catalog; load it only when a knob param
	// needs it.
	var cat *catalog.Catalog
	for _, p := range r.Params {
		if p.Knob == "" {
			continue
		}
		c, err := catalog.Default()
		if err != nil {
			return nil, fmt.Errorf("catalog: %w", err)
		}
		cat = c
		break
	}
	return applyWithCatalog(rawPatch, r, cat)
}

// applyWithCatalog is Apply with an explicit catalog, so tests can exercise
// catalog-dependent paths (for example AMBIGUOUS_BLOCK) on a small fixture.
func applyWithCatalog(rawPatch []byte, r Recipe, cat *catalog.Catalog) ([]byte, error) {
	if len(rawPatch) < patch.RawPatchBodyOffset {
		return nil, fmt.Errorf("raw_patch too short: %d bytes", len(rawPatch))
	}
	decompSize := int(uint16(rawPatch[patch.RawPatchDecompSize]) | uint16(rawPatch[patch.RawPatchDecompSize+1])<<8)
	compSize := int(uint16(rawPatch[patch.RawPatchCompSize]) | uint16(rawPatch[patch.RawPatchCompSize+1])<<8)
	if compSize == 0 {
		return nil, errors.New("EMPTY_PATCH: raw_patch carries no compressed body")
	}
	if patch.RawPatchBodyOffset+compSize > len(rawPatch) {
		return nil, errors.New("PATCH_BAD_SIZE: compressed body overruns the image")
	}
	decoded, err := patch.HuffmanUncompress(rawPatch[patch.RawPatchBodyOffset:patch.RawPatchBodyOffset+compSize], decompSize)
	if err != nil {
		return nil, fmt.Errorf("decompress body: %w", err)
	}
	d := append([]byte(nil), decoded...)

	// Resolve catalog names before touching the body: an unknown type is a
	// recipe error, not a half-applied patch.
	var ampType *int
	if r.Amp != nil && r.Amp.Type != "" {
		id, ok := body.TypeID("Amp", r.Amp.Type)
		if !ok {
			return nil, fmt.Errorf("UNKNOWN_TYPE: amp type %q is not in the catalog", r.Amp.Type)
		}
		ampType = &id
	}

	// Resolve every name-addressed param before the first body edit, so a
	// rejected knob never leaves a half-applied patch behind.
	knobs, err := resolveKnobs(cat, d, r.Params)
	if err != nil {
		return nil, err
	}

	for i, p := range r.Params {
		if w := knobs[i]; w != nil {
			if err := body.SetParamRaw(d, w.blk, p.Channel, w.param.ParamID, w.raw); err != nil {
				return nil, fmt.Errorf("param %s.%s: %w", w.param.Block, w.param.Knob, err)
			}
			continue
		}
		index := 0
		if p.Index != nil {
			index = *p.Index
		}
		if err := body.ApplyParams(d, p.Block, p.Channel, map[int]float64{index: p.Value}); err != nil {
			return nil, fmt.Errorf("param %s index %d: %w", p.Block, index, err)
		}
	}

	if r.Amp != nil {
		edit := body.AmpEdit{
			Channel:  r.Amp.Channel,
			TypeID:   ampType,
			Drive:    r.Amp.Drive,
			Bass:     r.Amp.Bass,
			Mid:      r.Amp.Mid,
			Treble:   r.Amp.Treble,
			Presence: r.Amp.Presence,
			Master:   r.Amp.Master,
		}
		if err := body.ApplyAmpEdit(d, edit); err != nil {
			return nil, fmt.Errorf("amp: %w", err)
		}
	}

	for _, s := range r.Scenes {
		if s.Name != "" {
			if err := body.SetSceneName(d, s.Scene, s.Name); err != nil {
				return nil, fmt.Errorf("scene %d name: %w", s.Scene, err)
			}
		}
		for block, letter := range s.Channels {
			if len(letter) != 1 {
				return nil, fmt.Errorf("scene %d block %s: channel %q must be A..D", s.Scene, block, letter)
			}
			ch := strings.IndexByte("ABCD", letter[0])
			if ch < 0 {
				return nil, fmt.Errorf("scene %d block %s: channel %q must be A..D", s.Scene, block, letter)
			}
			if err := body.SetSceneChannel(d, block, s.Scene, ch); err != nil {
				return nil, fmt.Errorf("scene %d block %s: %w", s.Scene, block, err)
			}
		}
		for block, bypass := range s.Bypass {
			if err := body.SetSceneBypass(d, block, s.Scene, bypass); err != nil {
				return nil, fmt.Errorf("scene %d block %s: %w", s.Scene, block, err)
			}
		}
	}

	out := patch.ReencodeRawPatch(rawPatch, d)
	if r.Name != "" {
		if err := patch.SetPresetName(out, r.Name); err != nil {
			return nil, fmt.Errorf("name: %w", err)
		}
	}
	return out, nil
}

// knobWrite is one name-addressed parameter resolved to a body word.
type knobWrite struct {
	blk   body.ChainBlock
	param catalog.Param
	raw   uint16
}

// resolveKnobs resolves every knob param of the recipe against cat and the
// decoded body. Entries for legacy (index-addressed) params stay nil.
func resolveKnobs(cat *catalog.Catalog, d []byte, params []ParamSpec) ([]*knobWrite, error) {
	out := make([]*knobWrite, len(params))
	for i, p := range params {
		if p.Knob == "" {
			continue
		}
		w, err := resolveKnob(cat, d, p)
		if err != nil {
			return nil, err
		}
		out[i] = w
	}
	return out, nil
}

// resolveKnob follows the contract's order: catalog lookup, usability, encoding,
// then the body block. The returned error text is passed through unwrapped so
// callers can match its UPPER_SNAKE prefix.
func resolveKnob(cat *catalog.Catalog, d []byte, p ParamSpec) (*knobWrite, error) {
	if cat == nil {
		return nil, errors.New("catalog unavailable: cannot resolve a knob-addressed param")
	}
	cp, err := cat.Lookup(p.Block, p.Knob)
	if err != nil {
		return nil, err
	}
	if !cp.Usable() {
		return nil, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s (status %s, encoding %s)",
			cp.Block, cp.Knob, cp.Status, cp.Encoding)
	}
	raw, err := catalog.Encode(cp, p.Value)
	if err != nil {
		return nil, err
	}
	blk, err := findCatalogBlock(cat, d, cp.Block)
	if err != nil {
		return nil, err
	}
	if _, err := body.ParamOffset(blk, p.Channel, cp.ParamID); err != nil {
		return nil, fmt.Errorf("param %s.%s: %w", cp.Block, cp.Knob, err)
	}
	return &knobWrite{blk: blk, param: cp, raw: raw}, nil
}

// findCatalogBlock locates a catalog block in the decoded body by its column
// count. Zero matches is BLOCK_NOT_FOUND; more than one is ambiguous until
// block instances are addressed.
func findCatalogBlock(cat *catalog.Catalog, d []byte, name string) (body.ChainBlock, error) {
	cb, ok := cat.Block(name)
	if !ok {
		return body.ChainBlock{}, fmt.Errorf("UNKNOWN_BLOCK: %q", name)
	}
	blocks := body.FindBlocks(d, cb.Cols)
	switch len(blocks) {
	case 0:
		return body.ChainBlock{}, fmt.Errorf("BLOCK_NOT_FOUND: %s (cols %v) is not in the preset chain", name, cb.Cols)
	case 1:
		return blocks[0], nil
	default:
		return body.ChainBlock{}, fmt.Errorf("AMBIGUOUS_BLOCK: %s matches %d blocks with cols %v", name, len(blocks), cb.Cols)
	}
}
