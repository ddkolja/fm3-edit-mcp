// Package safety implements the two-phase save protocol that this project
// requires after an incident where the active edit buffer was written into an
// unrelated preset slot.
//
// Rules encoded here:
//   - persistent writes are disabled by default;
//   - a save requires a plan (target slot + verified identity of buffer and
//     target) and an explicit confirmation token with a short TTL;
//   - if the device state changes between prepare and save, the plan is void.
package safety

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrWriteDisabled is returned when persistent writes are not allowed.
var ErrWriteDisabled = errors.New("WRITE_DISABLED: persistent writes are disabled by default")

// ErrNoPlan means the confirmation token is unknown or expired.
var ErrNoPlan = errors.New("NO_SAVE_PLAN: unknown or expired confirmation token")

// ErrStateChanged means the device no longer matches the prepared state.
var ErrStateChanged = errors.New("STATE_CHANGED: device state changed after prepare")

// Plan is a reviewed, non-destructive description of an intended save.
type Plan struct {
	Token       string    `json:"token"`
	Created     time.Time `json:"created"`
	Expires     time.Time `json:"expires"`
	TargetSlot  int       `json:"target_slot"`
	TargetName  string    `json:"target_name"`
	BufferSlot  int       `json:"buffer_slot"`
	BufferName  string    `json:"buffer_name"`
	BackupPath  string    `json:"backup_path"`
	Fingerprint string    `json:"fingerprint"`
	Note        string    `json:"note"`
	// SourcePath is the .syx file whose raw_patch will be written.
	SourcePath string `json:"source_path,omitempty"`
	// SourceSHA256 pins the source file's raw_patch; a changed file voids the plan.
	SourceSHA256 string `json:"source_sha256,omitempty"`
	// TargetSHA256 pins the target slot's raw_patch; a changed device voids the plan.
	TargetSHA256 string `json:"target_sha256,omitempty"`
}

// Manager holds outstanding plans.
type Manager struct {
	mu    sync.Mutex
	plans map[string]Plan
	ttl   time.Duration
}

// NewManager creates a manager with the given plan lifetime.
func NewManager(ttl time.Duration) *Manager {
	return &Manager{plans: map[string]Plan{}, ttl: ttl}
}

// Prepare registers a plan and returns it with a fresh token.
func (m *Manager) Prepare(p Plan) (Plan, error) {
	if p.TargetSlot < 0 {
		return Plan{}, errors.New("target slot required")
	}
	tok := make([]byte, 8)
	if _, err := rand.Read(tok); err != nil {
		return Plan{}, err
	}
	p.Token = hex.EncodeToString(tok)
	p.Created = time.Now()
	p.Expires = p.Created.Add(m.ttl)
	m.mu.Lock()
	m.plans[p.Token] = p
	m.mu.Unlock()
	return p, nil
}

// Peek returns a plan without consuming it, so a caller can re-verify the live
// state before committing. An expired plan is reported as ErrNoPlan.
func (m *Manager) Peek(token string) (Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[token]
	if !ok {
		return Plan{}, ErrNoPlan
	}
	if time.Now().After(p.Expires) {
		delete(m.plans, token)
		return Plan{}, fmt.Errorf("%w: plan expired", ErrNoPlan)
	}
	return p, nil
}

// Confirm validates a token against the live state and consumes the plan.
func (m *Manager) Confirm(token string, currentBufferName string, currentBufferSlot int) (Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.plans[token]
	if !ok {
		return Plan{}, ErrNoPlan
	}
	delete(m.plans, token)
	if time.Now().After(p.Expires) {
		return Plan{}, fmt.Errorf("%w: plan expired", ErrNoPlan)
	}
	if p.BufferName != currentBufferName || p.BufferSlot != currentBufferSlot {
		return Plan{}, ErrStateChanged
	}
	return p, nil
}

// Cancel drops a plan.
func (m *Manager) Cancel(token string) {
	m.mu.Lock()
	delete(m.plans, token)
	m.mu.Unlock()
}
