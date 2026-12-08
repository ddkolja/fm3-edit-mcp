package backup

import (
	"errors"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/device"
	"github.com/nikolai/fm3-edit-mcp/internal/patch"
)

// WaitStoredMatch polls the stored slot every 100 ms until its decoded raw_patch
// equals want, or the timeout elapses. A timeout returns (false, nil) so the
// caller can report a readback mismatch; an error is returned only when the
// device cannot be read at all (no usable dump came back on any poll).
func WaitStoredMatch(s *device.Session, slot int, want []byte, timeout time.Duration) (bool, error) {
	const pollInterval = 100 * time.Millisecond
	if len(want) == 0 {
		return false, errors.New("WaitStoredMatch: empty expected raw_patch")
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	readsOK := false
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		// Keep every read inside the polling window; 500 ms is ample for an
		// 8-chunk stored dump while still allowing several retries.
		readTimeout := 500 * time.Millisecond
		if remaining < readTimeout {
			readTimeout = remaining
		}
		got, err := storedRaw(s, slot, readTimeout)
		if err != nil {
			lastErr = err
		} else {
			readsOK = true
			if string(got) == string(want) {
				return true, nil
			}
		}
		if pause := time.Until(deadline); pause > 0 {
			if pause > pollInterval {
				pause = pollInterval
			}
			time.Sleep(pause)
		}
	}
	if !readsOK && lastErr != nil {
		return false, lastErr
	}
	return false, nil
}

// storedRaw reads a slot and returns its decoded raw_patch.
func storedRaw(s *device.Session, slot int, timeout time.Duration) ([]byte, error) {
	d, err := s.RequestStoredDump(slot, timeout)
	if err != nil {
		return nil, err
	}
	if d == nil || d.Footer.Payload == nil {
		return nil, device.ErrIncompleteDump
	}
	dec, err := patch.DecodeRawPatch(dumpChunks(d))
	if err != nil {
		return nil, err
	}
	return dec.RawPatch, nil
}
