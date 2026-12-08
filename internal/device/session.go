// Package device implements the request/response session over a transport.Link.
package device

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
	"github.com/nikolai/fm3-edit-mcp/internal/transport"
)

// ErrTimeout is returned when the device does not answer within the deadline.
var ErrTimeout = errors.New("DEVICE_TIMEOUT: no matching SysEx response")

// Session serializes every request sent to the FM3 and matches responses.
// All public methods are safe for concurrent use: the device answers one
// request at a time, so calls queue on mu.
type Session struct {
	link   transport.Link
	log    *slog.Logger
	mu     sync.Mutex
	inbox  chan []byte
	closed chan struct{}
	once   sync.Once
}

// NewSession starts the reader goroutine.
func NewSession(link transport.Link, log *slog.Logger) *Session {
	s := &Session{
		link:   link,
		log:    log,
		inbox:  make(chan []byte, 64),
		closed: make(chan struct{}),
	}
	go s.readLoop()
	return s
}

func (s *Session) readLoop() {
	buf := make([]byte, 4096)
	var pending []byte
	for {
		n, err := s.link.Read(buf)
		if err != nil {
			select {
			case <-s.closed:
				return
			default:
				s.log.Debug("read error", "err", err)
				return
			}
		}
		if n <= 0 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		pending = append(pending, buf[:n]...)
		frames, rest := sysex.SplitStream(pending)
		pending = rest
		for _, raw := range frames {
			select {
			case s.inbox <- raw:
			case <-s.closed:
				return
			}
		}
	}
}

// Close stops the reader and closes the link.
func (s *Session) Close() error {
	var err error
	s.once.Do(func() {
		close(s.closed)
		err = s.link.Close()
	})
	return err
}

// Send writes a frame without waiting for an answer.
func (s *Session) Send(fn byte, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	frame := sysex.Build(sysex.ModelFM3, fn, payload)
	_, err := s.link.Write(frame)
	return err
}

// Do sends a frame and waits for a response matching pred.
// Frames that do not match are kept as unsolicited traffic and returned via the
// second value so callers can log or ignore them.
func (s *Session) Do(fn byte, payload []byte, pred func(sysex.Frame) bool, timeout time.Duration) (sysex.Frame, []sysex.Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	frame := sysex.Build(sysex.ModelFM3, fn, payload)
	if _, err := s.link.Write(frame); err != nil {
		return sysex.Frame{}, nil, fmt.Errorf("write: %w", err)
	}

	deadline := time.After(timeout)
	var skipped []sysex.Frame
	for {
		select {
		case raw := <-s.inbox:
			f, err := sysex.Parse(raw)
			if err != nil {
				s.log.Debug("bad frame", "err", err, "bytes", fmt.Sprintf("% x", raw))
				continue
			}
			if pred(f) {
				return f, skipped, nil
			}
			skipped = append(skipped, f)
			if len(skipped) > 32 {
				skipped = skipped[1:]
			}
		case <-deadline:
			return sysex.Frame{}, skipped, ErrTimeout
		case <-s.closed:
			return sysex.Frame{}, skipped, errors.New("session closed")
		}
	}
}

// Listen collects every frame the device emits during d, without sending
// anything. Used for diagnostics (unsolicited traffic, NACKs, state bursts).
func (s *Session) Listen(d time.Duration) []sysex.Frame {
	var out []sysex.Frame
	deadline := time.After(d)
	for {
		select {
		case raw := <-s.inbox:
			if f, err := sysex.Parse(raw); err == nil {
				out = append(out, f)
			}
		case <-deadline:
			return out
		case <-s.closed:
			return out
		}
	}
}

// SendRaw writes bytes verbatim (used for .syx payloads).
func (s *Session) SendRaw(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.link.Write(b)
	return err
}
