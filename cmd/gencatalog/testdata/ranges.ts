// excerpt of packages/fractal-midi/src/gen3/fm3/ranges.generated.ts
export const FM3_RANGES: Readonly<Record<string, Readonly<Record<number, Fm3ParamRange>>>> = {
  CABINET: {
    0: { kind: 'enum', displayMin: 0, displayMax: 3, scale: 1, step: 1, typecode: 0x10, enumCount: 4 }, // CABINET_BANK1
  },
  DELAY: {
    0: { kind: 'float', displayMin: 0, displayMax: 100, scale: 100, step: 0.001, typecode: 0x571 }, // DELAY_MIX
    3: { kind: 'enum', displayMin: 0, displayMax: 4, scale: 1, step: 1, typecode: 0xc0, enumCount: 5 }, // DELAY_BYPASSMODE
    6: { kind: 'enum', displayMin: 0, displayMax: 26, scale: 1, step: 0, typecode: 0x10, enumCount: 27 }, // DELAY_MODEL
    7: { kind: 'enum', displayMin: 0, displayMax: 7, scale: 1, step: 0, typecode: 0x10, enumCount: 8 }, // DELAY_TYPE
    8: { kind: 'float', displayMin: 0, displayMax: 10, scale: 10, step: 0.001, typecode: 0x571 }, // DELAY_TIME
    16: { kind: 'float', displayMin: 20, displayMax: 2000, scale: 1, step: 0, typecode: 0x241 }, // DELAY_LOCUT
  },
  DISTORT: {
    6: { kind: 'enum', displayMin: 0, displayMax: 330, scale: 1, step: 0, typecode: 0x10, enumCount: 331 }, // DISTORT_TYPE
    7: { kind: 'float', displayMin: 0, displayMax: 10, scale: 10, step: 0.001, typecode: 0x32 }, // DISTORT_DRIVE
    12: { kind: 'float', displayMin: 10, displayMax: 1000, scale: 1, step: 0, typecode: 0x241 }, // DISTORT_HPFREQ
    20: { kind: 'enum', displayMin: 0, displayMax: 26, scale: 1, step: 0, typecode: 0x10, enumCount: 27 }, // DISTORT_MODEL
  },
  FUZZ: {
    1: { kind: 'float', displayMin: -80, displayMax: 20, scale: 1, step: 0.1, typecode: 0x181 }, // FUZZ_LEVEL
    2: { kind: 'float', displayMin: 0, displayMax: 5, scale: 10, step: 0.001, typecode: 0x32 }, // FUZZ_MIX
    3: { kind: 'float', displayMin: 1, displayMax: 10, scale: 10, step: 0.001, typecode: 0x32 }, // FUZZ_MINOFF
  },
  GATE: {
    0: { kind: 'float', displayMin: 20, displayMax: 2000, scale: 1, step: 0, typecode: 0x241 }, // GATE_THRESH
  },
  GEQ: {
    0: { kind: 'float', displayMin: -80, displayMax: 20, scale: 1, step: 0.1, typecode: 0x531 }, // GEQ_LEVEL
  },
  PEQ: {
    0: { kind: 'float', displayMin: 20, displayMax: 20000, scale: 1, step: 0, typecode: 0x531 }, // PEQ_FREQ
  },
  PITCH: {
    0: { kind: 'float', displayMin: -24, displayMax: 24, scale: 1, step: 0.01, typecode: 0x531 }, // PITCH_SHIFT
  },
  REVERB: {
    0: { kind: 'enum', displayMin: 0, displayMax: 78, scale: 1, step: 0, typecode: 0x10, enumCount: 79 }, // REVERB_TYPE
    1: { kind: 'float', displayMin: 0, displayMax: 10, scale: 10, step: 0.001, typecode: 0x32 }, // REVERB_TIME
    2: { kind: 'float', displayMin: 0, displayMax: 100, scale: 100, step: 0.001, typecode: 0x32 }, // REVERB_MIX
  },
};

export const FM3_RANGE_SECTIONS: Readonly<Record<string, Fm3RangeFamilyMeta>> = {
  CABINET: { sectionTag: 11, stride: 106, recordCount: 110 },
  DELAY: { sectionTag: 13, stride: 88, recordCount: 88 },
  DISTORT: { sectionTag: 10, stride: 144, recordCount: 144 },
  FUZZ: { sectionTag: 25, stride: 43, recordCount: 43 },
  GATE: { sectionTag: 35, stride: 19, recordCount: 19 },
  GEQ: { sectionTag: 8, stride: 20, recordCount: 20 },
  PEQ: { sectionTag: 9, stride: 33, recordCount: 33 },
  PITCH: { sectionTag: 23, stride: 114, recordCount: 114 },
  REVERB: { sectionTag: 12, stride: 71, recordCount: 71 },
};
