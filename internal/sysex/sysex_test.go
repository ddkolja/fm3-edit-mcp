package sysex

import (
	"bytes"
	"testing"
)

// Frames captured from FM3 firmware 13.00 during this project.
func TestChecksumOnCapturedFrames(t *testing.T) {
	cases := [][]byte{
		{0xF0, 0x00, 0x01, 0x74, 0x11, 0x0B, 0x3A, 0x00, 0x00, 0x25, 0xF7},
		{0xF0, 0x00, 0x01, 0x74, 0x11, 0x01, 0x09, 0x00, 0x3E, 0x00, 0x1F, 0x00, 0x00, 0x00, 0x00, 0x7C, 0x03, 0x00, 0x00, 0x00, 0x00, 0x42, 0xF7},
	}
	for i, c := range cases {
		f, err := Parse(c)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if f.Model != ModelFM3 || f.Fn == 0 {
			t.Fatalf("case %d: bad frame %+v", i, f)
		}
		// Rebuild must be byte-identical.
		if got := Build(f.Model, f.Fn, f.Payload); !bytes.Equal(got, c) {
			t.Fatalf("case %d: rebuild mismatch\n got % 02x\nwant % 02x", i, got, c)
		}
	}
}

func TestParseRejectsCorruptChecksum(t *testing.T) {
	c := []byte{0xF0, 0x00, 0x01, 0x74, 0x11, 0x0B, 0x3A, 0x00, 0x00, 0x26, 0xF7}
	if _, err := Parse(c); err == nil {
		t.Fatal("expected checksum error")
	}
}

func TestEncodeDecode14(t *testing.T) {
	for _, v := range []uint16{0, 1, 62, 127, 128, 255, 16383} {
		e := Encode14(v)
		if got := Decode14(e[0], e[1]); got != v {
			t.Fatalf("%d -> %v -> %d", v, e, got)
		}
	}
}

func TestSplitStreamPartial(t *testing.T) {
	a := Build(ModelFM3, 0x01, []byte{1, 2, 3})
	b := Build(ModelFM3, 0x02, []byte{4, 5})
	stream := append(append(append([]byte{}, a...), b[:4]...), nil...)
	frames, rest := SplitStream(stream)
	if len(frames) != 1 {
		t.Fatalf("want 1 frame, got %d", len(frames))
	}
	rest = append(rest, b[4:]...)
	frames2, rest2 := SplitStream(rest)
	if len(frames2) != 1 || len(rest2) != 0 {
		t.Fatalf("second pass: frames=%d rest=%d", len(frames2), len(rest2))
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte{0xF0, 0x00, 0x01, 0x74, 0x11, 0x0B, 0x3A, 0x00, 0x00, 0x25, 0xF7})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = Parse(b) // must never panic
	})
}
