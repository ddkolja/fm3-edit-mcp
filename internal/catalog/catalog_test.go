package catalog

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// ---- helpers -------------------------------------------------------------

var blockKeys = []string{"block", "family", "effect_base", "cols", "ref_stride", "headline", "address_evidence"}

var paramKeys = []string{
	"block", "knob", "param_id", "symbol", "label", "kind", "encoding",
	"unit", "display_min", "display_max", "enum_count", "status", "evidence",
}

func keysOf(raw json.RawMessage) []string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkRawKeys audits the literal JSON key sets: every block object must have
// exactly the 7 block keys and every param row exactly the 13 row keys. A
// missing key is as much an error as an extra one.
func checkRawKeys(data []byte) error {
	var top struct {
		Blocks []json.RawMessage `json:"blocks"`
		Params []json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(data, &top); err != nil {
		return err
	}
	if len(top.Blocks) == 0 || len(top.Params) == 0 {
		return fmt.Errorf("RAW_KEYS: no blocks or params")
	}
	wantB := append([]string(nil), blockKeys...)
	wantP := append([]string(nil), paramKeys...)
	sort.Strings(wantB)
	sort.Strings(wantP)
	for i, raw := range top.Blocks {
		got := keysOf(raw)
		if strings.Join(got, ",") != strings.Join(wantB, ",") {
			return fmt.Errorf("RAW_KEYS: block %d keys %v, want %v", i, got, wantB)
		}
	}
	for i, raw := range top.Params {
		got := keysOf(raw)
		if strings.Join(got, ",") != strings.Join(wantP, ",") {
			return fmt.Errorf("RAW_KEYS: param %d keys %v, want %v", i, got, wantP)
		}
	}
	return nil
}

func mustLoad(t *testing.T, js string) *Catalog {
	t.Helper()
	c, err := Load(strings.NewReader(js))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return c
}

// baseCatalog is a minimal valid one-block, one-row catalog.
func baseCatalog() Catalog {
	return Catalog{
		Schema:   1,
		Firmware: "13.00",
		Source: Source{
			Repo:    "example/repo",
			Commit:  "abc1234",
			Files:   []string{"a.ts"},
			License: "Apache-2.0",
		},
		Blocks: []Block{{
			Block:           "Delay",
			Family:          "DELAY",
			EffectBase:      70,
			Cols:            []int{89},
			RefStride:       88,
			Headline:        []string{"mix"},
			AddressEvidence: "test",
		}},
		Params: []Param{{
			Block:      "Delay",
			Knob:       "mix",
			ParamID:    0,
			Symbol:     "DELAY_MIX",
			Label:      "Mix",
			Kind:       "float",
			Encoding:   EncKnob10,
			Unit:       "percent",
			DisplayMin: 0,
			DisplayMax: 10,
			EnumCount:  0,
			Status:     StatusAddress,
			Evidence:   "",
		}},
	}
}

func baseJSON(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(baseCatalog())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// ---- embedded catalog ----------------------------------------------------

func TestDefaultLoadsAndValidates(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(c.Blocks) != 9 {
		t.Fatalf("blocks = %d, want 9", len(c.Blocks))
	}
	if len(c.Params) == 0 {
		t.Fatal("no params")
	}
}

func TestDefaultIsCached(t *testing.T) {
	a, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	b, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("Default returned a new catalog on the second call")
	}
}

func TestEmbeddedRawKeys(t *testing.T) {
	if err := checkRawKeys(paramsJSON); err != nil {
		t.Fatal(err)
	}
}

// ---- Load ----------------------------------------------------------------

func TestLoadStrict(t *testing.T) {
	base := baseJSON(t)
	cases := []struct {
		name string
		js   string
		code string
		sub  string
	}{
		{"trailing data", base + "{}", "INVALID_CATALOG", "trailing data"},
		{"invalid json", `{"schema":1,"blocks":[`, "INVALID_CATALOG", "unexpected EOF"},
		{"unknown field", strings.Replace(base, `"evidence":""`, `"evidence":"","zzz":1`, 1), "INVALID_CATALOG", "unknown field"},
		{"unknown top field", strings.Replace(base, `"firmware":"13.00"`, `"firmware":"13.00","zzz":1`, 1), "INVALID_CATALOG", "unknown field"},
		{"missing schema", strings.Replace(base, `"schema":1,`, ``, 1), "INVALID_CATALOG", "schema 0"},
	}
	for _, tc := range cases {
		_, err := Load(strings.NewReader(tc.js))
		if err == nil {
			t.Errorf("%s: Load accepted bad input", tc.name)
			continue
		}
		if !strings.HasPrefix(err.Error(), tc.code+":") {
			t.Errorf("%s: err = %v, want prefix %s", tc.name, err, tc.code)
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.sub)
		}
	}
}

func TestLoadRejectsWrongSchema(t *testing.T) {
	js := strings.Replace(baseJSON(t), `"schema":1`, `"schema":2`, 1)
	_, err := Load(strings.NewReader(js))
	if err == nil {
		t.Fatal("Load accepted schema 2")
	}
	if got, want := err.Error(), "INVALID_CATALOG: schema 2, want 1"; got != want {
		t.Fatalf("err = %q, want %q", got, want)
	}
}

