package catalog

// FullScale is the device's raw full scale: the corpus holds 65534 (54x) and never 65535 for 0..10 knobs.
const FullScale = 65534

type Encoding string

const (
	EncEnum    Encoding = "enum"    // raw = ordinal
	EncKnob10  Encoding = "knob10"  // x = v/10
	EncLinear  Encoding = "linear"  // x = (v-min)/(max-min)
	EncLog     Encoding = "log"     // x = ln(v/min)/ln(max/min), min > 0
	EncUnknown Encoding = "unknown" // not writable by name
)

type Status string

const (
	StatusVerified   Status = "verified"   // address + encoding proven on hardware (evidence = report path)
	StatusAddress    Status = "address"    // body address proven by the corpus test; encoding enum|knob10
	StatusUnverified Status = "unverified" // not writable by name
)

type Source struct {
	Repo    string   `json:"repo"`
	Commit  string   `json:"commit"`
	Files   []string `json:"files"`
	License string   `json:"license"`
}

type Block struct {
	Block           string   `json:"block"`            // recipe-facing name: Amp Cab Reverb Delay Drive Pitch PEQ GEQ Gate
	Family          string   `json:"family"`           // ref family symbol: DISTORT CABINET REVERB DELAY FUZZ PITCH PEQ GEQ GATE
	EffectBase      int      `json:"effect_base"`      // grid eid of instance 1 (Amp 58, Cab 62, Reverb 66, Delay 70, Drive 118, Pitch 110, PEQ 54, GEQ 50, Gate 146)
	Cols            []int    `json:"cols"`             // fw 13.00 column counts seen in bodies (Delay [89], Drive [44], Amp [144], Cab [106], Reverb [71], Pitch [114], PEQ [33], GEQ [20], Gate [19])
	RefStride       int      `json:"ref_stride"`       // ref fn=0x1F stride (Delay 88, Drive 43, others = cols)
	Headline        []string `json:"headline"`         // main knobs, subset of this block's knobs; may be empty
	AddressEvidence string   `json:"address_evidence"` // e.g. "corpus full-20261208: 71 blocks, enum agreement 1.000 at shift 0"
}

type Param struct {
	Block      string   `json:"block"`
	Knob       string   `json:"knob"`     // lower(symbol without "<FAMILY>_"), ^[a-z0-9_]+$
	ParamID    int      `json:"param_id"` // == body array index == live wire id (H1); 0 <= id < ref_stride
	Symbol     string   `json:"symbol"`   // e.g. DELAY_TIME
	Label      string   `json:"label"`    // ref displayLabel, "" when absent
	Kind       string   `json:"kind"`     // ref ranges kind: "float" | "enum" | "" (missing in ranges)
	Encoding   Encoding `json:"encoding"`
	Unit       string   `json:"unit"` // ref params.ts unit, "" when absent
	DisplayMin float64  `json:"display_min"`
	DisplayMax float64  `json:"display_max"`
	EnumCount  int      `json:"enum_count"` // 0 unless enum
	Status     Status   `json:"status"`
	Evidence   string   `json:"evidence"`
}

type Catalog struct {
	Schema   int     `json:"schema"`   // 1
	Firmware string  `json:"firmware"` // "13.00"
	Source   Source  `json:"source"`
	Blocks   []Block `json:"blocks"`
	Params   []Param `json:"params"`
}
