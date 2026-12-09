package main

import "testing"

// parseBackupArgs is the testable part of `backup`: the device read needs the unit.
// Regression: `backup DIR --reclaim` used to take "--reclaim" as the DIR.
func TestParseBackupArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    backupOpts
		wantErr bool
	}{
		{name: "dir only", args: []string{"/tmp/bk"}, want: backupOpts{dir: "/tmp/bk"}},
		{name: "dir then reclaim", args: []string{"/tmp/bk", "--reclaim"}, want: backupOpts{dir: "/tmp/bk", reclaim: true}},
		{name: "reclaim then dir", args: []string{"--reclaim", "/tmp/bk"}, want: backupOpts{dir: "/tmp/bk", reclaim: true}},
		{
			name: "dir then slots then reclaim",
			args: []string{"/tmp/bk", "--slots", "511-511", "--reclaim"},
			want: backupOpts{dir: "/tmp/bk", slots: "511-511", reclaim: true},
		},
		{
			name: "reclaim, resume, slots, dir",
			args: []string{"--reclaim", "--resume", "--slots", "0-3", "/tmp/bk"},
			want: backupOpts{dir: "/tmp/bk", slots: "0-3", resume: true, reclaim: true},
		},
		{name: "reclaim alone is not a dir", args: []string{"--reclaim"}, want: backupOpts{reclaim: true}},
		{name: "slots without value", args: []string{"/tmp/bk", "--slots"}, wantErr: true},
		{name: "slots value is a flag", args: []string{"/tmp/bk", "--slots", "--reclaim"}, wantErr: true},
		{name: "unknown flag is not a dir", args: []string{"--bogus"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBackupArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Regression: `restore DIR --apply --reclaim` used to take "--reclaim" as the DIR,
// and --apply makes restore destructive.
func TestParseRestoreArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    restoreOpts
		wantErr bool
	}{
		{name: "dir only is a dry run", args: []string{"/tmp/bk"}, want: restoreOpts{dir: "/tmp/bk"}},
		{name: "dir then apply", args: []string{"/tmp/bk", "--apply"}, want: restoreOpts{dir: "/tmp/bk", apply: true}},
		{name: "apply stays a flag, not a dir", args: []string{"--apply"}, want: restoreOpts{apply: true}},
		{name: "dir then reclaim", args: []string{"/tmp/bk", "--reclaim"}, want: restoreOpts{dir: "/tmp/bk", reclaim: true}},
		{name: "reclaim then dir", args: []string{"--reclaim", "/tmp/bk"}, want: restoreOpts{dir: "/tmp/bk", reclaim: true}},
		{
			name: "report case: dir slots apply trailing reclaim",
			args: []string{"/tmp/bk-test", "--slots", "511-511", "--apply", "--reclaim"},
			want: restoreOpts{dir: "/tmp/bk-test", slots: "511-511", apply: true, reclaim: true},
		},
		{
			name: "flags first, dir last",
			args: []string{"--reclaim", "--apply", "--slots", "0-3", "/tmp/bk"},
			want: restoreOpts{dir: "/tmp/bk", slots: "0-3", apply: true, reclaim: true},
		},
		{name: "slots without value", args: []string{"/tmp/bk", "--slots"}, wantErr: true},
		{name: "slots value is a flag", args: []string{"/tmp/bk", "--slots", "--apply"}, wantErr: true},
		{name: "unknown flag is not a dir", args: []string{"--bogus"}, wantErr: true},
		{name: "resume is a backup flag only", args: []string{"/tmp/bk", "--resume"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRestoreArgs(tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Regression: a trailing `--slot` / `--drive` etc. indexed past the end of args and panicked.
func TestParseSetampArgs(t *testing.T) {
	t.Run("full set", func(t *testing.T) {
		o, err := parseSetampArgs([]string{"--slot", "12", "--ch", "c", "--type", "21", "--drive", "7.5", "--sag", "3", "--out", "/tmp/o.syx"})
		if err != nil {
			t.Fatal(err)
		}
		if o.slot != 12 || o.ch != 2 || o.outPath != "/tmp/o.syx" {
			t.Fatalf("got %+v", o)
		}
		if o.edit.TypeID == nil || *o.edit.TypeID != 21 {
			t.Fatalf("type: %+v", o.edit.TypeID)
		}
		if o.edit.Drive == nil || *o.edit.Drive != 7.5 || o.edit.Sag == nil || *o.edit.Sag != 3 {
			t.Fatalf("drive/sag: %+v %+v", o.edit.Drive, o.edit.Sag)
		}
		if o.edit.Bass != nil {
			t.Fatalf("unset bass must stay nil")
		}
	})
	t.Run("defaults", func(t *testing.T) {
		o, err := parseSetampArgs([]string{"--out", "x.syx"})
		if err != nil {
			t.Fatal(err)
		}
		if o.slot != -1 || o.ch != 0 {
			t.Fatalf("got %+v", o)
		}
	})
	for _, flag := range []string{"--slot", "--ch", "--out", "--type", "--drive", "--bass", "--mid", "--treble", "--master", "--presence", "--depth", "--sag"} {
		t.Run("trailing "+flag, func(t *testing.T) {
			if _, err := parseSetampArgs([]string{"--out", "x.syx", flag}); err == nil {
				t.Fatal("want error, got nil")
			}
		})
	}
	t.Run("value is a flag", func(t *testing.T) {
		if _, err := parseSetampArgs([]string{"--drive", "--out", "x.syx"}); err == nil {
			t.Fatal("want error, got nil")
		}
	})
	t.Run("unparsable number reads as 0", func(t *testing.T) {
		o, err := parseSetampArgs([]string{"--drive", "abc", "--out", "x.syx"})
		if err != nil {
			t.Fatal(err)
		}
		if o.edit.Drive == nil || *o.edit.Drive != 0 {
			t.Fatalf("drive: %+v", o.edit.Drive)
		}
	})
	t.Run("negative number is a value, not a flag", func(t *testing.T) {
		o, err := parseSetampArgs([]string{"--drive", "-3", "--out", "x.syx"})
		if err != nil {
			t.Fatal(err)
		}
		if o.edit.Drive == nil || *o.edit.Drive != -3 {
			t.Fatalf("drive: %+v", o.edit.Drive)
		}
	})
	t.Run("unknown flag", func(t *testing.T) {
		if _, err := parseSetampArgs([]string{"--out", "x.syx", "--bogus"}); err == nil {
			t.Fatal("want error, got nil")
		}
	})
	t.Run("stray positional", func(t *testing.T) {
		if _, err := parseSetampArgs([]string{"--out", "x.syx", "extra"}); err == nil {
			t.Fatal("want error, got nil")
		}
	})
}
