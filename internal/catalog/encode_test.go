package catalog

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func knob10Param() Param {
	return Param{Block: "Delay", Knob: "mix", Encoding: EncKnob10, DisplayMin: 0, DisplayMax: 10, Status: StatusAddress}
}

func linearParam() Param {
	return Param{Block: "Delay", Knob: "time", Encoding: EncLinear, DisplayMin: 0, DisplayMax: 100, Status: StatusVerified}
}

func logParam() Param {
	return Param{Block: "Delay", Knob: "feed", Encoding: EncLog, DisplayMin: 20, DisplayMax: 200, Status: StatusVerified}
}

func enumParam() Param {
	return Param{Block: "Delay", Knob: "type", Encoding: EncEnum, DisplayMin: 0, DisplayMax: 7, EnumCount: 8, Status: StatusVerified}
}

func TestEncodeGoldens(t *testing.T) {
	cases := []struct {
		name string
		p    Param
		v    float64
		want uint16
	}{
		{"knob10 half", knob10Param(), 5, 32767},
		{"knob10 tenth", knob10Param(), 1, 6553},
		{"knob10 quarter", knob10Param(), 2.5, 16384},
		{"knob10 max", knob10Param(), 10, 65534},
		{"knob10 zero", knob10Param(), 0, 0},
		{"log mid", logParam(), 100, 45806},
		{"log high", logParam(), 120, 50995},
		{"log min", logParam(), 20, 0},
		{"log max", logParam(), 200, 65534},
		{"linear low", linearParam(), 15, 9830},
		{"linear max", linearParam(), 100, 65534},
		{"linear min", linearParam(), 0, 0},
		{"enum last", enumParam(), 7, 7},
		{"enum first", enumParam(), 0, 0},
	}
	for _, tc := range cases {
		got, err := Encode(tc.p, tc.v)
		if err != nil {
			t.Errorf("%s: Encode(%v) error: %v", tc.name, tc.v, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: Encode(%v) = %d, want %d", tc.name, tc.v, got, tc.want)
		}
	}
}

func TestEncodeRejects(t *testing.T) {
	cases := []struct {
		name string
		p    Param
		v    float64
		code string
	}{
		{"unknown encoding", Param{Encoding: EncUnknown, DisplayMin: 0, DisplayMax: 10}, 5, "UNCALIBRATED_PARAM"},
		{"knob10 over", knob10Param(), 10.01, "VALUE_OUT_OF_RANGE"},
		{"knob10 under", knob10Param(), -0.01, "VALUE_OUT_OF_RANGE"},
		{"linear over", linearParam(), 100.01, "VALUE_OUT_OF_RANGE"},
		{"linear under", linearParam(), -1, "VALUE_OUT_OF_RANGE"},
		{"log over", logParam(), 201, "VALUE_OUT_OF_RANGE"},
		{"log under", logParam(), 19.9, "VALUE_OUT_OF_RANGE"},
		{"enum over", enumParam(), 8, "VALUE_OUT_OF_RANGE"},
		{"enum negative", enumParam(), -1, "VALUE_OUT_OF_RANGE"},
		{"enum fraction", enumParam(), 2.5, "VALUE_OUT_OF_RANGE"},
	}
	for _, tc := range cases {
		_, err := Encode(tc.p, tc.v)
		if err == nil {
			t.Errorf("%s: Encode(%v) accepted", tc.name, tc.v)
			continue
		}
		if !strings.HasPrefix(err.Error(), tc.code) {
			t.Errorf("%s: err = %v, want prefix %s", tc.name, err, tc.code)
		}
	}
}

// NaN must never reach quantize: it would slip past every bound check and
// write raw 0 to the device.
func TestEncodeRejectsNonFinite(t *testing.T) {
	params := []struct {
		name string
		p    Param
	}{
		{"knob10", knob10Param()},
		{"linear", linearParam()},
		{"log", logParam()},
		{"enum", enumParam()},
	}
	values := map[string]float64{
		"NaN":  math.NaN(),
		"+Inf": math.Inf(1),
		"-Inf": math.Inf(-1),
	}
	for _, pp := range params {
		for name, v := range values {
			raw, err := Encode(pp.p, v)
			if err == nil {
				t.Errorf("%s %s: Encode returned (%d, nil), want VALUE_OUT_OF_RANGE", pp.name, name, raw)
				continue
			}
			if !strings.HasPrefix(err.Error(), "VALUE_OUT_OF_RANGE:") {
				t.Errorf("%s %s: err = %v, want prefix VALUE_OUT_OF_RANGE", pp.name, name, err)
			}
		}
	}
	// an unknown encoding is reported before the value is looked at
	if _, err := Encode(Param{Encoding: EncUnknown}, math.NaN()); err == nil ||
		!strings.HasPrefix(err.Error(), "UNCALIBRATED_PARAM:") {
		t.Errorf("unknown encoding with NaN: err = %v, want UNCALIBRATED_PARAM", err)
	}
}

func TestDecodeGoldens(t *testing.T) {
	cases := []struct {
		name string
		p    Param
		raw  uint16
		want float64
		tol  float64
	}{
		{"knob10 half", knob10Param(), 32767, 5, 0.001},
		{"knob10 zero", knob10Param(), 0, 0, 0.001},
		{"knob10 max", knob10Param(), 65534, 10, 0.001},
		{"linear mid", linearParam(), 9830, 15, 0.01},
		{"linear max", linearParam(), 65534, 100, 0.001},
		{"log mid", logParam(), 45806, 100, 0.1},
		{"log max", logParam(), 65534, 200, 0.001},
		{"log min", logParam(), 0, 20, 0.001},
		{"enum", enumParam(), 7, 7, 0},
	}
	for _, tc := range cases {
		got, err := Decode(tc.p, tc.raw)
		if err != nil {
			t.Errorf("%s: Decode(%d) error: %v", tc.name, tc.raw, err)
			continue
		}
		if math.Abs(got-tc.want) > tc.tol {
			t.Errorf("%s: Decode(%d) = %v, want %v", tc.name, tc.raw, got, tc.want)
		}
	}
	if _, err := Decode(Param{Encoding: EncUnknown}, 1); err == nil || !strings.HasPrefix(err.Error(), "UNCALIBRATED_PARAM") {
		t.Fatalf("Decode unknown encoding err = %v", err)
	}
}

// TestRoundTrip re-encodes the decoded value and demands the same raw word:
// that is the tightest form of "within one display step".
func TestRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		p    Param
		v    float64
	}{
		{"knob10", knob10Param(), 3.7},
		{"knob10 max", knob10Param(), 10},
		{"linear", linearParam(), 42.42},
		{"linear min", linearParam(), 0},
		{"log low", logParam(), 25},
		{"log mid", logParam(), 100},
		{"log high", logParam(), 190},
	}
	for _, tc := range cases {
		raw, err := Encode(tc.p, tc.v)
		if err != nil {
			t.Fatalf("%s: Encode: %v", tc.name, err)
		}
		back, err := Decode(tc.p, raw)
		if err != nil {
			t.Fatalf("%s: Decode: %v", tc.name, err)
		}
		raw2, err := Encode(tc.p, back)
		if err != nil {
			t.Fatalf("%s: re-Encode(%v): %v", tc.name, back, err)
		}
		if raw2 != raw {
			t.Errorf("%s: raw %d -> %v -> raw %d", tc.name, raw, back, raw2)
		}
		if err := inOneStep(tc.p, tc.v, back); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// inOneStep reports whether back is within one quantisation step of v.
func inOneStep(p Param, v, back float64) error {
	var step float64
	switch p.Encoding {
	case EncKnob10:
		step = 10.0 / FullScale
	case EncLinear:
		step = (p.DisplayMax - p.DisplayMin) / FullScale
	case EncLog:
		step = v * math.Log(p.DisplayMax/p.DisplayMin) / FullScale
	case EncEnum:
		step = 1
	default:
		return nil
	}
	if math.Abs(back-v) > step*1.01 {
		return fmt.Errorf("back %v is more than one step (%v) from %v", back, step, v)
	}
	return nil
}
