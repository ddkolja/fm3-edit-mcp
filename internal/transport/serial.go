// Package transport owns the exclusive USB-CDC control channel of the FM3.
//
// The FM3 is not a USB-MIDI device: it exposes a CDC serial endpoint
// (/dev/tty.usbmodem* on macOS). The endpoint can be opened by one process at
// a time; FM3-Edit and Fractal-Bot hold it exclusively. We therefore fail with
// ErrDeviceBusy instead of stealing the port or killing the other process.
package transport

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"
)

// ErrDeviceBusy means another process (typically FM3-Edit) holds the port.
var ErrDeviceBusy = errors.New("DEVICE_BUSY: serial port is held by another process")

// ErrNotConnected means no FM3 control endpoint was found.
var ErrNotConnected = errors.New("DEVICE_NOT_FOUND: no /dev/tty.usbmodem* control port")

// Link is the minimal byte pipe the protocol layer needs.
type Link interface {
	Write(p []byte) (int, error)
	Read(p []byte) (int, error)
	Close() error
}

// SerialLink is a live serial connection.
type SerialLink struct {
	port serial.Port
	name string
	mu   sync.Mutex
}

// Name returns the device path.
func (l *SerialLink) Name() string { return l.name }

// Write sends raw bytes.
func (l *SerialLink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.port.Write(p)
}

// Read reads whatever is available.
func (l *SerialLink) Read(p []byte) (int, error) {
	if err := l.port.SetReadTimeout(50 * time.Millisecond); err != nil {
		return 0, err
	}
	return l.port.Read(p)
}

// Close releases the port.
func (l *SerialLink) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.port.Close()
}

// Open opens a control endpoint exclusively. portName may be empty to
// auto-detect.
func Open(portName string) (*SerialLink, error) {
	name := portName
	if name == "" {
		var err error
		name, err = Detect()
		if err != nil {
			return nil, err
		}
	}
	if busy, holder := IsBusy(name); busy {
		return nil, fmt.Errorf("%w (held by: %s)", ErrDeviceBusy, holder)
	}
	mode := &serial.Mode{BaudRate: 0, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit}
	p, err := serial.Open(name, mode)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "permission") || strings.Contains(low, "busy") || strings.Contains(low, "resource") {
			return nil, fmt.Errorf("%w: %v", ErrDeviceBusy, err)
		}
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	return &SerialLink{port: p, name: name}, nil
}

// Detect returns the first plausible FM3 control endpoint.
func Detect() (string, error) {
	matches, err := filepath.Glob("/dev/tty.usbmodem*")
	if err != nil {
		return "", err
	}
	for _, m := range matches {
		return m, nil
	}
	return "", ErrNotConnected
}

// IsBusy reports whether another process holds the port, plus its command line.
func IsBusy(name string) (bool, string) {
	out, err := exec.Command("lsof", "-w", name).Output()
	if err != nil && len(out) == 0 {
		return false, ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return false, ""
	}
	// lsof prints a header line then one line per holder.
	return true, strings.Join(strings.Fields(strings.Join(lines[1:], " ")), " ")
}
