package body

import (
	"strings"
	"testing"
)

func findOne(t *testing.T, d []byte, cols int) ChainBlock {
	t.Helper()
	bs := FindBlocks(d, []int{cols})
	if len(bs) == 0 {
		t.Fatalf("no block with cols=%d", cols)
	}
	return bs[0]
}

func TestFindBlocksCounts(t *testing.T) {
	d := loadFixtureBody(t)
	cases := []struct {
		cols []int
		want int
	}{
		{[]int{37}, 2},
		{[]int{89}, 1},
		{[]int{88}, 0},
		{nil, 0},
	}
	for _, tc := range cases {
		if got := len(FindBlocks(d, tc.cols)); got != tc.want {
			t.Errorf("FindBlocks(%v) = %d blocks, want %d", tc.cols, got, tc.want)
		}
	}
}

func TestFindBlocksChainOrder(t *testing.T) {
	d := loadFixtureBody(t)
	bs := FindBlocks(d, []int{144, 106, 89, 37, 44, 71})
	if len(bs) != 7 {
		t.Fatalf("got %d blocks, want 7", len(bs))
	}
	for i := 1; i < len(bs); i++ {
		if bs[i].Pos <= bs[i-1].Pos {
			t.Errorf("blocks not in chain order: %d then %d", bs[i-1].Pos, bs[i].Pos)
		}
	}
}

func TestFindBlocksNoChain(t *testing.T) {
	if got := FindBlocks(make([]byte, 64), []int{144}); len(got) != 0 {
		t.Fatalf("got %d blocks from a body with no chain", len(got))
	}
}

