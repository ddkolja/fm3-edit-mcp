package device

import (
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nikolai/fm3-edit-mcp/internal/emulator"
	"github.com/nikolai/fm3-edit-mcp/internal/sysex"
)

func newSession(t *testing.T) (*Session, *emulator.Link) {
	t.Helper()
	l := emulator.NewLink()
	s := NewSession(l, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { _ = s.Close() })
	return s, l
}

func TestRequestStoredDump(t *testing.T) {
	s, _ := newSession(t)
	dump, err := s.RequestStoredDump(200, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if dump.Head.Payload == nil {
		t.Fatal("no head")
	}
	if len(dump.Chunks) != 8 {
		t.Fatalf("chunks=%d, want 8", len(dump.Chunks))
	}
}

func TestTimeoutWhenSilent(t *testing.T) {
	s, l := newSession(t)
	l.SetMute(true)
	_, err := s.RequestStoredDump(5, 150*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestConcurrentRequestsSerialize(t *testing.T) {
	s, _ := newSession(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			d, err := s.RequestStoredDump(slot, 3*time.Second)
			if err != nil {
				errs <- err
				return
			}
			if len(d.Chunks) != 8 {
				errs <- errShort
			}
		}(i + 100)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

var errShort = &shortErr{}

type shortErr struct{}

func (*shortErr) Error() string { return "short chunk list" }

func TestLateReplyDoesNotPoisonNextRequest(t *testing.T) {
	l := emulator.NewLink()
	s := NewSession(l, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer s.Close()

	// A stale footer from an earlier session arrives first.
	l.Push(sysex.Build(sysex.ModelFM3, FnPresetDumpFooter, []byte{1, 2, 3}))

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := s.RequestStoredDump(77, 2*time.Second); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("timeout")
	}
}

func TestEditBufferDump(t *testing.T) {
	s, _ := newSession(t)
	d, err := s.RequestEditBuffer(80*time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Bodies) != 3 {
		t.Fatalf("bodies=%d want 3", len(d.Bodies))
	}
}
