package main

import "testing"

func TestParseSlotRange(t *testing.T) {
	cases := []struct {
		spec    string
		lo, hi  int
		wantErr bool
	}{
		{"", 0, 511, false},
		{"7", 7, 7, false},
		{"505-511", 505, 511, false},
		{"511-505", 0, 0, true},
		{"abc", 0, 0, true},
		{"-3", 0, 0, true},
		{"0-99999", 0, 0, true},
	}
	for _, c := range cases {
		lo, hi, err := parseSlotRange(c.spec)
		if (err != nil) != c.wantErr {
			t.Fatalf("%q: err=%v, want error=%v", c.spec, err, c.wantErr)
		}
		if err != nil {
			continue
		}
		if lo != c.lo || hi != c.hi {
			t.Fatalf("%q: got %d-%d, want %d-%d", c.spec, lo, hi, c.lo, c.hi)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"Metallica MOP": "Metallica_MOP",
		"<EMPTY>":       "EMPTY",
		"a/b\\c:d*e?f":  "abcdef",
		"":              "preset",
		"кириллица":     "preset",
		"long-name-1234567890123456789012345678901234567890": "long-name-123456789012345678901234567890",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Fatalf("%q: got %q, want %q", in, got, want)
		}
	}
}
