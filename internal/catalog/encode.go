package catalog

import (
	"fmt"
	"math"
)

// Encode maps a display value to the raw 16-bit word the device stores.
// It does not look at Status: an unverified address may still be encoded.
func Encode(p Param, display float64) (uint16, error) {
	if p.Encoding == EncUnknown {
		return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has no known encoding", p.Block, p.Knob)
	}
	// NaN compares false against every bound, so it would slip through the
	// range checks below and quantize to raw 0 on the device.
	if math.IsNaN(display) || math.IsInf(display, 0) {
		return 0, fmt.Errorf("VALUE_OUT_OF_RANGE: %s.%s got non-finite value %v", p.Block, p.Knob, display)
	}
	switch p.Encoding {
	case EncEnum:
		if p.EnumCount < 1 {
			return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s is enum without enum_count", p.Block, p.Knob)
		}
		hi := float64(p.EnumCount - 1)
		if display < 0 || display > hi || display != math.Trunc(display) {
			return 0, fmt.Errorf("VALUE_OUT_OF_RANGE: %s.%s needs an integer in [0, %d], got %v",
				p.Block, p.Knob, p.EnumCount-1, display)
		}
		return uint16(display), nil
	case EncKnob10:
		if display < 0 || display > 10 {
			return 0, fmt.Errorf("VALUE_OUT_OF_RANGE: %s.%s needs [0, 10], got %v", p.Block, p.Knob, display)
		}
		return quantize(display / 10), nil
	case EncLinear:
		if display < p.DisplayMin || display > p.DisplayMax {
			return 0, fmt.Errorf("VALUE_OUT_OF_RANGE: %s.%s needs [%v, %v], got %v",
				p.Block, p.Knob, p.DisplayMin, p.DisplayMax, display)
		}
		if p.DisplayMax == p.DisplayMin {
			return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has an empty range", p.Block, p.Knob)
		}
		x := (display - p.DisplayMin) / (p.DisplayMax - p.DisplayMin)
		return quantize(x), nil
	case EncLog:
		if display < p.DisplayMin || display > p.DisplayMax {
			return 0, fmt.Errorf("VALUE_OUT_OF_RANGE: %s.%s needs [%v, %v], got %v",
				p.Block, p.Knob, p.DisplayMin, p.DisplayMax, display)
		}
		if p.DisplayMin <= 0 || p.DisplayMax <= p.DisplayMin {
			return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has a non-logarithmic range [%v, %v]",
				p.Block, p.Knob, p.DisplayMin, p.DisplayMax)
		}
		x := math.Log(display/p.DisplayMin) / math.Log(p.DisplayMax/p.DisplayMin)
		return quantize(x), nil
	}
	return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has encoding %q", p.Block, p.Knob, p.Encoding)
}

// DisplayUnit returns the unit to print next to a decoded value, or "" when
// the reference only carries a placeholder. params.json is generated and in
// this project is not edited by hand, so the placeholders are filtered here.
func DisplayUnit(unit string) string {
	switch unit {
	case "", "numeric", "unverified", "knob_0_10":
		return ""
	}
	return unit
}

// Decode is the inverse of Encode.
func Decode(p Param, raw uint16) (float64, error) {
	x := float64(raw) / FullScale
	switch p.Encoding {
	case EncEnum:
		return float64(raw), nil
	case EncKnob10:
		return x * 10, nil
	case EncLinear:
		return p.DisplayMin + x*(p.DisplayMax-p.DisplayMin), nil
	case EncLog:
		if p.DisplayMin <= 0 || p.DisplayMax <= p.DisplayMin {
			return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has a non-logarithmic range [%v, %v]",
				p.Block, p.Knob, p.DisplayMin, p.DisplayMax)
		}
		return p.DisplayMin * math.Pow(p.DisplayMax/p.DisplayMin, x), nil
	}
	return 0, fmt.Errorf("UNCALIBRATED_PARAM: %s.%s has no known encoding", p.Block, p.Knob)
}

// quantize rounds a normalised 0..1 value onto the device's raw scale.
func quantize(x float64) uint16 {
	return uint16(math.Floor(x*FullScale + 0.5))
}
