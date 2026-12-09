package recipe

import (
	"strings"
	"testing"
)

func TestParseValid(t *testing.T) {
	cases := []struct {
		name  string
		json  string
		check func(t *testing.T, r Recipe)
	}{
		{
			name: "name only",
			json: `{"name":"Clean"}`,
			check: func(t *testing.T, r Recipe) {
				if r.Name != "Clean" {
					t.Fatalf("Name = %q", r.Name)
				}
				if r.Amp != nil || len(r.Params) != 0 || len(r.Scenes) != 0 {
					t.Fatalf("unexpected sections: %+v", r)
				}
			},
		},
		{
			name: "empty object",
			json: `{}`,
			check: func(t *testing.T, r Recipe) {
				if r.Name != "" {
					t.Fatalf("Name = %q", r.Name)
				}
			},
		},
		{
			name: "full recipe",
			json: `{
				"name":"Brown",
				"amp":{"channel":0,"type":"Brit 800","drive":7.5,"bass":5,"mid":6,"treble":4,"presence":3,"master":8},
				"params":[{"block":"Drive","channel":1,"index":2,"value":10}],
				"scenes":[{"scene":1,"channels":{"Amp":"B","Drive":"A"},"bypass":{"Reverb":true}}]
			}`,
			check: func(t *testing.T, r Recipe) {
				if r.Amp == nil {
					t.Fatal("Amp is nil")
				}
				if r.Amp.Channel != 0 || r.Amp.Type != "Brit 800" {
					t.Fatalf("Amp = %+v", r.Amp)
				}
				if r.Amp.Drive == nil || *r.Amp.Drive != 7.5 {
					t.Fatalf("Drive = %v", r.Amp.Drive)
				}
				if r.Amp.Master == nil || *r.Amp.Master != 8 {
					t.Fatalf("Master = %v", r.Amp.Master)
				}
				if len(r.Params) != 1 {
					t.Fatalf("Params = %+v", r.Params)
				}
				p := r.Params[0]
				if p.Block != "Drive" || p.Channel != 1 || p.Index == nil || *p.Index != 2 || p.Knob != "" || p.Value != 10 {
					t.Fatalf("param = %+v", p)
				}
				if len(r.Scenes) != 1 {
					t.Fatalf("Scenes = %+v", r.Scenes)
				}
				s := r.Scenes[0]
				if s.Scene != 1 || s.Channels["Amp"] != "B" || !s.Bypass["Reverb"] {
					t.Fatalf("scene = %+v", s)
				}
			},
		},
		{
			name: "knob param",
			json: `{"params":[{"block":"Delay","channel":0,"knob":"time","value":250},{"block":"Drive","channel":1,"index":2,"value":8}]}`,
			check: func(t *testing.T, r Recipe) {
				if len(r.Params) != 2 {
					t.Fatalf("Params = %+v", r.Params)
				}
				k := r.Params[0]
				if k.Block != "Delay" || k.Knob != "time" || k.Index != nil || k.Value != 250 {
					t.Fatalf("knob param = %+v (a knob value is in row units, never 0..10)", k)
				}
				i := r.Params[1]
				if i.Knob != "" || i.Index == nil || *i.Index != 2 {
					t.Fatalf("index param = %+v", i)
				}
			},
		},
		{
			name: "boundary values",
			json: `{"amp":{"channel":3,"drive":0,"bass":10},"params":[{"block":"Amp","channel":0,"index":0,"value":0}],"scenes":[{"scene":0,"channels":{"Amp":"A"}},{"scene":7,"channels":{"Amp":"D"}}]}`,
			check: func(t *testing.T, r Recipe) {
				if r.Amp.Channel != 3 || *r.Amp.Drive != 0 || *r.Amp.Bass != 10 {
					t.Fatalf("Amp = %+v", r.Amp)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Parse(strings.NewReader(tc.json))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			tc.check(t, r)
		})
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{"scene out of range", `{"scenes":[{"scene":9}]}`, "scene must be 0..7"},
		{"scene negative", `{"scenes":[{"scene":-1}]}`, "scene must be 0..7"},
		{"value out of range", `{"params":[{"block":"Amp","index":0,"value":11}]}`, "value must be 0..10"},
		{"value negative", `{"params":[{"block":"Amp","index":0,"value":-0.5}]}`, "value must be 0..10"},
		{"param channel out of range", `{"params":[{"block":"Amp","channel":4,"index":0,"value":5}]}`, "channel must be 0..3"},
		{"param channel negative", `{"params":[{"block":"Amp","channel":-1,"index":0,"value":5}]}`, "channel must be 0..3"},
		{"amp channel out of range", `{"amp":{"channel":4}}`, "channel must be 0..3"},
		{"amp value out of range", `{"amp":{"channel":0,"drive":11}}`, "value must be 0..10"},
		{"negative index", `{"params":[{"block":"Amp","index":-1,"value":5}]}`, "parameter index must be >= 0"},
		{"index and knob", `{"params":[{"block":"Drive","channel":0,"index":1,"knob":"drive","value":5}]}`, "AMBIGUOUS_PARAM"},
		{"bad channel letter", `{"scenes":[{"scene":0,"channels":{"Amp":"E"}}]}`, "channel must be A..D"},
		{"unknown field", `{"nope":1}`, "unknown field"},
		{"unknown nested field", `{"amp":{"channel":0,"gain":3}}`, "unknown field"},
		{"malformed json", `{"name":`, "unexpected EOF"},
		{"trailing data", `{"name":"A"} {"name":"B"}`, "trailing data"},
		{"top level array", `[1,2]`, "cannot unmarshal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tc.json))
			if err == nil {
				t.Fatalf("Parse(%s) = nil error, want %q", tc.json, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.want)
			}
		})
	}
}
