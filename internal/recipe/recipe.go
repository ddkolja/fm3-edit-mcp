// Package recipe defines the declarative preset recipe format: the JSON that
// the CLI and MCP tools speak when they describe a change to a preset.
//
// The format mirrors the display units of the device (values 0..10), four
// channels (0..3) and eight scenes (0..7). Parse is deliberately strict: an
// unknown field, trailing data or an out-of-range number is an error, so a
// typo never turns into a silent no-op.
package recipe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Recipe is a single preset description. Every section is optional; a recipe
// containing only a name is legal.
type Recipe struct {
	Name   string      `json:"name,omitempty"`
	Amp    *AmpSpec    `json:"amp,omitempty"`
	Params []ParamSpec `json:"params,omitempty"`
	Scenes []SceneSpec `json:"scenes,omitempty"`
}

// AmpSpec addresses the amp block: a channel, an optional catalog type name and
// optional knob values in display units.
type AmpSpec struct {
	Channel  int      `json:"channel"`
	Type     string   `json:"type,omitempty"`
	Drive    *float64 `json:"drive,omitempty"`
	Bass     *float64 `json:"bass,omitempty"`
	Mid      *float64 `json:"mid,omitempty"`
	Treble   *float64 `json:"treble,omitempty"`
	Presence *float64 `json:"presence,omitempty"`
	Master   *float64 `json:"master,omitempty"`
}

// ParamSpec sets one parameter word of a block channel. A param is addressed
// either by the legacy body index or by a catalog knob name; Index == nil and
// Knob == "" keeps the legacy default of index 0. A knob value is in the
// catalog row's display units (ms, %, 0..10, ordinal), not necessarily 0..10.
type ParamSpec struct {
	Block   string  `json:"block"`
	Channel int     `json:"channel"`
	Index   *int    `json:"index,omitempty"`
	Knob    string  `json:"knob,omitempty"`
	Value   float64 `json:"value"`
}

// SceneSpec points blocks at channels or bypasses them per scene, and may carry
// the scene's display name (ASCII, up to 31 characters).
type SceneSpec struct {
	Scene    int               `json:"scene"`
	Name     string            `json:"name,omitempty"`
	Channels map[string]string `json:"channels,omitempty"`
	Bypass   map[string]bool   `json:"bypass,omitempty"`
}

// Parse decodes one recipe from r. Unknown fields are rejected, and any data
// after the top-level object is an error.
func Parse(r io.Reader) (Recipe, error) {
	var rec Recipe
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return Recipe{}, err
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); {
	case err == io.EOF:
	case err != nil:
		return Recipe{}, fmt.Errorf("trailing data after recipe: %v", err)
	default:
		return Recipe{}, errors.New("trailing data after recipe")
	}
	if err := validate(rec); err != nil {
		return Recipe{}, err
	}
	return rec, nil
}

func validate(rec Recipe) error {
	if rec.Amp != nil {
		if err := checkChannel(rec.Amp.Channel); err != nil {
			return err
		}
		knobs := map[string]*float64{
			"drive":    rec.Amp.Drive,
			"bass":     rec.Amp.Bass,
			"mid":      rec.Amp.Mid,
			"treble":   rec.Amp.Treble,
			"presence": rec.Amp.Presence,
			"master":   rec.Amp.Master,
		}
		for _, name := range []string{"drive", "bass", "mid", "treble", "presence", "master"} {
			if v := knobs[name]; v != nil && (*v < 0 || *v > 10) {
				return fmt.Errorf("amp.%s: value must be 0..10", name)
			}
		}
	}
	for _, p := range rec.Params {
		if p.Block == "" {
			return errors.New("block must not be empty")
		}
		if err := checkChannel(p.Channel); err != nil {
			return err
		}
		if p.Index != nil && p.Knob != "" {
			return fmt.Errorf("AMBIGUOUS_PARAM: %s.%s carries both an index and a knob", p.Block, p.Knob)
		}
		// A knob value is in the row's display units, so it is range-checked
		// against the catalog at Apply time, not against 0..10 here.
		if p.Knob != "" {
			continue
		}
		index := 0
		if p.Index != nil {
			index = *p.Index
		}
		if index < 0 {
			return errors.New("parameter index must be >= 0")
		}
		if p.Value < 0 || p.Value > 10 {
			return errors.New("value must be 0..10")
		}
	}
	for _, s := range rec.Scenes {
		if s.Scene < 0 || s.Scene > 7 {
			return errors.New("scene must be 0..7")
		}
		for block, letter := range s.Channels {
			if block == "" {
				return errors.New("block must not be empty")
			}
			if len(letter) != 1 || letter[0] < 'A' || letter[0] > 'D' {
				return errors.New("channel must be A..D")
			}
		}
	}
	return nil
}

func checkChannel(ch int) error {
	if ch < 0 || ch > 3 {
		return errors.New("channel must be 0..3")
	}
	return nil
}
