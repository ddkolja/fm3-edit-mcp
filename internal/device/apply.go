package device

import (
	"fmt"
	"time"
)

// AmpChannelSpec is one channel's amp settings (display units, 0..10 knobs).
type AmpChannelSpec struct {
	Channel  int // 0..3
	TypeID   int
	Drive    float64
	Bass     float64
	Mid      float64
	Treble   float64
	Presence float64
	Master   float64
}

// ApplyAmpChannel switches the amp block to ch, writes type and knobs, and
// leaves the amp on that channel. Verified on FM3 fw 13.00.
func (s *Session) ApplyAmpChannel(effectID int, spec AmpChannelSpec, gap time.Duration) error {
	e := [2]byte{byte(effectID & 0x7F), byte((effectID >> 7) & 0x7F)}
	if err := s.SendRaw(buildFrame(0x0B, []byte{e[0], e[1], byte(spec.Channel)})); err != nil {
		return err
	}
	time.Sleep(gap)
	if err := s.SendRaw(BuildParamFrameTyped(AmpParamType, uint16(effectID), spec.TypeID)); err != nil {
		return err
	}
	time.Sleep(gap)
	set := func(param uint16, v float64) error {
		if err := s.SendRaw(BuildSetParamContinuous(uint16(effectID), param, float32(v/10.0))); err != nil {
			return err
		}
		time.Sleep(gap)
		return nil
	}
	if err := set(AmpParamDrive, spec.Drive); err != nil {
		return err
	}
	if err := set(AmpParamBass, spec.Bass); err != nil {
		return err
	}
	if err := set(AmpParamMid, spec.Mid); err != nil {
		return err
	}
	if err := set(AmpParamTreble, spec.Treble); err != nil {
		return err
	}
	if err := set(AmpParamPresence, spec.Presence); err != nil {
		return err
	}
	return set(AmpParamMaster, spec.Master)
}

// BuildParamFrameTyped is the discrete (type/model) write.
func BuildParamFrameTyped(paramID, effectID uint16, ordinal int) []byte {
	return BuildSetParamTyped(effectID, paramID, float32(ordinal))
}

// SetSceneChannelLive points scene (0-based) of a block at a channel: switch to
// the scene, select the channel, and leave; the caller stores afterwards.
func (s *Session) SetSceneChannelLive(effectID, scene, channel int, gap time.Duration) error {
	if err := s.SendRaw(buildFrame(0x0C, []byte{byte(scene)})); err != nil {
		return err
	}
	time.Sleep(gap)
	e := [2]byte{byte(effectID & 0x7F), byte((effectID >> 7) & 0x7F)}
	if err := s.SendRaw(buildFrame(0x0B, []byte{e[0], e[1], byte(channel)})); err != nil {
		return err
	}
	time.Sleep(gap)
	return nil
}

func buildFrame(fn byte, payload []byte) []byte {
	out := make([]byte, 0, len(payload)+8)
	out = append(out, 0xF0, 0x00, 0x01, 0x74, 0x11, fn)
	out = append(out, payload...)
	var cs byte
	for _, b := range out {
		cs ^= b
	}
	out = append(out, cs&0x7F, 0xF7)
	return out
}

// SwitchPresetLive sends the preset switch and waits.
func (s *Session) SwitchPresetLive(slot int, gap time.Duration) error {
	if err := s.SendRaw(BuildSwitchPreset(slot)); err != nil {
		return err
	}
	time.Sleep(gap)
	return nil
}

// StoreLive sends STORE for the slot and waits.
func (s *Session) StoreLive(slot int, gap time.Duration) error {
	if err := s.SendRaw(BuildStorePreset(slot)); err != nil {
		return err
	}
	time.Sleep(gap)
	return nil
}

// ErrVerifyFailed means the read-back after a write did not match the request.
type ErrVerifyFailed struct {
	Field string
	Want  string
	Got   string
}

func (e ErrVerifyFailed) Error() string {
	return fmt.Sprintf("VERIFY_FAILED: %s want %s got %s", e.Field, e.Want, e.Got)
}
