package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/nikolai/fm3-edit-mcp/internal/cmdreg"
)

// TestCLIRegistrySync keeps internal/cmdreg/commands.json equal to the real
// command surface: every top-level `case` of `switch cmd` in main must have a
// cli row, and every cli row must still be dispatched.
func TestCLIRegistrySync(t *testing.T) {
	got := cliCaseNames(t)
	if len(got) == 0 {
		t.Fatal("no top-level case strings found in main.go")
	}
	reg, err := cmdreg.Default()
	if err != nil {
		t.Fatalf("cmdreg.Default: %v", err)
	}
	if missing, extra := diffNames(reg, "cli", got); len(missing)+len(extra) > 0 {
		t.Fatalf("registry out of sync with cmd/fm3ctl/main.go\nmissing from commands.json: %v\nextra in commands.json: %v",
			missing, extra)
	}
}

// TestCLIRegistryDriftBothWays proves the comparison reports both directions:
// a row dropped from a copy of the registry is "missing", and a bogus row with
// no case behind it is "extra". Only copies are mutated, never the file.
func TestCLIRegistryDriftBothWays(t *testing.T) {
	reg, err := cmdreg.Default()
	if err != nil {
		t.Fatalf("cmdreg.Default: %v", err)
	}
	got := cliCaseNames(t)
	if len(got) == 0 {
		t.Fatal("no top-level case strings found in main.go")
	}

	t.Run("missing row", func(t *testing.T) {
		cp := cloneRegistry(reg)
		cp.Commands = without(cp.Commands, "cli", "store")
		missing, extra := diffNames(cp, "cli", got)
		if !reflect.DeepEqual(missing, []string{"store"}) || len(extra) != 0 {
			t.Fatalf("missing = %v, extra = %v; want [store] and none", missing, extra)
		}
	})

	t.Run("extra row", func(t *testing.T) {
		cp := cloneRegistry(reg)
		cp.Commands = append(cp.Commands, cmdreg.Command{
			Surface: "cli", Name: "ghost", Status: "offline", Summary: "no case behind it",
		})
		missing, extra := diffNames(cp, "cli", got)
		if len(missing) != 0 || !reflect.DeepEqual(extra, []string{"ghost"}) {
			t.Fatalf("missing = %v, extra = %v; want none and [ghost]", missing, extra)
		}
	})
}

func TestCliCaseNamesFromFixture(t *testing.T) {
	// Only the switch inside func main tagged with the identifier `cmd` counts:
	// a nested switch with another tag and a switch cmd in another function
	// must be ignored.
	const src = `package main

func main() {
	cmd := "status"
	switch cmd {
	case "one", "two":
	}
	switch other {
	case "nested":
	}
}

func helper() {
	cmd := "x"
	switch cmd {
	case "helper":
	}
}
`
	got, err := cliCaseNamesFrom(src)
	if err != nil {
		t.Fatalf("cliCaseNamesFrom: %v", err)
	}
	if want := []string{"one", "two"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("case names = %v, want %v", got, want)
	}
}

// cliCaseNames returns the sorted case names of main.go.
func cliCaseNames(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	names, err := cliCaseNamesFrom(string(src))
	if err != nil {
		t.Fatalf("cliCaseNamesFrom(main.go): %v", err)
	}
	return names
}

// cliCaseNamesFrom parses src and returns the sorted string literals of every
// CaseClause of the switch statement inside func main whose tag is the
// identifier cmd. Nested switches (other tags) and cases in other functions
// are ignored.
func cliCaseNamesFrom(src string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "fixture.go", src, 0)
	if err != nil {
		return nil, err
	}
	var names []string
	var errCase error
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "main" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if errCase != nil {
				return false
			}
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			id, ok := sw.Tag.(*ast.Ident)
			if !ok || id.Name != "cmd" {
				return true
			}
			for _, stmt := range sw.Body.List {
				cc, ok := stmt.(*ast.CaseClause)
				if !ok {
					continue
				}
				for _, e := range cc.List {
					bl, ok := e.(*ast.BasicLit)
					if !ok || bl.Kind != token.STRING {
						errCase = fmt.Errorf("non-string case at %v", e.Pos())
						return false
					}
					s, err := strconv.Unquote(bl.Value)
					if err != nil {
						errCase = fmt.Errorf("unquote %s: %w", bl.Value, err)
						return false
					}
					names = append(names, s)
				}
			}
			return true
		})
	}
	if errCase != nil {
		return nil, errCase
	}
	sort.Strings(names)
	return names, nil
}

// diffNames compares the registry rows of one surface with the names found in
// code and returns what each side is missing, sorted: missing is present in
// code but absent from the registry, extra is in the registry with no code
// behind it.
func diffNames(reg *cmdreg.Registry, surface string, got []string) (missing, extra []string) {
	want := reg.Names(surface)
	inWant := make(map[string]bool, len(want))
	for _, n := range want {
		inWant[n] = true
	}
	inGot := make(map[string]bool, len(got))
	for _, n := range got {
		inGot[n] = true
	}
	for _, n := range got {
		if !inWant[n] {
			missing = append(missing, n)
		}
	}
	for _, n := range want {
		if !inGot[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}

// cloneRegistry returns a deep copy of reg so a test can mutate rows without
// touching the cached default or the embedded file.
func cloneRegistry(reg *cmdreg.Registry) *cmdreg.Registry {
	cp := &cmdreg.Registry{Schema: reg.Schema, Commands: make([]cmdreg.Command, 0, len(reg.Commands))}
	cp.Commands = append(cp.Commands, reg.Commands...)
	return cp
}

func without(cmds []cmdreg.Command, surface, name string) []cmdreg.Command {
	out := make([]cmdreg.Command, 0, len(cmds))
	for _, c := range cmds {
		if c.Surface == surface && c.Name == name {
			continue
		}
		out = append(out, c)
	}
	return out
}