func TestRawKeysRejectMissingAndExtra(t *testing.T) {
	base := baseJSON(t)
	extra := strings.Replace(base, `"evidence":""`, `"evidence":"","zzz":1`, 1)
	missing := strings.Replace(base, `"kind":"float",`, ``, 1)
	if err := checkRawKeys([]byte(base)); err != nil {
		t.Fatalf("base rejected: %v", err)
	}
	if err := checkRawKeys([]byte(extra)); err == nil {
		t.Error("extra key not rejected")
	}
	if err := checkRawKeys([]byte(missing)); err == nil {
		t.Error("missing key not rejected")
	}
}

// ---- Validate ------------------------------------------------------------

func TestValidateAcceptsBase(t *testing.T) {
	if err := mustLoad(t, baseJSON(t)).Validate(); err != nil {
		t.Fatalf("base: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	mutate := func(f func(*Catalog)) Catalog {
		c := baseCatalog()
		f(&c)
		return c
	}
	amp := mutate(func(c *Catalog) {
		c.Blocks[0] = Block{Block: "Amp", Family: "DISTORT", EffectBase: 58, Cols: []int{144},
			RefStride: 144, Headline: []string{"drive"}, AddressEvidence: "x"}
		c.Params[0].Block = "Amp"
		c.Params[0].Knob = "drive"
		c.Params[0].Symbol = "DISTORT_DRIVE"
		c.Params[0].ParamID = 0
	})

	cases := []struct {
		name string
		code string
		cat  Catalog
	}{
		{"duplicate block", "DUPLICATE_BLOCK", mutate(func(c *Catalog) {
			c.Blocks = append(c.Blocks, c.Blocks[0])
		})},
		{"duplicate knob", "DUPLICATE_KNOB", mutate(func(c *Catalog) {
			p := c.Params[0]
			p.ParamID = 1
			c.Params = append(c.Params, p)
		})},
		{"duplicate param_id", "DUPLICATE_PARAM_ID", mutate(func(c *Catalog) {
			p := c.Params[0]
			p.Knob = "feed"
			p.Symbol = "DELAY_FEED"
			c.Params = append(c.Params, p)
		})},
		{"duplicate symbol", "DUPLICATE_SYMBOL", mutate(func(c *Catalog) {
			p := c.Params[0]
			p.Block = "Delay"
			p.Knob = "feed"
			p.ParamID = 1
			c.Params = append(c.Params, p)
		})},
		{"param_id >= ref_stride", "PARAM_ID_OUT_OF_RANGE", mutate(func(c *Catalog) {
			c.Params[0].ParamID = 88
		})},
		{"negative param_id", "PARAM_ID_OUT_OF_RANGE", mutate(func(c *Catalog) {
			c.Params[0].ParamID = -1
		})},
		{"address with unknown encoding", "INVALID_ADDRESS_STATUS", mutate(func(c *Catalog) {
			c.Params[0].Encoding = EncUnknown
		})},
		{"amp row is address", "INVALID_ADDRESS_STATUS", amp},
		{"type knob is address", "INVALID_ADDRESS_STATUS", mutate(func(c *Catalog) {
			c.Params[0].Knob = "type"
			c.Params[0].Symbol = "DELAY_TYPE"
			c.Blocks[0].Headline = []string{"type"}
		})},
		{"headline knob missing", "UNKNOWN_HEADLINE", mutate(func(c *Catalog) {
			c.Blocks[0].Headline = []string{"nope"}
		})},
		{"param block missing", "INVALID_CATALOG", mutate(func(c *Catalog) {
			c.Params[0].Block = "Chorus"
		})},
		{"bad knob name", "INVALID_KNOB_NAME", mutate(func(c *Catalog) {
			c.Params[0].Knob = "Mix!"
		})},
		{"uppercase knob", "INVALID_KNOB_NAME", mutate(func(c *Catalog) {
			c.Params[0].Knob = "Mix"
		})},
		{"bad encoding", "INVALID_ENCODING", mutate(func(c *Catalog) {
			c.Params[0].Encoding = "quadratic"
		})},
		{"bad status", "INVALID_STATUS", mutate(func(c *Catalog) {
			c.Params[0].Status = "maybe"
		})},
		{"enum without enum_count", "INVALID_ENUM_COUNT", mutate(func(c *Catalog) {
			c.Params[0].Encoding = EncEnum
			c.Params[0].EnumCount = 0
			c.Params[0].Status = StatusUnverified
		})},
		{"log with non-positive min", "INVALID_LOG_RANGE", mutate(func(c *Catalog) {
			c.Params[0].Encoding = EncLog
			c.Params[0].DisplayMin = 0
			c.Params[0].Status = StatusUnverified
		})},
		{"min > max", "INVALID_RANGE", mutate(func(c *Catalog) {
			c.Params[0].DisplayMin = 10
			c.Params[0].DisplayMax = 0
		})},
		{"no cols", "INVALID_CATALOG", mutate(func(c *Catalog) {
			c.Blocks[0].Cols = nil
		})},
		{"zero ref_stride", "INVALID_CATALOG", mutate(func(c *Catalog) {
			c.Blocks[0].RefStride = 0
		})},
		{"ref_stride exceeds cols", "REF_STRIDE_EXCEEDS_COLS", mutate(func(c *Catalog) {
			c.Blocks[0].RefStride = 90
		})},
		{"effect_base overlap", "EFFECT_BASE_OVERLAP", mutate(func(c *Catalog) {
			c.Blocks = append(c.Blocks, Block{Block: "Cab", Family: "CABINET", EffectBase: 71,
				Cols: []int{106}, RefStride: 106, AddressEvidence: "x"})
		})},
		{"empty block name", "INVALID_CATALOG", mutate(func(c *Catalog) {
			c.Blocks[0].Block = ""
			c.Params[0].Block = ""
		})},
	}
	for _, tc := range cases {
		err := tc.cat.Validate()
		if err == nil {
			t.Errorf("%s: Validate accepted %+v", tc.name, tc.cat)
			continue
		}
		if !strings.HasPrefix(err.Error(), tc.code+":") {
			t.Errorf("%s: err = %v, want prefix %s", tc.name, err, tc.code)
		}
	}
}

// ---- lookups -------------------------------------------------------------

func TestBlockAndByEffectID(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if b, ok := c.Block("Delay"); !ok || b.EffectBase != 70 {
		t.Fatalf("Block(Delay) = %+v %v", b, ok)
	}
	if _, ok := c.Block("Chorus"); ok {
		t.Fatal("Block(Chorus) found")
	}
	for _, tc := range []struct {
		eid      int
		block    string
		instance int
		ok       bool
	}{
		{58, "Amp", 1, true},
		{61, "Amp", 4, true},
		{62, "Cab", 1, true},
		{65, "Cab", 4, true},
		{54, "PEQ", 1, true},
		{146, "Gate", 1, true},
		{149, "Gate", 4, true},
		{0, "", 0, false},
		{46, "", 0, false},
		{150, "", 0, false},
	} {
		b, inst, ok := c.BlockByEffectID(tc.eid)
		if ok != tc.ok || inst != tc.instance || b.Block != tc.block {
			t.Errorf("BlockByEffectID(%d) = %q,%d,%v want %q,%d,%v", tc.eid, b.Block, inst, ok, tc.block, tc.instance, tc.ok)
		}
	}
}

func TestLookup(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Lookup("Delay", "time")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if p.Block != "Delay" || p.Knob != "time" {
		t.Fatalf("Lookup = %+v", p)
	}
	_, err = c.Lookup("Chorus", "time")
	if err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN_BLOCK") {
		t.Fatalf("unknown block err = %v", err)
	}
	for _, name := range []string{"Amp", "Cab", "Delay", "Drive", "GEQ", "Gate", "PEQ", "Pitch", "Reverb"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("UNKNOWN_BLOCK message lacks %s: %v", name, err)
		}
	}
	_, err = c.Lookup("Delay", "nope")
	if err == nil || !strings.HasPrefix(err.Error(), "UNKNOWN_KNOB") {
		t.Fatalf("unknown knob err = %v", err)
	}
	knobs := []string{}
	for _, p := range c.ParamsOf("Delay") {
		knobs = append(knobs, p.Knob)
	}
	sort.Strings(knobs)
	last := ""
	for _, k := range knobs {
		if k < last {
			t.Fatalf("UNKNOWN_KNOB list is not sorted: %v", knobs)
		}
		last = k
		if !strings.Contains(err.Error(), k) {
			t.Errorf("UNKNOWN_KNOB message lacks %q: %v", k, err)
		}
	}
}

