package device

// FM3 amp parameter map, derived experimentally on the live unit
// (firmware 13.00, slot 199) by writing one parameter at a time, storing, and
// re-reading the slot.
//
// The values are fn=0x01 parameter ids; the continuous write uses sub-action
// 0x52 with float32(display/10). The rule "param = body word index + 6" holds
// for the amp block: drive w2 -> 8, bass w4 -> 10, mid w6 -> 12,
// treble w8 -> 14, master w10 -> 16, depth w32 -> 38, sag w38 -> 44,
// presence w40 -> 46.
//
// NOTE: these ids do NOT match the xLua/AM4-derived DISTORT ids published in
// fractal-midi (where drive=7, bass=8, ...). Writing 7 or 8 moves nothing; the
// FM3 fw 13 amp block answers to the even ids below.
const (
	AmpEffectID = 58 // grid eid for Amp 1 (Cab is 62)

	AmpParamType     = 6
	AmpParamDrive    = 8
	AmpParamBass     = 10
	AmpParamMid      = 12
	AmpParamTreble   = 14
	AmpParamMaster   = 16
	AmpParamDepth    = 38
	AmpParamSag      = 44
	AmpParamPresence = 46
)

// AmpKnobs maps a human knob name to its FM3 parameter id.
var AmpKnobs = map[string]uint16{
	"type":     AmpParamType,
	"drive":    AmpParamDrive,
	"bass":     AmpParamBass,
	"mid":      AmpParamMid,
	"treble":   AmpParamTreble,
	"master":   AmpParamMaster,
	"depth":    AmpParamDepth,
	"sag":      AmpParamSag,
	"presence": AmpParamPresence,
}
