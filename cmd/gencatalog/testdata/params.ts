// excerpt of packages/fractal-midi/src/gen3/fm3/params.ts
export const FM3_PARAMS: readonly Param[] = [
  { family: 'CABINET', paramId: 0, name: 'CABINET_BANK1', displayLabel: 'Bank', unit: 'enum' }, // inferred
  { family: 'DELAY', paramId: 0, name: 'DELAY_MIX', displayLabel: 'Mix', unit: '%' }, // inferred
  // deliberately out of param-id order: the generator must sort, not trust the file
  { family: 'DELAY', paramId: 16, name: 'DELAY_LOCUT', displayLabel: 'Low Cut', unit: 'hz' },
  { family: 'DELAY', paramId: 3, name: 'DELAY_BYPASSMODE', displayLabel: 'Bypass Mode', unit: 'enum' },
  { family: 'DELAY', paramId: 6, name: 'DELAY_MODEL', displayLabel: 'Type', unit: 'enum' },
  { family: 'DELAY', paramId: 7, name: 'DELAY_TYPE', displayLabel: 'Type', unit: 'enum' },
  { family: 'DELAY', paramId: 8, name: 'DELAY_TIME', displayLabel: 'Time', unit: 'ms' }, // 0..10 but not 0x32
  { family: 'DELAY', paramId: 40, name: 'DELAY_MISSING', displayLabel: 'Missing' },
  { family: 'DELAY', paramId: 200, name: 'DELAY_TABLE', displayLabel: 'Table' }, // table record: id >= stride
  { family: 'DISTORT', paramId: 6, name: 'DISTORT_TYPE', displayLabel: 'Type', unit: 'enum' },
  { family: 'DISTORT', paramId: 7, name: 'DISTORT_DRIVE', displayLabel: 'Drive', unit: 'numeric' },
  { family: 'DISTORT', paramId: 12, name: 'DISTORT_HPFREQ', displayLabel: 'Low Cut', unit: 'hz' },
  { family: 'DISTORT', paramId: 20, name: 'DISTORT_MODEL', unit: 'enum' },
  { family: 'FUZZ', paramId: 1, name: 'FUZZ_LEVEL' }, // no displayLabel, no unit
  { family: 'FUZZ', paramId: 2, name: 'FUZZ_MIX', displayLabel: 'Mix', unit: '%' }, // 0x32 but range 0..5
  { family: 'FUZZ', paramId: 3, name: 'FUZZ_MINOFF', displayLabel: 'Min Offset', unit: 'numeric' }, // 0x32, 1..10
  { family: 'GATE', paramId: 0, name: 'GATE_THRESH', displayLabel: 'Threshold', unit: 'db' },
  { family: 'GEQ', paramId: 0, name: 'GEQ_LEVEL', displayLabel: 'Level', unit: 'db' },
  { family: 'PEQ', paramId: 0, name: 'PEQ_FREQ', displayLabel: 'Frequency', unit: 'hz' },
  { family: 'PITCH', paramId: 0, name: 'PITCH_SHIFT', displayLabel: 'Shift', unit: 'semitones' },
  { family: 'REVERB', paramId: 0, name: 'REVERB_TYPE', displayLabel: 'Type', unit: 'enum' }, // non-Amp type knob
  { family: 'REVERB', paramId: 1, name: 'REVERB_TIME', displayLabel: 'Time', unit: 's' }, // 0x32 0..10 -> knob10
  { family: 'REVERB', paramId: 2, name: 'REVERB_MIX', displayLabel: 'Mix', unit: '%' }, // 0x32 but range 0..100
];
