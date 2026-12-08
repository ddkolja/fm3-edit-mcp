package main

import "testing"

// parseCreateArgs is the only part of `create` that is testable without a
// device: the donor read, the recipe apply and the write all need the unit.
func TestParseCreateArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    createOpts
		wantErr bool
	}{
		{
			name: "slot donor with apply",
			args: []string{"--from", "200", "--recipe", "/tmp/r.json", "--to", "511", "--apply"},
			want: createOpts{from: 200, recipe: "/tmp/r.json", to: 511, apply: true},
		},
		{
			name: "file donor preview",
			args: []string{"--file", "/tmp/d.syx", "--recipe", "r.json", "--to", "511"},
			want: createOpts{from: -1, file: "/tmp/d.syx", recipe: "r.json", to: 511},
		},
		{
			name: "slot 0 is a donor, not a missing flag",
			args: []string{"--from", "0", "--recipe", "r.json", "--to", "0"},
			want: createOpts{from: 0, recipe: "r.json", to: 0},
		},
		{name: "no donor", args: []string{"--recipe", "r.json", "--to", "511"}, wantErr: true},
		{name: "both donors", args: []string{"--from", "200", "--file", "/tmp/d.syx", "--recipe", "r.json", "--to", "511"}, wantErr: true},
		{name: "no recipe", args: []string{"--from", "200", "--to", "511"}, wantErr: true},
		{name: "no target", args: []string{"--from", "200", "--recipe", "r.json"}, wantErr: true},
		{name: "missing value", args: []string{"--from"}, wantErr: true},
		{name: "non-numeric slot", args: []string{"--from", "twenty", "--recipe", "r.json", "--to", "511"}, wantErr: true},
		{name: "unknown flag", args: []string{"--from", "200", "--recipe", "r.json", "--to", "511", "--dry"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCreateArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseCreateArgs(%v) = %+v, want an error", tc.args, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseCreateArgs(%v): %v", tc.args, err)
			}
			if got != tc.want {
				t.Fatalf("parseCreateArgs(%v) = %+v, want %+v", tc.args, got, tc.want)
			}
		})
	}
}
