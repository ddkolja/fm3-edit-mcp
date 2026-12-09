package cmdreg

import (
	"reflect"
	"strings"
	"testing"
)

// validDoc is the smallest document parse must accept: schema 1 and one
// command carrying exactly the seven contract keys.
const validDoc = `{"schema":1,"commands":[{
	"surface":"cli","name":"status","args":"","device":false,
	"writes":false,"status":"diagnostic","summary":"port"}]}`

func TestDefaultLoadsEmbeddedRegistry(t *testing.T) {
	r, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if r.Schema != 1 {
		t.Fatalf("schema = %d, want 1", r.Schema)
	}
	if got := r.Names("cli"); !reflect.DeepEqual(got, wantCLI) {
		t.Fatalf("cli names = %v, want %v", got, wantCLI)
	}
	if got := r.Names("mcp"); !reflect.DeepEqual(got, wantMCP) {
		t.Fatalf("mcp names = %v, want %v", got, wantMCP)
	}
	if got, want := len(r.Commands), len(wantCLI)+len(wantMCP); got != want {
		t.Fatalf("rows = %d, want %d", got, want)
	}
}

// wantCLI and wantMCP are the full command sets this card locks in. A new
// command must be added here together with its row (the sync tests compare
// the same sets against the code).
var wantCLI = []string{
	"backup", "bench", "buildmop", "chan", "clone", "commands", "create", "diag", "dump",
	"edit-buffer", "fingerprint", "inspect", "listen", "params", "patch", "probe",
	"probeparam", "push", "restore",
	"scene", "setamp", "setparam", "settype", "status", "store", "switch",
	"trysubs", "validate", "write",
}

var wantMCP = []string{
	"fm3_apply_recipe", "fm3_backup_preset", "fm3_backup_slots", "fm3_connect",
	"fm3_create_from_donor", "fm3_diagnostics", "fm3_disconnect", "fm3_export_syx",
	"fm3_get_connection_status", "fm3_get_device_info", "fm3_get_operation_history",
	"fm3_list_commands", "fm3_list_params", "fm3_prepare_save", "fm3_read_stored_preset",
	"fm3_restore_slots", "fm3_save_preset", "fm3_validate_syx",
}

func TestDefaultIsCached(t *testing.T) {
	a, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	b, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	if a != b {
		t.Fatal("Default returned a different registry on the second call")
	}
}

func TestNamesSortedAndFiltered(t *testing.T) {
	r, err := Default()
	if err != nil {
		t.Fatalf("Default: %v", err)
	}
	for _, surface := range []string{"cli", "mcp"} {
		names := r.Names(surface)
		for i := 1; i < len(names); i++ {
			if names[i-1] >= names[i] {
				t.Fatalf("%s names not strictly sorted at %d: %q >= %q", surface, i, names[i-1], names[i])
			}
		}
	}
	if got := r.Names("nope"); got != nil {
		t.Fatalf("Names(unknown) = %v, want nil", got)
	}
}

func TestValidateRejects(t *testing.T) {
	base := func() *Registry {
		return &Registry{Schema: 1, Commands: []Command{{
			Surface: "cli", Name: "status", Args: "", Device: false,
			Writes: false, Status: "diagnostic", Summary: "port",
		}}}
	}
	cases := []struct {
		name string
		mut  func(*Registry)
		want string
	}{
		{"bad schema", func(r *Registry) { r.Schema = 2 }, "CMDREG_SCHEMA"},
		{"no rows", func(r *Registry) { r.Commands = nil }, "CMDREG_EMPTY"},
		{"bad surface", func(r *Registry) { r.Commands[0].Surface = "rest" }, "CMDREG_SURFACE"},
		{"empty name", func(r *Registry) { r.Commands[0].Name = "" }, "CMDREG_NAME"},
		{"empty summary", func(r *Registry) { r.Commands[0].Summary = "" }, "CMDREG_SUMMARY"},
		{"bad status", func(r *Registry) { r.Commands[0].Status = "verified" }, "CMDREG_STATUS"},
		{"duplicate", func(r *Registry) { r.Commands = append(r.Commands, r.Commands[0]) }, "CMDREG_DUPLICATE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base()
			tc.mut(r)
			err := r.Validate()
			if err == nil {
				t.Fatalf("Validate accepted %s", tc.name)
			}
			if !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("error = %q, want prefix %q", err, tc.want)
			}
		})
	}
}

func TestValidateAccepts(t *testing.T) {
	r := &Registry{Schema: 1, Commands: []Command{
		{Surface: "cli", Name: "status", Device: false, Writes: false, Status: "diagnostic", Summary: "port state"},
		{Surface: "mcp", Name: "fm3_connect", Status: "diagnostic", Summary: "open the port"},
	}}
	if err := r.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

// TestParseRawKeys pins the seven-key row shape: a missing key and an extra key
// must both be rejected, while the reference document passes.
func TestParseRawKeys(t *testing.T) {
	if _, err := parse([]byte(validDoc)); err != nil {
		t.Fatalf("parse(valid) = %v", err)
	}

	missing := strings.Replace(validDoc, "\"args\":\"\",", "", 1)
	if _, err := parse([]byte(missing)); err == nil {
		t.Fatal("parse accepted a row without the args key")
	} else if !strings.HasPrefix(err.Error(), "CMDREG_KEYS") {
		t.Fatalf("missing-key error = %q, want CMDREG_KEYS prefix", err)
	}

	extra := strings.Replace(validDoc, "\"args\":\"\",", "\"args\":\"\",\"note\":\"x\",", 1)
	if _, err := parse([]byte(extra)); err == nil {
		t.Fatal("parse accepted a row with an extra key")
	}

	// null decodes to the zero value, so it must be rejected as a key error:
	// otherwise `"device": null` would silently mean false.
	nulls := []struct {
		old, new string
	}{
		{"\"args\":\"\"", "\"args\":null"},
		{"\"device\":false", "\"device\":null"},
	}
	for _, nc := range nulls {
		nullDoc := strings.Replace(validDoc, nc.old, nc.new, 1)
		_, err := parse([]byte(nullDoc))
		if err == nil {
			t.Fatalf("parse accepted %s", nc.new)
		}
		if !strings.HasPrefix(err.Error(), "CMDREG_KEYS") {
			t.Fatalf("null %s error = %q, want CMDREG_KEYS prefix", nc.new, err)
		}
	}

	if _, err := parse([]byte(validDoc + "{}")); err == nil {
		t.Fatal("parse accepted trailing data")
	}
}
