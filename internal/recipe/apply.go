package recipe

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nikolai/fm3-edit-mcp/internal/body"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
)

// Apply writes a recipe into an unpacked raw_patch and returns a new image with
// a fresh CRC. The input is never modified: the decompressed body and the
// re-encoded container are both copies, so a rejected recipe leaves the caller's
// buffer intact.
//
// The order of operations is fixed: indexed params, then the amp block, then
// scenes, then the name last — the body is edited and re-encoded before the name
// is written, so the CRC is only ever computed over the final image.
func Apply(rawPatch []byte, r Recipe) ([]byte, error) {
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

	for _, p := range r.Params {
		if err := body.ApplyParams(d, p.Block, p.Channel, map[int]float64{p.Index: p.Value}); err != nil {
			return nil, fmt.Errorf("param %s index %d: %w", p.Block, p.Index, err)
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
