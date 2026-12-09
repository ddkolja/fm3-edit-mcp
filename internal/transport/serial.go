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
	"os"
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
//
// FM3_ALLOW_SHARED=1 relaxes the exclusivity gate: the endpoint is opened even
// when another process (FM3-Edit) holds it, and detection prefers the /dev/cu.*
// node. That is the only mode in which the line answers while the editor is
// open; reads work reliably, writes must be verified by readback.
func Open(portName string) (*SerialLink, error) {
	name := portName
	if name == "" {
		var err error
		name, err = Detect()
		if err != nil {
			return nil, err
		}
	}
	if !sharedAllowed() {
		if busy, holder := IsBusyAny(name); busy {
			return nil, fmt.Errorf("%w (held by: %s)", ErrDeviceBusy, holder)
		}
	}
	mode := &serial.Mode{BaudRate: 0, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit}
	p, err := serial.Open(name, mode)
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "permission") || strings.Contains(low, "busy") || strings.Contains(low, "resource") {
			// Name the holder: with FM3-Edit open the tty node reports free while
			// the cu node is EBUSY, and "serial port busy" alone sends the caller
			// hunting for a process that is not there.
			if busy, holder := IsBusyAny(name); busy {
				return nil, fmt.Errorf("%w: %v (held by: %s)", ErrDeviceBusy, err, holder)
			}
			return nil, fmt.Errorf("%w: %v", ErrDeviceBusy, err)
		}
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	return &SerialLink{port: p, name: name}, nil
}

// Detect returns the first plausible FM3 control endpoint. With
// FM3_ALLOW_SHARED=1 the callout (/dev/cu.*) node is preferred, because the
// dial-in node is EBUSY while FM3-Edit holds the device.
func Detect() (string, error) {
	shared := sharedAllowed()
	globs := []string{"/dev/tty.usbmodem*"}
	if shared {
		globs = []string{"/dev/cu.usbmodem*", "/dev/tty.usbmodem*"}
	}
	for _, g := range globs {
		matches, err := filepath.Glob(g)
		if err != nil {
			return "", err
		}
		for _, m := range matches {
			return m, nil
		}
	}
	return "", ErrNotConnected
}

// sharedAllowed reports whether the caller opted into opening the endpoint while
// another process (FM3-Edit) holds it.
func sharedAllowed() bool {
	v := strings.TrimSpace(os.Getenv("FM3_ALLOW_SHARED"))
	return v == "1" || strings.EqualFold(v, "true")
}

// IsBusyAny checks the given endpoint and its dial-in/call-out twin, so a holder
// of the other node is still reported.
func IsBusyAny(name string) (bool, string) {
	for _, n := range twins(name) {
		if busy, holder := IsBusy(n); busy {
			return true, holder
		}
	}
	return false, ""
}

// twins returns the /dev/tty.* and /dev/cu.* nodes of one device (the input plus
// its counterpart), or just name when it is not a usbmodem node.
func twins(name string) []string {
	switch {
	case strings.HasPrefix(name, "/dev/tty.usbmodem"):
		return []string{name, "/dev/cu." + strings.TrimPrefix(name, "/dev/tty.")}
	case strings.HasPrefix(name, "/dev/cu.usbmodem"):
		return []string{name, "/dev/tty." + strings.TrimPrefix(name, "/dev/cu.")}
	}
	return []string{name}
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