func TestParamsSortedAndNil(t *testing.T) {
	c, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	ps := c.ParamsOf("Delay")
	if len(ps) == 0 {
		t.Fatal("no Delay params")
	}
	for i := 1; i < len(ps); i++ {
		if ps[i-1].ParamID > ps[i].ParamID {
			t.Fatalf("Params not sorted at %d: %d > %d", i, ps[i-1].ParamID, ps[i].ParamID)
		}
	}
	if got := c.ParamsOf("Chorus"); got != nil {
		t.Fatalf("Params(Chorus) = %v, want nil", got)
	}
}

func TestUsable(t *testing.T) {
	cases := []struct {
		status Status
		enc    Encoding
		want   bool
	}{
		{StatusVerified, EncKnob10, true},
		{StatusAddress, EncEnum, true},
		{StatusAddress, EncUnknown, false},
		{StatusUnverified, EncKnob10, false},
		{StatusUnverified, EncUnknown, false},
	}
	for _, tc := range cases {
		p := Param{Status: tc.status, Encoding: tc.enc}
		if got := p.Usable(); got != tc.want {
			t.Errorf("Usable(%s,%s) = %v, want %v", tc.status, tc.enc, got, tc.want)
		}
	}
	// the embedded catalog must expose at least one usable row
	c, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	usable := 0
	for _, p := range c.Params {
		if p.Usable() {
			usable++
		}
	}
	if usable == 0 {
		t.Fatal("no usable rows")
	}
}