func TestGetParamRawGolden(t *testing.T) {
	d := loadFixtureBody(t)
	cases := []struct {
		name   string
		cols   int
		ch, id int
		want   uint16
	}{
		{"amp 0/6", 144, 0, 6, 83},
		{"amp 0/7", 144, 0, 7, 24007},
		{"amp 0/8", 144, 0, 8, 26023},
		{"amp 1/7", 144, 1, 7, 32767},
		{"delay 0/3 (header region)", 89, 0, 3, 3},
		{"delay 0/8", 89, 0, 8, 680},
		{"delay 1/8", 89, 1, 8, 1022},
		{"delay 0/0", 89, 0, 0, 65534},
		{"drive 0/0", 44, 0, 0, 59},
		{"drive 0/1", 44, 0, 1, 0},
		{"drive 0/2", 44, 0, 2, 41414},
		{"drive 0/3", 44, 0, 3, 46306},
		{"reverb 0/0", 71, 0, 0, 37},
		{"reverb 0/1", 71, 0, 1, 806},
		{"reverb 0/13", 71, 0, 13, 65534},
	}
	for _, tc := range cases {
		b := findOne(t, d, tc.cols)
		got, err := GetParamRaw(d, b, tc.ch, tc.id)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: raw = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestSetParamRawRoundTripChangesTwoBytes(t *testing.T) {
	d := loadFixtureBody(t)
	b := findOne(t, d, 144)
	cp := append([]byte(nil), d...)

	old, err := GetParamRaw(cp, b, 1, 9)
	if err != nil {
		t.Fatal(err)
	}
	raw := ^old // differs from the stored word in both bytes
	if err := SetParamRaw(cp, b, 1, 9, raw); err != nil {
		t.Fatalf("SetParamRaw: %v", err)
	}
	got, err := GetParamRaw(cp, b, 1, 9)
	if err != nil || got != raw {
		t.Fatalf("GetParamRaw = (%#x, %v), want %#x", got, err, raw)
	}
	changed := 0
	for i := range d {
		if d[i] != cp[i] {
			changed++
		}
	}
	if changed != 2 {
		t.Fatalf("changed %d bytes, want exactly 2", changed)
	}
}

func TestParamOffsetMatchesLegacyFormula(t *testing.T) {
	d := loadFixtureBody(t)
	start := findChainStart(d)
	if start < 0 {
		t.Fatal("no chain")
	}
	checked := 0
	for _, en := range chainEntries(d, start) {
		if en.rows < 4 {
			continue
		}
		b := ChainBlock{Pos: en.pos, Cols: en.cols, Rows: en.rows}
		for ch := 0; ch <= 3; ch++ {
			for id := 6; id < en.cols; id++ {
				legacy := en.pos + BlockHeaderWords*2 + ch*en.cols*2 + (id-6)*2
				got, err := ParamOffset(b, ch, id)
				if err != nil {
					t.Fatalf("cols=%d ch=%d id=%d: %v", en.cols, ch, id, err)
				}
				if got != legacy {
					t.Fatalf("cols=%d ch=%d id=%d: offset %d, legacy %d", en.cols, ch, id, got, legacy)
				}
				checked++
			}
		}
	}
	if checked == 0 {
		t.Fatal("no block with rows >= 4 was checked")
	}
}

func TestParamErrors(t *testing.T) {
	d := loadFixtureBody(t)
	amp := findOne(t, d, 144)
	if amp.Rows < 4 {
		t.Fatalf("amp rows = %d", amp.Rows)
	}
	// Reuse a real chain position for a single-row block.
	single := ChainBlock{Pos: amp.Pos, Cols: 350, Rows: 1}

	cases := []struct {
		name   string
		b      ChainBlock
		ch, id int
		want   string
	}{
		{"channel 4", amp, 4, 0, "channel must be 0..3"},
		{"channel -1", amp, -1, 0, "channel must be 0..3"},
		{"channel 1 on rows==1", single, 1, 0, "channel must be 0..3"},
		{"param == cols", amp, 0, amp.Cols, "PARAM_OUT_OF_RANGE"},
		{"param -1", amp, 0, -1, "PARAM_OUT_OF_RANGE"},
	}
	for _, tc := range cases {
		if _, err := ParamOffset(tc.b, tc.ch, tc.id); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: ParamOffset err = %v, want %q", tc.name, err, tc.want)
		}
		if _, err := GetParamRaw(d, tc.b, tc.ch, tc.id); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: GetParamRaw err = %v, want %q", tc.name, err, tc.want)
		}
		before := append([]byte(nil), d...)
		if err := SetParamRaw(d, tc.b, tc.ch, tc.id, 1); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: SetParamRaw err = %v, want %q", tc.name, err, tc.want)
		}
		if string(before) != string(d) {
			t.Errorf("%s: body modified by rejected write", tc.name)
		}
	}
}

func TestParamRowsOneChannelZeroOK(t *testing.T) {
	single := ChainBlock{Pos: 0, Cols: 350, Rows: 1}
	if _, err := ParamOffset(single, 0, 349); err != nil {
		t.Fatalf("channel 0 on rows==1: %v", err)
	}
}

func TestParamTruncatedBody(t *testing.T) {
	d := loadFixtureBody(t)
	b := findOne(t, d, 144)
	off, err := ParamOffset(b, 0, 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{off, off + 1} { // word needs off and off+1 < len
		short := append([]byte(nil), d[:n]...)
		if _, err := GetParamRaw(short, b, 0, 7); err == nil || !strings.Contains(err.Error(), "BODY_TOO_SHORT") {
			t.Errorf("len %d: GetParamRaw err = %v, want BODY_TOO_SHORT", n, err)
		}
		if err := SetParamRaw(short, b, 0, 7, 5); err == nil || !strings.Contains(err.Error(), "BODY_TOO_SHORT") {
			t.Errorf("len %d: SetParamRaw err = %v, want BODY_TOO_SHORT", n, err)
		}
	}
	ok := append([]byte(nil), d[:off+2]...)
	if _, err := GetParamRaw(ok, b, 0, 7); err != nil {
		t.Errorf("exact-length body: %v", err)
	}
}
